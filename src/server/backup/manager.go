package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/database"
)

type SnapshotFunc func(context.Context, time.Time) ([]FileSource, error)

type Catalog interface {
	SaveBackup(context.Context, database.BackupRecord) error
	ListBackups(context.Context) ([]database.BackupRecord, error)
	DeleteBackup(context.Context, string) error
}

type ManagerOptions struct {
	Directory         *Directory
	SearchDirectories []*Directory
	StagingDir        string
	Project           string
	AppVersion        string
	SourceDriver      string
	Catalog           Catalog
	Snapshot          SnapshotFunc
	CleanupSnapshot   func([]FileSource)
	Limits            VerifyLimits
	Now               func() time.Time
}

type Manager struct {
	options ManagerOptions
	mu      sync.Mutex
}

var backupDirectoryLocks sync.Map

func (manager *Manager) lockDirectory() func() {
	manager.mu.Lock()
	path := filepath.Clean(manager.options.Directory.Path())
	lockValue, _ := backupDirectoryLocks.LoadOrStore(path, &sync.Mutex{})
	directoryLock := lockValue.(*sync.Mutex)
	directoryLock.Lock()
	return func() {
		directoryLock.Unlock()
		manager.mu.Unlock()
	}
}

type ArchiveInfo struct {
	Filename  string    `json:"filename"`
	SizeBytes int64     `json:"size_bytes"`
	Type      string    `json:"type"`
	CreatedAt time.Time `json:"created_at"`
	Checksum  string    `json:"checksum"`
}

type TestResult struct {
	Filename string `json:"filename"`
	Type     string `json:"type,omitempty"`
	Valid    bool   `json:"valid"`
	Error    string `json:"error,omitempty"`
}

type PreparedRestore struct {
	Directory string
	Manifest  Manifest
}

func (prepared *PreparedRestore) Close() error {
	if prepared == nil || prepared.Directory == "" {
		return nil
	}
	err := os.RemoveAll(prepared.Directory)
	prepared.Directory = ""
	return err
}

func NewManager(options ManagerOptions) (*Manager, error) {
	if options.Directory == nil || options.Project == "" || options.AppVersion == "" || options.SourceDriver == "" || options.StagingDir == "" || options.Snapshot == nil {
		return nil, errors.New("backup directory, staging directory, project, app version, source driver, and snapshot are required")
	}
	if _, err := OpenDirectory(options.Directory.Path()); err != nil {
		return nil, err
	}
	staging, err := os.Stat(options.StagingDir)
	if err != nil || !staging.IsDir() {
		return nil, errors.New("backup staging directory must already exist")
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	return &Manager{options: options}, nil
}

func (manager *Manager) List(ctx context.Context) ([]ArchiveInfo, error) {
	if manager == nil {
		return nil, errors.New("backup manager is nil")
	}
	byName := make(map[string]ArchiveInfo)
	for _, directory := range manager.directories() {
		entries, err := os.ReadDir(directory.Path())
		if err != nil && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !manager.archiveName(entry.Name()) {
				continue
			}
			item, err := manager.archiveInfoAt(directory, entry.Name())
			if err != nil {
				return nil, err
			}
			previous, exists := byName[item.Filename]
			if !exists || item.CreatedAt.After(previous.CreatedAt) {
				byName[item.Filename] = item
			}
		}
	}
	items := make([]ArchiveInfo, 0, len(byName))
	for _, item := range byName {
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt.After(items[j].CreatedAt) })
	return items, nil
}

func (manager *Manager) Get(ctx context.Context, name string) (ArchiveInfo, error) {
	if manager == nil || !manager.archiveName(name) || filepath.Base(name) != name {
		return ArchiveInfo{}, errors.New("invalid backup filename")
	}
	if err := ctx.Err(); err != nil {
		return ArchiveInfo{}, err
	}
	file, directory, err := manager.resolveArchive(name)
	if err != nil {
		return ArchiveInfo{}, err
	}
	if err := file.Close(); err != nil {
		return ArchiveInfo{}, err
	}
	return manager.archiveInfoAt(directory, name)
}

