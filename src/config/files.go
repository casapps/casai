package config

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// LoadFiles merges built-in defaults, server.yml, ordered drop-ins, and secrets.yml.
func LoadFiles(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string)) (map[string]any, error) {
	merged := cloneMap(defaults)
	serverFile := filepath.Join(configDir, "server.yml")
	if err := mergeConfigFile(&merged, defaults, serverFile, false, explicitEmpty, warn); err != nil {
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
		if err := mergeConfigFile(&merged, defaults, filepath.Join(dropInDir, name), false, explicitEmpty, warn); err != nil {
			return nil, err
		}
	}

	if err := mergeConfigFile(&merged, defaults, filepath.Join(configDir, "secrets.yml"), true, explicitEmpty, warn); err != nil {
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
	mergeMap(merged, validateConfigLayer(defaults, environmentOverrides, "", nil, "environment", explicitEmpty, warn), "", explicitEmpty)
	mergeMap(merged, validateConfigLayer(defaults, flagOverrides, "", nil, "command-line flags", explicitEmpty, warn), "", explicitEmpty)
	return merged, nil
}

func mergeConfigFile(target *map[string]any, schema map[string]any, filePath string, secretsOnly bool, explicitEmpty map[string]struct{}, warn func(string)) error {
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
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil || len(document.Content) != 1 {
		warnConfig(warn, fmt.Sprintf("ignoring invalid configuration file %q", filePath))
		return nil
	}
	lines := make(map[string]int)
	collectConfigLines(document.Content[0], "", lines)
	if secretsOnly {
		layer = filterSecrets(layer, "", lines, filePath, warn)
	}
	validated := validateConfigLayer(schema, layer, "", lines, filePath, explicitEmpty, warn)
	mergeMap(*target, validated, "", explicitEmpty)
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

// EnforceConfigPermissions makes a config file private (0600) or a drop-in
// directory private (0700), while allowing an already-private read-only path.
func EnforceConfigPermissions(filePath string, directory bool, warn func(string)) error {
	mode := os.FileMode(0o600)
	if directory {
		mode = 0o700
	}
	return enforcePrivatePath(filePath, mode, directory, warn)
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

func collectConfigLines(node *yaml.Node, prefix string, lines map[string]int) {
	if node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		key := keyNode.Value
		if prefix != "" {
			key = prefix + "." + key
		}
		lines[key] = keyNode.Line
		if valueNode.Kind == yaml.MappingNode {
			collectConfigLines(valueNode, key, lines)
		}
	}
}

func validateConfigLayer(schema, incoming map[string]any, prefix string, lines map[string]int, source string, explicitEmpty map[string]struct{}, warn func(string)) map[string]any {
	accepted := make(map[string]any, len(incoming))
	for key, value := range incoming {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		definition, known := schema[key]
		if !known {
			warnInvalidConfig(warn, source, lines[fullKey], fullKey, "unknown setting")
			continue
		}
		if value == nil || isEmptyConfigValue(value) && !isExplicitEmpty(fullKey, explicitEmpty) {
			continue
		}
		actualMap, actualIsMap := value.(map[string]any)
		definitionMap, definitionIsMap := definition.(map[string]any)
		if actualIsMap && definitionIsMap {
			if len(definitionMap) == 0 {
				accepted[key] = cloneValue(actualMap)
			} else {
				accepted[key] = validateConfigLayer(definitionMap, actualMap, fullKey, lines, source, explicitEmpty, warn)
			}
			continue
		}
		validated, valid := validateConfigValue(definition, value)
		if !valid {
			warnInvalidConfig(warn, source, lines[fullKey], fullKey, "wrong value type or invalid value")
			continue
		}
		accepted[key] = validated
	}
	return accepted
}

func validateConfigValue(definition, value any) (any, bool) {
	switch expected := definition.(type) {
	case bool:
		if actual, ok := value.(bool); ok {
			return actual, true
		}
		if text, ok := value.(string); ok {
			parsed, err := ParseBool(text)
			return parsed, err == nil
		}
	case string:
		actual, ok := value.(string)
		return actual, ok
	case int:
		actual, ok := value.(int)
		return actual, ok
	case int64:
		actual, ok := value.(int64)
		return actual, ok
	case float64:
		switch actual := value.(type) {
		case float64:
			return actual, true
		case int:
			return float64(actual), true
		default:
			return nil, false
		}
	case []any:
		actual, ok := value.([]any)
		return actual, ok
	case map[string]any:
		actual, ok := value.(map[string]any)
		return actual, ok
	default:
		return value, reflect.TypeOf(expected) == reflect.TypeOf(value)
	}
	return nil, false
}

func warnInvalidConfig(warn func(string), source string, line int, key, reason string) {
	location := source
	if line > 0 {
		location = fmt.Sprintf("%s:%d", source, line)
	}
	warnConfig(warn, fmt.Sprintf("ignoring %s in %q: %s", reason, location, key))
}

func filterSecrets(incoming map[string]any, prefix string, lines map[string]int, source string, warn func(string)) map[string]any {
	accepted := make(map[string]any)
	for key, value := range incoming {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if fullKey == "ssl.letsencrypt.dns_credentials" {
			credentials, ok := value.(map[string]any)
			if !ok {
				warnInvalidConfig(warn, source, lines[fullKey], fullKey, "non-credential setting in secrets file")
				continue
			}
			filtered := make(map[string]any)
			for name, credential := range credentials {
				if name == "DNSUPDATE_TSIG_FILE" {
					warnInvalidConfig(warn, source, lines[fullKey+"."+name], fullKey+"."+name, "non-credential setting in secrets file")
					continue
				}
				filtered[name] = credential
			}
			if len(filtered) > 0 {
				accepted[key] = filtered
			}
			continue
		}
		if isSecretConfigKey(fullKey, value) {
			accepted[key] = cloneValue(value)
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			filtered := filterSecrets(nested, fullKey, lines, source, warn)
			if len(filtered) > 0 {
				accepted[key] = filtered
			}
			continue
		}
		warnInvalidConfig(warn, source, lines[fullKey], fullKey, "non-credential setting in secrets file")
	}
	return accepted
}

func isSecretConfigKey(key string, value any) bool {
	if strings.HasPrefix(key, "token.") {
		return false
	}
	if strings.Contains(key, ".token.") || strings.Contains(key, ".webhooks_") || key == "metrics.loki.username" {
		return true
	}
	if key == "security.encryption_key" || key == "security.encryption_key_version" || key == "ssl.letsencrypt.dns_credentials" {
		return true
	}
	if key == "db.url" || key == "cache.url" {
		text, ok := value.(string)
		if !ok {
			return false
		}
		parsed, err := url.Parse(text)
		if err != nil {
			return false
		}
		if parsed.User != nil {
			return true
		}
		query := parsed.Query()
		for name := range query {
			switch strings.ToLower(name) {
			case "token", "access_token", "auth", "auth_token", "password", "api_key", "apikey", "secret":
				return true
			}
		}
		return false
	}
	last := key
	if separator := strings.LastIndexByte(key, '.'); separator >= 0 {
		last = key[separator+1:]
	}
	return last == "token" || last == "password" || last == "api_key" || last == "secret" || strings.HasSuffix(last, "_secret_key") || strings.HasSuffix(last, "_password") || strings.HasSuffix(last, "_token") || strings.HasSuffix(last, "_secret")
}
