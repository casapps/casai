package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"gopkg.in/yaml.v3"
)

type CLIPaths struct {
	ConfigDir  string
	ConfigFile string
	DataDir    string
	CacheDir   string
	LogDir     string
	SocketDir  string
	GlobalFile string
}

type CLIConfig struct {
	values   map[string]any
	sources  map[string]ConfigSource
	warnings []string
}

var (
	errInvalidCLIYAML = errors.New("invalid CLI configuration YAML")
	cliFlagName       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	cliRotateSize     = regexp.MustCompile(`^[1-9][0-9]*(MB|GB)$`)
)

func DefaultCLIPaths(internalOrg, internalName string) (CLIPaths, error) {
	directories, err := UserDirectories(internalOrg, internalName)
	if err != nil {
		return CLIPaths{}, err
	}
	return CLIPathsFor(runtime.GOOS, directories.Config, directories, os.Getenv("ProgramData"), internalOrg, internalName)
}

func CLIPathsFor(goos, configDir string, directories Directories, programData, internalOrg, internalName string) (CLIPaths, error) {
	if !validPathSegment.MatchString(internalOrg) || !validPathSegment.MatchString(internalName) {
		return CLIPaths{}, errors.New("invalid internal application path")
	}
	join := filepath.Join
	if goos == "windows" {
		join = func(parts ...string) string {
			return strings.ReplaceAll(path.Join(parts...), "/", `\`)
		}
	}
	globalFile := ""
	switch goos {
	case "windows":
		if programData != "" {
			globalFile = join(programData, internalOrg, "cli", internalName+".yml")
		}
	case "freebsd", "openbsd", "netbsd":
		globalFile = join("/usr/local/etc", internalOrg, "cli", internalName+".yml")
	case "darwin":
		globalFile = join("/Library/Application Support", internalOrg, "cli", internalName+".yml")
	default:
		globalFile = join("/etc", internalOrg, "cli", internalName+".yml")
	}
	return CLIPaths{
		ConfigDir:  configDir,
		ConfigFile: join(configDir, "cli.yml"),
		DataDir:    join(directories.Data, "cli"),
		CacheDir:   directories.Cache,
		LogDir:     directories.Log,
		SocketDir:  join(directories.Data, "sockets"),
		GlobalFile: globalFile,
	}, nil
}

func DefaultCLIValues() map[string]any {
	return map[string]any{
		"output": map[string]any{
			"format":  "table",
			"quiet":   false,
			"verbose": false,
		},
		"terminal": map[string]any{"color": "auto", "pager": "auto"},
		"tui": map[string]any{
			"enabled": true,
			"mouse":   true,
			"unicode": true,
			"theme":   "dark",
		},
		"display":  map[string]any{"mode": "auto"},
		"provider": map[string]any{"type": "openai-compatible", "base_url": "", "model": "", "timeout": "2m"},
		"logging": map[string]any{
			"level":    "warn",
			"file":     "",
			"rotate":   "weekly,50MB",
			"keep":     "none",
			"compress": false,
		},
		"debug":    false,
		"defaults": map[string]any{"lang": "auto"},
		"web":      map[string]any{"pref": map[string]any{}},
	}
}

func LoadCLIConfig(paths CLIPaths, getenv func(string) string) (CLIConfig, error) {
	if paths.ConfigFile == "" || paths.ConfigDir == "" {
		return CLIConfig{}, errors.New("CLI config file and directory paths are required")
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if err := ensureCLIConfigFile(paths.ConfigDir, paths.ConfigFile); err != nil {
		return CLIConfig{}, err
	}
	values := DefaultCLIValues()
	sources := make(map[string]ConfigSource)
	markConfigSources(values, "", sources, ConfigSource{Kind: "default"})
	var warnings []string
	if global, err := readGlobalCLIConfig(paths.GlobalFile); err == nil {
		mergeCLIConfig(values, sources, global, ConfigSource{Kind: "global", Name: paths.GlobalFile}, &warnings)
	}
	user, err := readUserCLIConfig(paths.ConfigFile)
	if err != nil {
		if !errors.Is(err, errInvalidCLIYAML) {
			return CLIConfig{}, err
		}
		warnings = append(warnings, "ignored unparseable user CLI configuration; using lower-precedence values")
	} else {
		mergeCLIConfig(values, sources, user, ConfigSource{Kind: "file", Name: paths.ConfigFile}, &warnings)
	}
	applyCLIEnvironment(values, sources, getenv, &warnings)
	return CLIConfig{values: values, sources: sources, warnings: warnings}, nil
}

func (c CLIConfig) Value(dottedKey string) any {
	if dottedKey == "" {
		return nil
	}
	value := valueAtDefaultPath(c.values, strings.Split(dottedKey, "."))
	if value == nil {
		return nil
	}
	return cloneCLIValue(value)
}

func (c CLIConfig) String(dottedKey string) string {
	value, _ := c.Value(dottedKey).(string)
	return value
}

func (c CLIConfig) Bool(dottedKey string) bool {
	value, ok := c.Value(dottedKey).(bool)
	return ok && value
}

func (c CLIConfig) Source(dottedKey string) ConfigSource { return c.sources[dottedKey] }

func (c CLIConfig) Sources() map[string]ConfigSource {
	result := make(map[string]ConfigSource, len(c.sources))
	for key, source := range c.sources {
		result[key] = source
	}
	return result
}

func (c CLIConfig) Warnings() []string { return append([]string(nil), c.warnings...) }

func ApplyCLIOverrides(config *CLIConfig, overrides map[string]any) error {
	if config == nil {
		return errors.New("CLI config is nil")
	}
	for key, value := range overrides {
		if key == "display.mode" || !cliFlagOverrideKey(key) {
			return fmt.Errorf("CLI override is not supported for %q", key)
		}
		validated, ok := validateCLISetting(key, value)
		if !ok {
			return fmt.Errorf("invalid CLI override for %q", key)
		}
		setDefaultValue(config.values, strings.Split(key, "."), validated)
		config.sources[key] = ConfigSource{Kind: "flag"}
	}
	return nil
}

func WriteCLIConfigValue(filePath, dottedKey string, value any) error {
	validated, ok := validateCLISetting(dottedKey, value)
	if !ok {
		return fmt.Errorf("invalid CLI configuration value for %q", dottedKey)
	}
	return WriteCLIConfigValues(filePath, map[string]any{dottedKey: validated})
}

// WriteCLIConfigValues atomically applies validated CLI settings while preserving unrelated configuration.
func WriteCLIConfigValues(filePath string, values map[string]any) error {
	if len(values) == 0 {
		return errors.New("CLI configuration values are required")
	}
	validatedValues := make(map[string]any, len(values))
	for key, value := range values {
		validated, ok := validateCLISetting(key, value)
		if !ok {
			return fmt.Errorf("invalid CLI configuration value for %q", key)
		}
		validatedValues[key] = validated
	}
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}
	return WriteConfigValues(filePath, validatedValues, "casai CLI preferences; see the casai documentation")
}

func ensureCLIConfigFile(configDir, filePath string) error {
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return fmt.Errorf("creating CLI configuration directory: %w", err)
	}
	if err := os.Chmod(configDir, 0o700); err != nil {
		return fmt.Errorf("securing CLI configuration directory: %w", err)
	}
	info, err := os.Lstat(filePath)
	if os.IsNotExist(err) {
		contents := []byte("# User CLI preferences. Uncomment only settings you want to change.\n" +
			"# output:\n" +
			"#   format: table\n" +
			"#   quiet: false\n" +
			"#   verbose: false\n" +
			"# terminal:\n" +
			"#   color: auto\n" +
			"#   pager: auto\n" +
			"# tui:\n" +
			"#   enabled: true\n" +
			"#   mouse: true\n" +
			"#   unicode: true\n" +
			"#   theme: dark\n" +
			"# display:\n" +
			"#   mode: auto\n" +
			"# provider:\n" +
			"#   type: openai-compatible\n" +
			"#   base_url: \"\"\n" +
			"#   model: \"\"\n" +
			"#   timeout: 2m\n" +
			"# logging:\n" +
			"#   level: warn\n" +
			"#   file: \"\"\n" +
			"#   rotate: weekly,50MB\n" +
			"#   keep: none\n" +
			"#   compress: false\n" +
			"# debug: false\n" +
			"# defaults:\n" +
			"#   lang: auto\n")
		if writeErr := atomicWritePrivate(filePath, contents); writeErr != nil {
			return writeErr
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking CLI configuration file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("CLI configuration symlink targets are read-only")
	}
	if !info.Mode().IsRegular() {
		return errors.New("CLI configuration path is not a regular file")
	}
	if err := EnforceConfigPermissions(filePath, false, nil); err != nil {
		return fmt.Errorf("securing CLI configuration file: %w", err)
	}
	return nil
}

func readGlobalCLIConfig(filePath string) (map[string]any, error) {
	if filePath == "" {
		return nil, errors.New("global CLI configuration path is not configured")
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("global CLI configuration is unavailable")
	}
	return readCLIYAML(filePath)
}

func readUserCLIConfig(filePath string) (map[string]any, error) {
	if err := EnforceConfigPermissions(filePath, false, nil); err != nil {
		return nil, err
	}
	values, err := readCLIYAML(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading CLI configuration: %w", err)
	}
	return values, nil
}

func readCLIYAML(filePath string) (map[string]any, error) {
	contents, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}
	values := make(map[string]any)
	if len(strings.TrimSpace(string(contents))) == 0 {
		return values, nil
	}
	if err := yaml.Unmarshal(contents, &values); err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidCLIYAML, err)
	}
	if values == nil {
		return map[string]any{}, nil
	}
	return values, nil
}

func mergeCLIConfig(target map[string]any, sources map[string]ConfigSource, incoming map[string]any, source ConfigSource, warnings *[]string) {
	for key, value := range incoming {
		flattenCLIConfig(key, value, source, target, sources, warnings)
	}
}

func flattenCLIConfig(prefix string, value any, source ConfigSource, target map[string]any, sources map[string]ConfigSource, warnings *[]string) {
	if nested, ok := value.(map[string]any); ok {
		for key, child := range nested {
			fullKey := key
			if prefix != "" {
				fullKey = prefix + "." + key
			}
			flattenCLIConfig(fullKey, child, source, target, sources, warnings)
		}
		return
	}
	validated, ok := validateCLISetting(prefix, value)
	if !ok {
		*warnings = append(*warnings, fmt.Sprintf("ignored invalid CLI configuration key %q from %s", prefix, source.Name))
		return
	}
	setDefaultValue(target, strings.Split(prefix, "."), validated)
	sources[prefix] = source
}

func validateCLISetting(key string, value any) (any, bool) {
	switch key {
	case "provider.type":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && oneOf(setting, "openai-compatible", "anthropic-compatible")
	case "provider.base_url":
		setting, ok := value.(string)
		if !ok || strings.TrimSpace(setting) != setting {
			return nil, false
		}
		if setting == "" {
			return setting, true
		}
		parsed, err := url.Parse(setting)
		return setting, err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != "" && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
	case "provider.model":
		setting, ok := value.(string)
		return strings.TrimSpace(setting), ok && strings.TrimSpace(setting) != ""
	case "provider.timeout":
		setting, ok := value.(string)
		if !ok {
			return nil, false
		}
		duration, err := time.ParseDuration(setting)
		return setting, err == nil && duration > 0 && duration <= 10*time.Minute
	case "output.format":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && oneOf(setting, "table", "json", "plain")
	case "terminal.color":
		if setting, ok := value.(string); ok && strings.EqualFold(strings.TrimSpace(setting), "auto") {
			return "auto", true
		}
		boolean, ok := cliBoolean(value)
		if !ok {
			return nil, false
		}
		if boolean {
			return "on", true
		}
		return "off", true
	case "terminal.emoji", "output.quiet", "output.verbose", "tui.enabled", "tui.mouse", "tui.unicode", "logging.compress", "debug":
		return cliBoolean(value)
	case "terminal.pager":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && oneOf(setting, "auto", "always", "never")
	case "tui.theme":
		setting, ok := value.(string)
		if !ok {
			return "dark", true
		}
		setting = strings.ToLower(strings.TrimSpace(setting))
		if !oneOf(setting, "dark", "light", "system") {
			return "dark", true
		}
		return setting, true
	case "display.mode":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && oneOf(setting, "auto", "gui", "tui")
	case "logging.level":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && oneOf(setting, "debug", "info", "warn", "error")
	case "logging.file":
		setting, ok := value.(string)
		return setting, ok
	case "logging.rotate":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && validCLIRotation(setting)
	case "logging.retention":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && validCLIKeep(setting)
	case "defaults.lang":
		setting, ok := value.(string)
		setting = strings.ToLower(strings.TrimSpace(setting))
		return setting, ok && (setting == "auto" || i18n.Supported(setting))
	}
	if strings.HasPrefix(key, "defaults.") {
		parts := strings.Split(key, ".")
		return cloneCLIValue(value), len(parts) == 2 && cliFlagName.MatchString(parts[1])
	}
	if strings.HasPrefix(key, "web.pref.") {
		parts := strings.Split(key, ".")
		return cloneCLIValue(value), len(parts) >= 3 && cliFlagName.MatchString(parts[2])
	}
	return nil, false
}

func cliBoolean(value any) (bool, bool) {
	if boolean, ok := value.(bool); ok {
		return boolean, true
	}
	setting, ok := value.(string)
	if !ok {
		return false, false
	}
	boolean, err := ParseBool(setting)
	return boolean, err == nil
}

func validCLIRotation(value string) bool {
	value = strings.ToLower(value)
	if oneOf(value, "never", "daily", "weekly", "monthly", "yearly") || cliRotateSize.MatchString(strings.ToUpper(value)) {
		return true
	}
	parts := strings.Split(value, ",")
	return len(parts) == 2 && oneOf(parts[0], "daily", "weekly", "monthly", "yearly") && cliRotateSize.MatchString(strings.ToUpper(parts[1]))
}

func validCLIKeep(value string) bool {
	return validRetentionValue(value)
}

func cliFlagOverrideKey(key string) bool {
	return oneOf(key, "output.format", "terminal.color", "debug", "defaults.lang")
}

func applyCLIEnvironment(values map[string]any, sources map[string]ConfigSource, getenv func(string) string, warnings *[]string) {
	settings := []struct {
		name string
		key  string
	}{
		{name: "CASAI_OUTPUT_COLOR", key: "terminal.color"},
		{name: "CASAI_OUTPUT_EMOJI", key: "terminal.emoji"},
		{name: "DEBUG", key: "debug"},
	}
	for _, setting := range settings {
		value := getenv(setting.name)
		if value == "" {
			continue
		}
		validated, ok := validateCLISetting(setting.key, value)
		if !ok {
			*warnings = append(*warnings, fmt.Sprintf("ignored invalid CLI environment setting %s", setting.name))
			continue
		}
		setDefaultValue(values, strings.Split(setting.key, "."), validated)
		sources[setting.key] = ConfigSource{Kind: "environment", Name: setting.name}
	}
}

func cloneCLIValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		copy := make(map[string]any, len(typed))
		for key, child := range typed {
			copy[key] = cloneCLIValue(child)
		}
		return copy
	case []any:
		copy := make([]any, len(typed))
		for index, child := range typed {
			copy[index] = cloneCLIValue(child)
		}
		return copy
	default:
		return typed
	}
}

func oneOf(value string, options ...string) bool {
	for _, option := range options {
		if value == option {
			return true
		}
	}
	return false
}
