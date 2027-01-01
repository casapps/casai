package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var backupColumnName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// BackupRecord is catalog metadata for an archive; archive contents and
// encryption credentials remain outside the database.
type BackupRecord struct {
	ID        int64
	Filename  string
	Filepath  string
	SizeBytes int64
	Type      string
	CreatedAt time.Time
	Checksum  string
	Notes     string
}

func (store *Store) SaveBackup(ctx context.Context, record BackupRecord) error {
	if record.Filename == "" || record.Filepath == "" || record.SizeBytes <= 0 {
		return errors.New("backup filename, path, and positive size are required")
	}
	if record.Type == "" {
		record.Type = "auto"
	}
	createdAt := record.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (filename, filepath, size_bytes, type, created_at, checksum, notes)
VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(filename) DO UPDATE SET filepath = excluded.filepath, size_bytes = excluded.size_bytes, type = excluded.type, created_at = excluded.created_at, checksum = excluded.checksum, notes = excluded.notes`, store.table("backups")), record.Filename, record.Filepath, record.SizeBytes, record.Type, createdAt.Unix(), nullableString(record.Checksum), nullableString(record.Notes))
		return err
	})
}

func (store *Store) ListBackups(ctx context.Context) ([]BackupRecord, error) {
	var records []BackupRecord
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, fmt.Sprintf(`SELECT id, filename, filepath, size_bytes, type, created_at, checksum, notes FROM %s ORDER BY created_at DESC, id DESC`, store.table("backups")))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var record BackupRecord
			var createdAt int64
			var checksum, notes sql.NullString
			if err := rows.Scan(&record.ID, &record.Filename, &record.Filepath, &record.SizeBytes, &record.Type, &createdAt, &checksum, &notes); err != nil {
				return err
			}
			record.CreatedAt = time.Unix(createdAt, 0).UTC()
			record.Checksum = checksum.String
			record.Notes = notes.String
			records = append(records, record)
		}
		return rows.Err()
	})
	return records, err
}

func (store *Store) DeleteBackup(ctx context.Context, filename string) error {
	if filename == "" {
		return errors.New("backup filename is required")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s WHERE filename = ?", store.table("backups")), filename)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err == nil && changed == 0 {
			return sql.ErrNoRows
		}
		return err
	})
}

// HasApplicationData reports whether any application table except app_secrets contains rows.
func (store *Store) HasApplicationData(ctx context.Context) (bool, error) {
	if store == nil {
		return false, errors.New("database unavailable")
	}
	tables := []string{
		"security_thanks", "security_reports", "security_pgp_key_metadata", "health_state", "health_hourly",
		"rate_limits", "ip_blocks", "audit_log", "learned_origins", "scheduler_tasks",
		"scheduler_history", "update_check_state", "backups", "owners", "api_tokens", "captcha_challenges",
	}
	found := false
	err := store.Read(ctx, func(query ReadQuerier) error {
		for _, name := range tables {
			var hasRows bool
			if err := query.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.table(name)+" LIMIT 1)").Scan(&hasRows); err != nil {
				return err
			}
			if hasRows {
				found = true
				return nil
			}
		}
		return nil
	})
	return found, err
}

// SeedFromSQLite copies application table rows from a verified SQLite backup into an empty remote store.
func (store *Store) SeedFromSQLite(ctx context.Context, sourcePath string) error {
	_, err := store.seedFromSQLite(ctx, sourcePath, false)
	return err
}

// SeedFromSQLiteIfEmpty seeds application tables only while the remote is empty.
func (store *Store) SeedFromSQLiteIfEmpty(ctx context.Context, sourcePath string) (bool, error) {
	return store.seedFromSQLite(ctx, sourcePath, true)
}

func (store *Store) seedFromSQLite(ctx context.Context, sourcePath string, onlyIfEmpty bool) (bool, error) {
	if store == nil || store.driver == "sqlite" {
		return false, errors.New("SQLite seeding requires a remote database store")
	}
	if store.isDegraded() {
		return false, errors.New("SQLite restore seeding requires a reachable remote database")
	}
	absolutePath, err := filepath.Abs(sourcePath)
	if err != nil {
		return false, err
	}
	source, err := Open(ctx, Config{Driver: "sqlite", Path: absolutePath})
	if err != nil {
		return false, fmt.Errorf("open SQLite backup for remote seeding: %w", err)
	}
	defer func() { _ = source.Close() }()
	tables := []string{
		"security_thanks", "security_reports", "health_state", "health_hourly",
		"rate_limits", "ip_blocks", "audit_log", "learned_origins", "scheduler_tasks",
		"scheduler_history", "update_check_state", "backups", "owners", "api_tokens", "captcha_challenges",
	}
	seeded := false
	err = store.Write(ctx, func(tx *sql.Tx) error {
		if onlyIfEmpty {
			var hasPGPMetadata bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.table("security_pgp_key_metadata")+" LIMIT 1)").Scan(&hasPGPMetadata); err != nil {
				return fmt.Errorf("check remote PGP metadata before restore seeding: %w", err)
			}
			if hasPGPMetadata {
				return nil
			}
			for _, name := range tables {
				var hasRows bool
				if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+store.table(name)+" LIMIT 1)").Scan(&hasRows); err != nil {
					return fmt.Errorf("check remote table %s before restore seeding: %w", name, err)
				}
				if hasRows {
					return nil
				}
			}
		}
		for _, name := range tables {
			query := "SELECT * FROM " + source.table(name)
			rows, err := source.readDB.QueryContext(ctx, query)
			if err != nil {
				if isMissingTable(err) {
					continue
				}
				return fmt.Errorf("read SQLite backup table %s: %w", name, err)
			}
			columns, err := rows.Columns()
			if err != nil {
				_ = rows.Close()
				return err
			}
			for _, column := range columns {
				if !backupColumnName.MatchString(column) {
					_ = rows.Close()
					return fmt.Errorf("SQLite backup table %s has an unsupported column name", name)
				}
			}
			quoted := make([]string, len(columns))
			marks := make([]string, len(columns))
			for index, column := range columns {
				quoted[index] = `"` + strings.ReplaceAll(column, `"`, `""`) + `"`
				marks[index] = "?"
			}
			statement := "INSERT INTO " + store.table(name) + " (" + strings.Join(quoted, ",") + ") VALUES (" + strings.Join(marks, ",") + ")"
			for rows.Next() {
				values := make([]any, len(columns))
				pointers := make([]any, len(columns))
				for index := range values {
					pointers[index] = &values[index]
				}
				if err := rows.Scan(pointers...); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, statement, values...); err != nil {
					return fmt.Errorf("seed remote table %s: %w", name, err)
				}
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return fmt.Errorf("seed remote database table %s: %w", name, err)
			}
		}
		seeded = true
		return nil
	})
	return seeded, err
}

func isMissingTable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
