package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

type backupFailureAuditObserverKey struct{}

func WithBackupFailureAuditObserver(ctx context.Context, observer func()) context.Context {
	if ctx == nil || observer == nil {
		return ctx
	}
	return context.WithValue(ctx, backupFailureAuditObserverKey{}, observer)
}

// RecordBackupEvent writes a backup subsystem event to the audit mirror.
func (store *Store) RecordBackupEvent(ctx context.Context, action, level, details string) error {
	if store == nil {
		return errors.New("database unavailable")
	}
	action = strings.TrimSpace(action)
	if action == "" || strings.ContainsAny(action, "\r\n\x00") {
		return errors.New("backup audit action is invalid")
	}
	if level != "info" && level != "warn" && level != "error" {
		return errors.New("backup audit level is invalid")
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, details, success) VALUES (?, ?, 'backup', ?, 'backup', ?, ?)", time.Now().UTC().Unix(), level, action, details, level != "error")
		return err
	}); err != nil {
		return err
	}
	if action == "backup.failed" {
		if observer, ok := ctx.Value(backupFailureAuditObserverKey{}).(func()); ok {
			observer()
		}
	}
	return nil
}
