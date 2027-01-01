package backup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/database"
)

// RuntimeOptions contains the resolved server settings needed for scheduled
// backups. Snapshot stays a callback so all archive reads share one T0.
type RuntimeOptions struct {
	Primary         string
	ConfigDir       string
	DataDir         string
	CacheDir        string
	Project         string
	InternalName    string
	PrimaryExplicit bool
	AppVersion      string
	SourceDriver    string
	DatabasePath    string
	Password        []byte
	Compliance      bool
	Retention       RetentionPolicy
	RetentionValue  string
	RestoreLimits   VerifyLimits
	DiskThreshold   int
	CurrentValues   func() map[string]any
	Store           *database.Store
	Values          map[string]any
	Warn            func(string, ...any)
	Notify          func(context.Context, string, string, string) error
	Now             func() time.Time
	VolumeStats     func(string) (int64, int64, error)
}

// Runtime coordinates fallback selection and persistent scheduled backup runs.
type Runtime struct {
	options        RuntimeOptions
	fallback       *Fallback
	mu             sync.Mutex
	noticeMu       sync.Mutex
	failureNotices map[string]time.Time
}

const failureAuditTimeout = 10 * time.Second

func NewRuntime(options RuntimeOptions) (*Runtime, error) {
	if options.Primary == "" || options.ConfigDir == "" || options.DataDir == "" || options.CacheDir == "" || options.Project == "" || options.InternalName == "" || options.AppVersion == "" || options.SourceDriver == "" || options.Store == nil {
		return nil, errors.New("backup runtime paths, identity, version, driver, and store are required")
	}
	if options.Retention.MaxBackups < 1 {
		options.Retention.MaxBackups = 1
	}
	if options.DiskThreshold <= 0 || options.DiskThreshold > 100 {
		options.DiskThreshold = 90
	}
	options.RestoreLimits = RestoreLimitsFromValues(options.Values, options.Warn)
	if err := ensureStaging(options.CacheDir); err != nil {
		return nil, err
	}
	if _, err := CleanStaleSnapshots(options.CacheDir); err != nil {
		return nil, err
	}
	return &Runtime{options: options, fallback: &Fallback{Primary: options.Primary, DataDir: options.DataDir, InternalName: options.InternalName, PrimaryExplicit: options.PrimaryExplicit}, failureNotices: make(map[string]time.Time)}, nil
}

// SyncBack attempts to move completed fallback archives to the primary target.
func (runtime *Runtime) SyncBack() error {
	return runtime.SyncBackContext(context.Background())
}

