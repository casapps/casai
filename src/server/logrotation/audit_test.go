package logrotation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAppendAuditBuildsVerifiableHashChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := AppendAudit(path, map[string]any{"event_id": "one", "action": "server.started"}); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(path, map[string]any{"event_id": "two", "action": "server.stopped"}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(mustRead(t, path)), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("audit line count = %d, want 2", len(lines))
	}
	firstHash := sha256.Sum256([]byte(strings.TrimSuffix(string(first), "\n")))
	var second map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatal(err)
	}
	unmapped, ok := second["unmapped"].(map[string]any)
	if !ok {
		t.Fatalf("second unmapped field = %#v", second["unmapped"])
	}
	if got := unmapped["prev"]; got != hex.EncodeToString(firstHash[:]) {
		t.Fatalf("second prev = %v, want hash of first line", got)
	}
	if err := VerifyAudit(path); err != nil {
		t.Fatalf("valid audit chain rejected: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("audit log permissions = %v, %v", info, err)
	}
}

func TestAppendAuditPreservesPreparedGroupReadableMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := os.WriteFile(path, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(path, map[string]any{"event": "server.started"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("prepared audit mode = %04o, want 0640", info.Mode().Perm())
	}
}

func TestVerifyAuditReportsTamperingAndMissingAnchor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := AppendAudit(path, map[string]any{"event_id": "one", "action": "server.started"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(path, map[string]any{"event_id": "two", "action": "server.stopped"}); err != nil {
		t.Fatal(err)
	}
	contents := mustRead(t, path)
	contents = []byte(strings.Replace(string(contents), "server.started", "server.startedx", 1))
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	var integrity *AuditIntegrityError
	if err := VerifyAudit(path); !errors.As(err, &integrity) || integrity.Reason != "anchor_mismatch" || integrity.Line != 2 {
		t.Fatalf("tampered chain error = %#v", err)
	}
	if err := os.WriteFile(path, []byte(`{"event_id":"legacy","prev":"`+strings.Repeat("a", 64)+`"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyAudit(path); !errors.As(err, &integrity) || integrity.Reason != "anchor_missing" || integrity.Line != 1 {
		t.Fatalf("missing anchor error = %#v", err)
	}
}

func TestAppendAuditReportsIntegrityFailureAndContinues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	if err := AppendAudit(path, map[string]any{"event": "server.started", "category": "server"}); err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(path, map[string]any{"event": "server.ready", "category": "server"}); err != nil {
		t.Fatal(err)
	}
	contents := mustRead(t, path)
	contents = []byte(strings.Replace(string(contents), "server.started", "server.changed", 1))
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := AppendAudit(path, map[string]any{"event": "server.stopped", "category": "server"}); err != nil {
		t.Fatalf("append after integrity failure = %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(mustRead(t, path)), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("line count after append = %d, want original two plus alert and event", len(lines))
	}
	var alert map[string]any
	if err := json.Unmarshal([]byte(lines[2]), &alert); err != nil {
		t.Fatal(err)
	}
	metadata, ok := alert["metadata"].(map[string]any)
	if !ok || metadata["event_code"] != "security.audit_chain_broken" || alert["severity_id"] != float64(5) {
		t.Fatalf("integrity alert = %#v", alert)
	}
	identifier, ok := metadata["uid"].(string)
	if !ok || len(identifier) != 26 {
		t.Fatalf("audit ID = %#v, want a 26-character ULID", metadata["uid"])
	}
	if err := AppendAudit(path, map[string]any{"event": "server.stopped", "category": "server"}); err != nil {
		t.Fatal(err)
	}
	lines = strings.Split(strings.TrimSuffix(string(mustRead(t, path)), "\n"), "\n")
	alerts := 0
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if auditEventName(line) == "security.audit_chain_broken" {
			alerts++
		}
	}
	if alerts != 1 {
		t.Fatalf("integrity alerts = %d, want one", alerts)
	}
}

func TestAppendAuditCEFBuildsVerifiableHashChain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	first, firstID, err := AppendAuditRecordFormat(path, map[string]any{
		"event": "admin.login", "category": "authentication", "severity": "info",
		"actor": map[string]any{"type": "admin", "uid": "steward"}, "result": "success",
	}, "cef")
	if err != nil {
		t.Fatal(err)
	}
	if len(firstID) != 26 || !strings.HasPrefix(string(first), "CEF:0|casapps|casai|") || strings.Contains(string(first), "\n") {
		t.Fatalf("first CEF record = %q, id=%q", first, firstID)
	}
	firstHash := sha256.Sum256(first)
	second, _, err := AppendAuditRecordFormat(path, map[string]any{
		"event": "server.started", "category": "server", "severity": "info",
		"actor": map[string]any{"type": "system"}, "result": "success",
	}, "cef")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(second), "cs1="+hex.EncodeToString(firstHash[:])) {
		t.Fatalf("second CEF record does not link first record: %q", second)
	}
	if err := VerifyAudit(path); err != nil {
		t.Fatalf("valid CEF chain rejected: %v", err)
	}
	decoded, err := DecodeAuditRecord(second)
	if err != nil || decoded["event"] != "server.started" || decoded["category"] != "server" || decoded["result"] != "success" {
		t.Fatalf("decoded CEF event = %#v, err=%v", decoded, err)
	}
}

func TestAuditCEFHeaderAndExtensionEscapingRoundTrip(t *testing.T) {
	line, _, err := AppendAuditRecordFormat(filepath.Join(t.TempDir(), "audit.log"), map[string]any{
		"event": "config|changed", "category": "configuration", "severity": "info",
		"actor": map[string]any{"type": "system"}, "result": "success",
		"details": map[string]any{"message": "value=a\nnext"},
	}, "cef")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `config\|changed`) || !strings.Contains(string(line), `value\=a`) {
		t.Fatalf("CEF escapes missing from %q", line)
	}
	decoded, err := DecodeAuditRecord(line)
	if err != nil || decoded["event"] != "config|changed" {
		t.Fatalf("decoded escaped CEF event = %#v, err=%v", decoded, err)
	}
	details, _ := decoded["details"].(map[string]any)
	if details["message"] != "value=a\nnext" {
		t.Fatalf("decoded CEF details = %#v", decoded["details"])
	}
}

func TestAuditOCSFMappingAndUserAgentSanitization(t *testing.T) {
	entry := map[string]any{
		"id": "01JHZQ8M3K5N7P9R2T4V6W8X0Y", "event": "admin.login", "category": "authentication",
		"severity": "warn", "time": "2025-01-15T10:30:00.123Z", "result": "failure",
		"actor":        map[string]any{"type": "admin", "uid": "steward"},
		"http_request": map[string]any{"user_agent": "browser\n" + strings.Repeat("é", 200)},
	}
	formatted := formatAuditOCSF(entry)
	if formatted["class_uid"] != 3002 || formatted["activity_id"] != 1 || formatted["type_uid"] != 300201 || formatted["severity_id"] != 3 || formatted["status_id"] != 2 {
		t.Fatalf("OCSF mapped fields = %#v", formatted)
	}
	request, ok := formatted["http_request"].(map[string]any)
	if !ok || len(request["user_agent"].(string)) > 256 || strings.Contains(request["user_agent"].(string), "\n") {
		t.Fatalf("sanitized user agent = %#v", formatted["http_request"])
	}
	entry["actor"] = map[string]any{"type": "system"}
	delete(entry, "http_request")
	formatted = formatAuditOCSF(entry)
	if _, exists := formatted["http_request"]; exists {
		t.Fatal("system event retained a request user agent")
	}
	decoded, err := DecodeAuditRecord(mustMarshalAudit(t, formatted))
	if err != nil || decoded["event"] != "admin.login" || decoded["result"] != "failure" {
		t.Fatalf("decoded OCSF event = %#v, err=%v", decoded, err)
	}
}

func mustMarshalAudit(t *testing.T, event map[string]any) []byte {
	t.Helper()
	line, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}
