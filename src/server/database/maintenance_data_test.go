package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMaintenanceDataExportAndDelete(t *testing.T) {
	ctx := context.Background()
	userStore, err := OpenUserStore(ctx, Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "users.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = userStore.Close() }()
	if err := userStore.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO system_users (username, uid, token_hash, created_at) VALUES ('operator', '1000', 'private-user-token-hash', 10)"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO system_sessions (session_hash, token_hash, username, uid, token_generation, relay_id, created_at, last_activity_at, expires_at) VALUES ('private-session-hash', 'private-session-token-hash', 'operator', '1000', 1, 'relay-id', 20, 21, 30)"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "CREATE TABLE preference_rows (id TEXT PRIMARY KEY, username TEXT NOT NULL REFERENCES system_users(username) ON DELETE CASCADE, preference TEXT NOT NULL, access_token_hash TEXT NOT NULL)"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO preference_rows (id, username, preference, access_token_hash) VALUES ('row-a', 'operator', 'theme=dark', 'private-preference-token-hash')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	userExport, err := userStore.ExportSystemUser(ctx, "operator")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(userExport)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-user-token-hash", "private-session-hash", "private-session-token-hash", "private-preference-token-hash"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("export disclosed %s", secret)
		}
	}
	if len(userExport.Records["system_sessions"]) != 1 {
		t.Fatalf("export sessions = %d", len(userExport.Records["system_sessions"]))
	}
	if len(userExport.Records["preference_rows"]) != 1 {
		t.Fatalf("discovered user rows = %d", len(userExport.Records["preference_rows"]))
	}
	if _, included := userExport.Records["system_sessions"][0]["token_generation"]; !included {
		t.Fatal("session metadata was omitted")
	}
	deleted, err := userStore.DeleteSystemUser(ctx, "operator")
	if err != nil || deleted != 3 {
		t.Fatalf("deleted user records = %d, %v", deleted, err)
	}

	ownerStore := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if err := ownerStore.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO owners (id) VALUES ('owner-a')"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO api_tokens (id, owner_id, kind, scope, token_hash, token_prefix, token_last4, token_enc) VALUES ('token-a', 'owner-a', 'primary', 'read-write', 'private-owner-token-hash', 'own_primary', '1234', 'private-ciphertext')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ownerExport, err := ownerStore.ExportOwner(ctx, "owner-a")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(ownerExport)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"private-owner-token-hash", "private-ciphertext"} {
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("owner export disclosed %s", secret)
		}
	}
	deleted, err = ownerStore.DeleteOwner(ctx, "owner-a")
	if err != nil || deleted != 2 {
		t.Fatalf("deleted owner records = %d, %v", deleted, err)
	}
}

func TestRotateInstallationSecretKeepsSevenDayGrace(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "installation-secret.db"))
	ctx := context.Background()
	if err := store.InitializeAppSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	previous, _, found, err := store.GetAppSecretBytes(ctx, "installation_secret")
	if err != nil || !found {
		t.Fatalf("read installation secret: found=%t error=%v", found, err)
	}
	next := make([]byte, 32)
	for index := range next {
		next[index] = byte(index + 1)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	if err := store.RotateInstallationSecret(ctx, previous, next, now); err != nil {
		t.Fatal(err)
	}
	current, _, found, err := store.GetAppSecretBytes(ctx, "installation_secret")
	if err != nil || !found || !bytes.Equal(current, next) {
		t.Fatalf("current installation secret mismatch: found=%t error=%v", found, err)
	}
	grace, _, found, err := store.GetAppSecretBytes(ctx, "installation_secret_previous")
	if err != nil || !found || !bytes.Equal(grace, previous) {
		t.Fatalf("previous installation secret mismatch: found=%t error=%v", found, err)
	}
	if err := store.RotateInstallationSecret(ctx, next, previous, now.Add(24*time.Hour)); err == nil {
		t.Fatal("rotation replaced the previous key during grace")
	}
	if err := store.RotateInstallationSecret(ctx, next, previous, now.Add(8*24*time.Hour)); err != nil {
		t.Fatalf("rotation after grace: %v", err)
	}
}
