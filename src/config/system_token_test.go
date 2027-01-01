package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLockSystemTokenSerializesConcurrentRotations(t *testing.T) {
	directory := t.TempDir()
	first, err := LockSystemToken(context.Background(), directory)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if second, err := LockSystemToken(ctx, directory); err == nil {
		_ = second.Close()
		t.Fatal("second process acquired the system token lock while it was held")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := LockSystemToken(context.Background(), directory)
	if err != nil {
		t.Fatalf("token lock was not released: %v", err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
}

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

func TestReplaceSystemTokenIsAtomicPrivateAndRequiresExpectedCurrentValue(t *testing.T) {
	directory := t.TempDir()
	current := "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	replacement := "sys_abcdefghijklmnopqrstuvwxyz012345"
	if err := os.WriteFile(filepath.Join(directory, "user.token"), []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceSystemToken(directory, current, replacement); err != nil {
		t.Fatal(err)
	}
	got, err := LoadOrCreateSystemToken(directory, func() (string, error) {
		t.Fatal("replacement token was missing")
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != replacement {
		t.Fatalf("stored token = %q, want replacement", got)
	}
	info, err := os.Stat(filepath.Join(directory, "user.token"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("user.token mode = %04o, want 0600", info.Mode().Perm())
	}
	if err := ReplaceSystemToken(directory, current, "sys_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdef"); err == nil {
		t.Fatal("replacement accepted a stale expected token")
	}
}

func TestReplaceSystemTokenRejectsInvalidReplacementAndLinkedFile(t *testing.T) {
	directory := t.TempDir()
	current := "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	if err := os.WriteFile(filepath.Join(directory, "user.token"), []byte(current), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceSystemToken(directory, current, "own_0123456789ABCDEFGHIJKLMNOPQRSTUV"); err == nil {
		t.Fatal("replacement accepted a non-system token")
	}
	path := filepath.Join(directory, "user.token")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(directory, "missing"), path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := ReplaceSystemToken(directory, current, "sys_abcdefghijklmnopqrstuvwxyz012345"); err == nil {
		t.Fatal("replacement followed a linked token path")
	}
}
