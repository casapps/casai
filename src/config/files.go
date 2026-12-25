package config

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// LoadFiles merges built-in defaults, server.yml, ordered drop-ins, and secrets.yml.
func LoadFiles(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string)) (map[string]any, error) {
	merged := cloneMap(defaults)
	serverFile := filepath.Join(configDir, "server.yml")
	if err := mergeConfigFile(&merged, serverFile, explicitEmpty, warn); err != nil {
		return nil, err
	}

	dropInDir := filepath.Join(configDir, "server.d")
	if err := enforcePrivatePath(dropInDir, 0o700, true, warn); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("reading configuration drop-in directory: %w", err)
	}
	sort.Slice(entries, func(left, right int) bool {
		return entries[left].Name() < entries[right].Name()
	})
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || entry.IsDir() {
			continue
		}
		if filepath.Ext(name) != ".yml" && filepath.Ext(name) != ".yaml" {
			continue
		}
		if err := mergeConfigFile(&merged, filepath.Join(dropInDir, name), explicitEmpty, warn); err != nil {
			return nil, err
		}
	}

	if err := mergeConfigFile(&merged, filepath.Join(configDir, "secrets.yml"), explicitEmpty, warn); err != nil {
		return nil, err
	}
	return merged, nil
}

// LoadEffective applies the every-start environment and CLI layers above file configuration.
func LoadEffective(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string)) (map[string]any, error) {
	merged, err := LoadFiles(configDir, defaults, explicitEmpty, warn)
	if err != nil {
		return nil, err
	}
	mergeMap(merged, environmentOverrides, "", explicitEmpty)
	mergeMap(merged, flagOverrides, "", explicitEmpty)
	return merged, nil
}

func mergeConfigFile(target *map[string]any, filePath string, explicitEmpty map[string]struct{}, warn func(string)) error {
	if err := enforcePrivatePath(filePath, 0o600, false, warn); err != nil {
		return err
	}
	contents, err := os.ReadFile(filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading configuration file %q: %w", filePath, err)
	}
	var layer map[string]any
	if err := yaml.Unmarshal(contents, &layer); err != nil {
		warnConfig(warn, fmt.Sprintf("ignoring invalid configuration file %q: %v", filePath, err))
		return nil
	}
	if layer == nil {
		return nil
	}
	mergeMap(*target, layer, "", explicitEmpty)
	return nil
}

func enforcePrivatePath(filePath string, mode os.FileMode, directory bool, warn func(string)) error {
	info, err := os.Lstat(filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking configuration permissions for %q: %w", filePath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(filePath)
		if err != nil {
			return fmt.Errorf("checking configuration permissions for %q: %w", filePath, err)
		}
	}
	if directory && !info.IsDir() {
		return fmt.Errorf("configuration drop-in path %q is not a directory", filePath)
	}
	if !directory && !info.Mode().IsRegular() {
		return fmt.Errorf("configuration path %q is not a regular file", filePath)
	}
	if info.Mode().Perm() == mode {
		return nil
	}
	if err := os.Chmod(filePath, mode); err == nil {
		return nil
	}
	info, err = os.Stat(filePath)
	if err != nil {
		return fmt.Errorf("checking configuration permissions for %q: %w", filePath, err)
	}
	if info.Mode().Perm()&0o077 == 0 {
		warnConfig(warn, fmt.Sprintf("using read-only private configuration path %q", filePath))
		return nil
	}
	return fmt.Errorf("configuration path %q is not private", filePath)
}

func mergeMap(target, incoming map[string]any, prefix string, explicitEmpty map[string]struct{}) {
	for key, value := range incoming {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if value == nil || isEmptyConfigValue(value) && !isExplicitEmpty(fullKey, explicitEmpty) {
			continue
		}
		incomingMap, isMap := value.(map[string]any)
		if isMap {
			if len(incomingMap) == 0 {
				target[key] = map[string]any{}
				continue
			}
			targetMap, ok := target[key].(map[string]any)
			if !ok {
				targetMap = make(map[string]any)
			}
			mergeMap(targetMap, incomingMap, fullKey, explicitEmpty)
			target[key] = targetMap
			continue
		}
		target[key] = cloneValue(value)
	}
}

func isEmptyConfigValue(value any) bool {
	switch typed := value.(type) {
	case string:
		return typed == ""
	case []any:
		return len(typed) == 0
	case map[string]any:
		return len(typed) == 0
	default:
		return false
	}
}

func isExplicitEmpty(key string, explicitEmpty map[string]struct{}) bool {
	_, ok := explicitEmpty[key]
	return ok
}

func cloneMap(input map[string]any) map[string]any {
	output := make(map[string]any, len(input))
	for key, value := range input {
		output[key] = cloneValue(value)
	}
	return output
}

func cloneValue(value any) any {
	if nested, ok := value.(map[string]any); ok {
		return cloneMap(nested)
	}
	if list, ok := value.([]any); ok {
		copied := make([]any, len(list))
		for index, item := range list {
			copied[index] = cloneValue(item)
		}
		return copied
	}
	return value
}

func warnConfig(warn func(string), message string) {
	if warn != nil {
		warn(message)
		return
	}
	log.Print(message)
}
