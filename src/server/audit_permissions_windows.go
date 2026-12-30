//go:build windows

package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func prepareSystemAuditPermissions(string, string, string, int, int) error {
	return nil
}

func prepareUserAuditPermissions(logDirectory, filename string) error {
	if logDirectory == "" || !filepath.IsAbs(logDirectory) {
		return errors.New("user audit path is invalid")
	}
	if !validUpdateAuditFilename(filename) {
		filename = "audit.log"
	}
	path := filepath.Join(logDirectory, filename)
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("user audit path is not a regular file")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open user audit file: %w", err)
	}
	info, statErr := file.Stat()
	if statErr == nil && !info.Mode().IsRegular() {
		statErr = errors.New("user audit path is not a regular file")
	}
	if statErr == nil {
		statErr = file.Chmod(0o600)
	}
	closeErr := file.Close()
	return errors.Join(statErr, closeErr)
}