func (manager *Manager) OpenDownload(ctx context.Context, name string) (*os.File, ArchiveInfo, error) {
	info, err := manager.Get(ctx, name)
	if err != nil {
		return nil, ArchiveInfo{}, err
	}
	file, _, err := manager.resolveArchive(name)
	if err != nil {
		return nil, ArchiveInfo{}, err
	}
	return file, info, nil
}

func (manager *Manager) Create(ctx context.Context, password []byte) (ArchiveInfo, error) {
	if manager == nil {
		return ArchiveInfo{}, errors.New("backup manager is nil")
	}
	unlock := manager.lockDirectory()
	defer unlock()
	now := manager.options.Now().UTC()
	files, err := manager.options.Snapshot(ctx, now)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("snapshot backup state: %w", err)
	}
	if manager.options.CleanupSnapshot != nil {
		defer manager.options.CleanupSnapshot(files)
	}
	name := manager.options.Project + "_backup_" + now.Format("2006-01-02_150405") + ".tar.gz"
	if len(password) > 0 {
		name += ".enc"
	}
	for suffix := 0; ; suffix++ {
		candidate := name
		if suffix > 0 {
			base := strings.TrimSuffix(name, ".tar.gz")
			if strings.HasSuffix(base, ".enc") {
				base = strings.TrimSuffix(base, ".enc")
				candidate = fmt.Sprintf("%s_%02d.tar.gz.enc", base, suffix)
			} else {
				candidate = fmt.Sprintf("%s_%02d.tar.gz", strings.TrimSuffix(name, ".tar.gz"), suffix)
			}
		}
		_, err := os.Lstat(filepath.Join(manager.options.Directory.Path(), candidate))
		if errors.Is(err, os.ErrNotExist) {
			name = candidate
			break
		}
		if err != nil {
			return ArchiveInfo{}, err
		}
	}
	manifest, err := CreateFull(manager.options.Directory, name, manager.options.AppVersion, manager.options.SourceDriver, now, files, password)
	if err != nil {
		return ArchiveInfo{}, err
	}
	info, err := manager.archiveInfo(name)
	if err != nil {
		return ArchiveInfo{}, err
	}
	info.Type = manifest.Type
	if manager.options.Catalog != nil {
		if err := manager.options.Catalog.SaveBackup(ctx, database.BackupRecord{Filename: name, Filepath: filepath.Join(manager.options.Directory.Path(), name), SizeBytes: info.SizeBytes, Type: manifest.Type, CreatedAt: now, Checksum: manifest.SHA256}); err != nil {
			return ArchiveInfo{}, fmt.Errorf("record backup metadata: %w", err)
		}
	}
	return info, nil
}

func (manager *Manager) Test(ctx context.Context, name string, password []byte) ([]TestResult, error) {
	if manager == nil {
		return nil, errors.New("backup manager is nil")
	}
	names, err := manager.testNames(name)
	if err != nil {
		return nil, err
	}
	results := make([]TestResult, 0, len(names))
	for _, candidate := range names {
		if err := ctx.Err(); err != nil {
			return results, err
		}
		result := TestResult{Filename: candidate}
		if err := manager.verifyForRestore(candidate, password); err != nil {
			result.Error = safeBackupError(err)
		} else {
			result.Valid = true
			manifest, manifestErr := manager.readManifest(candidate, password)
			if manifestErr == nil {
				result.Type = manifest.Type
			}
		}
		results = append(results, result)
	}
	for _, result := range results {
		if !result.Valid {
			return results, errors.New("one or more backups failed verification")
		}
	}
	return results, nil
}

// TestPath verifies an explicitly named archive beside its incremental base.
func (manager *Manager) TestPath(ctx context.Context, path string, password []byte) ([]TestResult, error) {
	external, name, err := manager.forArchivePath(path)
	if err != nil {
		return nil, err
	}
	return external.Test(ctx, name, password)
}

// NewestFull returns the newest full archive selected by its UTC filename date.
func (manager *Manager) NewestFull() (string, error) {
	if manager == nil {
		return "", errors.New("backup manager is nil")
	}
	return manager.newestFull()
}

