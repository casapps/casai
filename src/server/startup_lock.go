package server

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/casapps/casai/src/config"
	"github.com/gofrs/flock"
)

type startupInstanceLock struct {
	file *flock.Flock
}

func enforceStartupConfigPermissions(configDir string, warn func(string)) error {
	for _, path := range []struct {
		name      string
		directory bool
	}{{configDir, true}, {filepath.Join(configDir, "server.yml"), false}, {filepath.Join(configDir, "secrets.yml"), false}, {filepath.Join(configDir, "server.d"), true}} {
		if err := config.EnforceConfigPermissions(path.name, path.directory, warn); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(filepath.Join(configDir, "server.d"))
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read configuration drop-in directory: %w", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || entry.IsDir() {
			continue
		}
		extension := filepath.Ext(entry.Name())
		if extension != ".yml" && extension != ".yaml" {
			continue
		}
		path := filepath.Join(configDir, "server.d", entry.Name())
		if err := config.EnforceConfigPermissions(path, false, warn); err != nil {
			return err
		}
	}
	return nil
}

func acquireStartupInstanceLock(configDir string) (*startupInstanceLock, error) {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return nil, fmt.Errorf("create configuration directory for instance lock: %w", err)
	}
	path := filepath.Join(configDir, "instance.lock")
	lock := &startupInstanceLock{file: flock.New(path)}
	if err := lock.file.RLock(); err != nil {
		return nil, fmt.Errorf("acquire shared instance lock: %w", err)
	}
	return lock, nil
}

func (lock *startupInstanceLock) acquireExclusiveForReset() error {
	if lock == nil || lock.file == nil {
		return errors.New("instance lock is unavailable")
	}
	acquired, err := lock.file.TryLock()
	if err != nil {
		return fmt.Errorf("upgrade instance lock for reset: %w", err)
	}
	if !acquired {
		return errors.New("already running")
	}
	return nil
}

func (lock *startupInstanceLock) close() error {
	if lock == nil || lock.file == nil {
		return nil
	}
	if err := lock.file.Unlock(); err != nil {
		return fmt.Errorf("release instance lock: %w", err)
	}
	return nil
}
