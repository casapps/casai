package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtractUIFlag(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no flag", []string{"status"}, ""},
		{"space-separated", []string{"--ui", "tui", "status"}, "tui"},
		{"space-separated at end with no value", []string{"status", "--ui"}, ""},
		{"equals form", []string{"--ui=gui"}, "gui"},
		{"equals form empty value", []string{"--ui="}, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractUIFlag(tc.args); got != tc.want {
				t.Errorf("extractUIFlag(%v) = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestExtractServerDirective(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{name: "server subcommand", args: []string{"server"}, want: true},
		{name: "serve alias", args: []string{"serve"}, want: true},
		{name: "serve flag", args: []string{"--serve"}, want: true},
		{name: "server boolean flag", args: []string{"--server"}, want: true},
		{name: "server equals flag", args: []string{"--server=true"}, want: true},
		{name: "server URL is not a server-mode flag", args: []string{"--server", "https://example.test"}},
		{name: "ordinary CLI", args: []string{"--help"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := extractServerDirective(test.args); got != test.want {
				t.Fatalf("extractServerDirective(%v) = %v, want %v", test.args, got, test.want)
			}
		})
	}
}

func TestExtractConfigDir(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{args: []string{"--config", "/etc/casai"}, want: "/etc/casai"},
		{args: []string{"--config=/home/user/casai"}, want: "/home/user/casai"},
		{args: []string{"--port", "64000"}},
	}
	for _, test := range tests {
		if got := extractConfigDir(test.args); got != test.want {
			t.Fatalf("extractConfigDir(%v) = %q, want %q", test.args, got, test.want)
		}
	}
}

func TestRunFallsBackToCLI(t *testing.T) {
	if code := run([]string{"--help"}); code != 0 {
		t.Errorf("run([--help]) = %d, want 0", code)
	}
}

func TestRunHelpDoesNotChangeConfigPermissions(t *testing.T) {
	configDir := t.TempDir()
	configFile := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configFile, []byte("mode: server\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_DIR", configDir)
	if code := run([]string{"--help"}); code != 0 {
		t.Fatalf("run(--help) = %d, want 0", code)
	}
	info, err := os.Stat(configFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("help changed config file mode to %o", info.Mode().Perm())
	}
}
