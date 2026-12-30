package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMaintenanceRecoveryPersistsEpisodeAndFinalizesAudit(t *testing.T) {
	root := t.TempDir()
	manager, err := newMaintenanceRecovery(root, filepath.Join(root, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Enter("database_connection")
	if err != nil || !created {
		t.Fatalf("Enter() = (%t, %v), want a persisted episode", created, err)
	}
	if err := manager.Recover(context.Background(), "self_healing", false, nil); err != nil {
		t.Fatalf("Recover(): %v", err)
	}
	if manager.Active() {
		t.Fatal("maintenance episode remains active after recovery")
	}
	if _, err := os.Stat(filepath.Join(root, "maintenance-state.json")); !os.IsNotExist(err) {
		t.Fatalf("maintenance state file remains after recovery: %v", err)
	}
	audit, err := os.ReadFile(filepath.Join(root, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(audit), "action=server.maintenance_entered") || !strings.Contains(string(audit), "action=server.maintenance_exited") {
		t.Fatalf("audit log does not contain both episode transitions: %s", audit)
	}
}

func TestMaintenanceRecoveryDoesNotRepeatTerminalNotification(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "maintenance-state.json")
	record := maintenanceRecord{EpisodeID: "018f0000-0000-7000-8000-000000000001", Reason: "database_connection", Since: "2026-01-01T00:00:00Z", Phase: "notification_attempted", Cause: "self_healing"}
	if err := writeMaintenanceRecord(path, record); err != nil {
		t.Fatal(err)
	}
	manager, err := newMaintenanceRecovery(root, filepath.Join(root, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	notified := false
	if err := manager.Recover(context.Background(), "self_healing", true, func(context.Context) error {
		notified = true
		return nil
	}); err != nil {
		t.Fatalf("Recover() after recorded attempt: %v", err)
	}
	if notified {
		t.Fatal("recovery notification was sent twice")
	}
}

func TestMaintenanceGateRejectsAPIWritesAndKeepsHealthReadable(t *testing.T) {
	next := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { writer.WriteHeader(http.StatusNoContent) })
	handler := maintenanceGate(next, func() bool { return true }, func() bool { return false }, func() bool { return false }, func() bool { return true }, func() maintenancePublicState {
		return maintenancePublicState{Reason: "database_connection", Message: "The database is unavailable.", Since: "2026-01-01T00:00:00Z", Enabled: true, Attempts: 3}
	}, 30)
	write := httptest.NewRecorder()
	handler.ServeHTTP(write, httptest.NewRequest(http.MethodPost, "/api/v1/server/settings", nil))
	if write.Code != http.StatusServiceUnavailable || write.Header().Get("Retry-After") != "30" || write.Header().Get("X-Maintenance-Reason") != "database_connection" {
		t.Fatalf("maintenance write response = status %d headers %v", write.Code, write.Header())
	}
	if !strings.Contains(write.Body.String(), `"error": "MAINTENANCE"`) || !strings.Contains(write.Body.String(), `"self_healing": false`) {
		t.Fatalf("maintenance API response is not canonical: %s", write.Body.String())
	}
	health := httptest.NewRecorder()
	handler.ServeHTTP(health, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	if health.Code != http.StatusNoContent {
		t.Fatalf("health endpoint status = %d, want %d", health.Code, http.StatusNoContent)
	}
	blockedRead := httptest.NewRecorder()
	handler.ServeHTTP(blockedRead, httptest.NewRequest(http.MethodGet, "/api/v1/items", nil))
	if blockedRead.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable read backend status = %d, want %d", blockedRead.Code, http.StatusServiceUnavailable)
	}
	dashboard := httptest.NewRecorder()
	handler.ServeHTTP(dashboard, httptest.NewRequest(http.MethodGet, "/server/maintenance", nil))
	if dashboard.Code != http.StatusServiceUnavailable || !strings.Contains(dashboard.Body.String(), "2026-01-01T00:00:00Z") {
		t.Fatalf("maintenance dashboard status/body = %d/%q", dashboard.Code, dashboard.Body.String())
	}
}
