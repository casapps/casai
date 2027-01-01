package database

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRotateCookieSigningKeyReportsDegradedDeferral(t *testing.T) {
	store := &Store{mirrorState: "degraded"}
	rotated, warning, err := store.RotateCookieSigningKey(context.Background(), time.Now().UTC())
	if rotated || warning != "" || !errors.Is(err, ErrCookieKeyRotationDegraded) {
		t.Fatalf("degraded rotation = (%t, %q, %v)", rotated, warning, err)
	}
}

func TestRotateCookieSigningKeyKeepsSevenDayGraceAndAudits(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	oldKey := make([]byte, 32)
	for index := range oldKey {
		oldKey[index] = byte(index + 1)
	}
	if err := store.SetAppSecretBytes(ctx, cookieSigningKeyName, oldKey, now.Add(-91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rotated, warning, err := store.RotateCookieSigningKey(ctx, now)
	if err != nil || !rotated || warning != "" {
		t.Fatalf("rotation result = (%t, %q, %v)", rotated, warning, err)
	}
	current, _, found, err := store.GetAppSecretBytes(ctx, cookieSigningKeyName)
	if err != nil || !found || len(current) != 32 || base64.StdEncoding.EncodeToString(current) == base64.StdEncoding.EncodeToString(oldKey) {
		t.Fatalf("new cookie key invalid: found=%t length=%d err=%v", found, len(current), err)
	}
	previous, _, found, err := store.GetAppSecretBytes(ctx, cookiePreviousKeyName)
	if err != nil || !found || base64.StdEncoding.EncodeToString(previous) != base64.StdEncoding.EncodeToString(oldKey) {
		t.Fatalf("previous cookie key mismatch: found=%t err=%v", found, err)
	}
	until, found, err := store.GetAppSecret(ctx, cookiePreviousUntilKey)
	if err != nil || !found {
		t.Fatalf("previous-key expiry missing: found=%t err=%v", found, err)
	}
	parsedUntil, err := ParseSecretTimestamp(until.Value)
	if err != nil || !parsedUntil.Equal(now.Add(cookieKeyGracePeriod)) {
		t.Fatalf("previous-key expiry = %s, err=%v", parsedUntil, err)
	}
	rotated, _, err = store.RotateCookieSigningKey(ctx, now.Add(time.Hour))
	if err != nil || rotated {
		t.Fatalf("rotation during grace = (%t, %v)", rotated, err)
	}
	if err := store.Read(ctx, func(query ReadQuerier) error {
		var count int
		if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE category = ? AND action = ?", "security", "cookie_signing_key_rotated").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Errorf("rotation audit count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRotateCookieSigningKeyWaitsForExpiredPreviousValueCleanup(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	oldKey := make([]byte, 32)
	if err := store.SetAppSecretBytes(ctx, cookieSigningKeyName, oldKey, now.Add(-91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAppSecretBytes(ctx, cookiePreviousKeyName, []byte("previous"), now.Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetAppSecretTimestamp(ctx, cookiePreviousUntilKey, now.Add(-time.Hour), now); err != nil {
		t.Fatal(err)
	}
	rotated, _, err := store.RotateCookieSigningKey(ctx, now)
	if err != nil || rotated {
		t.Fatalf("rotation with expired but present previous value = (%t, %v), want no rotation", rotated, err)
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM app_secrets WHERE name = ? OR name = ?", cookiePreviousKeyName, cookiePreviousUntilKey)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rotated, _, err = store.RotateCookieSigningKey(ctx, now)
	if err != nil || !rotated {
		t.Fatalf("rotation after expired previous-value cleanup = (%t, %v)", rotated, err)
	}
}

func TestRotateCookieSigningKeySkipsRecentAndRepairsUnknownAge(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	key := make([]byte, 32)
	if err := store.SetAppSecretBytes(ctx, cookieSigningKeyName, key, now.Add(-89*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rotated, warning, err := store.RotateCookieSigningKey(ctx, now)
	if err != nil || rotated || warning != "" {
		t.Fatalf("recent key rotation = (%t, %q, %v)", rotated, warning, err)
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE app_secrets SET updated_at = ? WHERE name = ?", "unparseable", cookieSigningKeyName)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rotated, warning, err = store.RotateCookieSigningKey(ctx, now)
	if err != nil || !rotated || warning != "unparseable" {
		t.Fatalf("unknown-age key rotation = (%t, %q, %v)", rotated, warning, err)
	}
}
