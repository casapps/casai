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

func TestLoadFilesMigratesLegacyServerFile(t *testing.T) {
	configDir := t.TempDir()
	legacy := filepath.Join(configDir, "server.yaml")
	writeConfigFile(t, legacy, "server:\n  port: 64569\n")
	got, err := LoadFiles(configDir, map[string]any{"server": map[string]any{"port": 64000}}, nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["port"] != 64569 {
		t.Fatalf("merged server port = %#v, want legacy value", got["server"].(map[string]any)["port"])
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy file remains after migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); err != nil {
		t.Fatalf("migrated server.yml missing: %v", err)
	}
}

func TestLoadEffectiveWithSourcesReadOnlyDoesNotMigrateLegacyPaths(t *testing.T) {
	configDir := t.TempDir()
	legacyServer := filepath.Join(configDir, "server.yaml")
	legacyDropIn := filepath.Join(configDir, "yaml.d", "10-override.yml")
	writeConfigFile(t, legacyServer, "server:\n  port: 64569\n")
	if err := os.MkdirAll(filepath.Dir(legacyDropIn), 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, legacyDropIn, "server:\n  port: 64570\n")
	values, sources, err := LoadEffectiveWithSourcesReadOnly(configDir, map[string]any{"server": map[string]any{"port": 64000}}, nil, nil, nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got := values["server"].(map[string]any)["port"]; got != 64570 {
		t.Fatalf("effective port = %#v, want legacy drop-in value", got)
	}
	if sources["server.port"].Name != legacyDropIn {
		t.Fatalf("winning source = %#v, want %q", sources["server.port"], legacyDropIn)
	}
	for _, path := range []string{legacyServer, legacyDropIn} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("read-only load changed legacy path %q: %v", path, err)
		}
	}
	for _, path := range []string{filepath.Join(configDir, "server.yml"), filepath.Join(configDir, "server.d")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("read-only load created migrated path %q: %v", path, err)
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

func TestLoadFilesPrefersServerYMLWhenLegacyFileAlsoExists(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yaml"), "server:\n  port: 64569\n")
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64570\n")
	var warnings []string
	got, err := LoadFiles(configDir, map[string]any{"server": map[string]any{"port": 64000}}, nil, func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["port"] != 64570 {
		t.Fatalf("merged server port = %#v, want server.yml value", got["server"].(map[string]any)["port"])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "server.yaml") {
		t.Fatalf("warnings = %#v, want one server.yaml warning", warnings)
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

func TestLoadFilesMigratesLegacyDropInDirectory(t *testing.T) {
	configDir := t.TempDir()
	legacyDir := filepath.Join(configDir, "yaml.d")
	if err := os.Mkdir(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfigFile(t, filepath.Join(legacyDir, "10-port.yml"), "server:\n  port: 64567\n")
	got, err := LoadFiles(configDir, map[string]any{"server": map[string]any{"port": 64000}}, nil, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["port"] != 64567 {
		t.Fatalf("merged server port = %#v, want legacy drop-in value", got["server"].(map[string]any)["port"])
	}
	if _, err := os.Stat(filepath.Join(configDir, "yaml.d")); !os.IsNotExist(err) {
		t.Fatalf("legacy directory remains after successful migration: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.d", "10-port.yml")); err != nil {
		t.Fatalf("migrated drop-in missing: %v", err)
	}
}

func TestLoadFilesPrefersCurrentDropInsAndWarnsAboutLegacyDirectory(t *testing.T) {
	configDir := t.TempDir()
	for name, contents := range map[string]string{
		"server.d/10-port.yml": "server:\n  port: 64567\n",
		"yaml.d/10-port.yml":   "server:\n  port: 64568\n",
	} {
		path := filepath.Join(configDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		writeConfigFile(t, path, contents)
	}
	var warnings []string
	got, err := LoadFiles(configDir, map[string]any{"server": map[string]any{"port": 64000}}, nil, func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if got["server"].(map[string]any)["port"] != 64567 {
		t.Fatalf("merged server port = %#v, want server.d value", got["server"].(map[string]any)["port"])
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "yaml.d") {
		t.Fatalf("warnings = %#v, want one legacy-directory warning", warnings)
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
	if len(warnings) != 1 {
		t.Fatalf("invalid file value warnings = %#v, want one", warnings)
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
	writeConfigFile(t, secretsPath, "server:\n  token: saved-secret\n")
	defaults := map[string]any{
		"server": map[string]any{"mode": "production", "port": "{random}", "token": "", "address": "[::]"},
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
	if valueAtPath(values, "server.mode") != "production" || valueAtPath(values, "server.port") != "64003" || valueAtPath(values, "server.token") != "saved-secret" || valueAtPath(values, "web.cors") != "https://drop-in.example.test" {
		t.Fatalf("effective values = %#v", values)
	}
	wants := map[string]ConfigSource{
		"server.mode":    {Kind: "flag"},
		"server.port":    {Kind: "environment"},
		"server.token":   {Kind: "secrets", Name: secretsPath},
		"server.address": {Kind: "default"},
		"web.cors":       {Kind: "file", Name: dropInPath},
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

func TestLoadFilesUsesCompleteSchemaAndIgnoresInvalidEnumsAndRanges(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "server:\n  mode: fast\ncompression:\n  level: 10\nbackup:\n  retention:\n    max_backups: 366\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	if valueAtPath(got, "server.mode") != "production" || valueAtPath(got, "compression.level") != 5 || valueAtPath(got, "backup.retention.max_backups") != 1 {
		t.Fatalf("invalid settings replaced their defaults: %#v", got)
	}
	if len(warnings) != 3 {
		t.Fatalf("got %d warnings, want 3: %v", len(warnings), warnings)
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
	if len(warnings) != 3 {
		t.Fatalf("got %d warnings, want 3: %v", len(warnings), warnings)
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

func TestLoadFilesRejectsConfiguredNumericAndDurationOutOfRange(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yml"), "url_detection:\n  min_samples: 0\n  sample_window: 30s\nnotify:\n  email:\n    ssl_expiring_days: 2\n")
	var warnings []string
	got, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), func(message string) {
		warnings = append(warnings, message)
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"url_detection.min_samples":      3,
		"url_detection.sample_window":    "5m",
		"notify.email.ssl_expiring_days": 7,
	} {
		if valueAtPath(got, key) != want {
			t.Errorf("%s = %#v, want %#v", key, valueAtPath(got, key), want)
		}
	}
	if len(warnings) != 3 {
		t.Fatalf("got %d warnings, want 3: %v", len(warnings), warnings)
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
