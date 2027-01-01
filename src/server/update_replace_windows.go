//go:build windows

package server

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func preserveUpdateFileMetadata(path string, info os.FileInfo) error {
	return os.Chmod(path, info.Mode().Perm())
}

func replaceUpdateBinary(source, target string) error {
	from, err := windows.UTF16PtrFromString(source)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(target))
}

func atomicRestoreUpdateBinary(source, target string) error {
	return replaceUpdateBinary(source, target)
}

func prepareFailedUpdateBinary(current, failed string) error {
	if _, err := os.Lstat(current); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if _, err := os.Lstat(failed); err == nil {
		return os.ErrExist
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(current, failed); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(current))
}
