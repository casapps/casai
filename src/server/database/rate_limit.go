package database

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type RateLimitCounter struct {
	Key      string
	Count    int64
	Previous int64
	Started  int64
	Updated  int64
}

func (store *Store) FlushRateLimitCounters(ctx context.Context, counters []RateLimitCounter) error {
	if store == nil {
		return errors.New("rate limit store is unavailable")
	}
	if len(counters) == 0 {
		return nil
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		statement := "INSERT INTO " + store.table("rate_limits") + " (key, count, prev_count, window_start, updated_at) VALUES (?, ?, ?, ?, ?) ON CONFLICT(key) DO UPDATE SET count = excluded.count, prev_count = excluded.prev_count, window_start = excluded.window_start, updated_at = excluded.updated_at"
		for _, counter := range counters {
			if counter.Key == "" || counter.Started <= 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, statement, counter.Key, counter.Count, counter.Previous, counter.Started, counter.Updated); err != nil {
				return err
			}
		}
		return nil
	})
}

func (store *Store) IncrementRateLimit(ctx context.Context, key string, window time.Duration, now time.Time) (int64, int64, int64, error) {
	if store == nil || key == "" || window <= 0 {
		return 0, 0, 0, errors.New("rate limit store, key, and window are required")
	}
	windowSeconds := int64(window / time.Second)
	if windowSeconds < 1 {
		windowSeconds = 1
	}
	currentTime := now.UTC().Unix()
	var count, previous, start int64
	err := store.Write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT count, prev_count, window_start FROM "+store.table("rate_limits")+" WHERE key = ?", key).Scan(&count, &previous, &start)
		if errors.Is(err, sql.ErrNoRows) {
			count, previous, start = 1, 0, currentTime
			_, err = tx.ExecContext(ctx, "INSERT INTO "+store.table("rate_limits")+" (key, count, prev_count, window_start, updated_at) VALUES (?, ?, ?, ?, ?)", key, count, previous, start, currentTime)
			return err
		}
		if err != nil {
			return err
		}
		elapsed := currentTime - start
		if elapsed >= windowSeconds || elapsed < 0 {
			previous = count
			if elapsed >= windowSeconds*2 || elapsed < 0 {
				previous = 0
			}
			count, start = 1, currentTime
		} else {
			count++
		}
		_, err = tx.ExecContext(ctx, "UPDATE "+store.table("rate_limits")+" SET count = ?, prev_count = ?, window_start = ?, updated_at = ? WHERE key = ?", count, previous, start, currentTime, key)
		return err
	})
	return count, previous, start, err
}

func (store *Store) RateLimitValue(ctx context.Context, key string) (int64, int64, int64, error) {
	if store == nil || key == "" {
		return 0, 0, 0, errors.New("rate limit store and key are required")
	}
	var count, previous, start int64
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT count, prev_count, window_start FROM "+store.table("rate_limits")+" WHERE key = ?", key).Scan(&count, &previous, &start)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, 0, nil
	}
	return count, previous, start, err
}

// SetRateLimitValue writes a counter marker used for fixed-duration token throttles.
func (store *Store) SetRateLimitValue(ctx context.Context, key string, count int64, now time.Time) error {
	if store == nil || key == "" || count < 0 {
		return errors.New("rate limit store, key, and non-negative count are required")
	}
	current := now.UTC().Unix()
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("rate_limits")+" (key, count, prev_count, window_start, updated_at) VALUES (?, ?, 0, ?, ?) ON CONFLICT(key) DO UPDATE SET count = excluded.count, prev_count = 0, window_start = excluded.window_start, updated_at = excluded.updated_at", key, count, current, current)
		return err
	})
}

// RecordAPIAbuse stores at most one alert event for a token during each hour.
func (store *Store) RecordAPIAbuse(ctx context.Context, tokenHash, ip string, now time.Time) (bool, error) {
	if store == nil || tokenHash == "" {
		return false, errors.New("rate limit store and token hash are required")
	}
	var inserted bool
	current := now.UTC().Unix()
	err := store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, actor_ip, target_type, target_id, success) SELECT ?, 'warn', 'abuse', 'api_abuse', ?, 'token', ?, 1 WHERE NOT EXISTS (SELECT 1 FROM "+store.table("audit_log")+" WHERE category = 'abuse' AND action = 'api_abuse' AND target_type = 'token' AND target_id = ? AND timestamp > ?)", current, ip, tokenHash, tokenHash, current-3600)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		inserted = count > 0
		return err
	})
	return inserted, err
}

// RecordRequestFlood stores one request-flood audit event per IP per minute.
func (store *Store) RecordRequestFlood(ctx context.Context, ip string, now time.Time) (bool, error) {
	if store == nil || ip == "" {
		return false, errors.New("rate limit store and IP are required")
	}
	current := now.UTC().Unix()
	var inserted bool
	err := store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, actor_ip, target_type, target_id, success) SELECT ?, 'warn', 'abuse', 'request_flood', ?, 'ip', ?, 1 WHERE NOT EXISTS (SELECT 1 FROM "+store.table("audit_log")+" WHERE category = 'abuse' AND action = 'request_flood' AND target_type = 'ip' AND target_id = ? AND timestamp > ?)", current, ip, ip, ip, current-60)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		inserted = count > 0
		return err
	})
	return inserted, err
}

// NextIPBlockOffense increments a durable per-IP auto-block offense counter.
func (store *Store) NextIPBlockOffense(ctx context.Context, ip string, now time.Time) (int64, error) {
	if store == nil || ip == "" {
		return 0, errors.New("rate limit store and IP are required")
	}
	key := "abuse:ip:block:" + ip
	current := now.UTC().Unix()
	var count int64
	err := store.Write(ctx, func(tx *sql.Tx) error {
		table := store.table("rate_limits")
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+" (key, count, prev_count, window_start, updated_at) VALUES (?, 1, 0, ?, ?) ON CONFLICT(key) DO UPDATE SET count = "+table+".count + 1, updated_at = excluded.updated_at", key, current, current); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "SELECT count FROM "+store.table("rate_limits")+" WHERE key = ?", key).Scan(&count)
	})
	return count, err
}

func (store *Store) HasStoredTokenPrefix(ctx context.Context, prefix string) (bool, error) {
	if store == nil || len(prefix) != 8 {
		return false, nil
	}
	var found bool
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.table("api_tokens")+" WHERE substr(token_prefix, 1, 8) = ? AND revoked_at IS NULL)", prefix).Scan(&found)
	})
	return found, err
}

func (store *Store) PruneRateLimits(ctx context.Context, before time.Time) error {
	if store == nil {
		return errors.New("rate limit store is unavailable")
	}
	cutoff := before.UTC().Add(-48 * time.Hour).Unix()
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+store.table("rate_limits")+" WHERE window_start < ? AND key NOT LIKE 'abuse:ip:block:%'", cutoff)
		return err
	})
}
