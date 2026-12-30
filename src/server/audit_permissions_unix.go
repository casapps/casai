//go:build !windows

package server

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func prepareSystemAuditPermissions(logDirectory, filename, groupName string, uid, serviceGID int) error {
	if logDirectory == "" || !filepath.IsAbs(logDirectory) || uid < 0 || serviceGID < 0 {
		return errors.New("system audit path ownership is invalid")
	}
	if !validUpdateAuditFilename(filename) {
		filename = "audit.log"
	}
	mode := os.FileMode(0o600)
	groupID := serviceGID
	if groupName != "" {
		if !validAuditGroupName(groupName) {
			fmt.Fprintln(os.Stderr, "WARN log.audit.group_invalid action=use_private_permissions")
		} else if group, err := user.LookupGroup(groupName); err != nil {
			fmt.Fprintln(os.Stderr, "WARN log.audit.group_unknown action=use_private_permissions")
		} else if parsedID, err := strconv.Atoi(group.Gid); err != nil || parsedID < 0 {
			fmt.Fprintln(os.Stderr, "WARN log.audit.group_invalid action=use_private_permissions")
		} else {
			groupID = parsedID
			mode = 0o640
		}
	}
	resolvedDirectory, err := filepath.EvalSymlinks(logDirectory)
	if err != nil {
		return fmt.Errorf("resolve system log directory: %w", err)
	}
	directoryMode := os.FileMode(0o755)
	if mode == 0o640 {
		directoryMode = 0o750 | os.ModeSetgid
	}
	if err := os.Chown(resolvedDirectory, uid, groupID); err != nil {
		return fmt.Errorf("set system log directory group: %w", err)
	}
	if err := os.Chmod(resolvedDirectory, directoryMode); err != nil {
		return fmt.Errorf("set system log directory mode: %w", err)
	}
	path := filepath.Join(resolvedDirectory, filename)
	descriptor, err := syscall.Open(path, syscall.O_CREAT|syscall.O_APPEND|syscall.O_WRONLY|syscall.O_NOFOLLOW, uint32(mode.Perm()))
	if err != nil {
		return fmt.Errorf("open system audit file safely: %w", err)
	}
	file := os.NewFile(uintptr(descriptor), path)
	info, statErr := file.Stat()
	if statErr == nil && !info.Mode().IsRegular() {
		statErr = errors.New("system audit path is not a regular file")
	}
	if statErr == nil {
		statErr = file.Chown(uid, groupID)
	}
	if statErr == nil {
		statErr = file.Chmod(mode.Perm())
	}
	closeErr := file.Close()
	if statErr != nil || closeErr != nil {
		return errors.Join(statErr, closeErr)
	}
	return nil
}

func prepareUserAuditPermissions(logDirectory, filename string) error {
	if logDirectory == "" || !filepath.IsAbs(logDirectory) {
		return errors.New("user audit path is invalid")
	}
	if !validUpdateAuditFilename(filename) {
		filename = "audit.log"
	}
	resolvedDirectory, err := filepath.EvalSymlinks(logDirectory)
	if err != nil {
		return fmt.Errorf("resolve user log directory: %w", err)
	}
	if err := os.Chmod(resolvedDirectory, 0o700); err != nil {
		return fmt.Errorf("set user log directory mode: %w", err)
	}
	path := filepath.Join(resolvedDirectory, filename)
	descriptor, err := syscall.Open(path, syscall.O_CREAT|syscall.O_APPEND|syscall.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open user audit file safely: %w", err)
	}
	file := os.NewFile(uintptr(descriptor), path)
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

func validAuditGroupName(value string) bool {
	if value == "" || len(value) > 32 || value[0] < 'a' || value[0] > 'z' {
		return false
	}
	for _, character := range value[1:] {
		if (character < 'a' || character > 'z') && (character < '0' || character > '9') && character != '_' && character != '-' {
			return false
		}
	}
	return !strings.Contains(value, "..")
}