// SyncBackContext syncs completed fallback archives while honoring the caller's deadline.
func (runtime *Runtime) SyncBackContext(ctx context.Context) error {
	if runtime == nil {
		return errors.New("backup runtime is nil")
	}
	if ctx == nil {
		return errors.New("backup sync context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.refreshSettings()
	synced, err := runtime.fallback.SyncBack()
	if err != nil {
		return err
	}
	if err := runtime.recordSynced(ctx, synced); err != nil {
		return err
	}
	directory, usedFallback, err := runtime.fallback.Target()
	if err != nil || usedFallback {
		return err
	}
	retention := runtime.options.Retention
	if runtime.options.RetentionValue != "" {
		volumeSize, sizeErr := VolumeSize(directory.Path())
		if sizeErr != nil {
			return sizeErr
		}
		retention.MaxTotalSize, sizeErr = ParseMaxTotalSize(runtime.options.RetentionValue, volumeSize)
		if sizeErr != nil {
			return sizeErr
		}
	}
	deleted, err := ApplyRetention(directory, runtime.options.Project, retention)
	if err != nil {
		return err
	}
	for _, filename := range deleted {
		if err := runtime.options.Store.DeleteBackup(context.Background(), filename); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("remove retained backup catalog entry: %w", err)
		}
	}
	return nil
}

func (runtime *Runtime) RunDaily(ctx context.Context) error {
	if runtime == nil {
		return errors.New("backup runtime is nil")
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.refreshSettings()
	if runtime.options.Compliance && len(runtime.options.Password) == 0 {
		err := errors.New("backup blocked by compliance mode: set backup.encryption.password")
		return runtime.recordAndNotifyFailure(ctx, "backup_daily", err, "reason=compliance_encryption_required", true)
	}
	manager, usedFallback, err := runtime.manager(ctx)
	if err != nil {
		return runtime.recordAndNotifyFailure(ctx, "backup_daily", err, "error="+err.Error(), true)
	}
	if usedFallback && runtime.options.Warn != nil {
		runtime.options.Warn("backup.fallback", "primary", runtime.options.Primary, "fallback", runtime.fallbackPath())
	}
	result, err := manager.CreateDaily(ctx, runtime.options.Password, runtime.options.Retention)
	if err != nil {
		return runtime.recordAndNotifyFailure(ctx, "backup_daily", err, "error="+err.Error(), true)
	}
	if err := runtime.fallback.RecordSuccessful(manager.options.Directory.Path()); err != nil {
		return err
	}
	if err := runtime.recordEvent(ctx, "backup.created", "info", fmt.Sprintf("filename=%s encrypted=%t verification=passed", result.FullFilename, result.Full.Encrypted)); err != nil {
		return err
	}
	if result.Incremental != nil {
		if err := runtime.recordEvent(ctx, "backup.daily_updated", "info", "filename="+runtime.options.Project+"-daily.tar.gz"); err != nil {
			return err
		}
	}
	fullInfo, err := manager.Get(ctx, result.FullFilename)
	if err != nil {
		return err
	}
	runtime.resetFailureNotice("backup_daily")
	return runtime.notify(ctx, "backup_complete", "Backup complete", fmt.Sprintf("filename=%s size=%d encrypted=%t verification=passed", result.FullFilename, fullInfo.SizeBytes, result.Full.Encrypted))
}

func (runtime *Runtime) RunHourly(ctx context.Context) error {
	if runtime == nil {
		return errors.New("backup runtime is nil")
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.refreshSettings()
	if runtime.options.Compliance && len(runtime.options.Password) == 0 {
		err := errors.New("backup blocked by compliance mode: set backup.encryption.password")
		return runtime.recordAndNotifyFailure(ctx, "backup_hourly", err, "reason=compliance_encryption_required", true)
	}
	manager, usedFallback, err := runtime.manager(ctx)
	if err != nil {
		return runtime.recordAndNotifyFailure(ctx, "backup_hourly", err, "error="+err.Error(), true)
	}
	if usedFallback && runtime.options.Warn != nil {
		runtime.options.Warn("backup.fallback", "primary", runtime.options.Primary, "fallback", runtime.fallbackPath())
	}
	result, err := manager.CreateHourly(ctx, runtime.options.Password, runtime.options.Retention)
	if err != nil {
		return runtime.recordAndNotifyFailure(ctx, "backup_hourly", err, "error="+err.Error(), true)
	}
	if err := runtime.fallback.RecordSuccessful(manager.options.Directory.Path()); err != nil {
		return err
	}
	if err := runtime.recordEvent(ctx, "backup.created", "info", fmt.Sprintf("filename=%s encrypted=%t verification=passed", result.Filename, strings.HasSuffix(result.Filename, ".enc"))); err != nil {
		return err
	}
	runtime.resetFailureNotice("backup_hourly")
	return runtime.notify(ctx, "backup_complete", "Backup complete", fmt.Sprintf("filename=%s size=%d encrypted=%t verification=passed", result.Filename, result.SizeBytes, strings.HasSuffix(result.Filename, ".enc")))
}

// CreateManual writes a timestamped full archive using the current configured
// encryption password and requested content flags.
func (runtime *Runtime) CreateManual(ctx context.Context, includeSSL, includeData bool) (ArchiveInfo, error) {
	if runtime == nil {
		return ArchiveInfo{}, errors.New("backup runtime is nil")
	}
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	runtime.refreshSettings()
	if runtime.options.Compliance && len(runtime.options.Password) == 0 {
		err := errors.New("backup blocked by compliance mode: set backup.encryption.password")
		return ArchiveInfo{}, runtime.recordAndNotifyFailure(ctx, "", err, "reason=compliance_encryption_required", false)
	}
	manager, _, err := runtime.manager(ctx)
	if err != nil {
		return ArchiveInfo{}, runtime.recordAndNotifyFailure(ctx, "", err, "error="+err.Error(), false)
	}
	values := copySettings(runtime.options.Values)
	setBackupIncludeValues(values, includeSSL, includeData)
	previousValues := runtime.options.Values
	runtime.options.Values = values
	defer func() { runtime.options.Values = previousValues }()
	info, err := manager.Create(ctx, runtime.options.Password)
	if err != nil {
		return ArchiveInfo{}, runtime.recordAndNotifyFailure(ctx, "", err, "error="+err.Error(), false)
	}
	deleted, err := ApplyRetention(manager.options.Directory, runtime.options.Project, runtime.options.Retention)
	if err != nil {
		return ArchiveInfo{}, err
	}
	for _, filename := range deleted {
		if err := runtime.options.Store.DeleteBackup(ctx, filename); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ArchiveInfo{}, fmt.Errorf("remove retained backup catalog entry: %w", err)
		}
	}
	if err := runtime.fallback.RecordSuccessful(manager.options.Directory.Path()); err != nil {
		return ArchiveInfo{}, err
	}
	if err := runtime.recordEvent(ctx, "backup.created", "info", fmt.Sprintf("filename=%s size=%d encrypted=%t verification=passed", info.Filename, info.SizeBytes, strings.HasSuffix(info.Filename, ".enc"))); err != nil {
		return ArchiveInfo{}, err
	}
	if err := runtime.notify(ctx, "backup_complete", "Backup complete", fmt.Sprintf("filename=%s size=%d encrypted=%t verification=passed", info.Filename, info.SizeBytes, strings.HasSuffix(info.Filename, ".enc"))); err != nil {
		return ArchiveInfo{}, err
	}
	return info, nil
}

// ReadManager opens a manager that searches both the primary and fallback
// directories while leaving archive files in their current location.
func (runtime *Runtime) ReadManager(ctx context.Context) (*Manager, error) {
	if runtime == nil {
		return nil, errors.New("backup runtime is nil")
	}
	if err := ensureStaging(runtime.options.CacheDir); err != nil {
		return nil, err
	}
	fallbackPath := runtime.fallbackPath()
	if err := os.MkdirAll(fallbackPath, 0o700); err != nil {
		return nil, fmt.Errorf("create backup fallback %s: %w", fallbackPath, err)
	}
	if err := os.Chmod(fallbackPath, 0o700); err != nil {
		return nil, fmt.Errorf("secure backup fallback %s: %w", fallbackPath, err)
	}
	fallbackDirectory, err := OpenDirectory(fallbackPath)
	if err != nil {
		return nil, err
	}
	directories := []*Directory{fallbackDirectory}
	primaryDirectory, primaryErr := OpenDirectory(runtime.options.Primary)
	if primaryErr == nil {
		directories = append([]*Directory{primaryDirectory}, directories...)
	}
	writeDirectory := fallbackDirectory
	if primaryDirectory != nil {
		writeDirectory = primaryDirectory
	}
	return runtime.newManager(writeDirectory, directories)
}

func (runtime *Runtime) manager(ctx context.Context) (*Manager, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	synced, syncErr := runtime.fallback.SyncBack()
	if syncErr != nil && runtime.options.Warn != nil {
		runtime.options.Warn("backup.sync_back_failed", "error", syncErr)
	}
	if err := runtime.recordSynced(ctx, synced); err != nil {
		return nil, false, err
	}
	directory, usedFallback, err := runtime.fallback.Target()
	if err != nil {
		return nil, usedFallback, fmt.Errorf("backup target unavailable (primary %s, fallback %s): %w", runtime.options.Primary, runtime.fallbackPath(), err)
	}
	if err := ensureStaging(runtime.options.CacheDir); err != nil {
		return nil, usedFallback, err
	}
	if _, err := directory.SweepStaging(runtime.options.Project); err != nil {
		return nil, usedFallback, fmt.Errorf("sweep stale backup staging files: %w", err)
	}
	if err := checkBackupDiskSpaceWithStats(directory.Path(), runtime.options.Project, runtime.options.DiskThreshold, runtime.options.VolumeStats); err != nil {
		if runtime.options.Warn != nil {
			runtime.options.Warn("backup.skipped_disk_full", "error", err)
		}
		return nil, usedFallback, err
	}
	retention := runtime.options.Retention
	if runtime.options.RetentionValue != "" {
		volumeSize, sizeErr := VolumeSize(directory.Path())
		if sizeErr != nil {
			return nil, usedFallback, fmt.Errorf("discover backup volume size for retention: %w", sizeErr)
		}
		retention.MaxTotalSize, sizeErr = ParseMaxTotalSize(runtime.options.RetentionValue, volumeSize)
		if sizeErr != nil {
			if runtime.options.Warn != nil {
				runtime.options.Warn("backup.retention_size_invalid", "error", sizeErr)
			}
			retention.MaxTotalSize, _ = ParseMaxTotalSize("10%", volumeSize)
		}
	}
	runtime.options.Retention = retention
	directories := []*Directory{directory}
	if primaryDirectory, primaryErr := OpenDirectory(runtime.options.Primary); primaryErr == nil {
		directories = append(directories, primaryDirectory)
	}
	if fallbackDirectory, fallbackErr := OpenDirectory(runtime.fallbackPath()); fallbackErr == nil {
		directories = append(directories, fallbackDirectory)
	}
	manager, err := runtime.newManager(directory, directories)
	return manager, usedFallback, err
}

func (runtime *Runtime) newManager(directory *Directory, searchDirectories []*Directory) (*Manager, error) {
	manager, err := NewManager(ManagerOptions{
		Directory: directory, StagingDir: filepath.Join(runtime.options.CacheDir, "tmp"), Project: runtime.options.Project,
		SearchDirectories: searchDirectories,
		AppVersion:        runtime.options.AppVersion, SourceDriver: runtime.options.SourceDriver, Catalog: runtime.options.Store,
		Limits: runtime.options.RestoreLimits, Now: runtime.now,
		Snapshot: func(ctx context.Context, _ time.Time) ([]FileSource, error) {
			files, _, err := SnapshotSources(ctx, SnapshotOptions{
				ConfigDir: runtime.options.ConfigDir, DataDir: runtime.options.DataDir, CacheDir: runtime.options.CacheDir,
				DatabasePath: runtime.options.DatabasePath, SourceDriver: runtime.options.SourceDriver,
				Store: runtime.options.Store, Values: runtime.options.Values,
			})
			return files, err
		},
		CleanupSnapshot: CleanupSnapshotSources,
	})
	if err != nil {
		return nil, err
	}
	return manager, nil
}

func (runtime *Runtime) recordSynced(ctx context.Context, names []string) error {
	for _, name := range names {
		path := filepath.Join(runtime.options.Primary, name)
		file, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("open synced backup for catalog: %w", err)
		}
		digest := sha256.New()
		_, copyErr := io.Copy(digest, file)
		closeErr := file.Close()
		if err := errors.Join(copyErr, closeErr); err != nil {
			return fmt.Errorf("hash synced backup: %w", err)
		}
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		typeName := "full"
		if strings.Contains(name, "-daily") || strings.Contains(name, "-hourly") {
			typeName = "incremental"
		}
		if err := runtime.options.Store.SaveBackup(ctx, database.BackupRecord{
			Filename: name, Filepath: path, SizeBytes: info.Size(), Type: typeName,
			CreatedAt: info.ModTime().UTC(), Checksum: hex.EncodeToString(digest.Sum(nil)),
		}); err != nil {
			return fmt.Errorf("update synced backup catalog: %w", err)
		}
	}
	return nil
}

func (runtime *Runtime) refreshSettings() {
	if runtime.options.CurrentValues == nil {
		return
	}
	values := runtime.options.CurrentValues()
	runtime.options.Values = values
	runtime.options.Password = []byte(stringAt(values, "backup.encryption.password"))
	standards, _ := values["compliance"].(map[string]any)
	entries, _ := standards["standards"].([]any)
	runtime.options.Compliance = len(entries) > 0
	runtime.options.Retention.MaxBackups = validRetentionCount(intSetting(values, "backup.retention.daily", 1), 1, "backup.retention.daily", runtime.options.Warn)
	runtime.options.Retention.KeepWeekly = validRetentionCount(intSetting(values, "backup.retention.weekly", 0), 0, "backup.retention.weekly", runtime.options.Warn)
	runtime.options.Retention.KeepMonthly = validRetentionCount(intSetting(values, "backup.retention.monthly", 0), 0, "backup.retention.monthly", runtime.options.Warn)
	runtime.options.Retention.KeepYearly = validRetentionCount(intSetting(values, "backup.retention.yearly", 0), 0, "backup.retention.yearly", runtime.options.Warn)
	runtime.options.RetentionValue = stringAt(values, "backup.retention.max_size")
	runtime.options.RestoreLimits = RestoreLimitsFromValues(values, runtime.options.Warn)
	runtime.options.DiskThreshold = intSetting(values, "maintenance.cleanup.disk_threshold", 90)
}

func validRetentionCount(value, fallback int, key string, warn func(string, ...any)) int {
	if value < fallback {
		if warn != nil {
			warn("backup.retention_count_invalid", "key", key, "value", value, "fallback", fallback)
		}
		return fallback
	}
	return value
}

func checkBackupDiskSpaceWithStats(directory, project string, threshold int, stats func(string) (int64, int64, error)) error {
	if stats == nil {
		stats = VolumeStats
	}
	total, free, err := stats(directory)
	if err != nil {
		return fmt.Errorf("inspect backup volume space: %w", err)
	}
	if total <= 0 || free < 0 || free > total {
		return errors.New("backup volume reported invalid capacity")
	}
	latestSize := int64(0)
	name, err := newestFull(directory, project)
	if err != nil {
		return err
	}
	if name != "" {
		info, err := os.Stat(filepath.Join(directory, name))
		if err != nil {
			return err
		}
		latestSize = info.Size()
	}
	return checkDiskCapacity(total, free, latestSize, threshold)
}

func checkDiskCapacity(total, free, latestSize int64, threshold int) error {
	if total <= 0 || free < 0 || free > total || threshold < 1 || threshold > 100 {
		return errors.New("backup volume reported invalid capacity")
	}
	usedPercent := float64(total-free) * 100 / float64(total)
	if latestSize > 0 && free/2 < latestSize {
		return fmt.Errorf("free space %d bytes is below twice the latest backup size %d bytes", free, latestSize)
	}
	if usedPercent > float64(threshold) {
		return fmt.Errorf("backup volume usage %.1f%% exceeds threshold %d%%", usedPercent, threshold)
	}
	return nil
}

func (runtime *Runtime) recordEvent(ctx context.Context, action, level, details string) error {
	if runtime.options.Store == nil {
		return errors.New("backup audit database is unavailable")
	}
	return runtime.options.Store.RecordBackupEvent(ctx, action, level, details)
}

func (runtime *Runtime) recordAndNotifyFailure(_ context.Context, taskID string, failure error, details string, scheduled bool) error {
	failureCtx, cancel := context.WithTimeout(context.Background(), failureAuditTimeout)
	defer cancel()
	auditErr := runtime.recordEvent(failureCtx, "backup.failed", "error", details)
	if auditErr != nil {
		return errors.Join(failure, auditErr)
	}
	var notifyErr error
	if scheduled {
		notifyErr = runtime.notifyScheduledFailure(failureCtx, taskID, failure)
	} else {
		notifyErr = runtime.notify(failureCtx, "backup.failed", "Backup failed", failure.Error())
	}
	return errors.Join(failure, notifyErr)
}

func (runtime *Runtime) notify(ctx context.Context, event, subject, body string) error {
	if runtime.options.Notify == nil {
		return nil
	}
	return runtime.options.Notify(ctx, event, subject, body)
}

func (runtime *Runtime) notifyScheduledFailure(ctx context.Context, taskID string, err error) error {
	if runtime.options.Notify == nil {
		return nil
	}
	runtime.noticeMu.Lock()
	if runtime.failureNotices == nil {
		runtime.failureNotices = make(map[string]time.Time)
	}
	now := runtime.now()
	previous, sent := runtime.failureNotices[taskID]
	if sent && now.Sub(previous) < 24*time.Hour {
		runtime.noticeMu.Unlock()
		return nil
	}
	runtime.failureNotices[taskID] = now
	runtime.noticeMu.Unlock()
	return runtime.notify(ctx, "backup.failed", "Backup failed", err.Error())
}

func (runtime *Runtime) resetFailureNotice(taskID string) {
	runtime.noticeMu.Lock()
	delete(runtime.failureNotices, taskID)
	runtime.noticeMu.Unlock()
}

func (runtime *Runtime) now() time.Time {
	if runtime.options.Now != nil {
		return runtime.options.Now().UTC()
	}
	return time.Now().UTC()
}

func copySettings(values map[string]any) map[string]any {
	copyMap := make(map[string]any, len(values))
	for key, value := range values {
		if nested, ok := value.(map[string]any); ok {
			copyMap[key] = copySettings(nested)
		} else {
			copyMap[key] = value
		}
	}
	return copyMap
}

func setBackupIncludeValues(values map[string]any, includeSSL, includeData bool) {
	backupSettings, ok := values["backup"].(map[string]any)
	if !ok {
		backupSettings = make(map[string]any)
		values["backup"] = backupSettings
	}
	backupSettings["include_ssl"] = includeSSL
	backupSettings["include_data"] = includeData
}

func intSetting(values map[string]any, dotted string, fallback int) int {
	current := any(values)
	for _, key := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return fallback
		}
		current = mapping[key]
	}
	switch value := current.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case string:
		var parsed int
		if _, err := fmt.Sscan(value, &parsed); err == nil {
			return parsed
		}
	}
	return fallback
}

func (runtime *Runtime) fallbackPath() string {
	return strings.TrimRight(runtime.options.DataDir, "/\\") + "/backup"
}

func ensureStaging(cacheDir string) error {
	path := filepath.Join(cacheDir, "tmp")
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create backup staging directory: %w", err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("secure backup staging directory: %w", err)
	}
	return nil
}
