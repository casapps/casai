package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

type APITokenSummary struct {
	ID        string
	OwnerID   string
	Kind      string
	Scope     string
	Prefix    string
	LastFour  string
	CreatedAt time.Time
	ExpiresAt *time.Time
}

func (store *Store) ListAPITokens(ctx context.Context) ([]APITokenSummary, error) {
	result := make([]APITokenSummary, 0)
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, "SELECT id, owner_id, kind, scope, token_prefix, token_last4, created_at, expires_at FROM "+store.table("api_tokens")+" WHERE revoked_at IS NULL ORDER BY owner_id, kind, token_prefix")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var item APITokenSummary
			var created int64
			var expires sql.NullInt64
			if err := rows.Scan(&item.ID, &item.OwnerID, &item.Kind, &item.Scope, &item.Prefix, &item.LastFour, &created, &expires); err != nil {
				return err
			}
			item.CreatedAt = time.Unix(created, 0).UTC()
			if expires.Valid {
				value := time.Unix(expires.Int64, 0).UTC()
				item.ExpiresAt = &value
			}
			result = append(result, item)
		}
		return rows.Err()
	})
	return result, err
}

func (store *Store) LookupAPITokenPrefix(ctx context.Context, prefix string) (ownerID, kind string, err error) {
	if prefix == "" {
		return "", "", errors.New("token prefix is required")
	}
	err = store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, "SELECT owner_id, kind FROM "+store.table("api_tokens")+" WHERE token_prefix = ? AND revoked_at IS NULL", prefix)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		count := 0
		for rows.Next() {
			if err := rows.Scan(&ownerID, &kind); err != nil {
				return err
			}
			count++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if count != 1 {
			return errors.New("token prefix was not found or is ambiguous")
		}
		return nil
	})
	return ownerID, kind, err
}

func (store *Store) RevokeAPITokenPrefix(ctx context.Context, prefix string, now time.Time) (ownerID, kind string, err error) {
	return store.revokeAPITokenPrefix(ctx, prefix, now, "", "")
}

func (store *Store) RevokeAPITokenPrefixAudited(ctx context.Context, prefix string, now time.Time, actorType, actorID string) (ownerID, kind string, err error) {
	if actorType == "" || actorID == "" || strings.ContainsAny(actorType+actorID, "\r\n\x00") {
		return "", "", errors.New("token revocation audit actor is invalid")
	}
	return store.revokeAPITokenPrefix(ctx, prefix, now, actorType, actorID)
}

func (store *Store) revokeAPITokenPrefix(ctx context.Context, prefix string, now time.Time, actorType, actorID string) (ownerID, kind string, err error) {
	if prefix == "" {
		return "", "", errors.New("token prefix is required")
	}
	err = store.Write(ctx, func(tx *sql.Tx) error {
		rows, queryErr := tx.QueryContext(ctx, "SELECT owner_id, kind FROM "+store.table("api_tokens")+" WHERE token_prefix = ? AND revoked_at IS NULL", prefix)
		if queryErr != nil {
			return queryErr
		}
		defer func() { _ = rows.Close() }()
		count := 0
		for rows.Next() {
			if scanErr := rows.Scan(&ownerID, &kind); scanErr != nil {
				return scanErr
			}
			count++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if count != 1 {
			return errors.New("token prefix was not found or is ambiguous")
		}
		if kind == "primary" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("owners")+" WHERE id = ?", ownerID); err != nil {
				return fmt.Errorf("delete token owner: %w", err)
			}
		} else {
			if _, err := tx.ExecContext(ctx, "UPDATE "+store.table("api_tokens")+" SET revoked_at = ?, revoked_reason = 'operator_revoke' WHERE token_prefix = ? AND revoked_at IS NULL", now.UTC().Unix(), prefix); err != nil {
				return fmt.Errorf("revoke linked token: %w", err)
			}
		}
		if actorType != "" {
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, target_type, target_id, details, success) VALUES (?, 'info', 'token', 'token.revoked', 'api_token', ?, ?, 1)", now.UTC().Unix(), prefix, "actor.type="+actorType+" actor.id="+actorID); err != nil {
				return fmt.Errorf("record token revocation audit: %w", err)
			}
		}
		return nil
	})
	return ownerID, kind, err
}
