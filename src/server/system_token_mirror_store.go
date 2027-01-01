package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/instances"
)

type databaseSystemTokenMirrorStore struct {
	store  *database.Store
	driver string
	config database.Config
}

func (store databaseSystemTokenMirrorStore) EnsureSchema(ctx context.Context) error {
	return store.withStore(ctx, func(*database.Store) error { return nil })
}

func (store databaseSystemTokenMirrorStore) ensureSchema(ctx context.Context, active *database.Store) error {
	return active.Write(ctx, func(tx *sql.Tx) error {
		for _, statement := range []string{
			fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY CHECK (id = 1), sequence INTEGER NOT NULL CHECK (sequence >= 0))`, store.table("system_token_mirror_cursor")),
			fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (scope TEXT NOT NULL CHECK (scope IN ('web', 'agent')), username TEXT NOT NULL, uid TEXT NOT NULL, name TEXT NOT NULL DEFAULT '', generation INTEGER NOT NULL CHECK (generation > 0), enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)), created_at INTEGER NOT NULL, last_seen_at INTEGER, sequence INTEGER NOT NULL CHECK (sequence > 0), PRIMARY KEY (scope, username, name))`, store.table("system_token_mirror")),
			fmt.Sprintf(`INSERT INTO %s (id, sequence) VALUES (1, 0) ON CONFLICT(id) DO NOTHING`, store.table("system_token_mirror_cursor")),
		} {
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store databaseSystemTokenMirrorStore) AppliedTokenMirrorSequence(ctx context.Context) (uint64, error) {
	var sequence int64
	err := store.withStore(ctx, func(active *database.Store) error {
		return active.Read(ctx, func(query database.ReadQuerier) error {
			return query.QueryRowContext(ctx, fmt.Sprintf("SELECT sequence FROM %s WHERE id = 1", store.table("system_token_mirror_cursor"))).Scan(&sequence)
		})
	})
	if err != nil {
		return 0, err
	}
	if sequence < 0 {
		return 0, errors.New("system token mirror cursor is invalid")
	}
	return uint64(sequence), nil
}

func (store databaseSystemTokenMirrorStore) ApplyTokenMirrorEvent(ctx context.Context, event instances.TokenMirrorEvent) error {
	if event.Sequence == 0 || event.Username == "" || event.UID == "" || event.Generation == 0 || event.CreatedAt <= 0 || event.Scope != "web" && event.Scope != "agent" || event.Scope == "web" && event.Name != "" || event.Scope == "agent" && event.Name == "" {
		return errors.New("system token mirror event is invalid")
	}
	lastSeen := any(nil)
	if event.LastSeenAt != nil {
		lastSeen = *event.LastSeenAt
	}
	return store.withStore(ctx, func(active *database.Store) error {
		return active.Write(ctx, func(tx *sql.Tx) error {
			var cursor int64
			if err := tx.QueryRowContext(ctx, fmt.Sprintf("SELECT sequence FROM %s WHERE id = 1", store.table("system_token_mirror_cursor"))).Scan(&cursor); err != nil {
				return err
			}
			if cursor < 0 || uint64(cursor)+1 != event.Sequence {
				return errors.New("system token mirror event is out of order")
			}
			if event.Scope == "web" {
				status := "disabled"
				if event.Enabled {
					status = "active"
				}
				if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (username, uid, token_hash, token_generation, created_at, last_used_at, status)
VALUES (?, ?, NULL, ?, ?, ?, ?)
ON CONFLICT(username) DO UPDATE SET uid = excluded.uid, token_hash = NULL, token_generation = excluded.token_generation, last_used_at = excluded.last_used_at, status = excluded.status`, store.table("system_users")), event.Username, event.UID, event.Generation, event.CreatedAt, lastSeen, status); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (scope, username, uid, name, generation, enabled, created_at, last_seen_at, sequence)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(scope, username, name) DO UPDATE SET uid = excluded.uid, generation = excluded.generation, enabled = excluded.enabled, created_at = excluded.created_at, last_seen_at = excluded.last_seen_at, sequence = excluded.sequence`, store.table("system_token_mirror")), event.Scope, event.Username, event.UID, event.Name, event.Generation, event.Enabled, event.CreatedAt, lastSeen, event.Sequence); err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE %s SET sequence = ? WHERE id = 1 AND sequence = ?", store.table("system_token_mirror_cursor")), event.Sequence, cursor)
			if err != nil {
				return err
			}
			changed, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if changed != 1 {
				return errors.New("system token mirror cursor changed concurrently")
			}
			return nil
		})
	})
}

func (store databaseSystemTokenMirrorStore) withStore(ctx context.Context, callback func(*database.Store) error) error {
	if callback == nil {
		return errors.New("system token mirror database callback is required")
	}
	active := store.store
	owned := false
	if active == nil {
		opened, err := database.OpenUserStore(ctx, store.config)
		if err != nil {
			return err
		}
		active = opened
		owned = true
	}
	if owned {
		defer func() { _ = active.Close() }()
	}
	if err := store.ensureSchema(ctx, active); err != nil {
		return err
	}
	return callback(active)
}

func (store databaseSystemTokenMirrorStore) table(name string) string {
	if store.driver == "libsql" {
		return "usr_" + name
	}
	return name
}
