package database

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitializeAppSecretsIsStableAndGeneratedAtThirtyTwoBytes(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	if err := store.InitializeAppSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	first := make(map[string]SecretRecord, len(generatedAppSecretNames))
	for _, name := range generatedAppSecretNames {
		record, found, err := store.GetAppSecret(ctx, name)
		if err != nil || !found {
			t.Fatalf("GetAppSecret(%q) = (%t, %v), want a row", name, found, err)
		}
		decoded, err := base64.StdEncoding.DecodeString(record.Value)
		if err != nil || len(decoded) != 32 {
			t.Fatalf("%s decoded length = %d, error = %v; want 32 bytes", name, len(decoded), err)
		}
		first[name] = record
	}
	if err := store.InitializeAppSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range generatedAppSecretNames {
		record, found, err := store.GetAppSecret(ctx, name)
		if err != nil || !found {
			t.Fatalf("GetAppSecret(%q) after repeat = (%t, %v)", name, found, err)
		}
		if record != first[name] {
			t.Errorf("%s changed after repeat initialization", name)
		}
	}
}

func TestAppSecretBytesAndTimestampRowsUseCanonicalStorage(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	updatedAt := time.Date(2026, time.December, 27, 18, 19, 20, 123000000, time.FixedZone("offset", -5*60*60))
	value := []byte{0, 1, 2, 253, 254, 255}
	if err := store.SetAppSecretBytes(ctx, "test_key", value, updatedAt); err != nil {
		t.Fatal(err)
	}
	got, timestamp, found, err := store.GetAppSecretBytes(ctx, "test_key")
	if err != nil || !found || !bytes.Equal(got, value) {
		t.Fatalf("GetAppSecretBytes() = (%x, %t, %v)", got, found, err)
	}
	if !timestamp.Equal(updatedAt.UTC()) {
		t.Fatalf("updated_at = %s, want %s", timestamp, updatedAt.UTC())
	}
	record, found, err := store.GetAppSecret(ctx, "test_key")
	if err != nil || !found || record.Value != base64.StdEncoding.EncodeToString(value) {
		t.Fatalf("raw row = (%+v, %t, %v)", record, found, err)
	}
	if !strings.HasSuffix(record.UpdatedAt.Format(time.RFC3339Nano), "Z") {
		t.Fatalf("updated_at = %q, want UTC Z suffix", record.UpdatedAt.Format(time.RFC3339Nano))
	}
	until := time.Date(2027, time.January, 3, 4, 5, 6, 0, time.FixedZone("offset", 3*60*60))
	if err := store.SetAppSecretTimestamp(ctx, "test_key_previous_until", until, updatedAt); err != nil {
		t.Fatal(err)
	}
	timeRecord, found, err := store.GetAppSecret(ctx, "test_key_previous_until")
	if err != nil || !found {
		t.Fatalf("GetAppSecret timestamp = (%t, %v)", found, err)
	}
	parsed, err := ParseSecretTimestamp(timeRecord.Value)
	if err != nil || !parsed.Equal(until.UTC()) {
		t.Fatalf("stored timestamp = (%s, %v), want %s", parsed, err, until.UTC())
	}
}

func TestParseSecretTimestampAcceptsDatabaseTimestampRepresentations(t *testing.T) {
	want := time.Date(2026, time.December, 27, 23, 19, 20, 123000000, time.UTC)
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "RFC3339", value: "2026-12-27T23:19:20.123Z"},
		{name: "SQLite UTC", value: "2026-12-27 23:19:20.123"},
		{name: "SQLite zoned", value: "2026-12-27 18:19:20.123 -0500 EST"},
		{name: "native time", value: want.In(time.FixedZone("offset", -5*60*60))},
		{name: "bytes", value: []byte("2026-12-27T23:19:20.123Z")},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseSecretTimestamp(test.value)
			if err != nil || !got.Equal(want) {
				t.Fatalf("ParseSecretTimestamp() = (%s, %v), want %s", got, err, want)
			}
		})
	}
	if _, err := ParseSecretTimestamp("not a timestamp"); err == nil {
		t.Fatal("invalid timestamp was accepted")
	}
}

func TestSigned64BitEpochTimestampRoundTrips(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	var timestampType string
	if err := store.writeDB.QueryRowContext(ctx, "SELECT type FROM pragma_table_info('app_secrets') WHERE name = ?", "updated_at").Scan(&timestampType); err != nil {
		t.Fatalf("read app_secrets.updated_at schema type: %v", err)
	}
	if !strings.EqualFold(timestampType, "TEXT") {
		t.Fatalf("app_secrets.updated_at type = %q, want TEXT", timestampType)
	}
	for _, unixSeconds := range []int64{2147483647, 2147483648, 2208988800, 253402207200} {
		want := time.Unix(unixSeconds, 0).UTC()
		if got := want.Unix(); got != unixSeconds {
			t.Fatalf("time.Unix(%d).Unix() = %d", unixSeconds, got)
		}
		text := want.Format(time.RFC3339Nano)
		parsed, err := ParseSecretTimestamp(text)
		if err != nil || !parsed.Equal(want) || !strings.HasSuffix(text, "Z") {
			t.Fatalf("RFC 3339 round-trip for %d = (%s, %v), want %sZ form", unixSeconds, parsed, err, text)
		}
		name := "epoch_" + strings.ReplaceAll(strings.TrimPrefix(text, ""), ":", "_")
		name = strings.NewReplacer("-", "_", "T", "_", "Z", "", ".", "_").Replace(name)
		if err := store.SetAppSecretBytes(ctx, name, []byte{1}, want); err != nil {
			t.Fatalf("store timestamp %d: %v", unixSeconds, err)
		}
		_, storedAt, found, err := store.GetAppSecretBytes(ctx, name)
		if err != nil || !found || !storedAt.Equal(want) {
			t.Fatalf("database text timestamp round-trip for %d = (%s, %t, %v), want %s", unixSeconds, storedAt, found, err, want)
		}
	}
}

