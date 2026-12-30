package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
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
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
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
