package server

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/casapps/casai/src/config"
)

// acquireServerPID prevents duplicate server starts and returns a cleanup
// function that removes only the PID record written by this process.
func acquireServerPID(settings serverSettings, systemMode, container bool) (func() error, error) {
	if !settings.pidEnabled || container || runtime.GOOS == "windows" {
		return nil, nil
	}
	if strings.TrimSpace(settings.pidFile) == "" {
		return nil, errors.New("PID file path is empty")
	}

	if err := os.MkdirAll(filepath.Dir(settings.pidFile), 0o700); err != nil {
		return nil, fmt.Errorf("create PID file directory: %w", err)
	}
	if running, pid, err := checkServerPIDFile(settings.pidFile); err != nil {
		return nil, err
	} else if running {
		return nil, fmt.Errorf("already running (pid %d)", pid)
	}

	mode := fs.FileMode(0o600)
	if systemMode {
		mode = 0o644
	}
	file, err := os.OpenFile(settings.pidFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil, errors.New("already running (PID file was created concurrently)")
		}
		return nil, fmt.Errorf("create PID file: %w", err)
	}
	pidText := strconv.Itoa(os.Getpid())
	_, writeErr := file.WriteString(pidText)
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		removeErr := os.Remove(settings.pidFile)
		if errors.Is(removeErr, fs.ErrNotExist) {
			removeErr = nil
		}
		return nil, fmt.Errorf("write PID file: %w", errors.Join(err, removeErr))
	}

	return func() error {
		data, err := os.ReadFile(settings.pidFile)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read PID file for cleanup: %w", err)
		}
		if strings.TrimSpace(string(data)) != pidText {
			return nil
		}
		if err := os.Remove(settings.pidFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove PID file: %w", err)
		}
		return nil
	}, nil
}

func checkEarlyServerPID(overrides startupOverrides, container bool) error {
	if container || runtime.GOOS == "windows" {
		return nil
	}
	path := overrides.pidFile
	if !overrides.pidFileSet {
		path = os.Getenv("PID_FILE")
	}
	if strings.TrimSpace(path) == "" {
		if overrides.serverScope == "system" {
			path = filepath.Join(string(filepath.Separator), "var", "run", "casapps", "casai", "casai.pid")
		} else {
			directories, err := config.UserDirectories("casapps", "casai")
			if err != nil {
				return fmt.Errorf("resolve early PID file path: %w", err)
			}
			path = filepath.Join(directories.Data, "server", "casai.pid")
		}
	}
	safePath, err := config.SafeDirPath(path)
	if err != nil {
		return fmt.Errorf("invalid early PID file path: %w", err)
	}
	absolutePath, err := filepath.Abs(safePath)
	if err != nil {
		return fmt.Errorf("resolve early PID file path: %w", err)
	}
	running, pid, err := inspectServerPIDFile(absolutePath, false)
	if err != nil {
		return err
	}
	if running {
		return fmt.Errorf("already running (pid %d)", pid)
	}
	return nil
}

func checkRuntimeEarlyServerPID(overrides startupOverrides, container bool, systemChild *systemWebChildRuntime) error {
	if systemChild != nil {
		return nil
	}
	return checkEarlyServerPID(overrides, container)
}

func checkServerPIDFile(path string) (bool, int, error) {
	return inspectServerPIDFile(path, true)
}

func inspectServerPIDFile(path string, removeStale bool) (bool, int, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, fmt.Errorf("inspect PID file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, 0, fmt.Errorf("PID path %q has the wrong type: expected a regular file", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, 0, fmt.Errorf("read PID file: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		if removeStale {
			if removeErr := os.Remove(path); removeErr != nil {
				return false, 0, fmt.Errorf("remove corrupt PID file: %w", removeErr)
			}
		}
		return false, 0, nil
	}
	if !serverPIDProcessRunning(pid) || !serverPIDIsOwnProcess(pid) {
		if removeStale {
			if err := os.Remove(path); err != nil {
				return false, 0, fmt.Errorf("remove stale PID file: %w", err)
			}
		}
		return false, 0, nil
	}
	return true, pid, nil
}
