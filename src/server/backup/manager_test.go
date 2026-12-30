package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManagerCreatesListsTestsAndPreparesRestore(t *testing.T) {
	root := t.TempDir()
	backupPath := filepath.Join(root, "backup")
	stagePath := filepath.Join(root, "cache", "tmp")
	if err := os.MkdirAll(backupPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagePath, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("server:\n  port: 8080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	directory, err := OpenDirectory(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerOptions{
		Directory: directory, StagingDir: stagePath, Project: "casai",
		AppVersion: "1.0.0", SourceDriver: "sqlite",
		Now: func() time.Time { return time.Date(2026, time.December, 27, 1, 2, 3, 0, time.UTC) },
		Snapshot: func(context.Context, time.Time) ([]FileSource, error) {
			return []FileSource{{Path: source, Name: "server.yml"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Create(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if created.Filename != "casai_backup_2026-12-27_010203.tar.gz" || created.Type != "full" {
		t.Fatalf("created archive = %#v", created)
	}
	listed, err := manager.List(context.Background())
	if err != nil || len(listed) != 1 || listed[0].Filename != created.Filename {
		t.Fatalf("listed archives = %#v, error = %v", listed, err)
	}
	results, err := manager.Test(context.Background(), created.Filename, nil)
	if err != nil || len(results) != 1 || !results[0].Valid {
		t.Fatalf("test results = %#v, error = %v", results, err)
	}
	prepared, err := manager.PrepareRestore(context.Background(), created.Filename, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prepared.Close() }()
	data, err := os.ReadFile(filepath.Join(prepared.Directory, "server.yml"))
	if err != nil || string(data) != "server:\n  port: 8080\n" {
		t.Fatalf("restored server.yml = %q, error = %v", data, err)
	}
	externalDirectory := filepath.Join(root, "external")
	if err := os.MkdirAll(externalDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	externalArchive := filepath.Join(externalDirectory, created.Filename)
	content, err := os.ReadFile(filepath.Join(backupPath, created.Filename))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(externalArchive, content, 0o600); err != nil {
		t.Fatal(err)
	}
	pathResults, err := manager.TestPath(context.Background(), externalArchive, nil)
	if err != nil || len(pathResults) != 1 || !pathResults[0].Valid {
		t.Fatalf("external archive test = %#v, error = %v", pathResults, err)
	}
	pathRestore, err := manager.PrepareRestorePath(context.Background(), externalArchive, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pathRestore.Close() }()
}

func TestManagerRejectsArchivePathTraversal(t *testing.T) {
	root := t.TempDir()
	backupPath := filepath.Join(root, "backup")
	stagePath := filepath.Join(root, "tmp")
	if err := os.MkdirAll(backupPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagePath, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := OpenDirectory(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerOptions{
		Directory: directory, StagingDir: stagePath, Project: "casai",
		AppVersion: "1.0.0", SourceDriver: "sqlite",
		Snapshot: func(context.Context, time.Time) ([]FileSource, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Test(context.Background(), "../outside.tar.gz", nil); err == nil {
		t.Fatal("path traversal archive name was accepted")
	}
	if _, err := manager.PrepareRestore(context.Background(), "../outside.tar.gz", nil); err == nil {
		t.Fatal("path traversal restore name was accepted")
	}
}

func TestManagerCreatesVerifiedHourlyIncremental(t *testing.T) {
	root := t.TempDir()
	backupPath := filepath.Join(root, "backup")
	stagePath := filepath.Join(root, "cache", "tmp")
	if err := os.MkdirAll(backupPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stagePath, 0o700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "server.yml")
	if err := os.WriteFile(source, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	directory, err := OpenDirectory(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(ManagerOptions{
		Directory: directory, StagingDir: stagePath, Project: "casai",
		AppVersion: "1.0.0", SourceDriver: "sqlite",
		Now: func() time.Time { return time.Date(2026, time.December, 27, 1, 2, 3, 0, time.UTC) },
		Snapshot: func(context.Context, time.Time) ([]FileSource, error) {
			return []FileSource{{Path: source, Name: "server.yml"}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Create(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	created, err := manager.CreateHourly(context.Background(), nil, RetentionPolicy{MaxBackups: 1})
	if err != nil {
		t.Fatal(err)
	}
	if created.Filename != "casai-hourly.tar.gz" || created.Type != "incremental" {
		t.Fatalf("created hourly archive = %#v", created)
	}
	results, err := manager.Test(context.Background(), created.Filename, nil)
	if err != nil || len(results) != 1 || !results[0].Valid {
		t.Fatalf("hourly verification = %#v, error = %v", results, err)
	}
}
