package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

	defaults := map[string]any{
		"server": map[string]any{"port": 64000, "address": "[::]", "token": ""},
		"web":    map[string]any{"cors": "*", "labels": []any{}, "enabled": false},
	}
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

func TestEnforceConfigPermissionsProtectsFileAndDirectory(t *testing.T) {
	directory := t.TempDir()
	configFile := filepath.Join(directory, "server.yml")
	if err := os.WriteFile(configFile, []byte("server: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnforceConfigPermissions(configFile, false, func(string) {}); err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(configFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("config file mode = %o, want 600", got)
	}

	dropInDir := filepath.Join(directory, "server.d")
	if err := os.Mkdir(dropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := EnforceConfigPermissions(dropInDir, true, func(string) {}); err != nil {
		t.Fatal(err)
	}
	directoryInfo, err := os.Stat(dropInDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := directoryInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("drop-in directory mode = %o, want 700", got)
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
	defaults := map[string]any{"server": map[string]any{"port": 64000}}
	got, err := LoadFiles(configDir, defaults, nil, func(message string) {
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

func TestLoadFilesSkipsInvalidAndUnknownSettings(t *testing.T) {
	configDir := t.TempDir()
	filePath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, filePath, "server:\n  port: invalid\n  address: '[::1]'\n  unknown: true\n")
	defaults := map[string]any{"server": map[string]any{"port": 64000, "address": "[::]"}}
	var warnings []string
	got, err := LoadFiles(configDir, defaults, nil, func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	server := got["server"].(map[string]any)
	if server["port"] != 64000 {
		t.Fatalf("invalid port replaced the lower layer: %#v", server["port"])
	}
	if server["address"] != "[::1]" {
		t.Fatalf("valid sibling setting was skipped: %#v", server["address"])
	}
	if _, exists := server["unknown"]; exists {
		t.Fatal("unknown setting was not ignored")
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want 2: %v", len(warnings), warnings)
	}
	for _, part := range []string{filePath, ":2", "server.port", ":4", "server.unknown"} {
		found := false
		for _, warning := range warnings {
			if strings.Contains(warning, part) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("warnings do not include %q: %v", part, warnings)
		}
	}
}

func TestLoadEffectiveSkipsInvalidEnvironmentAndFlagValues(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  enabled: true\n")
	defaults := map[string]any{"server": map[string]any{"enabled": false}}
	var warnings []string
	got, err := LoadEffective(
		configDir,
		defaults,
		nil,
		map[string]any{"server": map[string]any{"enabled": "maybe"}},
		map[string]any{"server": map[string]any{"enabled": "perhaps"}},
		func(message string) { warnings = append(warnings, message) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["enabled"] != true {
		t.Fatalf("invalid higher layers changed the file value: %#v", got)
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want one for each invalid higher layer: %v", len(warnings), warnings)
	}
}

func TestSecretsFileAcceptsCredentialsOnly(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "server:\n  token: private\n  mode: debug\noutput:\n  color: on\n")
	defaults := map[string]any{
		"server": map[string]any{"token": "", "mode": "production"},
		"output": map[string]any{"color": "auto"},
	}
	var warnings []string
	got, err := LoadFiles(configDir, defaults, nil, func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	server := got["server"].(map[string]any)
	if server["token"] != "private" {
		t.Fatalf("secret token was not loaded: %#v", server["token"])
	}
	if server["mode"] != "production" || got["output"].(map[string]any)["color"] != "auto" {
		t.Fatalf("non-credential values in secrets.yml were applied: %#v", got)
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want 2: %v", len(warnings), warnings)
	}
}

func TestSecretsFileLoadsOnlyCredentialDatabaseURLs(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "db:\n  url: 'libsql://operator:secret@db.example.test'\n")
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "db:\n  url: 'libsql://db.example.test'\n")
	defaults := map[string]any{"db": map[string]any{"url": "", "token": ""}}
	var warnings []string
	got, err := LoadFiles(configDir, defaults, nil, func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["db"].(map[string]any)["url"] != "libsql://operator:secret@db.example.test" {
		t.Fatalf("non-credential URL from secrets.yml replaced the credential URL: %#v", got)
	}
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want one for the non-credential URL: %v", len(warnings), warnings)
	}
}

func writeConfigFile(t *testing.T, filePath, contents string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
