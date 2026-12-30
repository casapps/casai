package server

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
)

func isMaintenanceConfigCommand(args []string) bool {
	_, found, err := parseMaintenanceConfigCommand(args)
	return found && err == nil
}

func parseMaintenanceConfigCommand(args []string) ([]string, bool, error) {
	maintenance := false
	configCommand := false
	showCommand := false
	startup := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		argument := args[index]
		if argument == "--maintenance" {
			if maintenance {
				return nil, false, errors.New("multiple maintenance commands supplied")
			}
			maintenance = true
			continue
		}
		if !maintenance {
			startup = append(startup, argument)
			continue
		}
		if strings.HasPrefix(argument, "-") {
			startup = append(startup, argument)
			if maintenanceFlagHasValue(argument) && index+1 < len(args) {
				index++
				startup = append(startup, args[index])
			}
			continue
		}
		if !configCommand && argument == "config" {
			configCommand = true
			continue
		}
		if !configCommand {
			return startup, false, nil
		}
		if configCommand && !showCommand && argument == "show" {
			showCommand = true
			continue
		}
		return startup, configCommand, fmt.Errorf("unsupported maintenance config argument %q", argument)
	}
	if !maintenance {
		return startup, false, nil
	}
	if !configCommand {
		return startup, false, nil
	}
	if !showCommand {
		return startup, true, errors.New("maintenance config requires the show action")
	}
	return startup, true, nil
}

func runMaintenanceConfig(args []string, output io.Writer) error {
	startup, found, err := parseMaintenanceConfigCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if !found {
		return commandError{code: 2, err: errors.New("--maintenance config show is required")}
	}
	if output == nil {
		return errors.New("configuration output is required")
	}
	overrides, err := parseStartupArgs(startup)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.serverScope == "" {
		overrides.serverScope = "user"
	}
	if overrides.serverScope == "system" && !platform.IsPrivileged() {
		return commandError{code: 77, err: errors.New("system configuration requires root or Administrator")}
	}
	if overrides.configDir == "" {
		overrides.configDir = os.Getenv("CONFIG_DIR")
	}
	if overrides.configDir == "" {
		var directories config.Directories
		if overrides.serverScope == "system" {
			directories, err = config.SystemDirectories("casapps", "casai")
		} else {
			directories, err = config.UserDirectories("casapps", "casai")
			if err == nil {
				directories.Config = filepath.Join(directories.Config, "server")
			}
		}
		if err != nil {
			return err
		}
		overrides.configDir = directories.Config
	}
	overrides.configDir, err = config.SafeDirPath(overrides.configDir)
	if err != nil {
		return fmt.Errorf("invalid configuration directory: %w", err)
	}
	settings, err := resolveSettingsReadOnly(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return err
	}
	configSource := config.ConfigSource{Kind: "default"}
	if hasFlag(startup, "config") {
		configSource = config.ConfigSource{Kind: "flag", Name: "--config"}
	} else if os.Getenv("CONFIG_DIR") != "" {
		configSource = config.ConfigSource{Kind: "environment", Name: "CONFIG_DIR"}
	}
	setDottedValue(settings.values, "config.dir", overrides.configDir)
	settings.sources["config.dir"] = configSource
	if databaseDir := os.Getenv("DATABASE_DIR"); databaseDir != "" {
		group, ok := settings.values["environment"].(map[string]any)
		if !ok {
			group = make(map[string]any)
		}
		group["DATABASE_DIR"] = databaseDir
		settings.values["environment"] = group
		settings.sources["environment.DATABASE_DIR"] = config.ConfigSource{Kind: "environment"}
	}
	return writeMaintenanceConfig(settings.values, settings.sources, output)
}

func writeMaintenanceConfig(values map[string]any, sources map[string]config.ConfigSource, output io.Writer) error {
	flattened := make(map[string]any)
	flattenMaintenanceConfig("", values, flattened)
	keys := make([]string, 0, len(flattened))
	for key := range flattened {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		value := flattened[key]
		displayValue := fmt.Sprint(value)
		if config.IsSecretConfigValue(key, value) {
			displayValue = "********"
		}
		source := sources[key]
		sourceName := source.Kind
		if source.Name != "" {
			sourceName += ":" + source.Name
		} else if source.Kind == "environment" {
			if name := maintenanceEnvironmentName(key); name != "" {
				sourceName += ":" + name
			}
		}
		if sourceName == "" {
			sourceName = "unknown"
		}
		if _, err := fmt.Fprintf(output, "%s: %s (source: %s)\n", key, displayValue, sourceName); err != nil {
			return err
		}
	}
	return nil
}

func maintenanceEnvironmentName(key string) string {
	switch key {
	case "server.port":
		return "PORT"
	case "server.address":
		return "LISTEN"
	case "server.fqdn":
		return "DOMAIN"
	case "server.mode":
		return "MODE"
	case "data.dir":
		return "DATA_DIR"
	case "cache.dir":
		return "CACHE_DIR"
	case "log.dir":
		return "LOG_DIR"
	case "backup.dir":
		return "BACKUP_DIR"
	case "provider.api_key":
		return "CASAI_PROVIDER_API_KEY"
	case "output.color":
		return "CASAI_OUTPUT_COLOR"
	case "output.emoji":
		return "CASAI_OUTPUT_EMOJI"
	default:
		return ""
	}
}

func flattenMaintenanceConfig(prefix string, values map[string]any, output map[string]any) {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if nested, ok := values[key].(map[string]any); ok {
			flattenMaintenanceConfig(fullKey, nested, output)
			continue
		}
		output[fullKey] = values[key]
	}
}
