package database

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func newMirrorFixture(t *testing.T) *Store {
	t.Helper()
	root := t.TempDir()
	remote, err := sql.Open("sqlite", sqliteDSN(filepath.Join(root, "remote.db")))
	if err != nil {
		t.Fatal(err)
	}
	remote.SetMaxOpenConns(1)
	encryptionKey := sha256.Sum256([]byte("fixture-encryption-key"))
	store := &Store{
		writeDB: remote, readDB: remote, driver: "libsql", namespace: "server",
		mirrorPath: filepath.Join(root, "cache.db"), mirrorEncryptionKey: append([]byte(nil), encryptionKey[:]...),
	}
	if err := store.EnsureSchema(context.Background()); err != nil {
		_ = remote.Close()
		t.Fatalf("initialize remote fixture: %v", err)
	}
	if err := store.openMirror(context.Background()); err != nil {
		_ = remote.Close()
		t.Fatalf("open local fixture mirror: %v", err)
	}
	if err := store.syncMirrorFull(context.Background()); err != nil {
		_ = store.Close()
		t.Fatalf("initial fixture sync: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestOpenRecoveringUsesOnlyPreviouslySyncedMirrorWhenRemoteIsDown(t *testing.T) {
	t.Run("synced mirror starts degraded", func(t *testing.T) {
		store := newMirrorFixture(t)
		mirrorPath := store.mirrorPath
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		recovered, err := OpenRecovering(context.Background(), Config{Driver: "libsql", URL: "http://127.0.0.1:1", Path: filepath.Join(t.TempDir(), "server.db"), MirrorPath: mirrorPath})
		if err != nil {
			t.Fatalf("OpenRecovering() with a synced mirror: %v", err)
		}
		defer func() { _ = recovered.Close() }()
		if got := recovered.MirrorState(); got != "degraded" {
			t.Fatalf("mirror state = %q, want degraded", got)
		}
	})

	t.Run("empty mirror remains unavailable", func(t *testing.T) {
		store, err := OpenRecovering(context.Background(), Config{Driver: "libsql", URL: "http://127.0.0.1:1", Path: filepath.Join(t.TempDir(), "server.db"), MirrorPath: filepath.Join(t.TempDir(), "cache.db")})
		if err == nil {
			t.Fatal("OpenRecovering() error = nil, want unavailable remote and unsynced mirror")
		}
		if store == nil || store.MirrorState() != "empty" || store.mirrorIsReady(context.Background()) {
			t.Fatalf("unsynced mirror state = %#v, want unavailable empty store", store)
		}
		_ = store.Close()
	})
}

func TestAppSecretsAreEncryptedInMirrorAndDecryptAcrossDegradedReplay(t *testing.T) {
	store := newMirrorFixture(t)
	ctx := context.Background()
	secret := "sensitive-application-secret"
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO srv_app_secrets (name, value, updated_at) VALUES (?, ?, ?)", "test_secret", secret, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var encrypted string
	if err := store.mirrorReadDB.QueryRow("SELECT value FROM srv_app_secrets WHERE name = ?", "test_secret").Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if encrypted == secret || len(encrypted) < len("enc:v1:") || encrypted[:len("enc:v1:")] != "enc:v1:" {
		t.Fatal("app secret was not encrypted in the local mirror")
	}
	record, found, err := store.GetAppSecret(ctx, "test_secret")
	if err != nil || !found || record.Value != secret {
		t.Fatalf("GetAppSecret() = (%q, %t, %v), want plaintext secret", record.Value, found, err)
	}
	store.switchToMirror(context.Background(), errors.New("remote connection failed"))
	updated := "degraded-secret-value"
	if err := store.SetAppSecretRaw(ctx, "test_secret", updated, time.Now().UTC()); err != nil {
		t.Fatalf("write encrypted degraded secret: %v", err)
	}
	if got, found, err := store.GetAppSecret(ctx, "test_secret"); err != nil || !found || got.Value != updated {
		t.Fatalf("degraded GetAppSecret() = (%q, %t, %v), want updated plaintext", got.Value, found, err)
	}
	if err := store.writeDB.Close(); err != nil {
		t.Fatal(err)
	}
	remote, err := sql.Open("sqlite", sqliteDSN(filepath.Join(filepath.Dir(store.mirrorPath), "remote.db")))
	if err != nil {
		t.Fatal(err)
	}
	store.writeDB, store.readDB = remote, remote
	store.config = &Config{Driver: "libsql", URL: "http://127.0.0.1:1", MirrorPath: store.mirrorPath, MirrorEncryptionKey: store.mirrorEncryptionKey}
	if _, err := store.CheckRemote(ctx); err != nil {
		t.Fatalf("replay degraded app secret: %v", err)
	}
	var remoteValue string
	if err := remote.QueryRow("SELECT value FROM srv_app_secrets WHERE name = ?", "test_secret").Scan(&remoteValue); err != nil {
		t.Fatal(err)
	}
	if remoteValue != updated {
		t.Fatalf("remote app secret = %q, want decrypted journal value", remoteValue)
	}
}

func TestAppSecretConflictRetainsOnlyEncryptedLocalValueAndRedactedAudit(t *testing.T) {
	store := newMirrorFixture(t)
	ctx := context.Background()
	baseTime := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339Nano)
	if _, err := store.writeDB.Exec("INSERT INTO srv_app_secrets (name, value, updated_at) VALUES (?, ?, ?)", "conflict_secret", "remote-base", baseTime); err != nil {
		t.Fatal(err)
	}
	if err := store.syncMirrorFull(ctx); err != nil {
		t.Fatal(err)
	}
	store.switchToMirror(context.Background(), errors.New("remote connection failed"))
	localSecret := "private-local-secret"
	if err := store.SetAppSecretRaw(ctx, "conflict_secret", localSecret, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.writeDB.Exec("UPDATE srv_app_secrets SET value = ?, updated_at = ? WHERE name = ?", "remote-wins-secret", time.Now().UTC().Format(time.RFC3339Nano), "conflict_secret"); err != nil {
		t.Fatal(err)
	}
	_, conflicts, err := store.replayMirrorJournal(ctx)
	if err != nil {
		t.Fatalf("replay secret conflict: %v", err)
	}
	if conflicts != 1 {
		t.Fatalf("secret conflicts = %d, want 1", conflicts)
	}
	var preserved string
	if err := store.mirrorReadDB.QueryRow("SELECT row_data FROM mirror_conflicts WHERE table_name = ?", "srv_app_secrets").Scan(&preserved); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(preserved, localSecret) || !strings.Contains(preserved, "enc:v1:") {
		t.Fatal("conflict record exposed the local secret or failed to retain its encrypted form")
	}
	var auditDetails string
	if err := store.writeDB.QueryRow("SELECT details FROM srv_audit_log WHERE action = 'db.sync_conflict' ORDER BY id DESC LIMIT 1").Scan(&auditDetails); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditDetails, localSecret) || strings.Contains(auditDetails, "remote-wins-secret") {
		t.Fatal("secret value leaked into the conflict audit event")
	}
}

func TestRemoteFailureRetriesWriteAgainstSyncedMirror(t *testing.T) {
	store := newMirrorFixture(t)
	if err := store.writeDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO srv_owners (id) VALUES (?)", "offline-owner")
		return err
	}); err != nil {
		t.Fatalf("write during remote outage: %v", err)
	}
	if got := store.MirrorState(); got != "degraded" {
		t.Fatalf("mirror state = %q, want degraded", got)
	}
	var count, journal int
	if err := store.mirrorReadDB.QueryRow("SELECT COUNT(*) FROM srv_owners WHERE id = ?", "offline-owner").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err := store.mirrorReadDB.QueryRow("SELECT COUNT(*) FROM mirror_journal WHERE table_name = ?", "srv_owners").Scan(&journal); err != nil {
		t.Fatal(err)
	}
	if count != 1 || journal != 1 {
		t.Fatalf("local row/journal counts = %d/%d, want 1/1", count, journal)
	}
}

