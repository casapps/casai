package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDefaultCLIConfigIsCreatedPrivately(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "config", "casapps", "casai")
	paths := CLIPaths{ConfigDir: configDir, ConfigFile: filepath.Join(configDir, "cli.yml")}
	loaded, err := LoadCLIConfig(paths, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if loaded.String("display.mode") != "auto" || loaded.String("output.format") != "table" || loaded.String("terminal.color") != "auto" || loaded.String("terminal.pager") != "auto" || loaded.String("tui.theme") != "dark" || loaded.String("provider.type") != "openai-compatible" || loaded.String("provider.timeout") != "2m" {
		t.Fatalf("default CLI values are incomplete: %#v", loaded.values)
	}
	if loaded.Value("terminal.emoji") != nil {
		t.Fatalf("terminal.emoji default = %#v, want unset", loaded.Value("terminal.emoji"))
	}
	dirInfo, err := os.Stat(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("config directory mode = %o, want 700", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Stat(paths.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("config file mode = %o, want 600", fileInfo.Mode().Perm())
	}
	contents, err := os.ReadFile(paths.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(contents)), "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			t.Fatalf("generated CLI setting is active: %q", line)
		}
	}
}

func TestCLIProviderSettingsIgnoreUndeclaredEnvironmentOverrides(t *testing.T) {
	directory := t.TempDir()
	file := filepath.Join(directory, "cli.yml")
	if err := os.WriteFile(file, []byte("provider:\n  type: anthropic-compatible\n  base_url: https://models.example/v1\n  model: config-model\n  timeout: 30s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCLIConfig(CLIPaths{ConfigDir: directory, ConfigFile: file}, func(key string) string {
		switch key {
		case "CASAI_PROVIDER_TYPE":
			return "openai-compatible"
		case "CASAI_PROVIDER_BASE_URL":
			return "https://environment.example/v1"
		case "CASAI_PROVIDER_MODEL":
			return "environment-model"
		case "CASAI_PROVIDER_TIMEOUT":
			return "1m"
		case "CASAI_DEBUG":
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.String("provider.type") != "anthropic-compatible" || loaded.String("provider.base_url") != "https://models.example/v1" || loaded.String("provider.model") != "config-model" || loaded.String("provider.timeout") != "30s" || loaded.Bool("debug") {
		t.Fatalf("provider settings = %#v", loaded.values["provider"])
	}
	if got := loaded.Source("provider.model"); got.Kind != "file" || got.Name != file {
		t.Fatalf("provider.model source = %+v, want user file", got)
	}
	for _, test := range []struct {
		key   string
		value any
	}{
		{key: "provider.type", value: "unknown"},
		{key: "provider.base_url", value: "https://" + "user:password" + "@models.example/v1"},
		{key: "provider.base_url", value: "file:///tmp/model"},
		{key: "provider.model", value: ""},
		{key: "provider.timeout", value: "0s"},
		{key: "provider.timeout", value: "11m"},
	} {
		if _, ok := validateCLISetting(test.key, test.value); ok {
			t.Errorf("validateCLISetting(%q, %#v) accepted invalid value", test.key, test.value)
		}
	}
}

func TestLoadCLIConfigUsesGlobalUserEnvironmentAndFlagPrecedence(t *testing.T) {
	directory := t.TempDir()
	userDir := filepath.Join(directory, "user")
	globalDir := filepath.Join(directory, "global")
	if err := os.MkdirAll(userDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(userDir, "cli.yml")
	globalFile := filepath.Join(globalDir, "casai.yml")
	if err := os.WriteFile(globalFile, []byte("output:\n  format: json\ndisplay:\n  mode: tui\ntui:\n  theme: light\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userFile, []byte("output:\n  format: plain\ndisplay:\n  mode: gui\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := CLIPaths{ConfigDir: userDir, ConfigFile: userFile, GlobalFile: globalFile}
	environment := map[string]string{"CASAI_OUTPUT_COLOR": "off", "DEBUG": "oui"}
	loaded, err := LoadCLIConfig(paths, func(key string) string { return environment[key] })
	if err != nil {
		t.Fatal(err)
	}
	if loaded.String("output.format") != "plain" || loaded.String("terminal.color") != "off" || loaded.String("display.mode") != "gui" || loaded.String("tui.theme") != "light" || !loaded.Bool("debug") {
		t.Fatalf("effective CLI values = %#v", loaded.values)
	}
	if got := loaded.Source("output.format"); got.Kind != "file" || got.Name != userFile {
		t.Fatalf("output.format source = %+v, want user file", got)
	}
	if got := loaded.Source("terminal.color"); got.Kind != "environment" || got.Name != "CASAI_OUTPUT_COLOR" {
		t.Fatalf("terminal.color source = %+v, want the documented environment variable", got)
	}
	if got := loaded.Source("display.mode"); got.Kind != "file" || got.Name != userFile {
		t.Fatalf("display.mode source = %+v, want user file", got)
	}
	if err := ApplyCLIOverrides(&loaded, map[string]any{"output.format": "table", "defaults.lang": "es"}); err != nil {
		t.Fatal(err)
	}
	if loaded.String("output.format") != "table" || loaded.String("defaults.lang") != "es" || loaded.Source("output.format").Kind != "flag" {
		t.Fatalf("flag override was not applied: %#v", loaded.values)
	}
	if err := ApplyCLIOverrides(&loaded, map[string]any{"display.mode": "tui"}); err == nil {
		t.Fatal("ApplyCLIOverrides accepted display.mode, which has no flag")
	}
}

func TestLoadCLIConfigSkipsInvalidValuesAndUnknownKeys(t *testing.T) {
	directory := t.TempDir()
	userFile := filepath.Join(directory, "cli.yml")
	globalFile := filepath.Join(directory, "global.yml")
	if err := os.WriteFile(globalFile, []byte("output:\n  format: json\ndisplay:\n  mode: tui\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	userConfig := "output:\n  format: invalid\ndisplay:\n  mode: invalid\ntui:\n  theme: invalid\nunknown:\n  key: ignored\n"
	if err := os.WriteFile(userFile, []byte(userConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCLIConfig(CLIPaths{ConfigDir: directory, ConfigFile: userFile, GlobalFile: globalFile}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.String("output.format") != "json" || loaded.String("display.mode") != "tui" || loaded.String("tui.theme") != "dark" {
		t.Fatalf("invalid settings did not follow defaults: %#v", loaded.values)
	}
	if len(loaded.Warnings()) != 3 {
		t.Fatalf("warnings = %#v, want three invalid-setting warnings", loaded.Warnings())
	}
}

func TestLoadCLIConfigFallsBackWhenUserYAMLIsMalformed(t *testing.T) {
	directory := t.TempDir()
	userFile := filepath.Join(directory, "cli.yml")
	if err := os.WriteFile(userFile, []byte("output: [broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadCLIConfig(CLIPaths{ConfigDir: directory, ConfigFile: userFile}, nil)
	if err != nil {
		t.Fatalf("LoadCLIConfig() error = %v, want fallback to defaults", err)
	}
	if loaded.String("output.format") != "table" || len(loaded.Warnings()) != 1 {
		t.Fatalf("malformed config result = %#v, warnings %#v", loaded.values, loaded.Warnings())
	}
}

func TestLoadCLIConfigValidatesFullPreferenceSchema(t *testing.T) {
	tests := []struct {
		key   string
		value any
		valid bool
	}{
		{"output.format", "json", true},
		{"output.format", "csv", false},
		{"terminal.color", "oui", true},
		{"terminal.color", "auto", true},
		{"terminal.emoji", "ja", true},
		{"terminal.pager", "always", true},
		{"output.quiet", false, true},
		{"output.verbose", "maybe", false},
		{"tui.enabled", "enabled", true},
		{"tui.mouse", true, true},
		{"tui.unicode", false, true},
		{"tui.theme", "system", true},
		{"display.mode", "gui", true},
		{"display.mode", "cli", false},
		{"logging.level", "error", true},
		{"logging.file", "", true},
		{"logging.rotate", "weekly,50MB", true},
		{"logging.rotate", "daily,5mb", true},
		{"logging.rotate", "hourly", false},
		{"logging.retention", "30d", true},
		{"logging.retention", "forever", true},
		{"logging.retention", "-1", false},
		{"logging.compress", true, true},
		{"debug", "oui", true},
		{"defaults.lang", "ar", true},
		{"defaults.lang", "xx", false},
		{"defaults.limit", 10, true},
		{"web.pref.theme", "dark", true},
		{"web.pref.bad key", true, false},
		{"server.port", 8090, false},
	}
	for _, test := range tests {
		_, valid := validateCLISetting(test.key, test.value)
		if valid != test.valid {
			t.Errorf("validateCLISetting(%q, %#v) valid = %v, want %v", test.key, test.value, valid, test.valid)
		}
	}
}

func TestCLIPathsForUsesPlatformLocations(t *testing.T) {
	directories := Directories{
		Config: "/home/alice/.config/casapps/casai",
		Data:   "/home/alice/.local/share/casapps/casai",
		Cache:  "/home/alice/.cache/casapps/casai",
		Log:    "/home/alice/.local/log/casapps/casai",
	}
	tests := []struct {
		name    string
		goos    string
		config  string
		program string
		want    string
	}{
		{name: "linux", goos: "linux", config: directories.Config, want: "/etc/casapps/cli/casai.yml"},
		{name: "bsd", goos: "freebsd", config: "/home/alice/.config/casapps/casai", want: "/usr/local/etc/casapps/cli/casai.yml"},
		{name: "macos", goos: "darwin", config: directories.Config, want: "/Library/Application Support/casapps/cli/casai.yml"},
		{name: "windows", goos: "windows", config: `C:\Users\alice\AppData\Roaming\casapps\casai`, program: `C:\ProgramData`, want: `C:\ProgramData\casapps\cli\casai.yml`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := CLIPathsFor(test.goos, test.config, directories, test.program, "casapps", "casai")
			if err != nil {
				t.Fatal(err)
			}
			if got.GlobalFile != test.want {
				t.Fatalf("GlobalFile = %q, want %q", got.GlobalFile, test.want)
			}
			if got.ConfigFile != filepath.Join(test.config, "cli.yml") && test.goos != "windows" {
				t.Fatalf("ConfigFile = %q", got.ConfigFile)
			}
		})
	}
}

func TestWriteCLIConfigValueValidatesAndWritesPrivately(t *testing.T) {
	filePath := filepath.Join(t.TempDir(), "nested", "cli.yml")
	if err := WriteCLIConfigValue(filePath, "display.mode", "tui"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("config mode = %o, want 600", info.Mode().Perm())
	}
	if err := WriteCLIConfigValue(filePath, "display.mode", "invalid"); err == nil {
		t.Fatal("WriteCLIConfigValue accepted an invalid display mode")
	}
	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "mode: tui") {
		t.Fatalf("valid preference was not written: %q", contents)
	}
}

func TestCLIConfigValueCopiesNestedMaps(t *testing.T) {
	loaded := CLIConfig{values: DefaultCLIValues()}
	value := loaded.Value("output").(map[string]any)
	value["format"] = "bad"
	if got := loaded.String("output.format"); got != "table" {
		t.Fatalf("mutating returned map changed config value to %q", got)
	}
	if !reflect.DeepEqual(loaded.Value("tui.theme"), "dark") {
		t.Fatalf("tui.theme = %#v, want dark", loaded.Value("tui.theme"))
	}
}
