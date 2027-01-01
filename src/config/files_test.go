package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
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

func TestSecurityReportRetentionUsesSharedDurationUnits(t *testing.T) {
	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{"365d", 365 * 24 * time.Hour},
		{"1y", 365 * 24 * time.Hour},
		{"12mo", 360 * 24 * time.Hour},
	} {
		got, err := ParseDuration(test.value, 24*time.Hour)
		if err != nil || got != test.want {
			t.Errorf("ParseDuration(%q) = %s, %v; want %s", test.value, got, err, test.want)
		}
	}
	if !validateConfigSetting("security.reports.retention", "365d") || !validateConfigSetting("security.reports.retention", 365) {
		t.Fatal("valid security report retention values were rejected")
	}
	for _, value := range []any{"0d", "forever", -1, true} {
		if validateConfigSetting("security.reports.retention", value) {
			t.Errorf("invalid security report retention %#v was accepted", value)
		}
	}
}

func TestLoadEffectiveWithSourcesReadOnlyDoesNotChangeFilePermissions(t *testing.T) {
	configDir := t.TempDir()
	serverFile := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverFile, []byte("server:\n  port: 64572\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadEffectiveWithSourcesReadOnly(configDir, map[string]any{"server": map[string]any{"port": 64000}}, nil, nil, nil, func(string) {}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(serverFile)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("read-only config load changed permissions to %o", info.Mode().Perm())
	}
}

func TestExpandEnvironmentReferencesRecursively(t *testing.T) {
	values := map[string]any{
		"url":  "https://${HOST}/db?token=${TOKEN}",
		"list": []any{"${MISSING:-fallback}", "prefix-${EMPTY:-value}"},
	}
	lookup := func(name string) (string, bool) {
		values := map[string]string{"HOST": "db.example.test", "TOKEN": "secret", "EMPTY": ""}
		value, ok := values[name]
		return value, ok
	}
	got := expandEnvironmentReferences(values, lookup).(map[string]any)
	if got["url"] != "https://db.example.test/db?token=secret" {
		t.Fatalf("expanded url = %#v", got["url"])
	}
	wantList := []any{"fallback", "prefix-value"}
	if !reflect.DeepEqual(got["list"], wantList) {
		t.Fatalf("expanded list = %#v, want %#v", got["list"], wantList)
	}
}

func TestLoadFilesExpandsReferencesBeforeValidation(t *testing.T) {
	t.Setenv("CASAI_TEST_BIND_ADDRESS", "127.0.0.1")
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  address: ${CASAI_TEST_BIND_ADDRESS}\n")
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	address := got["server"].(map[string]any)["address"]
	if address != "127.0.0.1" {
		t.Fatalf("loaded server.address = %#v, want expanded value", address)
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
	malformedPath := filepath.Join(dropInDir, "10-bad.yml")
	malformedContents := "server: [invalid\n"
	writeConfigFile(t, malformedPath, malformedContents)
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
	contents, err := os.ReadFile(malformedPath)
	if err != nil || string(contents) != malformedContents {
		t.Fatalf("malformed file changed: %q, err=%v", contents, err)
	}
	if _, err := os.Stat(malformedPath + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("malformed file received a cleanup backup: %v", err)
	}
}

func TestLoadFilesIgnoresUnknownKeysFromReadOnlySymlinkedDropIn(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "read-only-source.yml")
	original := "server:\n  mode: development\n  unknown: true\n"
	writeConfigFile(t, target, original)
	if err := os.Symlink(target, filepath.Join(dropInDir, "10-linked.yml")); err != nil {
		t.Skipf("file symlinks are unavailable: %v", err)
	}
	var warnings []string
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) { warnings = append(warnings, message) })
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(values, "server.mode") != "development" || len(warnings) != 0 {
		t.Fatalf("effective mode=%#v warnings=%v", valueAtPath(values, "server.mode"), warnings)
	}
	contents, err := os.ReadFile(target)
	if err != nil || string(contents) != original {
		t.Fatalf("read-only source changed: %q, err=%v", contents, err)
	}
	if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("read-only source received a cleanup backup: %v", err)
	}
}