func (manager *Manager) PrepareRestore(ctx context.Context, name string, password []byte) (*PreparedRestore, error) {
	if manager == nil {
		return nil, errors.New("backup manager is nil")
	}
	if name == "" {
		var err error
		name, err = manager.newestFull()
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, errors.New("no full backup is available")
		}
	}
	if !manager.archiveName(name) || filepath.Base(name) != name {
		return nil, errors.New("invalid backup filename")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(manager.options.StagingDir, "casai-restore-")
	if err != nil {
		return nil, fmt.Errorf("create restore staging directory: %w", err)
	}
	if err := os.Chmod(stage, 0o700); err != nil {
		_ = os.RemoveAll(stage)
		return nil, fmt.Errorf("secure restore staging directory: %w", err)
	}
	file, sourceDirectory, err := manager.resolveArchive(name)
	if err != nil {
		_ = os.RemoveAll(stage)
		return nil, err
	}
	manifest, err := VerifyArchive(file, password, manager.options.Limits)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.RemoveAll(stage)
		return nil, err
	}
	if manifest.Type == "incremental" {
		base, openErr := manager.openArchiveAt(sourceDirectory, manifest.BaseBackup)
		if openErr != nil {
			_ = os.RemoveAll(stage)
			return nil, fmt.Errorf("ERR_BASE_MISSING: %w", openErr)
		}
		incremental, openErr := manager.openArchiveAt(sourceDirectory, name)
		if openErr != nil {
			_ = base.Close()
			_ = os.RemoveAll(stage)
			return nil, openErr
		}
		manifest, err = RestoreIncremental(base, incremental, filepath.Base(manifest.BaseBackup), password, stage, manager.options.Limits)
		baseErr, incrementalErr := base.Close(), incremental.Close()
		if err == nil {
			err = errors.Join(baseErr, incrementalErr)
		}
	} else {
		file, err = manager.openArchiveAt(sourceDirectory, name)
		if err == nil {
			manifest, err = ExtractVerified(file, password, stage, manager.options.Limits)
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
		}
	}
	if err != nil {
		_ = os.RemoveAll(stage)
		return nil, err
	}
	return &PreparedRestore{Directory: stage, Manifest: manifest}, nil
}

// PrepareRestorePath prepares a full archive supplied by an explicit path.
func (manager *Manager) PrepareRestorePath(ctx context.Context, path string, password []byte) (*PreparedRestore, error) {
	external, name, err := manager.forArchivePath(path)
	if err != nil {
		return nil, err
	}
	return external.PrepareRestore(ctx, name, password)
}

func (manager *Manager) forArchivePath(path string) (*Manager, string, error) {
	if manager == nil || strings.TrimSpace(path) == "" {
		return nil, "", errors.New("backup path is required")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, "", err
	}
	info, err := os.Lstat(absPath)
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() {
		return nil, "", errors.New("backup path is not a regular file")
	}
	name := filepath.Base(absPath)
	if !manager.archiveName(name) {
		return nil, "", errors.New("invalid backup filename")
	}
	directory, err := OpenDirectory(filepath.Dir(absPath))
	if err != nil {
		return nil, "", err
	}
	return &Manager{options: ManagerOptions{
		Directory: directory, StagingDir: manager.options.StagingDir,
		Project: manager.options.Project, AppVersion: manager.options.AppVersion,
		SourceDriver: manager.options.SourceDriver, Catalog: manager.options.Catalog,
		Snapshot: manager.options.Snapshot, CleanupSnapshot: manager.options.CleanupSnapshot,
		Limits: manager.options.Limits, Now: manager.options.Now,
	}}, name, nil
}

