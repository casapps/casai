package server

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"testing"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/server/database"
)

func TestMaintenancePGPGuardAuthorizationAndFreshAuthentication(t *testing.T) {
	if _, err := newMaintenancePGPGuard(nil, "operator-token"); err == nil {
		t.Fatal("nil database accepted")
	}
	store := openPGPGuardStore(t)
	if _, err := newMaintenancePGPGuard(store, " "); err == nil {
		t.Fatal("empty operator token accepted")
	}
	guard, err := newMaintenancePGPGuard(store, "operator-token")
	if err != nil {
		t.Fatal(err)
	}
	guard.currentUser = func() (*user.User, error) { return &user.User{Uid: "1001", Username: "operator"}, nil }
	guard.privileged = func() bool { return true }
	actor, err := guard.Authorize(context.Background(), "ignored")
	if err != nil || actor.Type != "root" || actor.ID != "uid:1001" || actor.OSUsername != "operator" {
		t.Fatalf("root authorization = %+v, %v", actor, err)
	}
	if err := guard.FreshAuthenticate(context.Background(), actor); err != nil {
		t.Fatalf("root fresh authentication = %v", err)
	}
	guard.currentUser = func() (*user.User, error) { return nil, errors.New("lookup failed") }
	if _, err := guard.Authorize(context.Background(), "ignored"); err == nil || err.Error() != "cannot identify the local operator" {
		t.Fatalf("failed identity lookup = %v", err)
	}
	guard.currentUser = func() (*user.User, error) { return &user.User{Username: "operator"}, nil }
	guard.privileged = func() bool { return false }
	guard.readSecret = func(string) ([]byte, error) { return []byte("operator-token"), nil }
	actor, err = guard.Authorize(context.Background(), "ignored")
	if err != nil || actor.Type != "server_token" || actor.ID != "operator" {
		t.Fatalf("token authorization = %+v, %v", actor, err)
	}
	guard.readSecret = func(string) ([]byte, error) { return []byte("wrong"), nil }
	if _, err := guard.Authorize(context.Background(), "ignored"); err == nil || err.Error() != "PGP maintenance authorization failed" {
		t.Fatalf("wrong operator token = %v", err)
	}
	if err := guard.FreshAuthenticate(context.Background(), actor); err == nil || err.Error() != "fresh server-token authentication failed" {
		t.Fatalf("wrong fresh token = %v", err)
	}
	guard.readSecret = func(string) ([]byte, error) { return nil, errors.New("read failed") }
	if err := guard.FreshAuthenticate(context.Background(), actor); err == nil || err.Error() != "read failed" {
		t.Fatalf("fresh token read failure = %v", err)
	}
}

func TestMaintenancePGPGuardRateLimitAuditAndTTYRequirements(t *testing.T) {
	store := openPGPGuardStore(t)
	guard, err := newMaintenancePGPGuard(store, "operator-token")
	if err != nil {
		t.Fatal(err)
	}
	guard.now = func() time.Time { return time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC) }
	actor := PGPActionActor{Type: "server_token", ID: "operator"}
	if allowed, err := guard.AllowAttempt(context.Background(), actor, "export", 0, time.Hour); err == nil || allowed {
		t.Fatalf("invalid rate limit = allowed %t, error %v", allowed, err)
	}
	for attempt := 1; attempt <= 3; attempt++ {
		allowed, err := guard.AllowAttempt(context.Background(), actor, "export", 2, time.Hour)
		if err != nil || allowed != (attempt <= 2) {
			t.Fatalf("attempt %d allowed=%t error=%v", attempt, allowed, err)
		}
	}
	if allowed, err := guard.AllowAttempt(context.Background(), actor, "rotate", 1, time.Hour); err != nil || !allowed {
		t.Fatalf("independent action rate limit = allowed %t, error %v", allowed, err)
	}
	if err := guard.Audit(context.Background(), PGPActionAudit{Action: "security.pgp_exported", Actor: actor, Reason: "recovery", Outcome: "success"}); err != nil {
		t.Fatalf("record PGP audit event: %v", err)
	}
	if err := guard.Audit(context.Background(), PGPActionAudit{Action: "security.pgp_rejected", Outcome: "rejected"}); err != nil {
		t.Fatalf("record anonymous PGP audit event: %v", err)
	}
	if _, _, err := guard.Confirm(context.Background(), actor, "CONFIRM", "warning"); err == nil {
		t.Fatal("confirmation succeeded without an interactive terminal")
	}
	if confirmed, err := guard.ConfirmIdentityMismatch(context.Background(), actor); err == nil || confirmed {
		t.Fatalf("identity mismatch confirmation = %t, %v", confirmed, err)
	}
	if isInteractiveFile(nil) {
		t.Fatal("nil file was considered interactive")
	}
	if _, err := readPGPSecret("unused"); err == nil || err.Error() != "server-token authentication requires an interactive terminal" {
		t.Fatalf("noninteractive secret prompt = %v", err)
	}
}

func TestMaintenancePGPGuardWritesAuthoritativeAuditLog(t *testing.T) {
	store := openPGPGuardStore(t)
	logDir := t.TempDir()
	settings := serverSettings{
		serverScope: "user",
		directories: config.Directories{Log: logDir},
		values:      map[string]any{"log": map[string]any{"audit": map[string]any{"file": "audit.log"}}},
	}
	if err := attachMaintenanceAuditSink(store, settings); err != nil {
		t.Fatal(err)
	}
	guard, err := newMaintenancePGPGuard(store, "operator-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Audit(context.Background(), PGPActionAudit{
		Action:  "security.private_key_exported",
		Actor:   PGPActionActor{Type: "operator", ID: "operator"},
		Source:  "local",
		Reason:  "backup",
		Outcome: "success",
	}); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(logDir, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(content, &event); err != nil {
		t.Fatalf("audit log event is not JSON: %v", err)
	}
	details, ok := event["details"].(map[string]any)
	if event["event"] != "security.private_key_exported" || !ok || details["source"] != "local" || details["reason"] != "backup" || details["outcome"] != "success" {
		t.Fatalf("authoritative PGP audit event = %#v", event)
	}
}

func openPGPGuardStore(t *testing.T) *database.Store {
	t.Helper()
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "pgp-guard.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeAppSecrets(context.Background()); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
