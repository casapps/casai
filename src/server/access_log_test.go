package server

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	servermetrics "github.com/casapps/casai/src/server/metrics"
)

func TestAccessLogFormatsRetainRequestIDAndSanitizeFields(t *testing.T) {
	event := servermetrics.AccessEvent{
		Time: time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC), RemoteIP: "192.0.2.1",
		Method: "GET", Path: "/api/v1/items", Query: "search=a\nb", Status: 200,
		Bytes: 42, UserAgent: "test\tagent", RequestID: "request-1", Latency: 12 * time.Millisecond,
	}
	for _, format := range []string{"apache", "apache_common", "nginx"} {
		line := formatAccessLog(event, format, "")
		if strings.ContainsAny(line, "\n\t") || !strings.Contains(line, `"request-1"`) {
			t.Errorf("%s access line is unsafe or lacks request ID: %q", format, line)
		}
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(formatAccessLog(event, "json", "")), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["request_id"] != "request-1" || fields["status"] != float64(200) || fields["path"] != "/api/v1/items?search=a\nb" {
		t.Fatalf("unexpected JSON access fields: %#v", fields)
	}
	custom := formatAccessLog(event, "custom", "{method} {path} {status}")
	if custom != "GET /api/v1/items 200 request_id=request-1" {
		t.Fatalf("custom access line = %q", custom)
	}
}

func TestAccessCustomFormatValidationAndSafeFilename(t *testing.T) {
	if !validAccessCustomFormat("{method} {path} {request_id}") || validAccessCustomFormat("{method} {authorization}") || validAccessCustomFormat("{path") {
		t.Fatal("custom access format validation accepted an invalid placeholder")
	}
	if safeLogFileName("access-custom.log", "access.log") != "access-custom.log" || safeLogFileName("../access.log", "access.log") != "access.log" || safeLogFileName("server.log", "access.log") != "access.log" {
		t.Fatal("access log filename validation did not enforce its directory and uniqueness")
	}
}

func TestSafeDatabaseErrorRedactsConfiguredSecrets(t *testing.T) {
	values := map[string]any{"notify": map[string]any{"email": map[string]any{"smtp": map[string]any{"password": "private-token"}}}}
	got := safeDatabaseError(errors.New("query rejected for private-token"), values)
	if strings.Contains(got, "private-token") || !strings.Contains(got, "xxxxx") {
		t.Fatalf("safe database error = %q, expected configured credential redaction", got)
	}
	if got := safeDatabaseError(nil, values); got != "database health probe failed" {
		t.Fatalf("empty database error fallback = %q", got)
	}
}

func TestSafeOperatorErrorRedactsConfiguredSecrets(t *testing.T) {
	values := map[string]any{"notify": map[string]any{"email": map[string]any{"smtp": map[string]any{"password": "private-token"}}}}
	got := safeOperatorError(errors.New("task failed with private-token"), values, "task failed")
	if strings.Contains(got, "private-token") || !strings.Contains(got, "xxxxx") {
		t.Fatalf("safe operator error = %q, expected configured credential redaction", got)
	}
	if got := safeOperatorError(nil, values, "task failed"); got != "task failed" {
		t.Fatalf("nil operator error fallback = %q", got)
	}
}