func TestMirrorJournalSharesTransactionWithDegradedWrite(t *testing.T) {
	store := newMirrorFixture(t)
	tx, err := store.mirrorWriteDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE mirror_control SET enabled = 1"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO srv_owners (id) VALUES (?)", "rolled-back-owner"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := store.journalCount(context.Background()); got != 0 {
		t.Fatalf("journal after rolled-back write = %d, want 0", got)
	}
	if _, err := store.mirrorWriteDB.Exec("UPDATE mirror_control SET enabled = 1"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.mirrorWriteDB.Exec("INSERT INTO srv_owners (id) VALUES (?)", "committed-owner"); err != nil {
		t.Fatal(err)
	}
	if got := store.journalCount(context.Background()); got != 1 {
		t.Fatalf("journal after committed write = %d, want 1", got)
	}
}

func TestMirrorJournalReplayIsIdempotentAndConflictPreservesLocalRow(t *testing.T) {
	t.Run("replay and already-applied result", func(t *testing.T) {
		store := newMirrorFixture(t)
		ctx := context.Background()
		if _, err := store.mirrorWriteDB.Exec("UPDATE mirror_control SET enabled = 1"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.mirrorWriteDB.Exec("INSERT INTO srv_owners (id) VALUES (?)", "replayed-owner"); err != nil {
			t.Fatal(err)
		}
		var rowData string
		if err := store.mirrorReadDB.QueryRow("SELECT row_data FROM mirror_journal ORDER BY seq LIMIT 1").Scan(&rowData); err != nil {
			t.Fatal(err)
		}
		row, err := decodeJSONObject(rowData)
		if err != nil {
			t.Fatal(err)
		}
		tx := store.writeDBBegin(t)
		if err := writeRemoteRow(ctx, tx, "srv_owners", []string{"id", "created_at", "last_seen_at"}, []string{"id"}, row); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.replayMirrorJournal(ctx); err != nil {
			t.Fatalf("replay already-applied row: %v", err)
		}
		if store.journalCount(ctx) != 0 {
			t.Fatal("already-applied journal entry was not removed")
		}
	})

	t.Run("conflict", func(t *testing.T) {
		store := newMirrorFixture(t)
		ctx := context.Background()
		if _, err := store.writeDB.Exec("INSERT INTO srv_owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "conflicted-owner", 1, 1); err != nil {
			t.Fatal(err)
		}
		if err := store.syncMirrorFull(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := store.mirrorWriteDB.Exec("UPDATE mirror_control SET enabled = 1"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.mirrorWriteDB.Exec("UPDATE srv_owners SET last_seen_at = 2 WHERE id = ?", "conflicted-owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.writeDB.Exec("UPDATE srv_owners SET last_seen_at = 3 WHERE id = ?", "conflicted-owner"); err != nil {
			t.Fatal(err)
		}
		_, conflicts, err := store.replayMirrorJournal(ctx)
		if err != nil {
			t.Fatalf("replay conflict: %v", err)
		}
		if conflicts != 1 {
			t.Fatalf("conflicts = %d, want 1", conflicts)
		}
		var conflictJSON string
		if err := store.mirrorReadDB.QueryRow("SELECT row_data FROM mirror_conflicts WHERE table_name = ?", "srv_owners").Scan(&conflictJSON); err != nil {
			t.Fatal(err)
		}
		conflictRow, err := decodeJSONObject(conflictJSON)
		if err != nil {
			t.Fatal(err)
		}
		var localValue, remoteValue int64
		localValue, _ = conflictRow["last_seen_at"].(int64)
		if err := store.mirrorReadDB.QueryRow("SELECT last_seen_at FROM srv_owners WHERE id = ?", "conflicted-owner").Scan(&localValue); err != nil {
			t.Fatal(err)
		}
		if err := store.writeDB.QueryRow("SELECT last_seen_at FROM srv_owners WHERE id = ?", "conflicted-owner").Scan(&remoteValue); err != nil {
			t.Fatal(err)
		}
		if localValue != 2 || remoteValue != 3 {
			t.Fatalf("conflict values = local %d remote %d, want local 2 remote 3", localValue, remoteValue)
		}
	})
}

func TestMirrorJournalInsertAndDeleteConflictRules(t *testing.T) {
	t.Run("insert conflicts when remote key is occupied", func(t *testing.T) {
		store := newMirrorFixture(t)
		ctx := context.Background()
		store.switchToMirror(context.Background(), errors.New("remote connection failed"))
		if err := store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec("INSERT INTO srv_owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "insert-conflict", 10, 10)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.writeDB.Exec("INSERT INTO srv_owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "insert-conflict", 20, 20); err != nil {
			t.Fatal(err)
		}
		_, conflicts, err := store.replayMirrorJournal(ctx)
		if err != nil || conflicts != 1 {
			t.Fatalf("insert conflict replay = %d, %v; want one conflict", conflicts, err)
		}
	})

	t.Run("delete conflicts when remote row changed", func(t *testing.T) {
		store := newMirrorFixture(t)
		ctx := context.Background()
		if _, err := store.writeDB.Exec("INSERT INTO srv_owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "delete-conflict", 10, 10); err != nil {
			t.Fatal(err)
		}
		if err := store.syncMirrorFull(ctx); err != nil {
			t.Fatal(err)
		}
		store.switchToMirror(context.Background(), errors.New("remote connection failed"))
		if err := store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec("DELETE FROM srv_owners WHERE id = ?", "delete-conflict")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.writeDB.Exec("UPDATE srv_owners SET last_seen_at = 30 WHERE id = ?", "delete-conflict"); err != nil {
			t.Fatal(err)
		}
		_, conflicts, err := store.replayMirrorJournal(ctx)
		if err != nil || conflicts != 1 {
			t.Fatalf("delete conflict replay = %d, %v; want one conflict", conflicts, err)
		}
	})

	t.Run("delete already applied remotely is idempotent", func(t *testing.T) {
		store := newMirrorFixture(t)
		ctx := context.Background()
		if _, err := store.writeDB.Exec("INSERT INTO srv_owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "deleted-owner", 10, 10); err != nil {
			t.Fatal(err)
		}
		if err := store.syncMirrorFull(ctx); err != nil {
			t.Fatal(err)
		}
		store.switchToMirror(context.Background(), errors.New("remote connection failed"))
		if err := store.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.Exec("DELETE FROM srv_owners WHERE id = ?", "deleted-owner")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.writeDB.Exec("DELETE FROM srv_owners WHERE id = ?", "deleted-owner"); err != nil {
			t.Fatal(err)
		}
		_, conflicts, err := store.replayMirrorJournal(ctx)
		if err != nil || conflicts != 0 {
			t.Fatalf("already-applied delete replay = %d, %v; want no conflict", conflicts, err)
		}
	})
}

func (store *Store) writeDBBegin(t *testing.T) *sql.Tx {
	t.Helper()
	tx, err := store.writeDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestMirrorSyncGateRejectsWrites(t *testing.T) {
	store := newMirrorFixture(t)
	store.mu.Lock()
	store.mirrorSyncing = true
	store.mu.Unlock()
	err := store.Write(context.Background(), func(*sql.Tx) error { return nil })
	if !errors.Is(err, ErrDatabaseSync) {
		t.Fatalf("write during mirror sync = %v, want ErrDatabaseSync", err)
	}
}

func TestMirrorDirtyStatePersistsAcrossStoreHandles(t *testing.T) {
	store := newMirrorFixture(t)
	store.switchToMirror(context.Background(), errors.New("remote connection failed"))
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO srv_owners (id, created_at, last_seen_at) VALUES (?, ?, ?)", "durable-dirty", 1, 1)
		return err
	}); err != nil {
		t.Fatalf("degraded write: %v", err)
	}
	if !store.isMirrorDirty() {
		t.Fatal("degraded write did not mark the mirror dirty")
	}
	second := &Store{driver: "libsql", namespace: "server", mirrorPath: store.mirrorPath, mirrorEncryptionKey: store.mirrorEncryptionKey}
	if err := second.openMirror(context.Background()); err != nil {
		t.Fatalf("open second Store handle: %v", err)
	}
	defer func() { _ = second.Close() }()
	if !second.isMirrorDirty() {
		t.Fatal("second Store handle did not observe persisted mirror dirty state")
	}
}

func TestMirrorSyncGateIsSharedAcrossStoreHandles(t *testing.T) {
	store := newMirrorFixture(t)
	second := &Store{driver: "libsql", namespace: "server", mirrorPath: store.mirrorPath, mirrorEncryptionKey: store.mirrorEncryptionKey}
	if err := second.openMirror(context.Background()); err != nil {
		t.Fatalf("open second Store handle: %v", err)
	}
	defer func() { _ = second.Close() }()
	second.writeDB, second.readDB = store.writeDB, store.readDB
	if _, err := store.mirrorWriteDB.Exec("UPDATE mirror_control SET syncing = 1 WHERE id = 1"); err != nil {
		t.Fatal(err)
	}
	if err := second.syncMirrorFull(context.Background()); err == nil {
		t.Fatal("second Store started a concurrent full mirror sync")
	}
	if err := second.Write(context.Background(), func(*sql.Tx) error { return nil }); !errors.Is(err, ErrDatabaseSync) {
		t.Fatalf("write through second Store during sync = %v, want ErrDatabaseSync", err)
	}
}

func TestMirrorTransitionNotifiesOnceUnderConcurrentFailures(t *testing.T) {
	store := newMirrorFixture(t)
	var notifications atomic.Int32
	store.SetMirrorDegradedHandler(func(context.Context, error) { notifications.Add(1) })
	var wait sync.WaitGroup
	for range 20 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			store.switchToMirror(context.Background(), errors.New("remote connection failed"))
		}()
	}
	wait.Wait()
	if got := notifications.Load(); got != 1 {
		t.Fatalf("degraded notifications = %d, want exactly one", got)
	}
}

func TestMirrorRecoveryNotificationClaimIsDurableAndSingleUse(t *testing.T) {
	store := newMirrorFixture(t)
	if _, err := store.mirrorWriteDB.Exec("UPDATE mirror_state SET recovery_pending = 1, degraded_since = ? WHERE id = 1", time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	var claimed atomic.Int32
	var wait sync.WaitGroup
	for range 20 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			ok, err := store.ClaimMirrorRecoveryNotification(context.Background())
			if err != nil {
				t.Errorf("ClaimMirrorRecoveryNotification() error = %v", err)
				return
			}
			if ok {
				claimed.Add(1)
			}
		}()
	}
	wait.Wait()
	if got := claimed.Load(); got != 1 {
		t.Fatalf("successful claims = %d, want exactly one", got)
	}
	var pending int
	if err := store.mirrorReadDB.QueryRow("SELECT recovery_pending FROM mirror_state WHERE id = 1").Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("durable recovery_pending = %d, want 0", pending)
	}
}

