package server

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/casapps/casai/src/config"
)

func TestParseMaintenanceConfigCommand(t *testing.T) {
	startup, found, err := parseMaintenanceConfigCommand([]string{"--server", "user", "--maintenance", "config", "show", "--config", "/tmp/casai"})
	if err != nil || !found {
		t.Fatalf("parseMaintenanceConfigCommand() found=%t error=%v", found, err)
	}
	if strings.Join(startup, " ") != "--server user --config /tmp/casai" {
		t.Fatalf("startup arguments = %q", startup)
	}
	if _, found, err := parseMaintenanceConfigCommand([]string{"--maintenance", "config", "set", "server.port", "8080"}); !found || err == nil {
		t.Fatalf("unsupported config action found=%t error=%v", found, err)
	}
	if _, found, err := parseMaintenanceConfigCommand([]string{"--maintenance", "backup"}); found || err != nil {
		t.Fatalf("backup was classified as config: found=%t error=%v", found, err)
	}
}

func TestWriteMaintenanceConfigMasksSecretsAndShowsSources(t *testing.T) {
	values := map[string]any{
		"db":     map[string]any{"token": "must-not-print", "driver": "libsql"},
		"server": map[string]any{"port": 8443},
	}
	sources := map[string]config.ConfigSource{
		"db.token":    {Kind: "secrets", Name: "/etc/casai/secrets.yml"},
		"db.driver":   {Kind: "file", Name: "/etc/casai/server.yml"},
		"server.port": {Kind: "environment", Name: "PORT"},
	}
	var output bytes.Buffer
	if err := writeMaintenanceConfig(values, sources, &output); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if strings.Contains(text, "must-not-print") || !strings.Contains(text, "db.token: ******** (source: secrets:/etc/casai/secrets.yml)") {
		t.Fatalf("secret was not masked with its source: %q", text)
	}
	if !strings.Contains(text, "db.driver: libsql (source: file:/etc/casai/server.yml)") || !strings.Contains(text, "server.port: 8443 (source: environment:PORT)") {
		t.Fatalf("effective values or sources are missing: %q", text)
	}
}

func TestWriteMaintenanceConfigShowsKeylessEnvironmentSource(t *testing.T) {
	var output bytes.Buffer
	values := map[string]any{"environment": map[string]any{"DATABASE_DIR": "/data/db/sqlite"}}
	sources := map[string]config.ConfigSource{"environment.DATABASE_DIR": {Kind: "environment"}}
	if err := writeMaintenanceConfig(values, sources, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "environment.DATABASE_DIR: /data/db/sqlite (source: environment)") {
		t.Fatalf("keyless environment value/source missing: %q", output.String())
	}
}

func TestWriteMaintenanceConfigShowsServerTimezone(t *testing.T) {
	t.Setenv("TZ", "America/Los_Angeles")
	var output bytes.Buffer
	if err := runMaintenanceConfig([]string{"--maintenance", "config", "show"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "environment.TZ: America/Los_Angeles (source: environment)") {
		t.Fatalf("server timezone is not shown with its source: %q", output.String())
	}
}

func TestRunMaintenanceConfigShowsDomainAsEnvironmentValue(t *testing.T) {
	t.Setenv("DOMAIN", "casai.example.test")
	var output bytes.Buffer
	if err := runMaintenanceConfig([]string{"--maintenance", "config", "show"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "environment.DOMAIN: casai.example.test (source: environment)") {
		t.Fatalf("DOMAIN is not shown as a keyless environment value: %q", output.String())
	}
}

func TestRunMaintenanceConfigUsesConfigDirEnvironmentReadOnly(t *testing.T) {
	configDir := t.TempDir()
	serverFile := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverFile, []byte("server:\n  port: 64571\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", configDir)
	var output bytes.Buffer
	if err := runMaintenanceConfig([]string{"--maintenance", "config", "show"}, &output); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "server.port: 64571 (source: file:"+serverFile+")") || !strings.Contains(output.String(), "environment.CONFIG_DIR: "+configDir+" (source: environment)") {
		t.Fatalf("configuration output did not show effective config source: %q", output.String())
	}
	if _, err := os.Stat(serverFile); err != nil {
		t.Fatalf("read-only config show changed the configuration file: %v", err)
	}
}
