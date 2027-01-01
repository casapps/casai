package database

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"strings"
	"time"
)

// CleanupExpiredTokens removes expired tokens and used or expired captcha
// challenges from the server database.
func (store *Store) CleanupExpiredTokens(ctx context.Context, now time.Time) error {
	return store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("api_tokens")+" WHERE expires_at IS NOT NULL AND expires_at <= ?", now.UTC().Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("captcha_challenges")+" WHERE CAST(strftime('%s', expires_at) AS INTEGER) <= ?", now.UTC().Unix())
		return err
	})
}

// CleanupExpiredSystemSessions removes expired system-user browser sessions.
func (store *Store) CleanupExpiredSystemSessions(ctx context.Context, now time.Time) error {
	if store == nil || store.namespace != "user" {
		return errors.New("expired system sessions require the user database")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("system_sessions")+" WHERE expires_at <= ?", now.UTC().Unix())
		return err
	})
}

// CountActiveSystemSessions returns the number of unexpired system-user sessions.
func (store *Store) CountActiveSystemSessions(ctx context.Context, now time.Time) (int, error) {
	if store == nil || store.namespace != "user" {
		return 0, errors.New("active system sessions require the user database")
	}
	var count int
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+store.table("system_sessions")+" AS sessions JOIN "+store.table("system_users")+" AS users ON users.username = sessions.username WHERE sessions.expires_at > ? AND users.status = 'active' AND sessions.token_generation = users.token_generation AND sessions.token_hash = users.token_hash", now.UTC().Unix()).Scan(&count)
	})
	return count, err
}

// CountSystemUsers returns the number of system-user account records.
func (store *Store) CountSystemUsers(ctx context.Context) (int64, error) {
	if store == nil || store.namespace != "user" {
		return 0, errors.New("system-user counts require the user database")
	}
	var count int64
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+store.table("system_users")).Scan(&count)
	})
	return count, err
}

// CountRecentlyActiveSystemUsers returns distinct users with a current session
// activity record in the previous 24 hours.
func (store *Store) CountRecentlyActiveSystemUsers(ctx context.Context, now time.Time) (int64, error) {
	if store == nil || store.namespace != "user" {
		return 0, errors.New("system-user counts require the user database")
	}
	cutoff := now.UTC().Add(-24 * time.Hour).Unix()
	var count int64
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(DISTINCT sessions.username) FROM "+store.table("system_sessions")+" AS sessions JOIN "+store.table("system_users")+" AS users ON users.username = sessions.username WHERE sessions.last_activity_at >= ? AND sessions.expires_at > ? AND users.status = 'active' AND sessions.token_generation = users.token_generation AND sessions.token_hash = users.token_hash", cutoff, now.UTC().Unix()).Scan(&count)
	})
	return count, err
}

// CountActiveAPITokens returns non-revoked tokens that have not expired.
func (store *Store) CountActiveAPITokens(ctx context.Context, now time.Time) (int64, error) {
	if store == nil || store.namespace != "server" {
		return 0, errors.New("API token counts require the server database")
	}
	var count int64
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+store.table("api_tokens")+" WHERE revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)", now.UTC().Unix()).Scan(&count)
	})
	return count, err
}

// CleanupExpiredIPBlocks lifts temporary blocks whose configured expiry passed.
func (store *Store) CleanupExpiredIPBlocks(ctx context.Context, now time.Time) error {
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("ip_blocks")+" WHERE expires_at <= ?", now.UTC().Unix())
		return err
	})
}

// IsIPBlocked reports whether an unexpired automatic block exists for an IP.
func (store *Store) IsIPBlocked(ctx context.Context, ip netip.Addr, now time.Time) (bool, error) {
	if store == nil || !ip.IsValid() {
		return false, nil
	}
	var exists bool
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+store.table("ip_blocks")+" WHERE ip = ? AND expires_at > ?)", ip.Unmap().String(), now.UTC().Unix()).Scan(&exists)
	})
	return exists, err
}

