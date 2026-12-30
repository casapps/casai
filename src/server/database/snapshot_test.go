package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotSQLiteCreatesProtectedConsistentCopy(t *testing.T) {
	root := t.TempDir()
	store := openTestStore(t, filepath.Join(root, "server.db"))
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO owners (id, created_at, last_seen_at) VALUES (?, strftime('%s', 'now'), strftime('%s', 'now'))", "snapshot-owner")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "snapshot.db")
	if err := store.SnapshotSQLite(context.Background(), destination); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("snapshot permissions = %o", info.Mode().Perm())
	}
	snapshot, err := sql.Open("sqlite", sqliteDSN(destination)+"&_pragma=query_only(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	var count int
	if err := snapshot.QueryRow("SELECT COUNT(*) FROM owners WHERE id = ?", "snapshot-owner").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("snapshot owner count = %d", count)
	}
	if err := store.SnapshotSQLite(context.Background(), destination); err == nil {
		t.Fatal("SnapshotSQLite() overwrote an existing snapshot")
	}
}
