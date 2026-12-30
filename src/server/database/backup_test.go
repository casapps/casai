package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestBackupCatalogUpsertListAndDelete(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "backup-catalog.db"))
	ctx := context.Background()
	createdAt := time.Date(2026, time.December, 27, 10, 30, 0, 0, time.UTC)
	record := BackupRecord{Filename: "casai_backup_2026-12-27.tar.gz", Filepath: "/backups/casai_backup_2026-12-27.tar.gz", SizeBytes: 42, Type: "full", CreatedAt: createdAt, Checksum: "abc"}
	if err := store.SaveBackup(ctx, record); err != nil {
		t.Fatal(err)
	}
	record.Filepath = "/fallback/casai_backup_2026-12-27.tar.gz"
	record.SizeBytes = 84
	if err := store.SaveBackup(ctx, record); err != nil {
		t.Fatal(err)
	}
	items, err := store.ListBackups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Filepath != record.Filepath || items[0].SizeBytes != 84 || !items[0].CreatedAt.Equal(createdAt) {
		t.Fatalf("backup catalog = %#v", items)
	}
	if err := store.DeleteBackup(ctx, record.Filename); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBackup(ctx, record.Filename); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing backup deletion error = %v", err)
	}
}

func TestRecordBackupEventWritesAuditMirror(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "backup-audit.db"))
	failureObserved := false
	ctx := WithBackupFailureAuditObserver(context.Background(), func() { failureObserved = true })
	if err := store.RecordBackupEvent(ctx, "backup.created", "info", "filename=casai_backup.tar.gz"); err != nil {
		t.Fatal(err)
	}
	if failureObserved {
		t.Fatal("non-failure backup audit notified the failure observer")
	}
	if err := store.RecordBackupEvent(ctx, "backup.failed", "error", "reason=verification_failed"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE category = 'backup' AND action = ?", "backup.failed").Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("backup audit events = %d, want 1", count)
	}
	if !failureObserved {
		t.Fatal("successful backup.failed audit did not notify its execution observer")
	}
}

func TestRestoreAppSecretsReplacesRowsAtomically(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "backup-secrets.db"))
	ctx := context.Background()
	if err := store.InitializeAppSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	updatedAt := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	want := []SecretRecord{{Name: "installation_secret", Value: "restored-value", UpdatedAt: updatedAt}}
	content, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RestoreAppSecrets(ctx, content); err != nil {
		t.Fatal(err)
	}
	got, err := store.ListAppSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("restored app secrets = %#v, want %#v", got, want)
	}
	if err := store.RestoreAppSecrets(ctx, []byte(`[{"Name":"invalid-name!","Value":"x","UpdatedAt":"2026-12-28T12:00:00Z"}]`)); err == nil {
		t.Fatal("RestoreAppSecrets() accepted an invalid name")
	}
	got, err = store.ListAppSecrets(ctx)
	if err != nil || len(got) != 1 || got[0] != want[0] {
		t.Fatalf("failed restore changed app secrets: records=%#v error=%v", got, err)
	}
}

func TestHasApplicationDataIgnoresOnlyAppSecrets(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "backup-empty.db"))
	hasData, err := store.HasApplicationData(context.Background())
	if err != nil || hasData {
		t.Fatalf("new database has application data = %t, error = %v", hasData, err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "restore-owner", time.Now().Unix(), time.Now().Unix())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hasData, err = store.HasApplicationData(context.Background())
	if err != nil || !hasData {
		t.Fatalf("populated database has application data = %t, error = %v", hasData, err)
	}
}
