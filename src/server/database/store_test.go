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
	expected := []string{"api_tokens", "app_secrets", "audit_log", "backups", "captcha_challenges", "health_hourly", "health_state", "ip_blocks", "learned_origins", "owners", "rate_limits", "scheduler_history", "scheduler_tasks", "security_pgp_key_metadata", "security_reports", "security_thanks", "server_state", "update_check_state"}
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
