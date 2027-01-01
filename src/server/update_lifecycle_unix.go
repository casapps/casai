//go:build !windows

package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

func handoffWindowsUpdateAttempt(writeAttempt, startService func() error) error {
	return errors.New("windows update handoff is unavailable on this platform")
}

func openUpdateFileNoFollow(path string, flags int) (*os.File, error) {
	fd, err := syscall.Open(path, flags|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("update input is not a regular file")
	}
	return file, nil
}

func updateFileOwner(path string, info os.FileInfo) (string, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return strconv.FormatUint(uint64(stat.Uid), 10), true
}

func validateWindowsUserInstall(string) error {
	return errors.New("windows update validation is not available on this platform")
}

func currentUpdateUID() (string, bool) { return strconv.Itoa(os.Geteuid()), true }

func executeUpdatedBinary(path string, args, env []string) error {
	return syscall.Exec(path, args, env)
}

func writeUserUpdateAttempt(directory, version string) error {
	if directory == "" || !validUpdateVersion(version, "stable") && !validUpdateVersion(version, "beta") && !validUpdateVersion(version, "devel") {
		return errors.New("update attempt destination or version is invalid")
	}
	if err := validateUserUpdateDirectory(directory); err != nil {
		return err
	}
	path := filepath.Join(directory, version+".attempt")
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), path)
	if _, err := file.WriteString(version + "\n"); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	if err := syncMaintenanceDirectory(directory); err != nil {
		return err
	}
	return nil
}

func consumeUserUpdateAttempt(directory, version string) (bool, error) {
	if directory == "" || !validUpdateVersion(version, "stable") && !validUpdateVersion(version, "beta") && !validUpdateVersion(version, "devel") {
		return false, errors.New("update attempt destination or version is invalid")
	}
	if err := validateUserUpdateDirectory(directory); err != nil {
		return false, err
	}
	attempt := filepath.Join(directory, version+".attempt")
	consumed := attempt + ".consumed"
	file, err := openUpdateFileNoFollow(attempt, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return false, err
	}
	owner, ownerKnown := updateFileOwner(attempt, info)
	if !ownerKnown || owner != strconv.Itoa(os.Geteuid()) || info.Size() != int64(len(version)+1) || info.Mode().Perm() != 0o600 {
		_ = file.Close()
		return false, errors.New("update attempt marker owner, mode, or size is invalid")
	}
	content, err := io.ReadAll(io.LimitReader(file, 65))
	closeErr := file.Close()
	if err != nil {
		return false, err
	}
	if closeErr != nil {
		return false, closeErr
	}
	if string(content) != version+"\n" {
		return false, errors.New("update attempt marker does not match pending version")
	}
	if _, err := os.Lstat(consumed); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.Rename(attempt, consumed); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	if err := syncMaintenanceDirectory(directory); err != nil {
		return false, fmt.Errorf("sync consumed update attempt marker: %w", err)
	}
	return true, nil
}

func validateUserUpdateDirectory(directory string) error {
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return errors.New("update attempt directory is not a private real directory")
	}
	owner, ownerKnown := updateFileOwner(directory, info)
	if !ownerKnown || owner != strconv.Itoa(os.Geteuid()) {
		return errors.New("update attempt directory owner does not match the running user")
	}
	return nil
}

func expectedWindowsServiceUID() (string, error) {
	return "", errors.New("windows service identity is unavailable on unix")
}

func setWindowsUpdateOwner(path string, service bool) error {
	return errors.New("windows owner changes are unavailable on unix")
}

func windowsServiceInstalled(ctx context.Context) bool { return false }

func applyWindowsManualUpdate(ctx context.Context, settings serverSettings, version, updateDir string) error {
	return errors.New("windows updater is unavailable on unix")
}

func controlWindowsUpdateService(ctx context.Context, action string) error {
	return errors.New("windows service control is unavailable on unix")
}
func writeWindowsUpdateAttempt(directory, version string) error {
	return errors.New("windows attempt marker is unavailable on unix")
}
func finishWindowsServiceUpdate(ctx context.Context, settings serverSettings, executable, updateDir string, pending updatePendingRecord) error {
	return errors.New("windows update recovery is unavailable on unix")
}

func writeWindowsUserAttempt(directory, version string) error {
	return errors.New("windows attempt marker is unavailable on unix")
}

func runWindowsUserUpdate(ctx context.Context, settings serverSettings, executable, updateDir string, pending updatePendingRecord, args, env []string) error {
	return errors.New("windows user update is unavailable on unix")
}

func recoverWindowsServiceAttempt(settings serverSettings) (*updateBootState, error) {
	return nil, errors.New("windows update recovery is unavailable on unix")
}
