package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFallbackUsesDataDirectoryAndSyncsVerifiedArchiveBack(t *testing.T) {
	root := t.TempDir()
	primary := filepath.Join(root, "missing-primary")
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	fallback := &Fallback{Primary: primary, DataDir: data, InternalName: "casai"}
	target, usedFallback, err := fallback.Target()
	if err != nil {
		t.Fatal(err)
	}
	if !usedFallback || target.Path() != filepath.Join(data, "backup") {
		t.Fatalf("target = %q, used fallback = %v", target.Path(), usedFallback)
	}
	if err := fallback.RecordSuccessful(target.Path()); err != nil {
		t.Fatal(err)
	}
	content := []byte("verified archive")
	if err := os.WriteFile(filepath.Join(target.Path(), "casai_backup_2026-12-27.tar.gz"), content, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(primary, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(primary, ".casai-backup"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	synced, err := fallback.SyncBack()
	if err != nil {
		t.Fatal(err)
	}
	if len(synced) != 1 || synced[0] != "casai_backup_2026-12-27.tar.gz" {
		t.Fatalf("synced archives = %#v", synced)
	}
	if actual, err := os.ReadFile(filepath.Join(primary, synced[0])); err != nil || string(actual) != string(content) {
		t.Fatalf("synced content = %q, %v", actual, err)
	}
	if _, err := os.Stat(filepath.Join(target.Path(), synced[0])); !os.IsNotExist(err) {
		t.Fatalf("fallback archive remains after sync: %v", err)
	}
}

func TestBackupOperationsDoNotCreatePrimaryDirectory(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	fallback := &Fallback{Primary: filepath.Join(root, "primary"), DataDir: data, InternalName: "casai"}
	if _, err := OpenDirectory(fallback.Primary); err == nil {
		t.Fatal("missing primary unexpectedly opened")
	}
	if _, err := os.Stat(fallback.Primary); !os.IsNotExist(err) {
		t.Fatalf("primary directory was created by check: %v", err)
	}
}
