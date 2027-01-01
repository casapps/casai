package database

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

var resetServerTables = []string{
	"rate_limits", "audit_log", "app_secrets", "server_state", "learned_origins",
	"scheduler_tasks", "scheduler_history", "update_check_state", "backups", "owners",
	"api_tokens", "health_request_totals", "health_request_buckets", "security_reports",
	"security_thanks", "security_pgp_key_metadata", "captcha_challenges", "health_state",
	"health_hourly", "ip_blocks",
}

var resetUserTables = []string{"system_sessions", "system_users"}

// ReadSQLiteTemplateState reads the reset marker without creating a database
// or changing its schema.
func ReadSQLiteTemplateState(ctx context.Context, path string, userStore bool) (string, bool, bool, error) {
	db, err := openSQLiteResetDB(ctx, path)
	if err != nil {
		return "", false, false, err
	}
	defer func() { _ = db.Close() }()

	tables := resetServerTables
	if userStore {
		tables = resetUserTables
	}
	exists := false
	for _, table := range tables {
		var found bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", table).Scan(&found); err != nil {
			return "", false, false, fmt.Errorf("inspect SQLite application tables: %w", err)
		}
		exists = exists || found
	}
	if !exists {
		return "", false, false, nil
	}
	if userStore {
		return "", true, true, nil
	}
	var version string
	err = db.QueryRowContext(ctx, "SELECT value FROM server_state WHERE key = 'spec_version'").Scan(&version)
	if err == sql.ErrNoRows {
		return "", true, false, nil
	}
	if err != nil {
		return "", true, false, fmt.Errorf("read SQLite specification version: %w", err)
	}
	return strings.TrimSpace(version), true, true, nil
}

// ResetSQLiteApplicationTables drops only the named application's SQLite
// tables, leaving unrelated tables and the database file in place.
func ResetSQLiteApplicationTables(ctx context.Context, path string, userStore bool) error {
	db, err := openSQLiteResetDB(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	if _, err := db.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("disable SQLite foreign keys for reset: %w", err)
	}
	tables := append([]string(nil), resetServerTables...)
	if userStore {
		tables = append([]string(nil), resetUserTables...)
	}
	var present []string
	for _, table := range tables {
		var found bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", table).Scan(&found); err != nil {
			return fmt.Errorf("inspect SQLite reset table: %w", err)
		}
		if found {
			present = append(present, table)
		}
	}
	sort.SliceStable(present, func(i, j int) bool {
		if present[i] == "server_state" {
			return false
		}
		if present[j] == "server_state" {
			return true
		}
		return resetTableRank(present[i]) < resetTableRank(present[j])
	})
	for _, table := range present {
		if _, err := db.ExecContext(ctx, "DROP TABLE \""+table+"\""); err != nil {
			return fmt.Errorf("drop SQLite application table %s: %w", table, err)
		}
	}
	return nil
}

func resetTableRank(table string) int {
	switch table {
	case "api_tokens", "system_sessions":
		return 0
	case "owners", "system_users":
		return 1
	default:
		return 2
	}
}

func openSQLiteResetDB(ctx context.Context, path string) (*sql.DB, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve SQLite reset path: %w", err)
	}
	dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}).String() + "?mode=rw&_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open SQLite database for reset: %w", err)
	}
	db.SetMaxOpenConns(1)
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(queryCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect to SQLite database for reset: %w", err)
	}
	return db, nil
}