func (manager *Manager) Delete(ctx context.Context, name string, password []byte) error {
	if manager == nil {
		return errors.New("backup manager is nil")
	}
	if !manager.archiveName(name) || filepath.Base(name) != name {
		return errors.New("invalid backup filename")
	}
	unlock := manager.lockDirectory()
	defer unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	file, directory, err := manager.resolveArchive(name)
	if err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	for _, candidate := range manager.allArchiveNames() {
		if candidate == name || !strings.Contains(candidate, "daily") && !strings.Contains(candidate, "hourly") {
			continue
		}
		candidateFile, candidateDirectory, err := manager.resolveArchive(candidate)
		if err != nil {
			return fmt.Errorf("cannot establish incremental dependencies: %w", err)
		}
		manifest, readErr := VerifyArchive(candidateFile, password, manager.options.Limits)
		closeErr := candidateFile.Close()
		if readErr == nil {
			readErr = closeErr
		}
		if readErr != nil {
			return fmt.Errorf("cannot establish incremental dependencies: %w", readErr)
		}
		if candidateDirectory.Path() == directory.Path() && manifest.Type == "incremental" && manifest.BaseBackup == name {
			return fmt.Errorf("BACKUP_BASE_IN_USE: %s depends on %s", candidate, name)
		}
	}
	path := filepath.Join(directory.Path(), name)
	if err := os.Remove(path); err != nil {
		return err
	}
	if manager.options.Catalog != nil {
		if err := manager.options.Catalog.DeleteBackup(ctx, name); err != nil {
			return fmt.Errorf("backup removed but catalog update failed: %w", err)
		}
	}
	return nil
}

func (manager *Manager) CreateDaily(ctx context.Context, password []byte, retention RetentionPolicy) (DailyResult, error) {
	if manager == nil {
		return DailyResult{}, errors.New("backup manager is nil")
	}
	unlock := manager.lockDirectory()
	defer unlock()
	now := manager.options.Now().UTC()
	files, err := manager.options.Snapshot(ctx, now)
	if err != nil {
		return DailyResult{}, fmt.Errorf("snapshot backup state: %w", err)
	}
	if manager.options.CleanupSnapshot != nil {
		defer manager.options.CleanupSnapshot(files)
	}
	result, err := RunDaily(manager.options.Directory, DailyOptions{
		Project: manager.options.Project, AppVersion: manager.options.AppVersion,
		SourceDriver: manager.options.SourceDriver, Password: password, StagingDir: manager.options.StagingDir, Retention: retention,
		Now: func() time.Time { return now }, Snapshot: func(time.Time) ([]FileSource, error) { return files, nil },
	})
	if err != nil {
		return result, err
	}
	if manager.options.Catalog != nil {
		for _, name := range append([]string{result.FullFilename}, func() []string {
			if result.Incremental == nil {
				return nil
			}
			if result.Incremental.Encrypted {
				return []string{manager.options.Project + "-daily.tar.gz.enc"}
			}
			return []string{manager.options.Project + "-daily.tar.gz"}
		}()...) {
			info, infoErr := manager.archiveInfo(name)
			if infoErr != nil {
				return result, infoErr
			}
			if err := manager.options.Catalog.SaveBackup(ctx, database.BackupRecord{Filename: name, Filepath: filepath.Join(manager.options.Directory.Path(), name), SizeBytes: info.SizeBytes, Type: info.Type, CreatedAt: info.CreatedAt, Checksum: info.Checksum}); err != nil {
				return result, fmt.Errorf("record backup metadata: %w", err)
			}
		}
		for _, deleted := range result.Deleted {
			if err := manager.options.Catalog.DeleteBackup(ctx, deleted); err != nil {
				return result, fmt.Errorf("remove retained backup catalog entry: %w", err)
			}
		}
		if result.Incremental != nil {
			otherDaily := manager.options.Project + "-daily.tar.gz"
			if !result.Incremental.Encrypted {
				otherDaily += ".enc"
			}
			if err := manager.options.Catalog.DeleteBackup(ctx, otherDaily); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return result, fmt.Errorf("remove superseded daily backup catalog entry: %w", err)
			}
		}
	}
	return result, nil
}

