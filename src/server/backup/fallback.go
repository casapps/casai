package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type directoryState struct {
	Primary  string   `json:"primary"`
	Recorded []string `json:"recorded"`
}

// Fallback preserves the configured primary and uses data/backup only while
// the primary is unavailable. Startup owns creation of the primary directory.
type Fallback struct {
	Primary         string
	DataDir         string
	InternalName    string
	PrimaryExplicit bool
	mu              sync.Mutex
}

func (fallback *Fallback) Target() (*Directory, bool, error) {
	if fallback == nil || fallback.Primary == "" || fallback.DataDir == "" || fallback.InternalName == "" {
		return nil, false, errors.New("backup fallback paths and internal name are required")
	}
	fallback.mu.Lock()
	defer fallback.mu.Unlock()
	state, err := fallback.readState()
	if err != nil {
		return nil, false, err
	}
	if state.Primary != "" && !fallback.PrimaryExplicit {
		fallback.Primary = state.Primary
	} else if state.Primary != "" && state.Primary != filepath.Clean(fallback.Primary) {
		return nil, false, errors.New("recorded backup primary differs from configured primary")
	}
	state.Primary = filepath.Clean(fallback.Primary)
	fallbackPath := filepath.Clean(filepath.Join(fallback.DataDir, "backup"))
	if filepath.Clean(fallback.Primary) == fallbackPath {
		if err := os.MkdirAll(fallbackPath, 0o700); err != nil {
			return nil, false, fmt.Errorf("create backup fallback %s: %w", fallbackPath, err)
		}
		directory, err := fallback.availableDirectory(fallbackPath)
		return directory, false, err
	}
	if directory, err := fallback.available(state); err == nil {
		return directory, false, nil
	}
	path := filepath.Join(fallback.DataDir, "backup")
	if err := os.MkdirAll(path, 0o700); err != nil {
		return nil, true, fmt.Errorf("create backup fallback %s: %w", path, err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		return nil, true, fmt.Errorf("secure backup fallback %s: %w", path, err)
	}
	directory, err := fallback.availableDirectory(path)
	if err != nil {
		return nil, true, err
	}
	return directory, true, nil
}

// RecordSuccessful stores locations only after an archive has verified.
func (fallback *Fallback) RecordSuccessful(path string) error {
	if fallback == nil || path == "" {
		return errors.New("backup fallback and successful path are required")
	}
	fallback.mu.Lock()
	defer fallback.mu.Unlock()
	clean := filepath.Clean(path)
	if _, err := OpenDirectory(clean); err != nil {
		return fmt.Errorf("verify successful backup directory: %w", err)
	}
	if err := ensureBackupMarker(clean, fallback.InternalName); err != nil {
		return err
	}
	state, err := fallback.readState()
	if err != nil {
		return err
	}
	state.Primary = filepath.Clean(fallback.Primary)
	for _, existing := range state.Recorded {
		if existing == clean {
			return fallback.writeState(state)
		}
	}
	state.Recorded = append(state.Recorded, clean)
	return fallback.writeState(state)
}

func ensureBackupMarker(directory, internalName string) error {
	if internalName == "" || filepath.Base(internalName) != internalName {
		return errors.New("backup marker name is invalid")
	}
	path := filepath.Join(directory, "."+internalName+"-backup")
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			return errors.New("backup marker is not a private regular file")
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect backup marker: %w", err)
	}
	marker, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return ensureBackupMarker(directory, internalName)
	}
	if err != nil {
		return fmt.Errorf("create backup marker: %w", err)
	}
	if err := marker.Sync(); err != nil {
		closeErr := marker.Close()
		_ = os.Remove(path)
		return fmt.Errorf("sync backup marker: %w", errors.Join(err, closeErr))
	}
	if err := marker.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close backup marker: %w", err)
	}
	return nil
}

