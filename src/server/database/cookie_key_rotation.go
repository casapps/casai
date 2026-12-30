package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

const (
	cookieKeyRotationAge   = 90 * 24 * time.Hour
	cookieKeyGracePeriod   = 7 * 24 * time.Hour
	cookieSigningKeyName   = "cookie_signing_key"
	cookiePreviousKeyName  = "cookie_signing_key_previous"
	cookiePreviousUntilKey = "cookie_signing_key_previous_until"
)

// RotateCookieSigningKey rotates the HMAC key when it is at least 90 days old.
// A non-empty warning value reports an unparseable updated_at value.
func (store *Store) RotateCookieSigningKey(ctx context.Context, now time.Time) (bool, string, error) {
	if store == nil {
		return false, "", errors.New("database unavailable")
	}
	ctx = secretContext(ctx)
	now = now.UTC()
	newKey := make([]byte, 32)
	if _, err := rand.Read(newKey); err != nil {
		return false, "", err
	}
	newValue := base64.StdEncoding.EncodeToString(newKey)
	updatedAt := now.Format(time.RFC3339Nano)
	rotated := false
	warning := ""
	err := store.Write(ctx, func(tx *sql.Tx) error {
		var currentValue string
		var currentUpdated any
		if err := tx.QueryRowContext(ctx, "SELECT value, updated_at FROM "+store.table("app_secrets")+" WHERE name = ?", cookieSigningKeyName).Scan(&currentValue, &currentUpdated); err != nil {
			return fmt.Errorf("read cookie signing key: %w", err)
		}
		var previousValue, previousUntil string
		previousErr := tx.QueryRowContext(ctx, "SELECT value FROM "+store.table("app_secrets")+" WHERE name = ?", cookiePreviousKeyName).Scan(&previousValue)
		untilErr := tx.QueryRowContext(ctx, "SELECT value FROM "+store.table("app_secrets")+" WHERE name = ?", cookiePreviousUntilKey).Scan(&previousUntil)
		if previousErr == nil {
			if errors.Is(untilErr, sql.ErrNoRows) {
				return nil
			}
			if untilErr != nil {
				return untilErr
			}
			until, parseErr := ParseSecretTimestamp(previousUntil)
			if parseErr != nil || until.After(now) {
				return nil
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("app_secrets")+" WHERE name = ? OR name = ?", cookiePreviousKeyName, cookiePreviousUntilKey); err != nil {
				return err
			}
		} else if !errors.Is(previousErr, sql.ErrNoRows) {
			return previousErr
		} else if untilErr != nil && !errors.Is(untilErr, sql.ErrNoRows) {
			return untilErr
		} else if untilErr == nil {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("app_secrets")+" WHERE name = ?", cookiePreviousUntilKey); err != nil {
				return err
			}
		}
		keyTime, parseErr := ParseSecretTimestamp(currentUpdated)
		if parseErr != nil {
			warning = fmt.Sprint(currentUpdated)
		} else if now.Sub(keyTime) < cookieKeyRotationAge {
			return nil
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", cookiePreviousKeyName, currentValue, updatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", cookiePreviousUntilKey, now.Add(cookieKeyGracePeriod).Format(time.RFC3339Nano), updatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+store.table("app_secrets")+" SET value = ?, updated_at = ? WHERE name = ?", newValue, updatedAt, cookieSigningKeyName); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, target_id, details, success) VALUES (?, 'info', 'security', 'cookie_signing_key_rotated', 'secret', ?, ?, 1)", now.Unix(), cookieSigningKeyName, "actor=scheduler reason=scheduled 90-day rotation"); err != nil {
			return err
		}
		rotated = true
		return nil
	})
	return rotated, warning, err
}