// CreateHourly writes the fixed hourly incremental from the newest full backup.
func (manager *Manager) CreateHourly(ctx context.Context, password []byte, retention RetentionPolicy) (ArchiveInfo, error) {
	if manager == nil {
		return ArchiveInfo{}, errors.New("backup manager is nil")
	}
	unlock := manager.lockDirectory()
	defer unlock()
	now := manager.options.Now().UTC()
	files, err := manager.options.Snapshot(ctx, now)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("snapshot backup state: %w", err)
	}
	if manager.options.CleanupSnapshot != nil {
		defer manager.options.CleanupSnapshot(files)
	}
	baseName, err := newestFull(manager.options.Directory.Path(), manager.options.Project)
	if err != nil {
		return ArchiveInfo{}, err
	}
	if baseName == "" {
		return ArchiveInfo{}, errors.New("hourly incremental requires an existing full backup")
	}
	basePath := filepath.Join(manager.options.Directory.Path(), baseName)
	baseArchive, err := os.ReadFile(basePath)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("read hourly backup base: %w", err)
	}
	canIncrement, err := sameArchivePassword(baseArchive, password)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("verify hourly backup base: %w", err)
	}
	if !canIncrement {
		return ArchiveInfo{}, errors.New("hourly incremental skipped because backup password differs from its base")
	}
	if _, err := VerifyArchive(bytes.NewReader(baseArchive), password, manager.options.Limits); err != nil {
		return ArchiveInfo{}, fmt.Errorf("verify hourly backup base: %w", err)
	}
	extension := ".tar.gz"
	if len(password) > 0 {
		extension += ".enc"
	}
	name := manager.options.Project + "-hourly" + extension
	stageName := "." + name + ".stage"
	stagePath := filepath.Join(manager.options.Directory.Path(), stageName)
	_ = os.Remove(stagePath)
	manifest, err := CreateIncremental(manager.options.Directory, stageName, manager.options.AppVersion, manager.options.SourceDriver, now, baseName, baseArchive, files, password)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("create hourly incremental: %w", err)
	}
	stageFile, err := os.Open(stagePath)
	if err != nil {
		_ = os.Remove(stagePath)
		return ArchiveInfo{}, err
	}
	stageManifest, err := VerifyArchive(stageFile, password, manager.options.Limits)
	closeErr := stageFile.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil || stageManifest.SHA256 != manifest.SHA256 || stageManifest.BaseBackup != baseName {
		_ = os.Remove(stagePath)
		if err != nil {
			return ArchiveInfo{}, fmt.Errorf("verify hourly incremental: %w", err)
		}
		return ArchiveInfo{}, errors.New("verify hourly incremental: manifest mismatch")
	}
	if err := verifyIncrementalStage(manager.options.StagingDir, stagePath, baseArchive, password); err != nil {
		_ = os.Remove(stagePath)
		return ArchiveInfo{}, fmt.Errorf("verify hourly incremental content: %w", err)
	}
	if err := publishReplace(manager.options.Directory.Path(), stageName, name); err != nil {
		_ = os.Remove(stagePath)
		return ArchiveInfo{}, fmt.Errorf("publish hourly incremental: %w", err)
	}
	otherName := manager.options.Project + "-hourly.tar.gz"
	if !strings.HasSuffix(name, ".enc") {
		otherName += ".enc"
	}
	if otherName != name {
		if err := os.Remove(filepath.Join(manager.options.Directory.Path(), otherName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return ArchiveInfo{}, fmt.Errorf("remove superseded hourly incremental: %w", err)
		}
		if manager.options.Catalog != nil {
			if err := manager.options.Catalog.DeleteBackup(ctx, otherName); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return ArchiveInfo{}, fmt.Errorf("remove superseded hourly backup catalog entry: %w", err)
			}
		}
	}
	deleted, err := ApplyRetention(manager.options.Directory, manager.options.Project, retention)
	if err != nil {
		return ArchiveInfo{}, fmt.Errorf("apply backup retention: %w", err)
	}
	if manager.options.Catalog != nil {
		for _, filename := range deleted {
			if err := manager.options.Catalog.DeleteBackup(ctx, filename); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return ArchiveInfo{}, fmt.Errorf("remove retained backup catalog entry: %w", err)
			}
		}
	}
	info, err := manager.archiveInfo(name)
	if err != nil {
		return ArchiveInfo{}, err
	}
	if manager.options.Catalog != nil {
		if err := manager.options.Catalog.SaveBackup(ctx, database.BackupRecord{Filename: name, Filepath: filepath.Join(manager.options.Directory.Path(), name), SizeBytes: info.SizeBytes, Type: manifest.Type, CreatedAt: now, Checksum: info.Checksum}); err != nil {
			return ArchiveInfo{}, fmt.Errorf("record hourly backup metadata: %w", err)
		}
	}
	return info, nil
}

