package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSetACMERenewalStateStoresAttemptAndClearsFailure(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	ctx := context.Background()
	attemptedAt := time.Date(2026, time.December, 29, 12, 30, 0, 0, time.UTC)
	code := "network_failed"
	if err := store.SetACMERenewalState(ctx, attemptedAt, &code); err != nil {
		t.Fatal(err)
	}
	attempt, found, err := store.GetAppSecret(ctx, "ssl_last_attempt_at")
	if err != nil || !found || attempt.Value != attemptedAt.Format(time.RFC3339Nano) {
		t.Fatalf("attempt state = (%q, %t, %v)", attempt.Value, found, err)
	}
	failure, found, err := store.GetAppSecret(ctx, "ssl_last_error_code")
	if err != nil || !found || failure.Value != code {
		t.Fatalf("failure state = (%q, %t, %v)", failure.Value, found, err)
	}
	cleared := ""
	if err := store.SetACMERenewalState(ctx, attemptedAt.Add(time.Minute), &cleared); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.GetAppSecret(ctx, "ssl_last_error_code"); err != nil || found {
		t.Fatalf("failure state after success = (found %t, %v)", found, err)
	}
}
