package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openTestStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(context.Background(), Config{Driver: "sqlite", Path: path, MaxOpen: 25, MaxIdle: 5})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestEnsureSchemaIsIdempotentAndCanonical(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.db")
	store := openTestStore(t, path)
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	expected := []string{"api_tokens", "app_secrets", "audit_log", "backups", "captcha_challenges", "health_hourly", "health_state", "ip_blocks", "learned_origins", "owners", "rate_limits", "scheduler_history", "scheduler_tasks", "security_pgp_key_metadata", "security_reports", "security_thanks", "update_check_state"}
	got := make(map[string]bool)
	if err := store.Read(context.Background(), func(db ReadQuerier) error {
		rows, err := db.QueryContext(context.Background(), "SELECT name FROM sqlite_master WHERE type = ? AND name NOT LIKE ? ORDER BY name", "table", "sqlite_%")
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
	if len(got) != len(expected) {
		t.Fatalf("schema table count = %d, want %d (tables: %v)", len(got), len(expected), got)
	}
	for _, name := range expected {
		if !got[name] {
			t.Errorf("canonical table %q is missing", name)
		}
	}
	if err := store.Read(context.Background(), func(db ReadQuerier) error {
		var count int
		if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?", "index", "idx_api_tokens_primary").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("canonical primary-token index count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureSchemaCreatesAndUpgradesSecurityReports(t *testing.T) {
	path := filepath.Join(t.TempDir(), "security-reports.db")
	legacy, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE security_reports (tracking_id VARCHAR(32) PRIMARY KEY, id_window BIGINT NOT NULL, severity VARCHAR(16) NOT NULL, component VARCHAR(255) NOT NULL, status VARCHAR(16) NOT NULL DEFAULT 'received', body_enc BLOB NOT NULL, body_alg VARCHAR(16) NOT NULL, contact_enc BLOB, credit_pref VARCHAR(8) NOT NULL DEFAULT 'no', credit_name VARCHAR(100), researcher_comment TEXT NOT NULL DEFAULT '', disclosure_date DATE, cve_requested BOOLEAN NOT NULL DEFAULT FALSE, cve_id VARCHAR(32), token_hash VARCHAR(64) NOT NULL, token_last_used DATE, created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP, closed_at TIMESTAMP)`)
	if err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, path)
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(context.Background(), func(db ReadQuerier) error {
		var languageDefault sql.NullString
		var contactNotNull int
		rows, err := db.QueryContext(context.Background(), "PRAGMA table_info(security_reports)")
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var cid, notNull, primary int
			var name, kind string
			var defaultValue sql.NullString
			if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
				return err
			}
			if name == "researcher_language" {
				languageDefault = defaultValue
			}
			if name == "contact_enc" {
				contactNotNull = notNull
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if !languageDefault.Valid || languageDefault.String != "'en'" {
			return fmt.Errorf("researcher_language default = %q, want 'en'", languageDefault.String)
		}
		if contactNotNull != 0 {
			return fmt.Errorf("legacy contact_enc nullability changed to NOT NULL")
		}
		var count int
		if err := db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM sqlite_master WHERE type = ? AND name = ?", "index", "idx_security_reports_status").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("security report status index count = %d, want 1", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSecurityReportExistsAndTableNameUseKnownSchema(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "security-report-lookup.db"))
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	if exists, err := store.SecurityReportExists(context.Background(), "sec_0123456789abcdef"); err != nil || exists {
		t.Fatalf("missing report lookup = %t, %v; want false, nil", exists, err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), "INSERT INTO security_reports (tracking_id, id_window, severity, component, body_enc, body_alg, contact_enc, token_hash) VALUES (?, ?, ?, ?, ?, ?, ?, ?)", "sec_0123456789abcdef", 1, "low", "api", []byte("body"), "aes-256-gcm", []byte("contact"), "digest")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if exists, err := store.SecurityReportExists(context.Background(), "sec_0123456789abcdef"); err != nil || !exists {
		t.Fatalf("stored report lookup = %t, %v; want true, nil", exists, err)
	}
	if name, err := store.TableName("security_reports"); err != nil || name != "security_reports" {
		t.Fatalf("security report table name = %q, %v", name, err)
	}
	if _, err := store.TableName("security_reports; DROP TABLE owners"); err == nil {
		t.Fatal("unrecognized SQL table name was accepted")
	}
}

func TestEnsureSchemaUpgradesPreviousSchedulerShapes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	legacy, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`CREATE TABLE scheduler_tasks (task_id TEXT PRIMARY KEY, task_name TEXT NOT NULL, schedule TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`CREATE TABLE scheduler_history (id INTEGER PRIMARY KEY AUTOINCREMENT, task_id TEXT NOT NULL, ran_at INTEGER NOT NULL, status TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, path)
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	for table, expected := range map[string][]string{
		"scheduler_tasks":   {"id", "name", "schedule", "enabled", "last_run", "next_run", "last_status", "last_error", "run_count", "fail_count"},
		"scheduler_history": {"id", "task_id", "started_at", "finished_at", "status", "error", "duration_ms"},
	} {
		if err := store.Read(context.Background(), func(db ReadQuerier) error {
			for _, column := range expected {
				var name string
				if err := db.QueryRowContext(context.Background(), "SELECT name FROM pragma_table_info(?) WHERE name = ?", table, column).Scan(&name); err != nil {
					return fmt.Errorf("%s.%s: %w", table, column, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSQLitePathAndFileURLReachSameFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "same.db")
	first, err := Open(context.Background(), Config{Driver: "sqlite", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	firstClosed := false
	t.Cleanup(func() {
		if !firstClosed {
			if err := first.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	if err := first.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO app_secrets(name, value, updated_at) VALUES (?, ?, ?)", "test", "value", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	firstClosed = true
	fileURL := (&url.URL{Scheme: "file", Path: path}).String()
	second, err := Open(context.Background(), Config{Driver: "sqlite", URL: fileURL})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := second.Read(context.Background(), func(db ReadQuerier) error {
		var value string
		return db.QueryRowContext(context.Background(), "SELECT value FROM app_secrets WHERE name = ?", "test").Scan(&value)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWriteRollsBackCallbackAndCommitFailures(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "write.db"))
	callbackFailure := errors.New("callback failed")
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO app_secrets(name, value, updated_at) VALUES (?, ?, ?)", "rolled-back", "x", "2026-01-01T00:00:00Z")
		if err != nil {
			return err
		}
		return callbackFailure
	}); !errors.Is(err, callbackFailure) {
		t.Fatalf("callback error = %v, want %v", err, callbackFailure)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE deferred_parent (id INTEGER PRIMARY KEY)`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`CREATE TABLE deferred_child (parent_id INTEGER REFERENCES deferred_parent(id) DEFERRABLE INITIALLY DEFERRED)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO deferred_child(parent_id) VALUES (?)", 77)
		return err
	}); err == nil {
		t.Fatal("commit with a deferred foreign-key violation unexpectedly succeeded")
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("INSERT INTO app_secrets(name, value, updated_at) VALUES (?, ?, ?)", "after-failure", "ok", "2026-01-01T00:00:00Z")
		return err
	}); err != nil {
		t.Fatalf("write after failed transaction: %v", err)
	}
}

func TestSQLiteConcurrentReadersAndWriters(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "concurrency.db"))
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`CREATE TABLE concurrency_probe (id INTEGER PRIMARY KEY, value INTEGER NOT NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const workers = 20
	deadline := time.Now().Add(10 * time.Second)
	var group sync.WaitGroup
	errCh := make(chan error, workers*2)
	for worker := 0; worker < workers; worker++ {
		worker := worker
		group.Add(2)
		go func() {
			defer group.Done()
			for time.Now().Before(deadline) {
				if err := store.Write(context.Background(), func(tx *sql.Tx) error {
					_, err := tx.Exec("INSERT INTO concurrency_probe(id, value) VALUES (?, ?) ON CONFLICT(id) DO UPDATE SET value = value + excluded.value", worker, 1)
					return err
				}); err != nil {
					errCh <- err
					return
				}
			}
		}()
		go func() {
			defer group.Done()
			for time.Now().Before(deadline) {
				if err := store.Read(context.Background(), func(db ReadQuerier) error {
					var count int
					return db.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM concurrency_probe").Scan(&count)
				}); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	group.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent database operation failed: %v", err)
	}
}

func TestDNSValidatedAtLifecycle(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if _, found, err := store.DNSValidatedAt(context.Background()); err != nil || found {
		t.Fatalf("initial validation timestamp found=%t err=%v", found, err)
	}
	value := time.Date(2026, 12, 27, 12, 0, 0, 0, time.FixedZone("offset", -5*60*60))
	if err := store.SetDNSValidatedAt(context.Background(), value); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateDNSCredentialFingerprint(context.Background(), "first"); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.DNSValidatedAt(context.Background())
	if err != nil || !found || !got.Equal(value.UTC()) {
		t.Fatalf("validation timestamp = %s found=%t err=%v", got, found, err)
	}
	if err := store.UpdateDNSCredentialFingerprint(context.Background(), "second"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.DNSValidatedAt(context.Background()); err != nil || found {
		t.Fatalf("changed DNS credentials retained timestamp found=%t err=%v", found, err)
	}
	if err := store.ClearDNSValidatedAt(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.DNSValidatedAt(context.Background()); err != nil || found {
		t.Fatalf("cleared validation timestamp found=%t err=%v", found, err)
	}
}

func TestHealthStatsPersistenceRoundTrip(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if err := store.CheckHealth(context.Background()); err != nil {
		t.Fatalf("database health check failed: %v", err)
	}
	hour := time.Now().UTC().Unix() / 3600
	want := HealthStats{RequestsTotal: 42, Hourly: map[int64]int64{hour - 1: 7, hour: 5}}
	if err := store.SaveHealthStats(context.Background(), want); err != nil {
		t.Fatal(err)
	}
	got, err := store.LoadHealthStats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.RequestsTotal != want.RequestsTotal || len(got.Hourly) != len(want.Hourly) {
		t.Fatalf("loaded health stats = %#v, want %#v", got, want)
	}
	for bucket, count := range want.Hourly {
		if got.Hourly[bucket] != count {
			t.Errorf("hour %d count = %d, want %d", bucket, got.Hourly[bucket], count)
		}
	}
	if err := store.SaveHealthStats(context.Background(), HealthStats{RequestsTotal: -1}); err == nil {
		t.Fatal("negative request total was accepted")
	}
}
