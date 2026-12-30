package backup

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type DailyOptions struct {
	Project      string
	AppVersion   string
	SourceDriver string
	Password     []byte
	StagingDir   string
	Retention    RetentionPolicy
	Warn         func(string)
	Now          func() time.Time
	Snapshot     func(time.Time) ([]FileSource, error)
}

type DailyResult struct {
	Full         Manifest
	FullFilename string
	Incremental  *Manifest
	Deleted      []string
}

// RunDaily snapshots one instant, verifies both staged archives, publishes the
// full before replacing the daily slot, and applies retention only afterward.
func RunDaily(directory *Directory, options DailyOptions) (DailyResult, error) {
	if directory == nil || options.Project == "" || options.SourceDriver == "" || options.Snapshot == nil {
		return DailyResult{}, errors.New("backup directory, project, source driver, and snapshot callback are required")
	}
	if _, err := OpenDirectory(directory.path); err != nil {
		return DailyResult{}, err
	}
	if options.StagingDir == "" {
		options.StagingDir = directory.path
	}
	if err := os.MkdirAll(options.StagingDir, 0o700); err != nil {
		return DailyResult{}, fmt.Errorf("create backup verification staging directory: %w", err)
	}
	if _, err := directory.SweepStaging(options.Project); err != nil {
		return DailyResult{}, fmt.Errorf("sweep stale backup staging files: %w", err)
	}
	now := time.Now
	if options.Now != nil {
		now = options.Now
	}
	snapshotAt := now().UTC()
	files, err := options.Snapshot(snapshotAt)
	if err != nil {
		return DailyResult{}, fmt.Errorf("snapshot backup state: %w", err)
	}
	extension := ".tar.gz"
	if len(options.Password) > 0 {
		extension += ".enc"
	}
	fullName := options.Project + "_backup_" + snapshotAt.Format("2006-01-02") + extension
	if _, err := os.Lstat(filepath.Join(directory.path, fullName)); err == nil {
		for offset := 0; ; offset++ {
			candidateTime := snapshotAt.Add(time.Duration(offset) * time.Second)
			fullName = options.Project + "_backup_" + candidateTime.Format("2006-01-02_150405") + extension
			if _, candidateErr := os.Lstat(filepath.Join(directory.path, fullName)); errors.Is(candidateErr, os.ErrNotExist) {
				break
			} else if candidateErr != nil {
				return DailyResult{}, candidateErr
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return DailyResult{}, err
	}
	fullStage := "." + fullName + ".stage"
	dailyName := options.Project + "-daily" + extension
	dailyStage := "." + dailyName + ".stage"
	cleanup := func() {
		_ = os.Remove(filepath.Join(directory.path, fullStage))
		_ = os.Remove(filepath.Join(directory.path, dailyStage))
	}
	defer cleanup()
	var result DailyResult
	var previousName string
	var previousArchive []byte
	passwordCheckFailed := false
	if candidate, err := newestFull(directory.path, options.Project); err != nil {
		return result, err
	} else if candidate != "" {
		previousName = candidate
		previousArchive, err = os.ReadFile(filepath.Join(directory.path, candidate))
		if err != nil {
			return result, fmt.Errorf("read previous full backup: %w", err)
		}
		canIncrement, err := sameArchivePassword(previousArchive, options.Password)
		if err != nil {
			passwordCheckFailed = true
			if options.Warn != nil {
				options.Warn("backup.previous_full_corrupt")
			}
			canIncrement = false
		}
		if !passwordCheckFailed && !canIncrement && options.Warn != nil {
			options.Warn("backup.password_changed")
		}
		if canIncrement {
			if _, err := VerifyArchive(bytes.NewReader(previousArchive), options.Password, VerifyLimits{}); err != nil {
				if options.Warn != nil {
					options.Warn("backup.previous_full_corrupt")
				}
			} else {
				incremental, err := CreateIncremental(directory, dailyStage, options.AppVersion, options.SourceDriver, snapshotAt, previousName, previousArchive, files, options.Password)
				if err != nil {
					return result, fmt.Errorf("create daily incremental: %w", err)
				}
				if err := verifyIncrementalStage(options.StagingDir, filepath.Join(directory.path, dailyStage), previousArchive, options.Password); err != nil {
					_ = os.Remove(filepath.Join(directory.path, dailyStage))
					return result, fmt.Errorf("verify daily incremental content: %w", err)
				}
				result.Incremental = &incremental
			}
		}
	}
	full, err := CreateFull(directory, fullStage, options.AppVersion, options.SourceDriver, snapshotAt, files, options.Password)
	if err != nil {
		return result, fmt.Errorf("create full backup: %w", err)
	}
	if err := verifyFullStage(options.StagingDir, filepath.Join(directory.path, fullStage), options.Password); err != nil {
		_ = os.Remove(filepath.Join(directory.path, fullStage))
		return result, fmt.Errorf("verify full backup content: %w", err)
	}
	if err := publishNew(directory.path, fullStage, fullName); err != nil {
		return result, fmt.Errorf("publish full backup: %w", err)
	}
	if result.Incremental != nil {
		if err := publishReplace(directory.path, dailyStage, dailyName); err != nil {
			return result, fmt.Errorf("publish daily incremental: %w", err)
		}
		otherDailyName := options.Project + "-daily.tar.gz"
		if !strings.HasSuffix(dailyName, ".enc") {
			otherDailyName += ".enc"
		}
		if otherDailyName != dailyName {
			if err := os.Remove(filepath.Join(directory.path, otherDailyName)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return result, fmt.Errorf("remove superseded daily incremental: %w", err)
			}
		}
	}
	fullPath := filepath.Join(directory.path, fullName)
	if err := os.Chmod(fullPath, 0o600); err != nil {
		return result, fmt.Errorf("secure full backup: %w", err)
	}
	result.Full = full
	result.FullFilename = fullName
	if options.Retention.MaxBackups < 1 {
		options.Retention.MaxBackups = 1
	}
	result.Deleted, err = ApplyRetention(directory, options.Project, options.Retention)
	if err != nil {
		return result, fmt.Errorf("apply backup retention: %w", err)
	}
	return result, nil
}

func sameArchivePassword(archive, password []byte) (bool, error) {
	if len(archive) >= len(archiveMagic) && string(archive[:len(archiveMagic)]) == archiveMagic {
		if len(password) == 0 {
			return false, nil
		}
		return PasswordMatches(archive, password)
	}
	if len(password) > 0 {
		return false, nil
	}
	manifest, err := VerifyArchive(bytes.NewReader(archive), nil, VerifyLimits{})
	if err != nil {
		return false, err
	}
	return !manifest.Encrypted, nil
}

func verifyFullStage(stagingDir, archivePath string, password []byte) error {
	stage, err := os.MkdirTemp(stagingDir, "casai-backup-verify-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	archive, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	_, extractErr := ExtractVerified(archive, password, stage, VerifyLimits{})
	return errors.Join(extractErr, archive.Close())
}

func verifyIncrementalStage(stagingDir, archivePath string, baseArchive, password []byte) error {
	stage, err := os.MkdirTemp(stagingDir, "casai-backup-verify-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	archive, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	manifest, verifyErr := VerifyArchive(archive, password, VerifyLimits{})
	if _, err := archive.Seek(0, 0); err != nil {
		return errors.Join(verifyErr, err, archive.Close())
	}
	if verifyErr != nil {
		return errors.Join(verifyErr, archive.Close())
	}
	_, restoreErr := RestoreIncremental(bytes.NewReader(baseArchive), archive, manifest.BaseBackup, password, stage, VerifyLimits{})
	return errors.Join(restoreErr, archive.Close())
}

func newestFull(path, project string) (string, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	prefix := project + "_backup_"
	var candidates []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), prefix) && (strings.HasSuffix(entry.Name(), ".tar.gz") || strings.HasSuffix(entry.Name(), ".tar.gz.enc")) {
			candidates = append(candidates, entry.Name())
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		left, right := backupNameDate(candidates[i], prefix), backupNameDate(candidates[j], prefix)
		if left.Equal(right) {
			leftInfo, _ := os.Stat(filepath.Join(path, candidates[i]))
			rightInfo, _ := os.Stat(filepath.Join(path, candidates[j]))
			return leftInfo.ModTime().Before(rightInfo.ModTime())
		}
		return left.Before(right)
	})
	if len(candidates) == 0 {
		return "", nil
	}
	return candidates[len(candidates)-1], nil
}

func publishNew(directory, staged, name string) error {
	if err := os.Link(filepath.Join(directory, staged), filepath.Join(directory, name)); err != nil {
		return err
	}
	return os.Remove(filepath.Join(directory, staged))
}

func publishReplace(directory, staged, name string) error {
	return os.Rename(filepath.Join(directory, staged), filepath.Join(directory, name))
}
