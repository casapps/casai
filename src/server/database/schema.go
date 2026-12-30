package database

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

type tableDefinition struct {
	name string
	sql  string
}

var createTables = []tableDefinition{
	{"security_thanks", `CREATE TABLE IF NOT EXISTS %s (tracking_id VARCHAR(32) PRIMARY KEY, credit VARCHAR(120) NOT NULL, visible BOOLEAN NOT NULL DEFAULT TRUE, severity VARCHAR(16) NOT NULL, disclosed_on DATE NOT NULL)`},
	{"security_reports", `CREATE TABLE IF NOT EXISTS %s (tracking_id VARCHAR(32) PRIMARY KEY, id_window BIGINT NOT NULL, severity VARCHAR(16) NOT NULL, component VARCHAR(255) NOT NULL, status VARCHAR(16) NOT NULL DEFAULT 'received', body_enc BLOB NOT NULL, body_alg VARCHAR(16) NOT NULL, contact_enc BLOB NOT NULL, researcher_language VARCHAR(255) NOT NULL DEFAULT 'en', credit_pref VARCHAR(8) NOT NULL DEFAULT 'no', credit_name VARCHAR(100), researcher_comment TEXT NOT NULL DEFAULT '', disclosure_date DATE, cve_requested BOOLEAN NOT NULL DEFAULT FALSE, cve_id VARCHAR(32), token_hash VARCHAR(64) NOT NULL, token_last_used DATE, created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, closed_at TIMESTAMP)`},
	{"security_pgp_key_metadata", `CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY CHECK (id = 1), fingerprint VARCHAR(40) NOT NULL, created_at TIMESTAMP NOT NULL, expires_at TIMESTAMP, last_rotated_at TIMESTAMP, keyservers_published TEXT NOT NULL DEFAULT '[]', revoked BOOLEAN NOT NULL DEFAULT FALSE)`},
	{"app_secrets", `CREATE TABLE IF NOT EXISTS %s (name TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`},
	{"health_state", `CREATE TABLE IF NOT EXISTS %s (name TEXT PRIMARY KEY, value INTEGER NOT NULL)`},
	{"health_hourly", `CREATE TABLE IF NOT EXISTS %s (hour INTEGER PRIMARY KEY, requests INTEGER NOT NULL CHECK (requests >= 0))`},
	{"rate_limits", `CREATE TABLE IF NOT EXISTS %s (key TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 1, prev_count INTEGER NOT NULL DEFAULT 0, window_start INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), updated_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')))`},
	{"ip_blocks", `CREATE TABLE IF NOT EXISTS %s (ip TEXT PRIMARY KEY, cidr TEXT, reason TEXT NOT NULL, blocked_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, offense_count INTEGER NOT NULL DEFAULT 1 CHECK (offense_count > 0), auto_blocked BOOLEAN NOT NULL DEFAULT TRUE)`},
	{"audit_log", `CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY AUTOINCREMENT, timestamp INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), level TEXT NOT NULL DEFAULT 'info', category TEXT NOT NULL, action TEXT NOT NULL, actor_ip TEXT, target_type TEXT, target_id TEXT, details TEXT, success INTEGER NOT NULL DEFAULT 1)`},
	{"learned_origins", `CREATE TABLE IF NOT EXISTS %s (host TEXT PRIMARY KEY, scheme TEXT CHECK (scheme IS NULL OR scheme IN ('http', 'https')), first_seen INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), observed_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), source TEXT NOT NULL DEFAULT 'trusted_proxy')`},
	{"scheduler_tasks", `CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, name TEXT NOT NULL, enabled INTEGER NOT NULL DEFAULT 1, schedule TEXT NOT NULL, last_run INTEGER, next_run INTEGER, last_status TEXT, last_error TEXT, run_count INTEGER NOT NULL DEFAULT 0, fail_count INTEGER NOT NULL DEFAULT 0, locked_by TEXT, locked_at INTEGER)`},
	{"scheduler_history", `CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL, started_at INTEGER NOT NULL, finished_at INTEGER, status TEXT NOT NULL, error TEXT, duration_ms INTEGER)`},
	{"update_check_state", `CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, channel TEXT NOT NULL, current_version TEXT NOT NULL, latest_version TEXT NOT NULL, available INTEGER NOT NULL, checked_at INTEGER NOT NULL)`},
	{"backups", `CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY AUTOINCREMENT, filename TEXT NOT NULL UNIQUE, filepath TEXT NOT NULL, size_bytes INTEGER NOT NULL, type TEXT NOT NULL DEFAULT 'auto', created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), checksum TEXT, notes TEXT)`},
	{"owners", `CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), last_seen_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')))`},
	{"api_tokens", `CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY, owner_id TEXT NOT NULL REFERENCES %s(id) ON DELETE CASCADE, kind TEXT NOT NULL CHECK (kind IN ('primary', 'linked')), name TEXT, scope TEXT NOT NULL DEFAULT 'read-write' CHECK (scope IN ('read', 'read-write', 'global')), token_hash TEXT NOT NULL UNIQUE, token_prefix TEXT NOT NULL, token_last4 TEXT NOT NULL, token_enc TEXT NOT NULL, created_at INTEGER NOT NULL DEFAULT (strftime('%s', 'now')), rotated_at INTEGER, expires_at INTEGER, last_used_at INTEGER, revoked_at INTEGER, revoked_reason TEXT)`},
	{"captcha_challenges", `CREATE TABLE IF NOT EXISTS %s (id VARCHAR(32) PRIMARY KEY, answer_hash VARCHAR(64) NOT NULL, expires_at TIMESTAMP NOT NULL)`},
}