func TestLibSQLSigned64BitEpochTimestampRoundTrips(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("CASAI_TEST_LIBSQL_URL"))
	if url == "" {
		t.Skip("CASAI_TEST_LIBSQL_URL is not set")
	}
	testDir := t.TempDir()
	store, err := Open(context.Background(), Config{
		Driver: "libsql", URL: url,
		Path: filepath.Join(testDir, "server.db"), MirrorPath: filepath.Join(testDir, "cache.db"),
	})
	if err != nil {
		t.Fatalf("open disposable libSQL server: %v", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("close disposable libSQL store: %v", err)
		}
	}()
	ctx := context.Background()
	var schema string
	if err := store.writeDB.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", store.table("app_secrets")).Scan(&schema); err != nil {
		t.Fatalf("read app_secrets schema: %v", err)
	}
	if !strings.Contains(strings.ToUpper(schema), "UPDATED_AT TEXT NOT NULL") {
		t.Fatalf("app_secrets.updated_at schema does not remain TEXT NOT NULL: %s", schema)
	}
	for _, unixSeconds := range []int64{2147483647, 2147483648, 2208988800, 253402207200} {
		want := time.Unix(unixSeconds, 0).UTC()
		name := "epoch_" + strings.NewReplacer("-", "_", "T", "_", ":", "_", "Z", "").Replace(want.Format(time.RFC3339))
		if err := store.SetAppSecretBytes(ctx, name, []byte{1}, want); err != nil {
			t.Fatalf("store epoch %d: %v", unixSeconds, err)
		}
		_, got, found, err := store.GetAppSecretBytes(ctx, name)
		if err != nil || !found || !got.Equal(want) {
			t.Fatalf("libSQL epoch %d round-trip = (%s, %t, %v), want %s", unixSeconds, got, found, err, want)
		}
	}
}

func TestAppSecretRejectsInvalidNamesAndInvalidBase64(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Now().UTC()
	if err := store.SetAppSecretRaw(ctx, "bad-name", "value", now); err == nil {
		t.Fatal("invalid secret name was accepted")
	}
	if _, found, err := store.GetAppSecret(ctx, "bad-name"); err == nil || found {
		t.Fatalf("invalid secret name lookup = (%t, %v), want error", found, err)
	}
	if err := store.SetAppSecretRaw(ctx, "test_key", "%%%", now); err != nil {
		t.Fatal(err)
	}
	if _, _, found, err := store.GetAppSecretBytes(ctx, "test_key"); err == nil || !found {
		t.Fatalf("invalid base64 decode = (found %t, err %v), want error", found, err)
	}
}

func TestRemoteApplicationTableResetScopeAndDependencyOrder(t *testing.T) {
	for _, name := range []string{"srv_server_state", "srv_api_tokens", "usr_system_sessions"} {
		if !remoteApplicationTableName(name) {
			t.Errorf("remote application table %q was rejected", name)
		}
	}
	for _, name := range []string{"other_table", "srv_table;drop", "user_srv_table"} {
		if remoteApplicationTableName(name) {
			t.Errorf("non-application table %q was accepted", name)
		}
	}
	if remoteTableDropRank("srv_api_tokens") >= remoteTableDropRank("srv_owners") {
		t.Fatal("server owner table is ordered before its dependent token table")
	}
	if remoteTableDropRank("usr_system_sessions") >= remoteTableDropRank("usr_system_users") {
		t.Fatal("system user table is ordered before its dependent session table")
	}
	if remoteTableDropRank("srv_server_state") <= remoteTableDropRank("srv_app_secrets") {
		t.Fatal("server_state is not ordered last")
	}
}

func TestDropRemoteApplicationTablesKeepsUnownedTables(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "remote.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE srv_owners (id TEXT PRIMARY KEY)",
		"CREATE TABLE srv_api_tokens (owner_id TEXT REFERENCES srv_owners(id))",
		"CREATE TABLE usr_system_users (username TEXT PRIMARY KEY)",
		"CREATE TABLE usr_system_sessions (username TEXT REFERENCES usr_system_users(username))",
		"CREATE TABLE srv_app_secrets (name TEXT PRIMARY KEY)",
		"CREATE TABLE srv_server_state (key TEXT PRIMARY KEY)",
		"CREATE TABLE unrelated_data (value TEXT)",
		"INSERT INTO srv_owners (id) VALUES ('owner')",
		"INSERT INTO srv_api_tokens (owner_id) VALUES ('owner')",
		"INSERT INTO usr_system_users (username) VALUES ('operator')",
		"INSERT INTO usr_system_sessions (username) VALUES ('operator')",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("execute setup statement %q: %v", statement, err)
		}
	}
	if err := dropRemoteApplicationTables(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var retained string
	if err := db.QueryRow("SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'unrelated_data'").Scan(&retained); err != nil || retained != "unrelated_data" {
		t.Fatalf("unrelated table after reset = %q, %v", retained, err)
	}
	var appTableCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND (name LIKE 'srv_%' OR name LIKE 'usr_%')").Scan(&appTableCount); err != nil || appTableCount != 0 {
		t.Fatalf("application tables after reset = %d, %v; want none", appTableCount, err)
	}
}
