package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadOrCreateSystemTokenCreatesPrivateStableToken(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	generated := 0
	generate := func() (string, error) {
		generated++
		return "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV", nil
	}
	first, err := LoadOrCreateSystemToken(directory, generate)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateSystemToken(directory, func() (string, error) {
		generated++
		return "sys_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if first != second || generated != 1 {
		t.Fatalf("tokens differ or were regenerated: first=%q second=%q generated=%d", first, second, generated)
	}
	for path, want := range map[string]os.FileMode{directory: 0o700, filepath.Join(directory, "user.token"): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("mode for %s = %o, want %o", filepath.Base(path), got, want)
		}
	}
}

func TestLoadOrCreateSystemTokenWithStatusDisclosesOnlyCreation(t *testing.T) {
	directory := t.TempDir()
	first, created, err := LoadOrCreateSystemTokenWithStatus(directory, func() (string, error) {
		return "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !created {
		t.Fatal("first call did not report token creation")
	}
	second, created, err := LoadOrCreateSystemTokenWithStatus(directory, func() (string, error) {
		t.Fatal("generator ran for an existing token")
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if created || second != first {
		t.Fatal("existing token was reported as new or changed")
	}
}

func TestLoadOrCreateSystemTokenRejectsInvalidAndLinkedFiles(t *testing.T) {
	directory := t.TempDir()
	if _, err := LoadOrCreateSystemToken(directory, func() (string, error) {
		return "own_0123456789ABCDEFGHIJKLMNOPQRSTUV", nil
	}); err == nil {
		t.Fatal("invalid generated token was accepted")
	}
	if err := os.Symlink(filepath.Join(directory, "missing"), filepath.Join(directory, "user.token")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := LoadOrCreateSystemToken(directory, func() (string, error) {
		t.Fatal("generator ran for a linked token file")
		return "", nil
	}); err == nil {
		t.Fatal("linked token file was accepted")
	}
}
