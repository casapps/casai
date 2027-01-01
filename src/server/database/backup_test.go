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

func TestRestoreAppSecretsIfEmptyNeverReplacesLiveRemoteRows(t *testing.T) {
	store := newMirrorFixture(t)
	ctx := context.Background()
	archivedAt := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	archived, err := json.Marshal([]SecretRecord{{Name: "installation_secret", Value: "archived-value", UpdatedAt: archivedAt}})
	if err != nil {
		t.Fatal(err)
	}
	restored, err := store.RestoreAppSecretsIfEmpty(ctx, archived)
	if err != nil || !restored {
		t.Fatalf("first conditional restore = (%t, %v), want restored", restored, err)
	}
	liveAt := archivedAt.Add(time.Minute)
	if err := store.SetAppSecretRaw(ctx, "installation_secret", "live-value", liveAt); err != nil {
		t.Fatal(err)
	}
	restored, err = store.RestoreAppSecretsIfEmpty(ctx, archived)
	if err != nil || restored {
		t.Fatalf("restore over live rows = (%t, %v), want no-op", restored, err)
	}
	records, err := store.ListAppSecrets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].Value != "live-value" || !records[0].UpdatedAt.Equal(liveAt) {
		t.Fatalf("conditional restore replaced remote secret rows: %#v", records)
	}
}

func TestSeedFromSQLiteIfEmptyProtectsLiveRemoteData(t *testing.T) {
	ctx := context.Background()
	for _, populated := range []bool{false, true} {
		name := "empty remote is seeded"
		if populated {
			name = "concurrently populated remote is preserved"
		}
		t.Run(name, func(t *testing.T) {
			store := newMirrorFixture(t)
			sourcePath := filepath.Join(t.TempDir(), "restore.db")
			source := openTestStore(t, sourcePath)
			if err := source.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, "INSERT INTO owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "archive-owner", 10, 10)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if populated {
				if err := store.Write(ctx, func(tx *sql.Tx) error {
					_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("owners")+" (id, created_at, last_seen_at) VALUES (?, ?, ?)", "live-owner", 20, 20)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			seeded, err := store.SeedFromSQLiteIfEmpty(ctx, sourcePath)
			if err != nil || seeded == populated {
				t.Fatalf("SeedFromSQLiteIfEmpty() = (%t, %v), populated=%t", seeded, err, populated)
			}
			var owner string
			if err := store.Read(ctx, func(query ReadQuerier) error {
				return query.QueryRowContext(ctx, "SELECT id FROM "+store.table("owners")+" ORDER BY id LIMIT 1").Scan(&owner)
			}); err != nil {
				t.Fatal(err)
			}
			wantOwner := "archive-owner"
			if populated {
				wantOwner = "live-owner"
			}
			if owner != wantOwner {
				t.Fatalf("remote owner = %q, want %q", owner, wantOwner)
			}
		})
	}
}

func TestSeedFromSQLiteIfEmptyRequiresReachableRemote(t *testing.T) {
	store := newMirrorFixture(t)
	sourcePath := filepath.Join(t.TempDir(), "restore.db")
	if source := openTestStore(t, sourcePath); source == nil {
		t.Fatal("openTestStore returned nil")
	}
	store.switchToMirror(context.Background(), errors.New("remote connection failed"))
	if seeded, err := store.SeedFromSQLiteIfEmpty(context.Background(), sourcePath); err == nil || seeded {
		t.Fatalf("degraded SeedFromSQLiteIfEmpty() = (%t, %v), want an error and no seed", seeded, err)
	}
}

func TestSeedFromSQLiteIfEmptyTreatsRemotePGPMetadataAsApplicationData(t *testing.T) {
	ctx := context.Background()
	store := newMirrorFixture(t)
	sourcePath := filepath.Join(t.TempDir(), "restore.db")
	source := openTestStore(t, sourcePath)
	if err := source.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "archive-owner", 10, 10)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("security_pgp_key_metadata")+" (id, fingerprint, created_at, keyservers_published, revoked) VALUES (?, ?, ?, ?, ?)", 1, "fingerprint", time.Now().UTC(), "[]", false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seeded, err := store.SeedFromSQLiteIfEmpty(ctx, sourcePath)
	if err != nil || seeded {
		t.Fatalf("PGP-metadata-only remote seed = (%t, %v), want no-op", seeded, err)
	}
	var owners int
	if err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+store.table("owners")).Scan(&owners)
	}); err != nil || owners != 0 {
		t.Fatalf("archive owners were copied over remote PGP metadata: count=%d error=%v", owners, err)
	}
}

func TestHasApplicationDataIgnoresOnlyAppSecrets(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "backup-empty.db"))
	hasData, err := store.HasApplicationData(context.Background())
	if err != nil || hasData {
		t.Fatalf("new database has application data = %t, error = %v", hasData, err)
	}
	if err := store.SetAppSecretRaw(context.Background(), "installation_secret", "test-secret", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	hasData, err = store.HasApplicationData(context.Background())
	if err != nil || hasData {
		t.Fatalf("app_secrets-only database has application data = %t, error = %v", hasData, err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO security_pgp_key_metadata (id, fingerprint, created_at, keyservers_published, revoked) VALUES (?, ?, ?, ?, ?)", 1, "fingerprint", time.Now().UTC(), "[]", false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hasData, err = store.HasApplicationData(context.Background())
	if err != nil || !hasData {
		t.Fatalf("PGP-metadata-only database has application data = %t, error = %v", hasData, err)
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
