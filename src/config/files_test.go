package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadFilesMergesOrderedLayers(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64500\n  address: '[::]'\nweb:\n  cors: '*'\n  labels: [base]\n")
	writeConfigFile(t, filepath.Join(dropInDir, "10-web.yml"), "web:\n  cors: ''\n  labels: [first]\n")
	writeConfigFile(t, filepath.Join(dropInDir, "20-web.yaml"), "web:\n  labels: [last]\n  enabled: true\n")
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "server:\n  token: secret-value\n")
	writeConfigFile(t, filepath.Join(dropInDir, ".ignored.yml"), "server:\n  port: 1\n")
	writeConfigFile(t, filepath.Join(dropInDir, "backup.yml.bak"), "server:\n  port: 2\n")

	defaults := map[string]any{"server": map[string]any{"port": 64000}, "web": map[string]any{"enabled": false}}
	got, err := LoadFiles(configDir, defaults, map[string]struct{}{"web.cors": {}}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"server": map[string]any{"port": 64500, "address": "[::]", "token": "secret-value"},
		"web":    map[string]any{"cors": "", "labels": []any{"last"}, "enabled": true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadFiles() = %#v, want %#v", got, want)
	}
	if defaults["server"].(map[string]any)["port"] != 64000 {
		t.Fatal("LoadFiles modified the defaults map")
	}
	for _, filePath := range []string{
		filepath.Join(configDir, "server.yml"),
		filepath.Join(dropInDir, "10-web.yml"),
		filepath.Join(dropInDir, "20-web.yaml"),
		filepath.Join(configDir, "secrets.yml"),
	} {
		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("permissions for %q = %o, want 600", filePath, info.Mode().Perm())
		}
	}
}

func TestLoadFilesSkipsMalformedLayer(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64500\n")
	writeConfigFile(t, filepath.Join(dropInDir, "10-bad.yml"), "server: [invalid\n")
	var warnings []string
	got, err := LoadFiles(configDir, map[string]any{}, nil, func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["port"] != 64500 {
		t.Fatalf("malformed drop-in changed the base configuration: %#v", got)
	}
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want one", len(warnings))
	}
}

func TestLoadEffectiveAppliesEnvironmentThenFlag(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: '64000'\n")
	got, err := LoadEffective(
		configDir,
		map[string]any{"server": map[string]any{"port": "64001"}},
		nil,
		map[string]any{"server": map[string]any{"port": "64002"}},
		map[string]any{"server": map[string]any{"port": "64003"}},
		func(string) {},
	)
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["port"] != "64003" {
		t.Fatalf("flag did not win configuration precedence: %#v", got)
	}
}

func writeConfigFile(t *testing.T, filePath, contents string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
