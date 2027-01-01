package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestFormatSecurityEventSupportsConfiguredFormats(t *testing.T) {
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	entry := map[string]any{"event": "security.login_failed", "ip": "192.0.2.10"}
	for _, test := range []struct {
		format string
		want   string
	}{
		{format: "fail2ban", want: "[security] security.login_failed from 192.0.2.10"},
		{format: "syslog", want: "<134>1 2026-12-31T12:00:00Z - casai - security - security.login_failed"},
		{format: "cef", want: "CEF:0|casapps|casai|1.0.0|security.login_failed|security.login_failed|6|src=192.0.2.10"},
		{format: "text", want: "[SECURITY] security.login_failed ip=192.0.2.10"},
	} {
		got := formatSecurityEvent(entry, test.format, now)
		if !strings.Contains(got, test.want) {
			t.Errorf("%s format = %q, want substring %q", test.format, got, test.want)
		}
		if strings.ContainsAny(got, "\r\n") {
			t.Errorf("%s format contains a line break: %q", test.format, got)
		}
	}
	encoded := formatSecurityEvent(entry, "json", now)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(encoded), &decoded); err != nil || decoded["event"] != "security.login_failed" {
		t.Fatalf("JSON format = %q, decoded=%#v, err=%v", encoded, decoded, err)
	}
}

func TestFormatSecurityEventSanitizesInjectedFields(t *testing.T) {
	entry := map[string]any{"event": "bad\nevent", "ip": "192.0.2.10\nforged"}
	for _, format := range []string{"fail2ban", "syslog", "cef", "text"} {
		if got := formatSecurityEvent(entry, format, time.Now().UTC()); strings.ContainsAny(got, "\r\n") {
			t.Errorf("%s format contains a line break: %q", format, got)
		}
	}
}