func TestLoadFilesWithSourcesStrictRejectsMalformedFileWithoutPartialValues(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64500\n")
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(dropInDir, "10-bad.yml"), "server: [invalid\n")
	values, sources, err := LoadFilesWithSourcesStrict(configDir, map[string]any{
		"server": map[string]any{"port": 64000},
	}, nil, func(string) {})
	if err == nil {
		t.Fatal("strict reload accepted malformed YAML")
	}
	if values != nil || sources != nil {
		t.Fatalf("strict reload returned a partial snapshot: values=%#v sources=%#v", values, sources)
	}
}

func TestLoadFilesWithSourcesStrictRejectsWrongContainerType(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server: invalid\n")
	values, sources, err := LoadFilesWithSourcesStrict(configDir, map[string]any{
		"server": map[string]any{"port": 64000},
	}, nil, func(string) {})
	if err == nil {
		t.Fatal("strict reload accepted a scalar where a configuration mapping is required")
	}
	if values != nil || sources != nil {
		t.Fatalf("strict reload returned a partial snapshot: values=%#v sources=%#v", values, sources)
	}
}

func TestLoadFilesWithSourcesStrictRejectsPermissionInvalidPath(t *testing.T) {
	configDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(configDir, "server.yml"), 0o700); err != nil {
		t.Fatal(err)
	}
	values, sources, err := LoadFilesWithSourcesStrict(configDir, map[string]any{
		"server": map[string]any{"port": 64000},
	}, nil, func(string) {})
	if err == nil {
		t.Fatal("strict reload accepted a directory at the server.yml path")
	}
	if values != nil || sources != nil {
		t.Fatalf("strict reload returned a partial snapshot: values=%#v sources=%#v", values, sources)
	}
}