func (manager *Manager) archiveInfo(name string) (ArchiveInfo, error) {
	return manager.archiveInfoAt(manager.options.Directory, name)
}

func (manager *Manager) archiveInfoAt(directory *Directory, name string) (ArchiveInfo, error) {
	file, err := manager.openArchiveAt(directory, name)
	if err != nil {
		return ArchiveInfo{}, err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		_ = file.Close()
		return ArchiveInfo{}, err
	}
	if err := file.Close(); err != nil {
		return ArchiveInfo{}, err
	}
	info, err := os.Stat(filepath.Join(directory.Path(), name))
	if err != nil {
		return ArchiveInfo{}, err
	}
	typeName := "full"
	if strings.Contains(name, "-daily") || strings.Contains(name, "-hourly") {
		typeName = "incremental"
	}
	return ArchiveInfo{Filename: name, SizeBytes: info.Size(), Type: typeName, CreatedAt: info.ModTime().UTC(), Checksum: hex.EncodeToString(hash.Sum(nil))}, nil
}

func (manager *Manager) archiveName(name string) bool {
	return strings.HasPrefix(name, manager.options.Project+"_backup_") || name == manager.options.Project+"-daily.tar.gz" || name == manager.options.Project+"-daily.tar.gz.enc" || name == manager.options.Project+"-hourly.tar.gz" || name == manager.options.Project+"-hourly.tar.gz.enc"
}

func (manager *Manager) openArchive(name string) (*os.File, error) {
	file, _, err := manager.resolveArchive(name)
	return file, err
}

func (manager *Manager) resolveArchive(name string) (*os.File, *Directory, error) {
	var missing error
	var selected *os.File
	var selectedDirectory *Directory
	var selectedMod time.Time
	for _, directory := range manager.directories() {
		file, err := manager.openArchiveAt(directory, name)
		if err == nil {
			info, statErr := os.Stat(filepath.Join(directory.Path(), name))
			if statErr != nil {
				_ = file.Close()
				if selected != nil {
					_ = selected.Close()
				}
				return nil, nil, statErr
			}
			if selected == nil || info.ModTime().After(selectedMod) {
				if selected != nil {
					_ = selected.Close()
				}
				selected, selectedDirectory, selectedMod = file, directory, info.ModTime()
			} else {
				_ = file.Close()
			}
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			missing = err
			continue
		}
		if selected != nil {
			_ = selected.Close()
		}
		return nil, nil, err
	}
	if selected != nil {
		return selected, selectedDirectory, nil
	}
	if missing == nil {
		missing = os.ErrNotExist
	}
	return nil, nil, missing
}

func (manager *Manager) openArchiveAt(directory *Directory, name string) (*os.File, error) {
	if filepath.Base(name) != name || !manager.archiveName(name) {
		return nil, errors.New("invalid backup filename")
	}
	if directory == nil {
		return nil, ErrDirectoryUnavailable
	}
	path := filepath.Join(directory.Path(), name)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("backup path is not a regular file")
	}
	return os.Open(path)
}

func (manager *Manager) directories() []*Directory {
	result := make([]*Directory, 0, len(manager.options.SearchDirectories)+1)
	seen := make(map[string]bool)
	if manager.options.Directory != nil {
		result = append(result, manager.options.Directory)
		seen[manager.options.Directory.Path()] = true
	}
	for _, directory := range manager.options.SearchDirectories {
		if directory == nil || seen[directory.Path()] {
			continue
		}
		result = append(result, directory)
		seen[directory.Path()] = true
	}
	return result
}

