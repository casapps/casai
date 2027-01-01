package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/logrotation"
	servermetrics "github.com/casapps/casai/src/server/metrics"
)

type auditSinkFunc func(servermetrics.LokiEvent) bool

func (sink auditSinkFunc) Write(event servermetrics.LokiEvent) bool {
	return sink(event)
}

func TestAppendDatabaseAuditForwardsRedactedAuthoritativeRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	var forwarded []servermetrics.LokiEvent
	remote := &auditRemotePublisher{enabled: true}
	remote.SetSinks(auditSinkFunc(func(event servermetrics.LokiEvent) bool {
		forwarded = append(forwarded, event)
		return true
	}), nil)
	entry := database.AuditEntry{
		Timestamp: time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC),
		Level:     "warn", Category: "security", Action: "security.alert", ActorIP: "192.0.2.4",
		TargetType: "credential", TargetID: "hidden-secret", Details: "message=hidden-secret",
		Success: false,
	}
	auditID, err := appendDatabaseAudit(path, entry, []string{"hidden-secret"}, remote)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.TrimSuffix(string(contents), "\n")
	record, err := logrotation.DecodeAuditRecord([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	if record["id"] != auditID || len(forwarded) != 1 {
		t.Fatalf("audit record ID=%v, returned ID=%q, forwarded=%d", record["id"], auditID, len(forwarded))
	}
	if forwarded[0].Line != line || forwarded[0].Stream != "audit" || forwarded[0].Level != "warn" {
		t.Fatalf("remote audit event = %#v, want the exact local record", forwarded[0])
	}
	details, ok := record["details"].(map[string]any)
	if !ok || details["audit_id"] != auditID || strings.Contains(line, "hidden-secret") || !strings.Contains(line, "xxxxx") {
		t.Fatalf("audit details were not linked and redacted: %s", line)
	}
}

func TestAuditRemotePublisherFlushesBoundedStartupQueue(t *testing.T) {
	remote := &auditRemotePublisher{enabled: true}
	queued := servermetrics.LokiEvent{Line: "startup", Stream: "audit"}
	remote.Publish(queued)
	var got []servermetrics.LokiEvent
	remote.SetSinks(auditSinkFunc(func(event servermetrics.LokiEvent) bool {
		got = append(got, event)
		return true
	}), nil)
	if len(got) != 1 || got[0] != queued {
		t.Fatalf("flushed startup audit events = %#v, want %#v", got, queued)
	}
}

func TestSanitizeAuditUserAgentRemovesControlsAndTruncatesAtUTF8Boundary(t *testing.T) {
	value := strings.Repeat("é", 130) + "\nagent"
	got := sanitizeAuditUserAgent(value)
	if len(got) != 256 || !utf8.ValidString(got) || strings.ContainsAny(got, "\r\n") {
		t.Fatalf("sanitized user agent has invalid length or contents: bytes=%d value=%q", len(got), got)
	}
}

func TestDatabaseAuditEventKeepsClientAddressOnlyForPCIEvents(t *testing.T) {
	entry := database.AuditEntry{Action: "security.login_failed", Category: "security", Level: "warn", ActorIP: "192.0.2.8", Source: "api"}
	withoutPCI := databaseAuditEvent(entry, nil)
	actor, _ := withoutPCI["actor"].(map[string]any)
	if _, found := actor["ip"]; found || withoutPCI["src_endpoint"] != nil {
		t.Fatalf("non-PCI audit event retained client address: %#v", withoutPCI)
	}
	if withoutPCI["source"] != "api" {
		t.Fatalf("audit event source = %v, want api", withoutPCI["source"])
	}
	withPCI := databaseAuditEvent(entry, nil, true)
	endpoint, _ := withPCI["src_endpoint"].(map[string]any)
	if endpoint["ip"] != "192.0.2.8" {
		t.Fatalf("PCI audit source IP = %v, want the event origin", endpoint["ip"])
	}
}

func TestAppendDatabaseAuditHonorsFormatAndUserAgentSetting(t *testing.T) {
	entry := database.AuditEntry{
		Timestamp: time.Date(2026, time.December, 29, 12, 0, 0, 0, time.UTC),
		Level:     "info", Category: "security", Action: "security.login", ActorIP: "192.0.2.8",
		Source: "web", UserAgent: "client\nagent", Success: true,
	}
	path := filepath.Join(t.TempDir(), "audit.log")
	if _, err := appendDatabaseAudit(path, entry, nil, nil, auditOutputOptions{format: "ocsf", includeUserAgent: true}); err != nil {
		t.Fatal(err)
	}
	records := readAuditRecordsForTest(t, path)
	request, _ := records[0]["http_request"].(map[string]any)
	if request["user_agent"] != "clientagent" {
		t.Fatalf("audit user agent = %#v, want sanitized request value", request)
	}

	withoutUserAgent := filepath.Join(t.TempDir(), "audit.log")
	if _, err := appendDatabaseAudit(withoutUserAgent, entry, nil, nil, auditOutputOptions{format: "ocsf"}); err != nil {
		t.Fatal(err)
	}
	noUARecords := readAuditRecordsForTest(t, withoutUserAgent)
	if _, found := noUARecords[0]["http_request"]; found {
		t.Fatalf("disabled user-agent setting retained request metadata: %#v", noUARecords[0])
	}

	cefPath := filepath.Join(t.TempDir(), "audit.log")
	if _, err := appendDatabaseAudit(cefPath, entry, nil, nil, auditOutputOptions{format: "cef", includeUserAgent: true}); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(cefPath)
	if err != nil || !strings.HasPrefix(string(contents), "CEF:0|") {
		t.Fatalf("configured CEF audit line = %q, %v", contents, err)
	}
}

func readAuditRecordsForTest(t *testing.T, path string) []map[string]any {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.TrimSuffix(string(contents), "\n")
	if text == "" {
		return nil
	}
	lines := strings.Split(text, "\n")
	records := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		record, err := logrotation.DecodeAuditRecord([]byte(line))
		if err != nil {
			t.Fatalf("decode audit record: %v", err)
		}
		records = append(records, record)
	}
	return records
}

func hasAuditEventForTest(records []map[string]any, event string) bool {
	for _, record := range records {
		if record["event"] == event {
			return true
		}
	}
	return false
}
