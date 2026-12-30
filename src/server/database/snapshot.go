package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// SnapshotSQLite writes a transactionally consistent, integrity-checked copy
// of the local database to an existing parent directory without overwriting.
func (store *Store) SnapshotSQLite(ctx context.Context, destination string) error {
	if store == nil || store.driver != "sqlite" {
		return errors.New("sqlite snapshot requires the local sqlite driver")
	}
	if err := store.ensureConnected(ctx); err != nil {
		return err
	}
	if destination == "" || !filepath.IsAbs(destination) || filepath.Clean(destination) != destination {
		return errors.New("sqlite snapshot destination must be an absolute clean path")
	}
	parent, err := os.Stat(filepath.Dir(destination))
	if err != nil {
		return fmt.Errorf("sqlite snapshot parent directory must already exist: %w", err)
	}
	if !parent.IsDir() {
		return errors.New("sqlite snapshot parent path is not a directory")
	}
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("sqlite snapshot destination already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect sqlite snapshot destination: %w", err)
	}
	if _, err := store.writeDB.ExecContext(ctx, "VACUUM INTO ?", destination); err != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("create sqlite snapshot: %w", err)
	}
	if err := os.Chmod(destination, 0o600); err != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("secure sqlite snapshot: %w", err)
	}
	snapshot, err := sql.Open("sqlite", sqliteDSN(destination)+"&_pragma=query_only(1)")
	if err != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("open sqlite snapshot for integrity check: %w", err)
	}
	defer func() { _ = snapshot.Close() }()
	var result string
	if err := snapshot.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil || result != "ok" {
		_ = os.Remove(destination)
		if err != nil {
			return fmt.Errorf("check sqlite snapshot integrity: %w", err)
		}
		return fmt.Errorf("check sqlite snapshot integrity: %s", result)
	}
	return nil
}
