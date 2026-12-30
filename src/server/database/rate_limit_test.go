package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestIncrementRateLimitPersistsSlidingWindowState(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	count, previous, started, err := store.IncrementRateLimit(context.Background(), "ip:192.0.2.1:read", time.Minute, now)
	if err != nil || count != 1 || previous != 0 || started != now.Unix() {
		t.Fatalf("first increment = (%d, %d, %d, %v)", count, previous, started, err)
	}
	count, previous, started, err = store.IncrementRateLimit(context.Background(), "ip:192.0.2.1:read", time.Minute, now.Add(10*time.Second))
	if err != nil || count != 2 || previous != 0 || started != now.Unix() {
		t.Fatalf("second increment = (%d, %d, %d, %v)", count, previous, started, err)
	}
	count, previous, started, err = store.IncrementRateLimit(context.Background(), "ip:192.0.2.1:read", time.Minute, now.Add(time.Minute))
	if err != nil || count != 1 || previous != 2 || started != now.Add(time.Minute).Unix() {
		t.Fatalf("window rollover = (%d, %d, %d, %v)", count, previous, started, err)
	}
	var storedCount, storedPrevious int64
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT count, prev_count FROM rate_limits WHERE key = ?", "ip:192.0.2.1:read").Scan(&storedCount, &storedPrevious)
	}); err != nil {
		t.Fatal(err)
	}
	if storedCount != 1 || storedPrevious != 2 {
		t.Fatalf("persisted values = (%d, %d), want (1, 2)", storedCount, storedPrevious)
	}
}

func TestFlushRateLimitCountersReadsAndPrunes(t *testing.T) {
	ctx := context.Background()
	if err := (*Store)(nil).FlushRateLimitCounters(ctx, nil); err == nil {
		t.Fatal("nil store counter flush was accepted")
	}
	if err := (*Store)(nil).PruneRateLimits(ctx, time.Now()); err == nil {
		t.Fatal("nil store prune was accepted")
	}
	if _, _, _, err := (*Store)(nil).IncrementRateLimit(ctx, "key", time.Minute, time.Now()); err == nil {
		t.Fatal("nil store increment was accepted")
	}
	if _, _, _, err := (*Store)(nil).RateLimitValue(ctx, "key"); err == nil {
		t.Fatal("nil store lookup was accepted")
	}

	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if err := store.FlushRateLimitCounters(ctx, nil); err != nil {
		t.Fatalf("empty flush: %v", err)
	}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	counters := []RateLimitCounter{
		{Key: "fresh", Count: 4, Previous: 2, Started: now.Add(-time.Hour).Unix(), Updated: now.Unix()},
		{Key: "stale", Count: 1, Started: now.Add(-72 * time.Hour).Unix(), Updated: now.Unix()},
		{Key: "", Count: 9, Started: now.Unix(), Updated: now.Unix()},
		{Key: "no-start", Count: 9, Started: 0, Updated: now.Unix()},
	}
	if err := store.FlushRateLimitCounters(ctx, counters); err != nil {
		t.Fatalf("flush counters: %v", err)
	}
	count, previous, started, err := store.RateLimitValue(ctx, "fresh")
	if err != nil || count != 4 || previous != 2 || started != now.Add(-time.Hour).Unix() {
		t.Fatalf("stored counter = (%d, %d, %d, %v)", count, previous, started, err)
	}
	missing, _, _, err := store.RateLimitValue(ctx, "missing")
	if err != nil || missing != 0 {
		t.Fatalf("missing counter = %d, %v", missing, err)
	}
	if found, err := store.HasStoredTokenPrefix(ctx, "short"); err != nil || found {
		t.Fatalf("invalid token prefix lookup = %t, %v", found, err)
	}
	if found, err := store.HasStoredTokenPrefix(ctx, "abcdefgh"); err != nil || found {
		t.Fatalf("unknown token prefix lookup = %t, %v", found, err)
	}
	if err := store.PruneRateLimits(ctx, now); err != nil {
		t.Fatalf("prune counters: %v", err)
	}
	if _, _, _, err := store.RateLimitValue(ctx, "stale"); err != nil {
		t.Fatalf("read pruned counter: %v", err)
	} else if count, _, _, _ := store.RateLimitValue(ctx, "stale"); count != 0 {
		t.Fatalf("stale counter remains after prune: %d", count)
	}
}

func TestTokenAbuseThrottleAndAuditWindow(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if err := store.SetRateLimitValue(ctx, "abuse:token:digest", 1, now); err != nil {
		t.Fatal(err)
	}
	count, _, started, err := store.RateLimitValue(ctx, "abuse:token:digest")
	if err != nil || count != 1 || started != now.Unix() {
		t.Fatalf("throttle marker = (%d, %d, %v)", count, started, err)
	}
	if recorded, err := store.RecordAPIAbuse(ctx, "digest", "192.0.2.9", now); err != nil || !recorded {
		t.Fatalf("first abuse event recorded=%t err=%v", recorded, err)
	}
	if recorded, err := store.RecordAPIAbuse(ctx, "digest", "192.0.2.9", now.Add(30*time.Minute)); err != nil || recorded {
		t.Fatalf("duplicate hourly abuse event recorded=%t err=%v", recorded, err)
	}
	if recorded, err := store.RecordAPIAbuse(ctx, "digest", "192.0.2.9", now.Add(time.Hour)); err != nil || !recorded {
		t.Fatalf("post-window abuse event recorded=%t err=%v", recorded, err)
	}
}

func TestRequestFloodAuditWindowAndPersistentBlockOffenses(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if recorded, err := store.RecordRequestFlood(ctx, "192.0.2.44", now); err != nil || !recorded {
		t.Fatalf("first flood audit recorded=%t err=%v", recorded, err)
	}
	if recorded, err := store.RecordRequestFlood(ctx, "192.0.2.44", now.Add(30*time.Second)); err != nil || recorded {
		t.Fatalf("duplicate flood audit recorded=%t err=%v", recorded, err)
	}
	if recorded, err := store.RecordRequestFlood(ctx, "192.0.2.44", now.Add(time.Minute)); err != nil || !recorded {
		t.Fatalf("post-window flood audit recorded=%t err=%v", recorded, err)
	}
	for expected := int64(1); expected <= 3; expected++ {
		count, err := store.NextIPBlockOffense(ctx, "192.0.2.44", now.Add(time.Duration(expected)*time.Hour))
		if err != nil || count != expected {
			t.Fatalf("persistent auto-block offense count=%d, want %d, err=%v", count, expected, err)
		}
	}
	if err := store.PruneRateLimits(ctx, now.Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	count, err := store.NextIPBlockOffense(ctx, "192.0.2.44", now.Add(73*time.Hour))
	if err != nil || count != 4 {
		t.Fatalf("persistent offense count after cleanup=%d, want 4, err=%v", count, err)
	}
}