// AddTemporaryIPBlock persists an automatic block and increments its offense count.
func (store *Store) AddTemporaryIPBlock(ctx context.Context, ip netip.Addr, reason string, now time.Time, duration time.Duration) error {
	if store == nil || !ip.IsValid() || strings.TrimSpace(reason) == "" || duration <= 0 {
		return errors.New("valid IP, reason, and positive block duration are required")
	}
	address := ip.Unmap().String()
	blockedAt := now.UTC().Unix()
	expiresAt := now.Add(duration).UTC().Unix()
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("ip_blocks")+" (ip, reason, blocked_at, expires_at, offense_count, auto_blocked) VALUES (?, ?, ?, ?, 1, TRUE) ON CONFLICT(ip) DO UPDATE SET reason = excluded.reason, expires_at = MAX(ip_blocks.expires_at, excluded.expires_at), offense_count = ip_blocks.offense_count + 1, auto_blocked = TRUE", address, strings.TrimSpace(reason), blockedAt, expiresAt)
		if err != nil {
			return err
		}
		return nil
	})
}

// ReleaseAllowlistedIPBlocks deletes temporary blocks superseded by the live allowlist.
func (store *Store) ReleaseAllowlistedIPBlocks(ctx context.Context, allowlist []netip.Prefix) error {
	if store == nil || len(allowlist) == 0 {
		return nil
	}
	addresses := make([]string, 0)
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, "SELECT ip FROM "+store.table("ip_blocks"))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var value string
			if err := rows.Scan(&value); err != nil {
				return err
			}
			address, err := netip.ParseAddr(value)
			if err != nil {
				continue
			}
			for _, prefix := range allowlist {
				if prefix.IsValid() && prefix.Contains(address) {
					addresses = append(addresses, address.String())
					break
				}
			}
		}
		return rows.Err()
	})
	if err != nil || len(addresses) == 0 {
		return err
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		for _, address := range addresses {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("ip_blocks")+" WHERE ip = ?", address); err != nil {
				return err
			}
		}
		return nil
	})
}

// CleanupSecurityMetadata removes expired app-secret rotation grace rows.
func (store *Store) CleanupSecurityMetadata(ctx context.Context, now time.Time) error {
	return store.Write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT name, value FROM "+store.table("app_secrets"))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		var expired []string
		for rows.Next() {
			var name, value string
			if err := rows.Scan(&name, &value); err != nil {
				return err
			}
			if !strings.HasSuffix(name, "_previous_until") {
				continue
			}
			until, parseErr := ParseSecretTimestamp(value)
			if parseErr == nil && !until.After(now) {
				expired = append(expired, strings.TrimSuffix(name, "_until"))
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, previousName := range expired {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("app_secrets")+" WHERE name = ? OR name = ?", previousName, previousName+"_until"); err != nil {
				return err
			}
		}
		return nil
	})
}

// CleanupClosedSecurityReports removes only closed reports at or before the
// cutoff. The select and deletes share one transaction so a concurrent status
// update cannot make an open report eligible between those operations.
func (store *Store) CleanupClosedSecurityReports(ctx context.Context, cutoff time.Time) (int64, error) {
	if store == nil {
		return 0, errors.New("security report cleanup is unavailable")
	}
	var removed int64
	err := store.Write(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT tracking_id, CAST(closed_at AS TEXT) FROM "+store.table("security_reports")+" WHERE closed_at IS NOT NULL")
		if err != nil {
			return err
		}
		var expired []string
		for rows.Next() {
			var trackingID, closedAt string
			if err := rows.Scan(&trackingID, &closedAt); err != nil {
				_ = rows.Close()
				return err
			}
			closed, err := ParseSecretTimestamp(closedAt)
			if err != nil {
				_ = rows.Close()
				return errors.New("security report has an invalid closed timestamp")
			}
			if !closed.After(cutoff) {
				expired = append(expired, trackingID)
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, trackingID := range expired {
			result, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("security_reports")+" WHERE tracking_id = ? AND closed_at IS NOT NULL", trackingID)
			if err != nil {
				return err
			}
			count, err := result.RowsAffected()
			if err != nil {
				return err
			}
			removed += count
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

// PruneAuditMirror deletes query-mirror rows older than the specified horizon.
func (store *Store) PruneAuditMirror(ctx context.Context, before time.Time) error {
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("audit_log")+" WHERE timestamp < ?", before.UTC().Unix())
		return err
	})
}