func TestLoadEffectiveWithSourcesStrictFallsThroughInvalidValueAndReappliesOverlays(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 0\n")
	var warnings []string
	values, sources, err := LoadEffectiveWithSourcesStrict(configDir,
		map[string]any{"server": map[string]any{"port": 64000}}, nil,
		map[string]any{"server": map[string]any{"port": 64001}},
		map[string]any{"server": map[string]any{"port": 64002}},
		func(message string) { warnings = append(warnings, message) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := values["server"].(map[string]any)["port"]; got != 64002 {
		t.Fatalf("effective port = %#v, want flag overlay", got)
	}
	if got := sources["server.port"].Kind; got != "flag" {
		t.Fatalf("effective source kind = %q, want flag", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("shadowed invalid file value warnings = %#v, want none", warnings)
	}
}

func TestLoadEffectiveWithSourcesInvalidEnvironmentDoesNotShadowFileWarnings(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64003\n")
	var warnings []string
	values, sources, err := LoadEffectiveWithSourcesStrict(configDir,
		map[string]any{"server": map[string]any{"port": 64000}}, nil,
		map[string]any{"server": map[string]any{"port": 0}}, nil,
		func(message string) { warnings = append(warnings, message) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := values["server"].(map[string]any)["port"]; got != 64003 {
		t.Fatalf("effective port = %#v, want file value", got)
	}
	if got := sources["server.port"].Kind; got != "file" {
		t.Fatalf("effective source kind = %q, want file", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "environment") {
		t.Fatalf("invalid environment warnings = %#v, want one environment warning", warnings)
	}
}

func TestLoadEffectiveWithSourcesEmptyEnvironmentDoesNotShadowFileWarnings(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 0\n")
	var warnings []string
	_, _, err := LoadEffectiveWithSourcesStrict(configDir,
		map[string]any{"server": map[string]any{"port": 64000}}, nil,
		map[string]any{"server": map[string]any{"port": ""}}, nil,
		func(message string) { warnings = append(warnings, message) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "server.yml") {
		t.Fatalf("empty environment warnings = %#v, want one file warning", warnings)
	}
}

func TestLoadEffectiveWithSourcesDoesNotSuppressSecretsPolicyWarnings(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "web:\n  enabled: true\n")
	var warnings []string
	values, _, err := LoadEffectiveWithSourcesStrict(configDir,
		map[string]any{"web": map[string]any{"enabled": true}}, nil,
		map[string]any{"web": map[string]any{"enabled": false}}, nil,
		func(message string) { warnings = append(warnings, message) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := values["web"].(map[string]any)["enabled"]; got != false {
		t.Fatalf("effective web.enabled = %#v, want environment override", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "non-credential setting in") {
		t.Fatalf("secrets policy warnings = %#v, want the non-credential warning", warnings)
	}
}

func TestLoadEffectiveWithSourcesStrictInvalidUnshadowedValueFallsBack(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 0\n")
	var warnings []string
	values, sources, err := LoadEffectiveWithSourcesStrict(configDir,
		map[string]any{"server": map[string]any{"port": 64000}}, nil, nil, nil,
		func(message string) { warnings = append(warnings, message) },
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := values["server"].(map[string]any)["port"]; got != 64000 {
		t.Fatalf("effective port = %#v, want lower default", got)
	}
	if got := sources["server.port"].Kind; got != "default" {
		t.Fatalf("effective source kind = %q, want default", got)
	}
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want one invalid-value warning: %#v", len(warnings), warnings)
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

func TestLoadEffectiveWithSourcesReportsWinningLayer(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	basePath := filepath.Join(configDir, "server.yml")
	dropInPath := filepath.Join(dropInDir, "10-overrides.yml")
	secretsPath := filepath.Join(configDir, "secrets.yml")
	writeConfigFile(t, basePath, "server:\n  mode: development\n  port: 64001\n")
	writeConfigFile(t, dropInPath, "server:\n  mode: debug\n  port: 64002\nweb:\n  cors: https://drop-in.example.test\n")
	writeConfigFile(t, secretsPath, "server:\n  operator_token: saved-secret\n")
	defaults := map[string]any{
		"server": map[string]any{"mode": "production", "port": "{random}", "operator_token": "", "address": "[::]"},
		"web":    map[string]any{"cors": "*"},
	}
	values, sources, err := LoadEffectiveWithSources(
		configDir,
		defaults,
		ExplicitEmptyKeys(),
		map[string]any{"server": map[string]any{"port": "64003"}},
		map[string]any{"server": map[string]any{"mode": "production"}},
		func(string) {},
	)
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(values, "server.mode") != "production" || valueAtPath(values, "server.port") != "64003" || valueAtPath(values, "server.operator_token") != "saved-secret" || valueAtPath(values, "web.cors") != "https://drop-in.example.test" {
		t.Fatalf("effective values = %#v", values)
	}
	wants := map[string]ConfigSource{
		"server.mode":           {Kind: "flag"},
		"server.port":           {Kind: "environment"},
		"server.operator_token": {Kind: "secrets", Name: secretsPath},
		"server.address":        {Kind: "default"},
		"web.cors":              {Kind: "file", Name: dropInPath},
	}
	for key, want := range wants {
		if got := sources[key]; got != want {
			t.Errorf("source for %s = %#v, want %#v", key, got, want)
		}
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
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want one invalid known-value warning: %v", len(warnings), warnings)
	}
	for _, part := range []string{filePath, ":2", "server.port"} {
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
	updated, err := os.ReadFile(filePath)
	if err != nil || strings.Contains(string(updated), "unknown:") {
		t.Fatalf("unknown key remains in source: %s, err=%v", updated, err)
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

func TestLoadFilesUsesCompleteSchemaAndIgnoresInvalidEnumsAndRanges(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  mode: fast\n  obsolete: true\nunrecognized_group:\n  value: ignored\nbackup:\n  retention:\n    daily: 366\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(got, "server.mode") != "production" || valueAtPath(got, "backup.retention.daily") != 1 {
		t.Fatalf("invalid settings replaced their defaults: %#v", got)
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want 2 for invalid known values: %v", len(warnings), warnings)
	}
	updated, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), "unrecognized_group:") || strings.Contains(string(updated), "obsolete:") {
		t.Fatalf("unknown keys remain in server.yml: %s", updated)
	}
}

func TestLoadFilesRemovesUnknownKeysWithBackupAndKeepsComments(t *testing.T) {
	configDir := t.TempDir()
	filePath := filepath.Join(configDir, "server.yml")
	original := "# kept header\nserver:\n  # kept setting comment\n  mode: production\n  obsolete: true # removed key comment\n"
	writeConfigFile(t, filePath, original)
	var warnings []string
	if _, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) { warnings = append(warnings, message) }); err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unknown setting emitted a warning: %v", warnings)
	}
	updated, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), "obsolete:") || !strings.Contains(string(updated), "kept header") || !strings.Contains(string(updated), "kept setting comment") || !strings.Contains(string(updated), "removed key comment") {
		t.Fatalf("unknown-key cleanup did not preserve required content/comments: %s", updated)
	}
	backup, err := os.ReadFile(filePath + ".bak")
	if err != nil || string(backup) != original {
		t.Fatalf("backup = %q, err=%v; want byte-for-byte original", backup, err)
	}
	if info, err := os.Stat(filePath + ".bak"); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %v, err=%v; want 0600", info, err)
	}
}

func TestLoadFilesValidatesDynamicBrandingAndExplicitEmptyBody(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "branding:\n  content:\n    about:\n      body: previous\nweb:\n  cors: '*'\n")
	writeConfigFile(t, filepath.Join(dropInDir, "10-branding.yml"), "branding:\n  content:\n    about:\n      body: ''\n    header:\n      format: md\n    unknown:\n      body: ignored\nweb:\n  cors: [https://example.test, 7]\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(got, "branding.content.about.body") != "" {
		t.Fatalf("empty dynamic body did not override the lower layer: %#v", valueAtPath(got, "branding.content.about.body"))
	}
	if valueAtPath(got, "web.cors") != "*" {
		t.Fatalf("invalid CORS list replaced the default: %#v", valueAtPath(got, "web.cors"))
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want 2 for invalid known values: %v", len(warnings), warnings)
	}
	cleaned, err := os.ReadFile(filepath.Join(dropInDir, "10-branding.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cleaned), "unknown:") {
		t.Fatalf("unknown branding key remains in drop-in: %s", cleaned)
	}
}

func TestLoadFilesIgnoresDuplicateScalarSetting(t *testing.T) {
	configDir := t.TempDir()
	filePath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, filePath, "server:\n  mode: development\n  mode: debug\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(got, "server.mode") != "production" {
		t.Fatalf("duplicate setting replaced its default: %#v", valueAtPath(got, "server.mode"))
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "server.mode") || !strings.Contains(warnings[0], "duplicate setting") {
		t.Fatalf("warnings = %v, want one duplicate-setting warning", warnings)
	}
}

func TestLoadFilesSkipsInvalidAllowlistEntries(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "security:\n  allowlist:\n    - cidr: 192.0.2.0/24\n    - cidr: invalid\n    - 2001:db8::1\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, ok := valueAtPath(got, "security.allowlist").([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("security.allowlist = %#v, want two valid entries", valueAtPath(got, "security.allowlist"))
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "invalid allowlist entry") {
		t.Fatalf("warnings = %v, want one invalid-entry warning", warnings)
	}
}

func TestLoadFilesAcceptsConfiguredBlockedIPDescriptionsAndSkipsInvalidEntries(t *testing.T) {
	configDirectory := t.TempDir()
	writeConfigFile(t, filepath.Join(configDirectory, "server.yml"), "security:\n  ip_block:\n    addresses:\n      - cidr: 198.51.100.0/24\n        description: Scraper network\n      - cidr: invalid\n      - 2001:db8::1\n")
	var warnings []string
	values, err := LoadFiles(configDirectory, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	entries, ok := valueAtPath(values, "security.ip_block.addresses").([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("security.ip_block.addresses = %#v, want the valid CIDR object and address", valueAtPath(values, "security.ip_block.addresses"))
	}
	entry, ok := entries[0].(map[string]any)
	if !ok || entry["cidr"] != "198.51.100.0/24" || entry["description"] != "Scraper network" {
		t.Fatalf("configured blocked-IP entry = %#v", entries[0])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "invalid blocked IP entry") {
		t.Fatalf("warnings = %v, want one warning for the invalid entry", warnings)
	}
}

func TestLoadFilesValidatesComplianceStandards(t *testing.T) {
	configDirectory := t.TempDir()
	writeConfigFile(t, filepath.Join(configDirectory, "server.yml"), "compliance:\n  standards: [gdpr, soc2]\n")
	values, err := LoadFiles(configDirectory, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		t.Fatal(err)
	}
	standards, ok := valueAtPath(values, "compliance.standards").([]any)
	if !ok || len(standards) != 2 || standards[0] != "gdpr" || standards[1] != "soc2" {
		t.Fatalf("compliance.standards = %#v, want [gdpr soc2]", valueAtPath(values, "compliance.standards"))
	}

	writeConfigFile(t, filepath.Join(configDirectory, "server.yml"), "compliance:\n  standards: [gdpr, unknown]\n")
	warnings := make([]string, 0, 1)
	values, err = LoadFiles(configDirectory, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	standards, ok = valueAtPath(values, "compliance.standards").([]any)
	if !ok || len(standards) != 0 || len(warnings) != 1 {
		t.Fatalf("invalid compliance standards = %#v, warnings = %v", standards, warnings)
	}
}

func TestLoadFilesValidatesNotificationEvents(t *testing.T) {
	configDirectory := t.TempDir()
	writeConfigFile(t, filepath.Join(configDirectory, "server.yml"), "notify:\n  email:\n    events: [startup, backup_failed]\n")
	values, err := LoadFiles(configDirectory, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		t.Fatal(err)
	}
	events, ok := valueAtPath(values, "notify.email.events").([]any)
	if !ok || len(events) != 2 || events[0] != "startup" || events[1] != "backup_failed" {
		t.Fatalf("notify.email.events = %#v, want [startup backup_failed]", valueAtPath(values, "notify.email.events"))
	}

	writeConfigFile(t, filepath.Join(configDirectory, "server.yml"), "notify:\n  email:\n    events: [startup, unknown]\n")
	warnings := make([]string, 0, 1)
	values, err = LoadFiles(configDirectory, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	events, ok = valueAtPath(values, "notify.email.events").([]any)
	if !ok || len(events) != 10 || len(warnings) != 1 {
		t.Fatalf("invalid notification events = %#v, warnings = %v", events, warnings)
	}
}

func TestLoadFilesRejectsConfiguredNumericAndDurationOutOfRange(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "url_detection:\n  min_samples: 0\n  sample_window: 30s\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"url_detection.min_samples":   3,
		"url_detection.sample_window": "5m",
	} {
		if valueAtPath(got, key) != want {
			t.Errorf("%s = %#v, want %#v", key, valueAtPath(got, key), want)
		}
	}
	if len(warnings) != 2 {
		t.Fatalf("got %d warnings, want 2: %v", len(warnings), warnings)
	}
}

func TestUpdateDeferAcceptsBoundedDurationValues(t *testing.T) {
	configDir := t.TempDir()
	filePath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, filePath, "update:\n  defer: 365\n  unknown_setting: 30\n")
	var warnings []string
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(values, "update.defer") != 365 {
		t.Fatalf("update.defer = %#v, want maximum bare duration value 365 days", valueAtPath(values, "update.defer"))
	}
	if valueAtPath(values, "update.unknown_setting") != nil {
		t.Fatalf("unknown update setting was retained: %#v", valueAtPath(values, "update.unknown_setting"))
	}
	if len(warnings) != 0 {
		t.Fatalf("unknown-key cleanup emitted warnings: %v", warnings)
	}

	durationDir := t.TempDir()
	writeConfigFile(t, filepath.Join(durationDir, "server.yml"), "update:\n  defer: 30d\n")
	durationValues, err := LoadFiles(durationDir, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(durationValues, "update.defer") != "30d" {
		t.Fatalf("duration-form update.defer = %#v, want 30d", valueAtPath(durationValues, "update.defer"))
	}
	updated, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(updated), "unknown_setting") {
		t.Fatalf("unknown update setting remains in config: %s", updated)
	}

	for _, test := range []struct {
		value string
		want  time.Duration
	}{
		{value: "30d", want: 30 * 24 * time.Hour},
		{value: "12h", want: 12 * time.Hour},
		{value: "0", want: 0},
	} {
		parsed, err := ParseBoundedDuration(test.value, 24*time.Hour, 365*24*time.Hour)
		if err != nil || parsed != test.want {
			t.Errorf("ParseBoundedDuration(%q) = %s, %v; want %s", test.value, parsed, err, test.want)
		}
	}
	for _, invalid := range []string{"366", "366d", "-1", "1.5d"} {
		if _, err := ParseBoundedDuration(invalid, 24*time.Hour, 365*24*time.Hour); err == nil {
			t.Errorf("ParseBoundedDuration(%q) succeeded beyond the 365-day limit", invalid)
		}
	}
}

func TestLoadFilesMergesRepeatedMapsAndRejectsRepeatedScalars(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64010\nserver:\n  port: 64011\n  address: '[::1]'\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(got, "server.port") != "{random}" || valueAtPath(got, "server.address") != "[::1]" {
		t.Fatalf("repeated mappings or scalar handling failed: %#v", got["server"])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "server.port") {
		t.Fatalf("warnings = %v, want one duplicate scalar warning", warnings)
	}
}

func TestLoadFilesRemovesUnknownConfigurationKeys(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "notify:\n  email:\n    unknown_setting: stale.example.test\nmetrics:\n  enabled: false\n")
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got := configValueAtPath(values, "notify.email.unknown_setting"); got != nil {
		t.Fatalf("unknown email setting = %#v, want absent", got)
	}
	if got := configValueAtPath(values, "metric.enabled"); got != true {
		t.Fatalf("canonical metrics enabled = %#v, want default true", got)
	}
}

func TestLoadFilesLeavesDNSCredentialInConfiguredFile(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, serverPath, "ssl:\n  letsencrypt:\n    dns:\n      credentials:\n        CF_DNS_API_TOKEN: dns-secret\n")
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := configValueAtPath(values, "ssl.letsencrypt.dns.credentials.CF_DNS_API_TOKEN"); got != "dns-secret" {
		t.Fatalf("DNS credential = %#v", got)
	}
	serverContents, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serverContents), "dns-secret") {
		t.Fatal("generic config loading changed the configured DNS credential")
	}
	if _, err := os.Lstat(filepath.Join(configDir, "secrets.yml")); !os.IsNotExist(err) {
		t.Fatalf("generic config loading created secrets.yml for plaintext DNS credential: %v", err)
	}
}

func configValueAtPath(values map[string]any, dotted string) any {
	var current any = values
	for _, segment := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = mapping[segment]
	}
	return current
}

func TestLoadFilesDecodesAndMergesDeepNestedMappings(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "db:\n  pool:\n    max_open: 10\n    max_idle: 2\n")
	writeConfigFile(t, filepath.Join(dropInDir, "10-db.yml"), "db:\n  pool:\n    max_idle: 3\n")

	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(got, "db.pool.max_open") != 10 || valueAtPath(got, "db.pool.max_idle") != 3 {
		t.Fatalf("db.pool settings = %#v, want max_open=10 and max_idle=3", valueAtPath(got, "db.pool"))
	}
}

func writeConfigFile(t *testing.T, filePath, contents string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