var addColumns = []struct{ table, name, definition string }{
	{"security_reports", "researcher_language", "VARCHAR(255) NOT NULL DEFAULT 'en'"},
	{"scheduler_tasks", "name", "TEXT NOT NULL DEFAULT ''"},
	{"scheduler_tasks", "enabled", "INTEGER NOT NULL DEFAULT 1"},
	{"scheduler_tasks", "schedule", "TEXT NOT NULL DEFAULT ''"},
	{"scheduler_tasks", "last_run", "INTEGER"},
	{"scheduler_tasks", "next_run", "INTEGER"},
	{"scheduler_tasks", "last_status", "TEXT"},
	{"scheduler_tasks", "last_error", "TEXT"},
	{"scheduler_tasks", "run_count", "INTEGER NOT NULL DEFAULT 0"},
	{"scheduler_tasks", "fail_count", "INTEGER NOT NULL DEFAULT 0"},
	{"scheduler_tasks", "locked_by", "TEXT"},
	{"scheduler_tasks", "locked_at", "INTEGER"},
	{"scheduler_history", "task_id", "TEXT NOT NULL DEFAULT ''"},
	{"scheduler_history", "started_at", "INTEGER NOT NULL DEFAULT 0"},
	{"scheduler_history", "finished_at", "INTEGER"},
	{"scheduler_history", "status", "TEXT NOT NULL DEFAULT 'interrupted'"},
	{"scheduler_history", "error", "TEXT"},
	{"scheduler_history", "duration_ms", "INTEGER"},
}

