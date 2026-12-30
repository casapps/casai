package logrotation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotateByTimeAndDeleteWhenKeepNone(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "server.log")
	if err := os.WriteFile(path, []byte("old log"), 0o600); err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	if err := Rotate(context.Background(), []File{{Path: path, Policy: "daily", Keep: "none"}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("active log still exists after rotation: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("rotated files = %v, want none", entries)
	}
}

func TestRotateBySizeCompressesAndAppliesCountRetention(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "access.log")
	if err := os.WriteFile(path, []byte(strings.Repeat("x", 1025)), 0o600); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(root, "access.log.20260101T000000Z.gz")
	if err := os.WriteFile(old, []byte("older"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	if err := Rotate(context.Background(), []File{{Path: path, Policy: "1KB", Keep: "1", Compress: true}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + "." + now.Format("20060102T150405Z") + ".gz"); err != nil {
		t.Fatalf("compressed rotated file missing: %v", err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old rotated file was not pruned: %v", err)
	}
}

func TestAuditRotationAnchorsAndReopensCurrentFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "audit.log")
	if err := AppendAudit(path, map[string]any{"event_id": "first", "action": "server.started", "level": "info"}); err != nil {
		t.Fatal(err)
	}
	modified := time.Date(2026, 12, 26, 23, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, modified, modified); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	if err := Rotate(context.Background(), []File{{Path: path, Policy: "daily", Keep: "none", Audit: true}}, now); err != nil {
		t.Fatal(err)
	}
	anchor, err := os.ReadFile(filepath.Join(root, "audit.anchor"))
	if err != nil || len(strings.TrimSpace(string(anchor))) != 64 {
		t.Fatalf("audit anchor = %q, %v", anchor, err)
	}
	if info, err := os.Stat(filepath.Join(root, "audit.anchor")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("audit anchor permissions = %v, %v", info, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("rotation left %d files, want current log and anchor", len(entries))
	}
	if err := AppendAudit(path, map[string]any{"event_id": "second", "action": "server.stopped", "level": "info"}); err != nil {
		t.Fatal(err)
	}
	if err := VerifyAudit(path); err != nil {
		t.Fatalf("rotated audit chain did not verify: %v", err)
	}
}
