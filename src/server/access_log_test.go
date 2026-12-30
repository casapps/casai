package server

import (
	"encoding/json"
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