// SyncBack copies complete archives before rolling incrementals. A source is
// removed only after a destination copy has an identical SHA-256 digest.
func (fallback *Fallback) SyncBack() ([]string, error) {
	if fallback == nil {
		return nil, errors.New("backup fallback is nil")
	}
	fallback.mu.Lock()
	defer fallback.mu.Unlock()
	state, err := fallback.readState()
	if err != nil {
		return nil, err
	}
	primary, err := fallback.available(state)
	if err != nil {
		return nil, err
	}
	fallbackPath := filepath.Join(fallback.DataDir, "backup")
	if filepath.Clean(fallback.Primary) == filepath.Clean(fallbackPath) {
		return nil, nil
	}
	sources, err := os.ReadDir(fallbackPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read backup fallback: %w", err)
	}
	names := make([]string, 0, len(sources))
	for _, entry := range sources {
		if entry.Type().IsRegular() && isArchiveName(entry.Name()) {
			names = append(names, entry.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		return syncOrder(names[i]) < syncOrder(names[j]) || syncOrder(names[i]) == syncOrder(names[j]) && names[i] < names[j]
	})
	var synced []string
	for _, name := range names {
		source := filepath.Join(fallbackPath, name)
		destination := filepath.Join(primary.Path(), name)
		if err := copyVerified(source, destination); err != nil {
			return synced, fmt.Errorf("sync backup %s: %w", name, err)
		}
		if err := os.Remove(source); err != nil {
			return synced, fmt.Errorf("remove synced fallback backup %s: %w", name, err)
		}
		synced = append(synced, name)
	}
	if len(synced) > 0 {
		state.Recorded = appendUnique(state.Recorded, primary.Path())
		if err := fallback.writeState(state); err != nil {
			return synced, err
		}
	}
	return synced, nil
}

func (fallback *Fallback) available(state directoryState) (*Directory, error) {
	path := filepath.Clean(fallback.Primary)
	if hasPath(state.Recorded, path) {
		marker := filepath.Join(path, "."+fallback.InternalName+"-backup")
		if _, err := os.Stat(marker); err != nil {
			return nil, fmt.Errorf("backup marker unavailable: %w", err)
		}
	}
	return fallback.availableDirectory(path)
}

func (fallback *Fallback) availableDirectory(path string) (*Directory, error) {
	deadline := time.Now().Add(30 * time.Second)
	for {
		directory, err := OpenDirectory(path)
		if err == nil {
			probe, createErr := os.CreateTemp(path, "."+fallback.InternalName+"-backup-probe-*")
			if createErr == nil {
				probeName := probe.Name()
				_, writeErr := probe.Write([]byte("probe"))
				if writeErr == nil {
					writeErr = probe.Sync()
				}
				closeErr := probe.Close()
				removeErr := os.Remove(probeName)
				if writeErr == nil && closeErr == nil && removeErr == nil {
					return directory, nil
				}
				err = errors.Join(writeErr, closeErr, removeErr)
			} else {
				err = createErr
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("backup directory %s is unavailable after 30 seconds: %w", path, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (fallback *Fallback) readState() (directoryState, error) {
	path := filepath.Join(fallback.DataDir, "backup.state")
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return directoryState{}, nil
	}
	if err != nil {
		return directoryState{}, fmt.Errorf("read backup state: %w", err)
	}
	var state directoryState
	if err := json.Unmarshal(content, &state); err != nil {
		return directoryState{}, fmt.Errorf("decode backup state: %w", err)
	}
	return state, nil
}

func (fallback *Fallback) writeState(state directoryState) error {
	content, err := json.Marshal(state)
	if err != nil {
		return err
	}
	path := filepath.Join(fallback.DataDir, "backup.state")
	temporary, err := os.CreateTemp(fallback.DataDir, ".backup-state-*.tmp")
	if err != nil {
		return fmt.Errorf("stage backup state: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("commit backup state: %w", err)
	}
	return nil
}

func copyVerified(source, destination string) error {
	sourceInfo, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("backup source is not a regular file: %w", err)
	}
	if !sourceInfo.Mode().IsRegular() {
		return errors.New("backup source is not a regular file")
	}
	if destinationInfo, err := os.Stat(destination); err == nil && !sourceInfo.ModTime().After(destinationInfo.ModTime()) {
		return nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".backup-sync-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := io.Copy(temporary, input); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	sourceHash, err := hashFile(source)
	if err != nil {
		return err
	}
	destinationHash, err := hashFile(temporaryPath)
	if err != nil || sourceHash != destinationHash {
		return errors.New("synced backup checksum mismatch")
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	return nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func isArchiveName(name string) bool {
	return strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc")
}

func syncOrder(name string) int {
	if strings.Contains(name, "-daily.tar.gz") || strings.Contains(name, "-hourly.tar.gz") {
		return 1
	}
	return 0
}

func appendUnique(values []string, value string) []string {
	if !hasPath(values, value) {
		return append(values, value)
	}
	return values
}

func hasPath(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}
