package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteConfigValuePreservesOtherSettingsAndComments(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "server.yml")
	contents := "# File header\nserver:\n  # Port explanation\n  port: 64000\nweb:\n  cors: '*'\n"
	if err := os.WriteFile(filePath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigValue(filePath, "server.port", 64580, ""); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"# File header", "# Port explanation", "port: 64580", "cors: '*'"} {
		if !strings.Contains(string(updated), expected) {
			t.Errorf("updated configuration is missing %q:\n%s", expected, updated)
		}
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("configuration file mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWriteConfigValuesAppliesAtomicallyAndPreservesUnrelatedSettings(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "cli.yml")
	contents := "tui:\n  # Theme choice\n  theme: dark\ndefaults:\n  lang: auto\nprovider:\n  model: sample\n"
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigValues(filePath, map[string]any{"tui.theme": "light", "defaults.lang": "fr"}, ""); err != nil {
		t.Fatal(err)
	}
	updated, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"# Theme choice", "theme: light", "lang: fr", "model: sample"} {
		if !strings.Contains(string(updated), expected) {
			t.Errorf("updated CLI config is missing %q:\n%s", expected, updated)
		}
	}
}

func TestWriteConfigValueCreatesNestedSetting(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "server.yml")
	header := "# Base configuration. Drop-ins override it."
	if err := WriteConfigValue(filePath, "server.address", "[::]", header); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "# Base configuration. Drop-ins override it.\nserver:\n  address: '[::]'\n" {
		t.Fatalf("created configuration = %q", contents)
	}
}

func TestWriteConfigValueRejectsNonMappingParentWithoutChangingFile(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "server.yml")
	contents := []byte("server: production\n")
	if err := os.WriteFile(filePath, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigValue(filePath, "server.port", 64580, ""); err == nil {
		t.Fatal("WriteConfigValue accepted a scalar parent")
	}
	got, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(contents) {
		t.Fatalf("failed update changed file to %q", got)
	}
}

func TestWriteConfigValueRejectsSymlinkTarget(t *testing.T) {
	directory := t.TempDir()
	target := filepath.Join(directory, "target.yml")
	link := filepath.Join(directory, "server.yml")
	contents := []byte("server:\n  port: 64000\n")
	if err := os.WriteFile(target, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlink on this platform: %v", err)
	}
	if err := WriteConfigValue(link, "server.port", 64580, ""); err == nil {
		t.Fatal("WriteConfigValue accepted a symlink target")
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(contents) {
		t.Fatalf("symlink write changed target to %q", got)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("WriteConfigValue replaced the symlink")
	}
}

func TestWriteEffectiveConfigValueUsesWinningFile(t *testing.T) {
	configDir := t.TempDir()
	dropInPath := filepath.Join(configDir, "server.d", "10-web.yml")
	if err := os.MkdirAll(filepath.Dir(dropInPath), 0o700); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(basePath, []byte("web:\n  cors: '*'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropInPath, []byte("web:\n  cors: https://old.example.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteEffectiveConfigValue(configDir, "web.cors", "https://new.example.test", ConfigSource{Kind: "file", Name: dropInPath}); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "cors: '*'") {
		t.Fatalf("base setting changed: %s", base)
	}
	dropIn, err := os.ReadFile(dropInPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dropIn), "https://new.example.test") {
		t.Fatalf("winning drop-in was not updated: %s", dropIn)
	}
}

func TestWriteEffectiveConfigValueCreatesDefaultAndRejectsOverrides(t *testing.T) {
	configDir := t.TempDir()
	if err := WriteEffectiveConfigValue(configDir, "server.address", "127.0.0.1", ConfigSource{Kind: "default"}); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md.") {
		t.Fatalf("new server.yml lacks its required header: %s", contents)
	}
	for _, source := range []ConfigSource{{Kind: "environment"}, {Kind: "flag"}} {
		if err := WriteEffectiveConfigValue(configDir, "server.address", "::1", source); err == nil {
			t.Errorf("WriteEffectiveConfigValue accepted read-only source %q", source.Kind)
		}
	}
}

