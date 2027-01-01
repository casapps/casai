package database

import (
	"context"
	"database/sql"
	"errors"
)

// TableName resolves a known application table to its driver-specific name.
func (store *Store) TableName(name string) (string, error) {
	if store == nil {
		return "", errors.New("database table lookup is unavailable")
	}
	switch name {
	case "api_tokens", "audit_log", "backups", "captcha_challenges", "security_pgp_key_metadata", "security_reports", "system_users", "system_sessions":
		return store.table(name), nil
	default:
		return "", errors.New("database table is not available")
	}
}

// SecurityReportExists reports whether a tracking ID has a stored report.
func (store *Store) SecurityReportExists(ctx context.Context, trackingID string) (bool, error) {
	if store == nil || trackingID == "" {
		return false, errors.New("security report lookup is unavailable")
	}
	var found int
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT 1 FROM "+store.table("security_reports")+" WHERE tracking_id = ?", trackingID).Scan(&found)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
