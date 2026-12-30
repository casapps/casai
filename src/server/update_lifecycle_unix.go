//go:build !windows

package server

import (
	"context"
	"errors"
	"os"
	"strconv"
	"syscall"
)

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
