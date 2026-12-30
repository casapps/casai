package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRecoveringReopensAfterInitialSQLitePathFailure(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	databasePath := filepath.Join(blocker, "server.db")
	store, err := OpenRecovering(context.Background(), Config{Driver: "sqlite", Path: databasePath})
	if err == nil || store == nil {
		t.Fatalf("OpenRecovering() = (%v, %v), want non-nil store and initial error", store, err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocker, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureAvailable(context.Background()); err != nil {
		t.Fatalf("EnsureAvailable() after repairing path: %v", err)
	}
	if err := store.CheckHealth(context.Background()); err != nil {
		t.Fatalf("CheckHealth() after reconnect: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
}

func TestCriticalWriteFailureRecognition(t *testing.T) {
	for _, message := range []string{"database is locked", "database or disk is full", "connection refused", "context deadline exceeded", "constraint failed"} {
		got := isCriticalWriteFailure(errors.New(message))
		want := message != "constraint failed"
		if got != want {
			t.Errorf("isCriticalWriteFailure(%q) = %t, want %t", message, got, want)
		}
	}
}
