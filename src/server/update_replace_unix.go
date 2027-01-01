//go:build !windows

package server

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

func preserveUpdateFileMetadata(path string, info os.FileInfo) error {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		if os.Geteuid() == 0 {
			if err := os.Chown(path, int(stat.Uid), int(stat.Gid)); err != nil {
				return err
			}
		} else if stat.Uid != uint32(os.Geteuid()) {
			return errors.New("update binary owner does not match the effective user")
		}
	}
	return os.Chmod(path, info.Mode().Perm())
}

func replaceUpdateBinary(source, target string) error {
	if err := os.Rename(source, target); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(target))
}

func atomicRestoreUpdateBinary(source, target string) error {
	return replaceUpdateBinary(source, target)
}

func prepareFailedUpdateBinary(current, failed string) error {
	if _, err := os.Lstat(current); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := os.Lstat(failed + ".copying"); err == nil {
		if _, err := recoverInterruptedBinaryCopy(current, failed); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if failedHash, err := hashUpdateFile(failed); err == nil {
		currentHash, currentErr := hashUpdateFile(current)
		if currentErr != nil {
			return currentErr
		}
		if failedHash == currentHash {
			return nil
		}
		return errors.New("failed update copy does not match the installed candidate")
	} else if !os.IsNotExist(err) {
		return err
	}
	return preservePreviousBinary(current, failed)
}
