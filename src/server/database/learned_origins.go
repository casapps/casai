package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

type LearnedOrigin struct {
	Host       string
	Scheme     string
	FirstSeen  int64
	ObservedAt int64
}

func (store *Store) SaveLearnedOrigin(ctx context.Context, host, scheme string, observedAt time.Time) (bool, error) {
	canonical, err := normalizeLearnedOriginHost(host)
	if err != nil {
		return false, err
	}
	if scheme != "" && scheme != "http" && scheme != "https" {
		return false, errors.New("learned origin scheme is invalid")
	}
	if strings.HasSuffix(canonical, ":80") || strings.HasSuffix(canonical, ":443") {
		canonical = strings.TrimSuffix(strings.TrimSuffix(canonical, ":80"), ":443")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var changed bool
	err = store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (host, scheme, first_seen, observed_at, source)
VALUES (?, NULLIF(?, ''), ?, ?, 'trusted_proxy')
ON CONFLICT(host) DO UPDATE SET scheme = COALESCE(NULLIF(excluded.scheme, ''), %s.scheme), observed_at = excluded.observed_at
WHERE excluded.observed_at >= %s.observed_at + 60`, store.table("learned_origins"), store.table("learned_origins"), store.table("learned_origins")), canonical, scheme, observedAt.UTC().Unix(), observedAt.UTC().Unix())
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		changed = rows == 1
		return err
	})
	return changed, err
}

func (store *Store) ListLearnedOrigins(ctx context.Context) ([]LearnedOrigin, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	origins := make([]LearnedOrigin, 0)
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, fmt.Sprintf("SELECT host, COALESCE(scheme, ''), first_seen, observed_at FROM %s WHERE source = ? ORDER BY observed_at DESC, host", store.table("learned_origins")), "trusted_proxy")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var origin LearnedOrigin
			if err := rows.Scan(&origin.Host, &origin.Scheme, &origin.FirstSeen, &origin.ObservedAt); err != nil {
				return err
			}
			origins = append(origins, origin)
		}
		return rows.Err()
	})
	return origins, err
}

func (store *Store) LatestLearnedOriginScheme(ctx context.Context) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	scheme := ""
	err := store.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, fmt.Sprintf("SELECT scheme FROM %s WHERE source = ? AND scheme IS NOT NULL ORDER BY observed_at DESC, host LIMIT 1", store.table("learned_origins")), "trusted_proxy").Scan(&scheme)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return scheme, err
}

func (store *Store) PruneLearnedOrigins(ctx context.Context, now time.Time) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cutoff := now.UTC().Add(-30 * 24 * time.Hour).Unix()
	return store.Write(ctx, func(tx *sql.Tx) error {
		table := store.table("learned_origins")
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE observed_at < ?", table), cutoff); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE host IN (
SELECT host FROM %s ORDER BY observed_at DESC, host LIMIT -1 OFFSET 1000
)`, table, table))
		return err
	})
}

func normalizeLearnedOriginHost(raw string) (string, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" || strings.ContainsAny(raw, "/\\?#@\r\n\t") {
		return "", errors.New("learned origin host is invalid")
	}
	host := raw
	port := ""
	if strings.HasPrefix(raw, "[") || strings.Count(raw, ":") == 1 {
		parsedHost, parsedPort, err := net.SplitHostPort(raw)
		if err == nil {
			host = parsedHost
			port, err = normalizeLearnedOriginPort(parsedPort)
			if err != nil {
				return "", err
			}
		} else if strings.HasPrefix(raw, "[") {
			return "", errors.New("learned origin host is invalid")
		}
	}
	if net.ParseIP(strings.Trim(host, "[]")) != nil || len(host) > 253 || strings.HasSuffix(host, ".") {
		return "", errors.New("learned origin host is invalid")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", errors.New("learned origin host is invalid")
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("learned origin host is invalid")
		}
		for _, character := range label {
			valid := character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-'
			if !valid {
				return "", errors.New("learned origin host is invalid")
			}
		}
	}
	if port == "" {
		return host, nil
	}
	return host + ":" + port, nil
}

func normalizeLearnedOriginPort(raw string) (string, error) {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > 65535 {
		return "", errors.New("learned origin port is invalid")
	}
	return strconv.Itoa(value), nil
}