func TestWriteEffectiveConfigValueNamesUnwritableSource(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.MkdirAll(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		source ConfigSource
	}{
		{name: "file source", source: ConfigSource{Kind: "file", Name: dropInDir}},
		{name: "default source", source: ConfigSource{Kind: "default"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.source.Kind == "default" {
				if err := os.Mkdir(filepath.Join(configDir, "server.yml"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			err := WriteEffectiveConfigValue(configDir, "web.cors", "https://new.example.com", test.source)
			if err == nil {
				t.Fatal("WriteEffectiveConfigValue accepted a directory as the source file")
			}
			wantPath := test.source.Name
			if test.source.Kind == "default" {
				wantPath = filepath.Join(configDir, "server.yml")
			}
			if !strings.Contains(err.Error(), wantPath) {
				t.Fatalf("write error %q does not name source file %q", err, wantPath)
			}
		})
	}
}

func TestWriteEffectiveConfigValueValidatesSchemaValues(t *testing.T) {
	configDir := t.TempDir()
	if err := WriteEffectiveConfigValue(configDir, "web.hsts.preload", "affirmative", ConfigSource{Kind: "default"}); err != nil {
		t.Fatalf("WriteEffectiveConfigValue rejected a valid boolean spelling: %v", err)
	}
	if err := WriteEffectiveConfigValue(configDir, "web.hsts.preload", "perhaps", ConfigSource{Kind: "default"}); err == nil {
		t.Fatal("WriteEffectiveConfigValue accepted an invalid boolean")
	}
	if err := WriteEffectiveConfigValue(configDir, "web.hsts.unknown", true, ConfigSource{Kind: "default"}); err == nil {
		t.Fatal("WriteEffectiveConfigValue accepted an unknown key")
	}
}

func TestWriteEffectiveConfigValueAcceptsUpdateDeferDurations(t *testing.T) {
	configDir := t.TempDir()
	if err := WriteEffectiveConfigValue(configDir, "update.defer", "30d", ConfigSource{Kind: "default"}); err != nil {
		t.Fatalf("WriteEffectiveConfigValue rejected duration-form update.defer: %v", err)
	}
	if err := WriteEffectiveConfigValue(configDir, "update.defer", "366d", ConfigSource{Kind: "default"}); err == nil {
		t.Fatal("WriteEffectiveConfigValue accepted update.defer beyond 365 days")
	}
}

func TestWriteEffectiveConfigValueRejectsRecordedSpecVersion(t *testing.T) {
	configDir := t.TempDir()
	if err := WriteEffectiveConfigValue(configDir, "server.spec_version", "202701010200", ConfigSource{Kind: "default"}); err == nil {
		t.Fatal("recorded specification version was accepted as an editable setting")
	}
}

func TestWriteEffectiveConfigValuePersistsEmptyBlocklistSources(t *testing.T) {
	configDir := t.TempDir()
	if err := WriteEffectiveConfigValue(configDir, "security.blocklists.sources", []any{}, ConfigSource{Kind: "default"}); err != nil {
		t.Fatalf("WriteEffectiveConfigValue rejected an empty blocklist source list: %v", err)
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "sources: []") {
		t.Fatalf("empty blocklist source list was not persisted:\n%s", contents)
	}
}

func TestWriteEffectiveConfigValueMovesCredentialsToSecrets(t *testing.T) {
	configDir := t.TempDir()
	basePath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(basePath, []byte("server:\n  # retained setting\n  mode: production\n  operator_token: old-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteEffectiveConfigValue(configDir, "server.operator_token", "adm_new-secret", ConfigSource{Kind: "file", Name: basePath}); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(basePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(base), "old-secret") || strings.Contains(string(base), "adm_new-secret") || !strings.Contains(string(base), "# retained setting") {
		t.Fatalf("credential update did not remove only the old value: %s", base)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secrets), "adm_new-secret") {
		t.Fatalf("secrets.yml does not contain the updated credential: %s", secrets)
	}
}

func TestWriteConfigAllowsOnlyRequiredFiveLevelSMTPModeKey(t *testing.T) {
	configDir := t.TempDir()
	if err := WriteConfigValue(filepath.Join(configDir, "server.yml"), "notify.email.smtp.tls.mode", "starttls", ""); err != nil {
		t.Fatalf("required SMTP TLS mode key was rejected: %v", err)
	}
	if err := WriteConfigValue(filepath.Join(configDir, "server.yml"), "notify.email.smtp.extra.mode", "starttls", ""); err == nil {
		t.Fatal("unlisted five-level configuration key was accepted")
	}
}
