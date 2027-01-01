package database

import (
	"context"
	"path/filepath"
	"testing"
)

func TestUserSchemaCreatesOnlyUserTables(t *testing.T) {
	store, err := OpenUserStore(context.Background(), Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "users.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	want := map[string]bool{"system_users": true, "system_sessions": true}
	got := make(map[string]bool)
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		rows, err := query.QueryContext(context.Background(), "SELECT name FROM sqlite_master WHERE type = ? AND name NOT LIKE ? ORDER BY name", "table", "sqlite_%")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return err
			}
			got[name] = true
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("user tables = %v, want only %v", got, want)
	}
	for name := range want {
		if !got[name] {
			t.Errorf("user table %q is missing", name)
		}
	}
}

func TestUserStoreUsesRemoteUserPrefix(t *testing.T) {
	store := &Store{driver: "libsql", namespace: "user"}
	if got := store.table("system_users"); got != "usr_system_users" {
		t.Fatalf("user table name = %q, want usr_system_users", got)
	}
	if got := store.index("idx_system_sessions_user"); got != "usr_idx_system_sessions_user" {
		t.Fatalf("user index name = %q, want usr_idx_system_sessions_user", got)
	}
}
