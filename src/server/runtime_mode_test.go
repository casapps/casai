package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigApplicationModeUsesOrderedDropIns(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  mode: production\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-mode.yml"), "server:\n  mode: development\n")
	writeServerConfig(t, filepath.Join(dropInDir, "20-mode.yml"), "server:\n  mode: debug\n")

	got, err := ConfigApplicationMode(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "debug" {
		t.Fatalf("ConfigApplicationMode() = %q, want debug", got)
	}
}

func TestConfigApplicationModeInvalidDropInKeepsEarlierValue(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  mode: production\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-mode.yml"), "server:\n  mode: invalid\n")

	got, err := ConfigApplicationMode(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "production" {
		t.Fatalf("ConfigApplicationMode() = %q, want production", got)
	}
}

func TestConfigApplicationModeDefaultsToProduction(t *testing.T) {
	got, err := ConfigApplicationMode(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got != "production" {
		t.Fatalf("ConfigApplicationMode() = %q, want production", got)
	}
}

func TestConfigApplicationModeMigratesLegacyBaseFile(t *testing.T) {
	configDir := t.TempDir()
	legacy := filepath.Join(configDir, "server.yaml")
	writeServerConfig(t, legacy, "server:\n  mode: development\n")
	got, err := ConfigApplicationMode(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "development" {
		t.Fatalf("ConfigApplicationMode() = %q, want development", got)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy base file remains after application mode load: %v", err)
	}
}

func TestConfigApplicationModeIgnoresTopLevelPersonaMode(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "mode: server\n")
	got, err := ConfigApplicationMode(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "production" {
		t.Fatalf("ConfigApplicationMode() = %q, want production", got)
	}
}
