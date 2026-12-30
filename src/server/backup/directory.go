package backup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var ErrDirectoryUnavailable = errors.New("backup directory is unavailable")

// Directory is a verified, already-existing backup target. Opening it never
// creates or repairs a directory; startup owns directory creation.
type Directory struct {
	path string
}

func OpenDirectory(path string) (*Directory, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: path is empty", ErrDirectoryUnavailable)
	}
	clean := filepath.Clean(path)
	info, err := os.Stat(clean)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrDirectoryUnavailable, clean, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: %s is not a directory", ErrDirectoryUnavailable, clean)
	}
	return &Directory{path: clean}, nil
}

func (directory *Directory) Path() string {
	if directory == nil {
		return ""
	}
	return directory.path
}

// SweepStaging removes only temporary names produced by this package. Valid
// backup archives are never candidates for startup or pre-run cleanup.
func (directory *Directory) SweepStaging(project string) ([]string, error) {
	if directory == nil || directory.path == "" || project == "" {
		return nil, ErrDirectoryUnavailable
	}
	if _, err := OpenDirectory(directory.path); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(directory.path)
	if err != nil {
		return nil, err
	}
	removed := make([]string, 0)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !isStagingName(entry.Name(), project) {
			continue
		}
		if err := os.Remove(filepath.Join(directory.path, entry.Name())); err != nil {
			return removed, fmt.Errorf("remove stale backup staging file %s: %w", entry.Name(), err)
		}
		removed = append(removed, entry.Name())
	}
	return removed, nil
}

func isStagingName(name, project string) bool {
	return strings.HasPrefix(name, ".casai-backup-") && strings.HasSuffix(name, ".tmp") ||
		strings.HasPrefix(name, "."+project+"_backup_") && strings.HasSuffix(name, ".stage") ||
		strings.HasPrefix(name, "."+project+"-daily") && strings.HasSuffix(name, ".stage") ||
		strings.HasPrefix(name, "."+project+"-hourly") && strings.HasSuffix(name, ".stage")
}

// WriteAtomic stages a file in the existing target directory and renames it
// into place only after the writer and file sync succeed.
func (directory *Directory) WriteAtomic(name string, write func(io.Writer) error) error {
	return directory.writeAtomic(name, write, nil, false)
}

func (directory *Directory) ReplaceAtomic(name string, write func(io.Writer) error) error {
	return directory.writeAtomic(name, write, nil, true)
}

func (directory *Directory) WriteVerifiedAtomic(name string, write func(io.Writer) error, verify func(io.Reader) error) error {
	return directory.writeAtomic(name, write, verify, false)
}

func (directory *Directory) ReplaceVerifiedAtomic(name string, write func(io.Writer) error, verify func(io.Reader) error) error {
	return directory.writeAtomic(name, write, verify, true)
}

func (directory *Directory) writeAtomic(name string, write func(io.Writer) error, verify func(io.Reader) error, replace bool) error {
	if directory == nil || directory.path == "" {
		return ErrDirectoryUnavailable
	}
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		return fmt.Errorf("invalid backup filename %q", name)
	}
	if write == nil {
		return errors.New("backup writer is nil")
	}
	current, err := OpenDirectory(directory.path)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(current.path, ".casai-backup-*.tmp")
	if err != nil {
		return fmt.Errorf("create backup staging file in %s: %w", current.path, err)
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := write(temporary); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("write backup staging file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync backup staging file: %w", err)
	}
	if verify != nil {
		if _, err := temporary.Seek(0, io.SeekStart); err != nil {
			_ = temporary.Close()
			return fmt.Errorf("rewind backup staging file: %w", err)
		}
		if err := verify(temporary); err != nil {
			_ = temporary.Close()
			return fmt.Errorf("verify backup staging file: %w", err)
		}
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close backup staging file: %w", err)
	}
	destination := filepath.Join(current.path, name)
	if replace {
		if err := os.Rename(temporaryPath, destination); err != nil {
			return fmt.Errorf("replace backup file %s: %w", name, err)
		}
		return nil
	}
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("backup file already exists: %s", name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect backup destination %s: %w", name, err)
	}
	if err := os.Link(temporaryPath, destination); err != nil {
		return fmt.Errorf("commit backup file %s: %w", name, err)
	}
	return nil
}
