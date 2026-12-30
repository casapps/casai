package app

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWorkspaceListsAndReadsFilesWithoutFollowingEscapingLinks(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("CASAI_PROVIDER_API_KEY=private"), 0600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "outside.txt")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	files, err := workspace.ListFiles()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(files, []string{"main.go"}) {
		t.Fatalf("ListFiles() = %#v, want only main.go", files)
	}
	if _, err := workspace.ReadFile("outside.txt"); err == nil {
		t.Fatal("ReadFile(outside link) succeeded")
	}
	for _, path := range []string{"../secret.txt", "/etc/passwd", "."} {
		if _, err := workspace.ReadFile(path); !errors.Is(err, ErrWorkspacePath) {
			t.Errorf("ReadFile(%q) error = %v, want ErrWorkspacePath", path, err)
		}
	}
	for _, path := range []string{".env", ".claude/settings.local.json", "server/secrets.yml", "id_ed25519"} {
		if _, err := workspace.ReadFile(path); !errors.Is(err, ErrWorkspacePath) {
			t.Errorf("ReadFile(%q) error = %v, want protected path rejection", path, err)
		}
	}
}

func TestWorkspaceRequiresApprovalAndDetectsConflicts(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(path, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	change, err := workspace.ProposeFileChange("notes.txt", []byte("after"))
	if err != nil {
		t.Fatal(err)
	}
	if err := workspace.ApplyFileChange(change, false); !errors.Is(err, ErrChangeNotApproved) {
		t.Fatalf("ApplyFileChange(unapproved) error = %v", err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "before" {
		t.Fatalf("file after unapproved change = %q, %v", content, err)
	}
	if err := workspace.ApplyFileChange(change, true); err != nil {
		t.Fatal(err)
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "after" {
		t.Fatalf("file after approved change = %q, %v", content, err)
	}
	conflicted, err := workspace.ProposeFileChange("notes.txt", []byte("proposed"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("concurrent"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := workspace.ApplyFileChange(conflicted, true); !errors.Is(err, ErrChangeConflict) {
		t.Fatalf("ApplyFileChange(conflict) error = %v", err)
	}
}

func TestWorkspaceRejectsOversizedFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "large.txt")
	if err := os.WriteFile(path, make([]byte, maxWorkspaceFileBytes+1), 0600); err != nil {
		t.Fatal(err)
	}
	workspace, err := OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = workspace.Close() }()
	if _, err := workspace.ReadFile("large.txt"); !errors.Is(err, ErrWorkspaceFileLarge) {
		t.Fatalf("ReadFile(large) error = %v", err)
	}
	if _, err := workspace.ProposeFileChange("main.go", make([]byte, maxWorkspaceFileBytes+1)); !errors.Is(err, ErrWorkspaceFileLarge) {
		t.Fatalf("ProposeFileChange(large) error = %v", err)
	}
}
