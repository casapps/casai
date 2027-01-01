//go:build !windows

package server

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUserUpdateAttemptIsDurableAndConsumedOnce(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeUserUpdateAttempt(directory, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(directory, "1.2.3.attempt")
	info, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("attempt mode = %04o, want 0600", info.Mode().Perm())
	}
	started, err := consumeUserUpdateAttempt(directory, "1.2.3")
	if err != nil || !started {
		t.Fatalf("first consume = (%t, %v), want (true, nil)", started, err)
	}
	if _, err := os.Stat(marker + ".consumed"); err != nil {
		t.Fatalf("consumed marker missing: %v", err)
	}
	started, err = consumeUserUpdateAttempt(directory, "1.2.3")
	if err != nil || started {
		t.Fatalf("second consume = (%t, %v), want (false, nil)", started, err)
	}
}

func TestUserUpdateAttemptRejectsUntrustedMarkersWithoutChangingThem(t *testing.T) {
	for _, test := range []struct {
		name    string
		content string
		mode    os.FileMode
	}{
		{name: "wrong version", content: "1.2.4\n", mode: 0o600},
		{name: "partial content", content: "1.2", mode: 0o600},
		{name: "broad permissions", content: "1.2.3\n", mode: 0o644},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			marker := filepath.Join(directory, "1.2.3.attempt")
			if err := os.WriteFile(marker, []byte(test.content), test.mode); err != nil {
				t.Fatal(err)
			}
			_, err := consumeUserUpdateAttempt(directory, "1.2.3")
			if err == nil {
				t.Fatal("untrusted attempt marker was accepted")
			}
			got, readErr := os.ReadFile(marker)
			if readErr != nil || string(got) != test.content {
				t.Fatalf("attempt marker changed after rejection: %q, %v", got, readErr)
			}
			if _, statErr := os.Lstat(marker + ".consumed"); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("untrusted marker was consumed: %v", statErr)
			}
		})
	}
}

func TestUserUpdateAttemptRejectsSymlink(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target")
	marker := filepath.Join(directory, "1.2.3.attempt")
	if err := os.WriteFile(target, []byte("1.2.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, marker); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := consumeUserUpdateAttempt(directory, "1.2.3"); err == nil {
		t.Fatal("symlink attempt marker was accepted")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("symlink marker was changed: %v", err)
	}
}
