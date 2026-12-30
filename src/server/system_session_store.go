package server

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/web"
)

type databaseSystemSessionStore struct {
	store  *database.Store
	driver string
	config database.Config
}

func (store databaseSystemSessionStore) CreateSystemSession(ctx context.Context, record web.SystemSessionRecord) error {
	if !validDatabaseSystemSessionRecord(record) {
		return errors.New("system session record is invalid")
	}
	return store.withStore(ctx, func(active *database.Store) error {
		return active.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (username, uid, token_hash, token_generation, status)
VALUES (?, ?, ?, ?, 'active')
ON CONFLICT(username) DO UPDATE SET
uid = excluded.uid,
rotated_at = CASE WHEN token_hash IS NOT excluded.token_hash THEN strftime('%%s', 'now') ELSE rotated_at END,
token_hash = excluded.token_hash,
token_generation = excluded.token_generation,
status = 'active'`, store.table("system_users")), record.Username, record.UID, hex.EncodeToString(record.TokenHash), record.TokenGeneration)
			if err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s
(session_hash, token_hash, username, uid, token_generation, relay_id, created_at, last_activity_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, store.table("system_sessions")), hex.EncodeToString(record.SessionHash), hex.EncodeToString(record.TokenHash), record.Username, record.UID, record.TokenGeneration, record.RelayID, record.CreatedAt.Unix(), record.LastActivityAt.Unix(), record.ExpiresAt.Unix())
			return err
		})
	})
}

func (store databaseSystemSessionStore) FindSystemSession(ctx context.Context, sessionHash []byte) (web.SystemSessionRecord, bool, error) {
	if len(sessionHash) != 32 {
		return web.SystemSessionRecord{}, false, errors.New("system session lookup is invalid")
	}
	var record web.SystemSessionRecord
	var storedSessionHash, storedTokenHash string
	var createdAt, lastActivityAt, expiresAt int64
	err := store.withStore(ctx, func(active *database.Store) error {
		return active.Read(ctx, func(query database.ReadQuerier) error {
			return query.QueryRowContext(ctx, fmt.Sprintf(`SELECT session_hash, token_hash, username, uid, token_generation, relay_id, created_at, last_activity_at, expires_at
FROM %s WHERE session_hash = ?`, store.table("system_sessions")), hex.EncodeToString(sessionHash)).Scan(&storedSessionHash, &storedTokenHash, &record.Username, &record.UID, &record.TokenGeneration, &record.RelayID, &createdAt, &lastActivityAt, &expiresAt)
		})
	})
	if errors.Is(err, sql.ErrNoRows) {
		return web.SystemSessionRecord{}, false, nil
	}
	if err != nil {
		return web.SystemSessionRecord{}, false, err
	}
	var decodeErr error
	record.SessionHash, decodeErr = hex.DecodeString(storedSessionHash)
	if decodeErr != nil {
		return web.SystemSessionRecord{}, false, errors.New("stored system session hash is invalid")
	}
	record.TokenHash, decodeErr = hex.DecodeString(storedTokenHash)
	if decodeErr != nil {
		return web.SystemSessionRecord{}, false, errors.New("stored system token hash is invalid")
	}
	record.CreatedAt = time.Unix(createdAt, 0).UTC()
	record.LastActivityAt = time.Unix(lastActivityAt, 0).UTC()
	record.ExpiresAt = time.Unix(expiresAt, 0).UTC()
	if !validDatabaseSystemSessionRecord(record) {
		return web.SystemSessionRecord{}, false, errors.New("stored system session is invalid")
	}
	return record, true, nil
}

func (store databaseSystemSessionStore) ReplaceSystemSessionIdentity(ctx context.Context, sessionHash []byte, expected, replacement web.SystemSessionIdentity) (bool, error) {
	if len(sessionHash) != 32 || !validSystemSessionIdentity(expected) || !validSystemSessionIdentity(replacement) {
		return false, errors.New("system session identity replacement is invalid")
	}
	var replaced bool
	err := store.withStore(ctx, func(active *database.Store) error {
		return active.Write(ctx, func(tx *sql.Tx) error {
			result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s
SET username = ?, uid = ?, token_generation = ?, relay_id = ?
WHERE session_hash = ? AND username = ? AND uid = ? AND token_generation = ? AND relay_id = ?`, store.table("system_sessions")), replacement.Username, replacement.UID, replacement.TokenGeneration, replacement.RelayID, hex.EncodeToString(sessionHash), expected.Username, expected.UID, expected.TokenGeneration, expected.RelayID)
			if err != nil {
				return err
			}
			changed, err := result.RowsAffected()
			replaced = changed == 1
			return err
		})
	})
	return replaced, err
}

func (store databaseSystemSessionStore) FlushSystemSessionActivities(ctx context.Context, activities []web.SystemSessionActivity) error {
	for _, activity := range activities {
		if len(activity.SessionHash) != 32 || activity.LastActivityAt.IsZero() {
			return errors.New("system session activity is invalid")
		}
	}
	return store.withStore(ctx, func(active *database.Store) error {
		return active.Write(ctx, func(tx *sql.Tx) error {
			statement := fmt.Sprintf("UPDATE %s SET last_activity_at = ? WHERE session_hash = ? AND last_activity_at <= ?", store.table("system_sessions"))
			for _, activity := range activities {
				at := activity.LastActivityAt.UTC().Unix()
				if _, err := tx.ExecContext(ctx, statement, at, hex.EncodeToString(activity.SessionHash), at-60); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

func validSystemSessionIdentity(identity web.SystemSessionIdentity) bool {
	return identity.Username != "" && identity.UID != "" && identity.TokenGeneration > 0 && identity.RelayID != ""
}

func (store databaseSystemSessionStore) DeleteSystemSession(ctx context.Context, sessionHash []byte) error {
	if len(sessionHash) != 32 {
		return errors.New("system session deletion is invalid")
	}
	return store.withStore(ctx, func(active *database.Store) error {
		return active.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE session_hash = ?", store.table("system_sessions")), hex.EncodeToString(sessionHash))
			return err
		})
	})
}

func (store databaseSystemSessionStore) withStore(ctx context.Context, callback func(*database.Store) error) error {
	if callback == nil {
		return errors.New("system session database callback is required")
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
	return callback(active)
}

func (store databaseSystemSessionStore) table(name string) string {
	if store.driver == "libsql" {
		return "usr_" + name
	}
	return name
}

func validDatabaseSystemSessionRecord(record web.SystemSessionRecord) bool {
	return len(record.SessionHash) == 32 && len(record.TokenHash) == 32 && record.Username != "" && record.UID != "" && record.TokenGeneration > 0 && record.RelayID != "" && !record.CreatedAt.IsZero() && !record.LastActivityAt.IsZero() && record.ExpiresAt.After(record.CreatedAt)
}
