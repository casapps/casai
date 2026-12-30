package config

import (
	"strings"
)

// EnvironmentOverrides returns only the settings that the specification reads at every start.
func EnvironmentOverrides(getenv func(string) string, projectName string, warn func(string)) map[string]any {
	overrides := make(map[string]any)
	addStringOverride(overrides, "server.port", getenv("PORT"))
	addStringOverride(overrides, "server.address", getenv("LISTEN"))
	addStringOverride(overrides, "server.fqdn", getenv("DOMAIN"))
	addStringOverride(overrides, "data.dir", getenv("DATA_DIR"))
	addStringOverride(overrides, "log.dir", getenv("LOG_DIR"))
	addStringOverride(overrides, "cache.dir", getenv("CACHE_DIR"))
	addStringOverride(overrides, "backup.dir", getenv("BACKUP_DIR"))
	addStringOverride(overrides, "provider.api_key", getenv("CASAI_PROVIDER_API_KEY"))

	if mode := strings.ToLower(strings.TrimSpace(getenv("MODE"))); mode != "" {
		switch mode {
		case "prod":
			mode = "production"
		case "dev", "devel":
			mode = "development"
		case "production", "development", "debug":
		default:
			warnConfig(warn, "ignoring invalid MODE environment value")
			mode = ""
		}
		addStringOverride(overrides, "server.mode", mode)
	}

	outputPrefix := strings.ToUpper(strings.ReplaceAll(projectName, "-", "_")) + "_OUTPUT_"
	addStringOverride(overrides, "output.color", getenv(outputPrefix+"COLOR"))
	addStringOverride(overrides, "output.emoji", getenv(outputPrefix+"EMOJI"))
	return overrides
}

func addStringOverride(target map[string]any, dottedKey, value string) {
	if value == "" {
		return
	}
	segments := strings.Split(dottedKey, ".")
	current := target
	for _, segment := range segments[:len(segments)-1] {
		nested, ok := current[segment].(map[string]any)
		if !ok {
			nested = make(map[string]any)
			current[segment] = nested
		}
		current = nested
	}
	current[segments[len(segments)-1]] = value
}
