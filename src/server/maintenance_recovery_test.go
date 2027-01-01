package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/casapps/casai/src/common/i18n"
)

func TestMaintenanceNoticeFlatKeysAndExhaustionDefault(t *testing.T) {
	defaults := map[string]any{"notify": map[string]any{"email": map[string]any{"events": []any{"maintenance_entered", "maintenance_recovered"}}}}
	if !maintenanceNoticeEnabled(defaults, "maintenance_entered") || !maintenanceNoticeEnabled(defaults, "maintenance_recovered") {
		t.Fatal("configured maintenance notice events should be enabled")
	}
	values := map[string]any{"notify": map[string]any{"email": map[string]any{"events": []any{"maintenance_recovered"}}}}
	if maintenanceNoticeEnabled(values, "maintenance_entered") || !maintenanceNoticeEnabled(values, "maintenance_recovered") {
		t.Fatal("maintenance event list was not applied independently")
	}
	if !maintenanceNoticeEnabled(values, "self_healing_exhausted") {
		t.Fatal("self-healing exhaustion notice must stay enabled at max attempts")
	}
}

func TestMaintenanceRecoveryEmailValuesUsePersistedCauseAndLocalizedStatus(t *testing.T) {
	locale, err := i18n.Load("en")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		cause string
		want  string
	}{
		{cause: "self_healing", want: locale.Text("health.self_healing")},
		{cause: "operator_restart", want: "Operator restart"},
	} {
		cause, status := maintenanceRecoveryDisplayValues(locale, test.cause, "healthy")
		if cause != test.want || status != locale.Text("health.status.healthy") {
			t.Errorf("recovery display values for %q = (%q, %q)", test.cause, cause, status)
		}
		if cause == test.cause || status == "healthy" {
			t.Errorf("recovery email retained untranslated or stale values: cause=%q status=%q", cause, status)
		}
	}
}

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
	records := readAuditRecordsForTest(t, filepath.Join(root, "audit.log"))
	if !hasAuditEventForTest(records, "server.maintenance_entered") || !hasAuditEventForTest(records, "server.maintenance_exited") {
		t.Fatalf("audit log does not contain both episode transitions: %#v", records)
	}
}

func TestMaintenanceRecoveryDoesNotRepeatTerminalNotification(t *testing.T) {
	for _, phase := range []string{"notification_attempted", "notification_suppressed"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "maintenance-state.json")
			record := maintenanceRecord{EpisodeID: "018f0000-0000-7000-8000-000000000001", Reason: "database_connection", Since: "2026-01-01T00:00:00Z", Phase: phase, Cause: "self_healing"}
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
				t.Fatalf("Recover() after terminal phase %q: %v", phase, err)
			}
			if notified {
				t.Fatalf("recovery notification was sent again after terminal phase %q", phase)
			}
		})
	}
}

func TestMaintenanceEnterDoesNotReportBeforeStateIsDurable(t *testing.T) {
	root := t.TempDir()
	blockedParent := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blockedParent, []byte("blocker"), 0o600); err != nil {
		t.Fatal(err)
	}
	manager := &maintenanceRecovery{
		statePath: filepath.Join(blockedParent, "maintenance-state.json"),
		auditPath: filepath.Join(root, "audit.log"),
	}
	created, err := manager.Enter("database_connection")
	if err == nil || created {
		t.Fatalf("Enter() = (%t, %v), want failure without reporting entry", created, err)
	}
	if !manager.Active() {
		t.Fatal("maintenance was not kept active after state persistence failed")
	}
}

func TestMaintenanceEnterRetryCompletesAuditBeforeRecovery(t *testing.T) {
	root := t.TempDir()
	auditDirectory := filepath.Join(root, "audit-directory")
	manager, err := newMaintenanceRecovery(root, filepath.Join(auditDirectory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Enter("database_connection")
	if err == nil || !created {
		t.Fatalf("first Enter() = (%t, %v), want durable state and audit failure", created, err)
	}
	if err := os.Mkdir(auditDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if created, err := manager.Enter("database_connection"); err != nil || created {
		t.Fatalf("retry Enter() = (%t, %v), want audit repair without a new episode", created, err)
	}
	if err := manager.Recover(context.Background(), "self_healing", false, nil); err != nil {
		t.Fatalf("Recover() after audit repair: %v", err)
	}
	records := readAuditRecordsForTest(t, filepath.Join(auditDirectory, "audit.log"))
	if !hasAuditEventForTest(records, "server.maintenance_entered") || !hasAuditEventForTest(records, "server.maintenance_exited") {
		t.Fatalf("maintenance transition audit order is incomplete: %#v", records)
	}
}

func TestMaintenanceExhaustionPersistsEpisodeAndEntryAuditFirst(t *testing.T) {
	root := t.TempDir()
	auditDirectory := filepath.Join(root, "audit-directory")
	manager := &maintenanceRecovery{
		statePath: filepath.Join(root, "maintenance-state.json"),
		auditPath: filepath.Join(auditDirectory, "audit.log"),
		active:    true,
		record: maintenanceRecord{
			EpisodeID: "018f0000-0000-7000-8000-000000000001",
			Reason:    "database_connection", Since: "2026-01-01T00:00:00Z", Phase: "open",
		},
	}
	if notified, err := manager.MarkExhausted(3); err == nil || notified {
		t.Fatalf("MarkExhausted() before audit directory exists = (%t, %v)", notified, err)
	}
	if _, err := os.Stat(manager.statePath); err != nil {
		t.Fatalf("maintenance state was not persisted before exhaustion audit: %v", err)
	}
	if err := os.Mkdir(auditDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if notified, err := manager.MarkExhausted(3); err != nil || !notified {
		t.Fatalf("MarkExhausted() retry = (%t, %v), want one notification", notified, err)
	}
	records := readAuditRecordsForTest(t, manager.auditPath)
	entryIndex := -1
	exhaustedIndex := -1
	for index, record := range records {
		if record["event"] == "server.maintenance_entered" {
			entryIndex = index
		}
		if record["event"] == "server.self_healing_exhausted" {
			exhaustedIndex = index
		}
	}
	if entryIndex < 0 || exhaustedIndex <= entryIndex {
		t.Fatalf("maintenance audit order is wrong: %#v", records)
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