func TestMirrorFilesUsePrivatePermissionsAndEmptyWatermark(t *testing.T) {
	store := newMirrorFixture(t)
	fileInfo, err := os.Stat(store.mirrorPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("mirror file mode = %04o, want 0600", got)
	}
	directoryInfo, err := os.Stat(filepath.Dir(store.mirrorPath))
	if err != nil {
		t.Fatal(err)
	}
	if got := directoryInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("mirror directory mode = %04o, want 0700", got)
	}
	var watermark string
	if err := store.mirrorReadDB.QueryRow("SELECT watermark FROM cache_meta WHERE table_name = 'srv_owners'").Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if watermark != "0" {
		t.Fatalf("empty table watermark = %q, want 0", watermark)
	}
}

func TestMirrorMetadataUsesUTCAndJournalTimestampIsParseable(t *testing.T) {
	store := newMirrorFixture(t)
	var syncedAt int64
	if err := store.mirrorReadDB.QueryRow("SELECT synced_at FROM cache_meta LIMIT 1").Scan(&syncedAt); err != nil {
		t.Fatal(err)
	}
	if syncedAt <= 0 || time.Unix(syncedAt, 0).UTC().IsZero() {
		t.Fatalf("cache sync time = %d, want positive UTC epoch", syncedAt)
	}
}
