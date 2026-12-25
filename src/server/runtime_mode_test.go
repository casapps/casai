package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigRuntimeModeUsesOrderedDropIns(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "mode: gui\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-mode.yml"), "mode: tui\n")
	writeServerConfig(t, filepath.Join(dropInDir, "20-mode.yml"), "mode: cli\n")

	got, err := ConfigRuntimeMode(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "cli" {
		t.Fatalf("ConfigRuntimeMode() = %q, want cli", got)
	}
}

func TestConfigRuntimeModeInvalidDropInKeepsEarlierValue(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "mode: gui\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-mode.yml"), "mode: development\n")

	got, err := ConfigRuntimeMode(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "gui" {
		t.Fatalf("ConfigRuntimeMode() = %q, want gui", got)
	}
}

func TestConfigRuntimeModeMissingLeavesAutomaticSelection(t *testing.T) {
	got, err := ConfigRuntimeMode(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("ConfigRuntimeMode() = %q, want empty mode", got)
	}
}