var createIndexes = []struct{ name, table, columns, suffix string }{
	{"idx_rate_limits_window", "rate_limits", "window_start", ""},
	{"idx_ip_blocks_expires", "ip_blocks", "expires_at", ""},
	{"idx_audit_timestamp", "audit_log", "timestamp", ""},
	{"idx_audit_category", "audit_log", "category", ""},
	{"idx_audit_actor_ip", "audit_log", "actor_ip", ""},
	{"idx_audit_target", "audit_log", "target_type, target_id", ""},
	{"idx_learned_origins_observed", "learned_origins", "observed_at", ""},
	{"idx_scheduler_history_task", "scheduler_history", "task_id", ""},
	{"idx_scheduler_history_started", "scheduler_history", "started_at", ""},
	{"idx_backups_created", "backups", "created_at", ""},
	{"idx_api_tokens_primary", "api_tokens", "owner_id", " WHERE kind = 'primary' AND revoked_at IS NULL"},
	{"idx_api_tokens_hash", "api_tokens", "token_hash", ""},
	{"idx_api_tokens_prefix", "api_tokens", "token_prefix", ""},
	{"idx_api_tokens_owner", "api_tokens", "owner_id", ""},
	{"idx_api_tokens_active", "api_tokens", "revoked_at", " WHERE revoked_at IS NULL"},
	{"idx_captcha_challenges_expires", "captcha_challenges", "expires_at", ""},
	{"idx_security_reports_status", "security_reports", "status, created_at", ""},
}

// EnsureSchema applies the idempotent schema phases in specification order.
func (s *Store) EnsureSchema(ctx context.Context) error {
	if s.namespace == "user" {
		return s.ensureUserSchema(ctx)
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		for _, table := range createTables {
			query := fmt.Sprintf(table.sql, s.table(table.name))
			if table.name == "api_tokens" {
				query = fmt.Sprintf(table.sql, s.table(table.name), s.table("owners"))
			}
			if _, err := tx.ExecContext(ctx, query); err != nil {
				return fmt.Errorf("create table %s: %w", table.name, err)
			}
		}
		if err := s.renameCanonicalColumns(ctx, tx); err != nil {
			return fmt.Errorf("rename canonical scheduler columns: %w", err)
		}
		for _, column := range addColumns {
			if err := ensureColumn(ctx, tx, s.table(column.table), column.name, column.definition); err != nil {
				return fmt.Errorf("add column %s.%s: %w", column.table, column.name, err)
			}
		}
		for _, index := range createIndexes {
			statement := fmt.Sprintf("CREATE %sINDEX IF NOT EXISTS %s ON %s (%s)%s", indexPrefix(index), s.index(index.name), s.table(index.table), index.columns, index.suffix)
			if _, err := tx.ExecContext(ctx, statement); err != nil {
				return fmt.Errorf("create index %s: %w", index.name, err)
			}
		}
		return nil
	})
}

func indexPrefix(index struct{ name, table, columns, suffix string }) string {
	if index.name == "idx_api_tokens_primary" {
		return "UNIQUE "
	}
	return ""
}

func (s *Store) table(name string) string {
	if s.driver == "libsql" {
		prefix := "srv_"
		if s.namespace == "user" {
			prefix = "usr_"
		}
		return prefix + name
	}
	return name
}

func (s *Store) index(name string) string { return s.table(name) }

func (s *Store) renameCanonicalColumns(ctx context.Context, tx *sql.Tx) error {
	changes := []struct{ table, old, current string }{
		{"scheduler_tasks", "task_id", "id"},
		{"scheduler_tasks", "task_name", "name"},
		{"scheduler_history", "ran_at", "started_at"},
	}
	for _, change := range changes {
		columns, err := tableColumns(ctx, tx, s.table(change.table))
		if err != nil {
			return err
		}
		if columns[change.old] && !columns[change.current] {
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s", s.table(change.table), change.old, change.current)); err != nil {
				return fmt.Errorf("%s.%s: %w", change.table, change.old, err)
			}
		}
	}
	return nil
}

func ensureColumn(ctx context.Context, tx *sql.Tx, table, name, definition string) error {
	columns, err := tableColumns(ctx, tx, table)
	if err != nil {
		return err
	}
	if columns[name] {
		return nil
	}
	_, err = tx.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, name, definition))
	if err != nil && !isColumnExistsError(err) {
		return err
	}
	return nil
}

func tableColumns(ctx context.Context, tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	columns := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func isColumnExistsError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "duplicate column")
}
