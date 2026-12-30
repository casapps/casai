package server

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func TestPGPDatabaseStoreRotatesReportsAndMetadataAtomically(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "pgp.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	adapter, err := newPGPDatabaseStore(store)
	if err != nil {
		t.Fatal(err)
	}
	initial := security.PGPKeyMetadata{Fingerprint: strings.Repeat("a", 40), CreatedAt: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
	if err := adapter.PutPGPMetadata(ctx, initial); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO security_reports (tracking_id, id_window, severity, component, body_enc, body_alg, contact_enc, token_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)", "sec_0123456789abcdef", 1, "low", "api", []byte("old-ciphertext"), "pgp", []byte("contact"), strings.Repeat("b", 64))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rotated := security.PGPKeyMetadata{Fingerprint: strings.Repeat("c", 40), CreatedAt: initial.CreatedAt, LastRotatedAt: timePointer(time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC))}
	rollbackErr := errors.New("test re-encryption failure")
	if err := adapter.RotatePGPKey(ctx, rotated, func([]byte) ([]byte, error) { return nil, rollbackErr }); !errors.Is(err, rollbackErr) {
		t.Fatalf("failed rotation error = %v, want callback error", err)
	}
	metadata, err := adapter.GetPGPMetadata(ctx)
	if err != nil || metadata.Fingerprint != initial.Fingerprint {
		t.Fatalf("metadata after rollback = %#v, %v", metadata, err)
	}
	var ciphertext string
	if err := store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT body_enc FROM security_reports WHERE tracking_id = ?", "sec_0123456789abcdef").Scan(&ciphertext)
	}); err != nil {
		t.Fatal(err)
	}
	if ciphertext != "old-ciphertext" {
		t.Fatalf("ciphertext after rollback = %q", ciphertext)
	}
	if err := adapter.RotatePGPKey(ctx, rotated, func(old []byte) ([]byte, error) {
		return append([]byte("new:"), old...), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT body_enc FROM security_reports WHERE tracking_id = ?", "sec_0123456789abcdef").Scan(&ciphertext)
	}); err != nil {
		t.Fatal(err)
	}
	if ciphertext != "new:old-ciphertext" {
		t.Fatalf("rotated ciphertext = %q", ciphertext)
	}
	metadata, err = adapter.GetPGPMetadata(ctx)
	if err != nil || metadata.Fingerprint != rotated.Fingerprint {
		t.Fatalf("metadata after rotation = %#v, %v", metadata, err)
	}
	if err := adapter.RevokePGPKey(ctx, rotated.Fingerprint); err != nil {
		t.Fatal(err)
	}
	metadata, err = adapter.GetPGPMetadata(ctx)
	if err != nil || !metadata.Revoked {
		t.Fatalf("metadata after revoke = %#v, %v", metadata, err)
	}
}

func timePointer(value time.Time) *time.Time { return &value }
