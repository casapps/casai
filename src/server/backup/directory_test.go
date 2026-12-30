package backup

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenDirectoryDoesNotCreateMissingPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-created", "backups")
	if _, err := OpenDirectory(path); !errors.Is(err, ErrDirectoryUnavailable) {
		t.Fatalf("OpenDirectory() error = %v, want ErrDirectoryUnavailable", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing backup directory changed: stat error = %v", err)
	}
}

func TestWriteAtomicRequiresExistingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	directory := &Directory{path: path}
	if err := directory.WriteAtomic("backup.tar.gz", func(writer io.Writer) error {
		_, err := writer.Write([]byte("contents"))
		return err
	}); !errors.Is(err, ErrDirectoryUnavailable) {
		t.Fatalf("WriteAtomic() error = %v, want ErrDirectoryUnavailable", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("backup operation created directory: stat error = %v", err)
	}
}

func TestWriteAtomicCommitsInExistingDirectoryAndDoesNotOverwrite(t *testing.T) {
	path := t.TempDir()
	directory, err := OpenDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	write := func(writer io.Writer) error {
		_, err := writer.Write([]byte("archive"))
		return err
	}
	if err := directory.WriteAtomic("backup.tar.gz", write); err != nil {
		t.Fatal(err)
	}
	if err := directory.WriteAtomic("backup.tar.gz", write); err == nil {
		t.Fatal("WriteAtomic() overwrote an existing backup")
	}
	contents, err := os.ReadFile(filepath.Join(path, "backup.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "archive" {
		t.Fatalf("archive contents = %q, want archive", contents)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || strings.HasSuffix(entries[0].Name(), ".tmp") {
		t.Fatalf("unexpected staging files left behind: %#v", entries)
	}
}

func TestSweepStagingRemovesOnlyKnownIncompleteFiles(t *testing.T) {
	root := t.TempDir()
	directory, err := OpenDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		".casai_backup_2026-12-27.tar.gz.stage": "partial",
		"casai_backup_2026-12-27.tar.gz":        "valid",
		"notes.tmp":                             "unrelated",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := directory.SweepStaging("casai")
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != ".casai_backup_2026-12-27.tar.gz.stage" {
		t.Fatalf("removed staging files = %#v", removed)
	}
	for _, name := range []string{"casai_backup_2026-12-27.tar.gz", "notes.tmp"} {
		if _, err := os.Stat(filepath.Join(root, name)); err != nil {
			t.Errorf("sweep removed or lost %s: %v", name, err)
		}
	}
}

func TestWriteAtomicRejectsPathNames(t *testing.T) {
	directory, err := OpenDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", ".", "..", "../outside.tar.gz", `nested\\backup.tar.gz`} {
		if err := directory.WriteAtomic(name, func(io.Writer) error { return nil }); err == nil {
			t.Errorf("WriteAtomic(%q) succeeded", name)
		}
	}
}
