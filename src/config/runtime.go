package config

import (
	"os"
	"strings"
)

// ServerConfig is the process configuration passed from the entry point to app.Run.
// File-backed settings are loaded later by server startup, after directories and
// permissions have been prepared.
type ServerConfig struct {
	Args         []string
	Flags        map[string][]string
	CLIPaths     CLIPaths
	Environment  map[string]string
	Values       map[string]any
	Sections     map[string]map[string]any
	Version      string
	CommitID     string
	BuildEpoch   string
	OfficialSite string
}

// Load parses process inputs and resolves user paths without reading server files.
func Load(args []string) (ServerConfig, error) {
	var paths CLIPaths
	if !hasSystemServerMode(args) {
		var err error
		paths, err = DefaultCLIPaths("casapps", "casai")
		if err != nil {
			return ServerConfig{}, err
		}
	}
	environment := make(map[string]string)
	for _, key := range []string{"CONFIG_DIR", "DATA_DIR", "CACHE_DIR", "LOG_DIR", "BACKUP_DIR", "LISTEN", "PORT", "DOMAIN", "MODE", "CASAI_PROVIDER_API_KEY", "NO_COLOR", "TERM", "DISPLAY", "WAYLAND_DISPLAY", "SSH_CLIENT", "SSH_TTY", "INVOCATION_ID"} {
		if value, exists := os.LookupEnv(key); exists {
			environment[key] = value
		}
	}
	values := DefaultValues()
	environmentOverrides := EnvironmentOverrides(os.Getenv, "casai", nil)
	mergeMapWithSource(values, environmentOverrides, "", ExplicitEmptyKeys(), nil, ConfigSource{Kind: "environment"})
	sections := make(map[string]map[string]any, len(values))
	for name, value := range values {
		if section, ok := value.(map[string]any); ok {
			sections[name] = section
		}
	}
	return ServerConfig{
		Args:        append([]string(nil), args...),
		Flags:       parseRuntimeFlags(args),
		CLIPaths:    paths,
		Environment: environment,
		Values:      values,
		Sections:    sections,
	}, nil
}

func hasSystemServerMode(args []string) bool {
	for index, arg := range args {
		if arg == "--server=system" || (arg == "--server" && index+1 < len(args) && args[index+1] == "system") {
			return true
		}
	}
	return false
}

func parseRuntimeFlags(args []string) map[string][]string {
	flags := make(map[string][]string)
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if !strings.HasPrefix(arg, "--") || arg == "--" {
			continue
		}
		key, value, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if !hasValue {
			value = "true"
			if index+1 < len(args) && !strings.HasPrefix(args[index+1], "-") {
				value = args[index+1]
				index++
			}
		}
		if key != "" {
			flags[key] = append(flags[key], value)
		}
	}
	return flags
}

// HasArgument reports whether an exact argument is present.
func (config ServerConfig) HasArgument(argument string) bool {
	for _, value := range config.Args {
		if value == argument || strings.HasPrefix(value, argument+"=") {
			return true
		}
	}
	return false
}
