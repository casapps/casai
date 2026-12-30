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
	if got := second["prev"]; got != hex.EncodeToString(firstHash[:]) {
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
	if alert["event"] != "security.audit_chain_broken" || alert["severity"] != "critical" {
		t.Fatalf("integrity alert = %#v", alert)
	}
	identifier, ok := alert["id"].(string)
	if !ok || len(identifier) != 26 {
		t.Fatalf("audit ID = %#v, want a 26-character ULID", alert["id"])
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
		if entry["event"] == "security.audit_chain_broken" {
			alerts++
		}
	}
	if alerts != 1 {
		t.Fatalf("integrity alerts = %d, want one", alerts)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}
