package server

import (
	"reflect"
	"testing"
)

func TestParseMaintenanceSecretCommand(t *testing.T) {
	valid := []struct {
		args    []string
		name    string
		startup []string
	}{
		{args: []string{"--maintenance", "secret", "rotate", "installation_secret"}, name: "installation_secret"},
		{args: []string{"--config-dir", "/tmp/casai", "--maintenance", "secret", "rotate", "encryption_key"}, name: "encryption_key", startup: []string{"--config-dir", "/tmp/casai"}},
	}
	for _, test := range valid {
		t.Run(test.name, func(t *testing.T) {
			command, err := parseMaintenanceSecretCommand(test.args)
			if err != nil {
				t.Fatal(err)
			}
			if command.name != test.name || !reflect.DeepEqual(command.startup, test.startup) {
				t.Fatalf("parsed command = %#v", command)
			}
		})
	}
	invalid := [][]string{
		{},
		{"--maintenance", "secret"},
		{"--maintenance", "secret", "rotate", "cookie_signing_key"},
		{"--maintenance", "secret", "rotate", "installation_secret", "extra"},
		{"--maintenance", "secret", "--maintenance", "secret", "rotate", "encryption_key"},
		{"--maintenance", "secret", "rotate", "encryption_key", "--config-dir"},
	}
	for index, args := range invalid {
		t.Run(string(rune('a'+index)), func(t *testing.T) {
			if _, err := parseMaintenanceSecretCommand(args); err == nil {
				t.Fatalf("parseMaintenanceSecretCommand(%q) succeeded", args)
			}
		})
	}
	if !isMaintenanceSecretCommand([]string{"--maintenance", "secret", "rotate", "encryption_key"}) {
		t.Fatal("secret maintenance command was not detected")
	}
	if isMaintenanceSecretCommand([]string{"--maintenance"}) {
		t.Fatal("incomplete maintenance command was detected as secret rotation")
	}
}
