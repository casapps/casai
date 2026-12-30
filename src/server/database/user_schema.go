package database

import (
	"context"
	"database/sql"
	"fmt"
)

func (store *Store) ensureUserSchema(ctx context.Context) error {
	if store == nil || store.namespace != "user" {
		return fmt.Errorf("user schema requires a user database")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		statements := []string{
			fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (username TEXT PRIMARY KEY, uid TEXT NOT NULL, token_hash TEXT UNIQUE, token_generation INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL DEFAULT (strftime('%%s', 'now')), rotated_at INTEGER, last_used_at INTEGER, status TEXT NOT NULL DEFAULT 'active')`, store.table("system_users")),
			fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (session_hash TEXT PRIMARY KEY, token_hash TEXT NOT NULL, username TEXT NOT NULL REFERENCES %s(username) ON DELETE CASCADE, uid TEXT NOT NULL, token_generation INTEGER NOT NULL, relay_id TEXT NOT NULL, created_at INTEGER NOT NULL, last_activity_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, CHECK (expires_at > created_at))`, store.table("system_sessions"), store.table("system_users")),
		}
		for _, statement := range statements {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		if err := ensureColumn(ctx, tx, store.table("system_users"), "token_generation", "INTEGER NOT NULL DEFAULT 0"); err != nil {
			return fmt.Errorf("add system_users.token_generation: %w", err)
		}
		for _, index := range []struct{ name, table, columns string }{
			{"idx_system_sessions_user", "system_sessions", "username, expires_at"},
			{"idx_system_sessions_expiry", "system_sessions", "expires_at"},
		} {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s (%s)", store.table(index.name), store.table(index.table), index.columns)); err != nil {
				return fmt.Errorf("create user index %s: %w", index.name, err)
			}
		}
		return nil
	})
}
