package server

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseMaintenanceTokenCommand(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		want      maintenanceTokenCommand
		wantError bool
	}{
		{
			name: "list with startup flags",
			args: []string{"--config", "/tmp/server", "--maintenance", "token", "list"},
			want: maintenanceTokenCommand{action: "list", startup: []string{"--config", "/tmp/server"}},
		},
		{
			name: "revoke confirmed token prefix",
			args: []string{"--maintenance", "token", "revoke", "tok_123", "--yes"},
			want: maintenanceTokenCommand{action: "revoke", prefix: "tok_123", yes: true},
		},
		{name: "not a token command", args: []string{"--maintenance", "backup"}, wantError: true},
		{name: "missing action", args: []string{"--maintenance", "token"}, wantError: true},
		{name: "unsupported action", args: []string{"--maintenance", "token", "rotate"}, wantError: true},
		{name: "revoke needs prefix", args: []string{"--maintenance", "token", "revoke"}, wantError: true},
		{name: "list rejects confirmation", args: []string{"--maintenance", "token", "list", "--yes"}, wantError: true},
		{name: "repeated confirmation", args: []string{"--maintenance", "token", "revoke", "tok_123", "--yes", "--yes"}, wantError: true},
		{name: "extra prefix", args: []string{"--maintenance", "token", "revoke", "tok_123", "tok_456"}, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseMaintenanceTokenCommand(test.args)
			if (err != nil) != test.wantError {
				t.Fatalf("parseMaintenanceTokenCommand() error = %v, wantError %t", err, test.wantError)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parseMaintenanceTokenCommand() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestMaintenanceTokenCommandDetectionAndConfirmation(t *testing.T) {
	if !isMaintenanceTokenCommand([]string{"--config", ".", "--maintenance", "token", "list"}) {
		t.Fatal("token maintenance command was not detected after startup flags")
	}
	if isMaintenanceTokenCommand([]string{"--maintenance", "backup"}) {
		t.Fatal("backup command was detected as token maintenance")
	}
	if err := confirmMaintenanceTokenRevocation("tok_123"); err == nil || !strings.Contains(err.Error(), "interactive terminal") {
		t.Fatalf("noninteractive token revocation confirmation error = %v", err)
	}
}

func TestParseMaintenanceModeCommand(t *testing.T) {
	for _, test := range []struct {
		name      string
		args      []string
		wantMode  string
		wantStart []string
		wantError bool
	}{
		{name: "mode with port option", args: []string{"--maintenance", "mode", "debug", "--port", "0"}, wantMode: "debug", wantStart: []string{"--port", "0"}},
		{name: "startup flags precede maintenance", args: []string{"--config", "/tmp/server", "--maintenance", "mode", "production"}, wantMode: "production", wantStart: []string{"--config", "/tmp/server"}},
		{name: "duplicate maintenance marker", args: []string{"--maintenance", "--maintenance", "mode", "debug"}, wantError: true},
		{name: "missing mode", args: []string{"--maintenance", "mode"}, wantError: true},
		{name: "unknown mode", args: []string{"--maintenance", "mode", "safe"}, wantError: true},
		{name: "extra argument", args: []string{"--maintenance", "mode", "debug", "extra"}, wantError: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseMaintenanceModeCommand(test.args)
			if (err != nil) != test.wantError {
				t.Fatalf("parseMaintenanceModeCommand() error = %v, wantError %t", err, test.wantError)
			}
			if err == nil && (got.mode != test.wantMode || !reflect.DeepEqual(got.startup, test.wantStart)) {
				t.Fatalf("parseMaintenanceModeCommand() = %#v, want mode %q startup %#v", got, test.wantMode, test.wantStart)
			}
		})
	}
	if !isMaintenanceModeCommand([]string{"--maintenance", "mode", "debug"}) || isMaintenanceModeCommand([]string{"--maintenance", "token", "list"}) {
		t.Fatal("maintenance mode command detection returned an incorrect result")
	}
}