func (manager *Manager) newestFull() (string, error) {
	var candidates []struct {
		name string
		date time.Time
		mod  time.Time
	}
	for _, directory := range manager.directories() {
		name, err := newestFull(directory.Path(), manager.options.Project)
		if err != nil {
			return "", err
		}
		if name == "" {
			continue
		}
		info, err := os.Stat(filepath.Join(directory.Path(), name))
		if err != nil {
			return "", err
		}
		candidates = append(candidates, struct {
			name string
			date time.Time
			mod  time.Time
		}{name: name, date: backupNameDate(name, manager.options.Project+"_backup_"), mod: info.ModTime()})
	}
	if len(candidates) == 0 {
		return "", nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].date.Equal(candidates[j].date) {
			return candidates[i].mod.Before(candidates[j].mod)
		}
		return candidates[i].date.Before(candidates[j].date)
	})
	return candidates[len(candidates)-1].name, nil
}

func (manager *Manager) readManifest(name string, password []byte) (Manifest, error) {
	file, err := manager.openArchive(name)
	if err != nil {
		return Manifest{}, err
	}
	manifest, err := VerifyArchive(file, password, manager.options.Limits)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return manifest, err
}

func (manager *Manager) verifyForRestore(name string, password []byte) (resultErr error) {
	archive, directory, err := manager.resolveArchive(name)
	if err != nil {
		return err
	}
	manifest, err := VerifyArchive(archive, password, manager.options.Limits)
	closeErr := archive.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(manager.options.StagingDir, "casai-backup-test-")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(stage)) }()
	if manifest.Type != "incremental" {
		file, err := manager.openArchiveAt(directory, name)
		if err != nil {
			return err
		}
		_, extractErr := ExtractVerified(file, password, stage, manager.options.Limits)
		closeErr := file.Close()
		return errors.Join(extractErr, closeErr)
	}
	base, err := manager.openArchiveAt(directory, manifest.BaseBackup)
	if err != nil {
		return fmt.Errorf("ERR_BASE_MISSING: %w", err)
	}
	incremental, err := manager.openArchiveAt(directory, name)
	if err != nil {
		_ = base.Close()
		return err
	}
	_, restoreErr := RestoreIncremental(base, incremental, filepath.Base(manifest.BaseBackup), password, stage, manager.options.Limits)
	return errors.Join(restoreErr, base.Close(), incremental.Close())
}

func (manager *Manager) testNames(name string) ([]string, error) {
	if name != "" {
		if !manager.archiveName(name) || filepath.Base(name) != name {
			return nil, errors.New("invalid backup filename")
		}
		return []string{name}, nil
	}
	full, err := manager.newestFull()
	if err != nil {
		return nil, err
	}
	if full == "" {
		return nil, errors.New("no full backup is available")
	}
	names := []string{full}
	for _, slot := range []string{"daily", "hourly"} {
		for _, suffix := range []string{".tar.gz", ".tar.gz.enc"} {
			candidate := manager.options.Project + "-" + slot + suffix
			if _, _, err := manager.resolveArchive(candidate); err == nil {
				names = append(names, candidate)
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
	}
	return names, nil
}

func (manager *Manager) allArchiveNames() []string {
	seen := make(map[string]bool)
	for _, directory := range manager.directories() {
		entries, err := os.ReadDir(directory.Path())
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.Type().IsRegular() && manager.archiveName(entry.Name()) {
				seen[entry.Name()] = true
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func safeBackupError(err error) string {
	if err == nil {
		return ""
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "password"), strings.Contains(message, "decrypt"), strings.Contains(message, "authentication failed"):
		return "password_mismatch"
	case strings.Contains(message, "err_restore_limit"):
		return "restore_limit_exceeded"
	case strings.Contains(message, "err_base_missing"):
		return "base_missing"
	case strings.Contains(message, "err_base_corrupt"):
		return "base_corrupt"
	default:
		return "backup_verification_failed"
	}
}
