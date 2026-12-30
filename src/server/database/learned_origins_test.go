package database

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestLearnedOriginsPersistTrustedHostAndThrottleRefresh(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "origins.db"))
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	changed, err := store.SaveLearnedOrigin(context.Background(), "API.Example.test:8443", "https", base)
	if err != nil || !changed {
		t.Fatalf("initial SaveLearnedOrigin() = (%t, %v), want (true, nil)", changed, err)
	}
	changed, err = store.SaveLearnedOrigin(context.Background(), "api.example.test:8443", "http", base.Add(59*time.Second))
	if err != nil || changed {
		t.Fatalf("throttled SaveLearnedOrigin() = (%t, %v), want (false, nil)", changed, err)
	}
	changed, err = store.SaveLearnedOrigin(context.Background(), "api.example.test:8443", "http", base.Add(time.Minute))
	if err != nil || !changed {
		t.Fatalf("minute SaveLearnedOrigin() = (%t, %v), want (true, nil)", changed, err)
	}
	origins, err := store.ListLearnedOrigins(context.Background())
	if err != nil || len(origins) != 1 {
		t.Fatalf("ListLearnedOrigins() = (%d, %v), want one origin", len(origins), err)
	}
	if origins[0].Host != "api.example.test:8443" || origins[0].Scheme != "http" || origins[0].ObservedAt != base.Add(time.Minute).Unix() {
		t.Fatalf("learned origin = %+v", origins[0])
	}
	if scheme, err := store.LatestLearnedOriginScheme(context.Background()); err != nil || scheme != "http" {
		t.Fatalf("LatestLearnedOriginScheme() = (%q, %v), want (http, nil)", scheme, err)
	}
}

func TestLearnedOriginsRejectInvalidHostsAndStripDefaultPorts(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "origins-invalid.db"))
	for _, host := range []string{"127.0.0.1", "localhost", "bad..example.test", "-bad.example.test", "bad.example.test/path", "bad.example.test:0", "bad.example.test:65536"} {
		if _, err := store.SaveLearnedOrigin(context.Background(), host, "https", time.Now()); err == nil {
			t.Errorf("SaveLearnedOrigin(%q) unexpectedly succeeded", host)
		}
	}
	if _, err := store.SaveLearnedOrigin(context.Background(), "example.test:443", "https", time.Now()); err != nil {
		t.Fatal(err)
	}
	origins, err := store.ListLearnedOrigins(context.Background())
	if err != nil || len(origins) != 1 || origins[0].Host != "example.test" {
		t.Fatalf("default-port origin = %+v, %v", origins, err)
	}
}

func TestPruneLearnedOriginsKeepsRecentThousand(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "origins-prune.db"))
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		for index := 0; index < 1002; index++ {
			name := fmt.Sprintf("h%d.example.test", index)
			if _, err := tx.ExecContext(context.Background(), "INSERT INTO learned_origins (host, scheme, first_seen, observed_at, source) VALUES (?, 'https', ?, ?, 'trusted_proxy')", name, now.Add(time.Duration(index)*time.Second).Unix(), now.Add(time.Duration(index)*time.Second).Unix()); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(context.Background(), "INSERT INTO learned_origins (host, scheme, first_seen, observed_at, source) VALUES ('old.example.test', 'https', ?, ?, 'trusted_proxy')", now.Add(-31*24*time.Hour).Unix(), now.Add(-31*24*time.Hour).Unix())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneLearnedOrigins(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	origins, err := store.ListLearnedOrigins(context.Background())
	if err != nil || len(origins) != 1000 {
		t.Fatalf("after prune count = %d, err = %v; want 1000", len(origins), err)
	}
}
