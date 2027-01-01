package config

import (
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// ConfigSource identifies the layer currently supplying a configuration key.
type ConfigSource struct {
	Kind string
	Name string
}

// LoadFiles merges built-in defaults, server.yml, ordered drop-ins, and secrets.yml.
func LoadFiles(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string)) (map[string]any, error) {
	values, _, err := LoadFilesWithSources(configDir, defaults, explicitEmpty, warn)
	return values, err
}

// LoadFilesWithSources merges the file layers and reports each effective key's source.
func LoadFilesWithSources(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string)) (map[string]any, map[string]ConfigSource, error) {
	return loadFilesWithSources(configDir, defaults, explicitEmpty, warn, false)
}

// LoadFilesWithSourcesStrict rejects unparseable or structurally invalid files.
func LoadFilesWithSourcesStrict(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string)) (map[string]any, map[string]ConfigSource, error) {
	return loadFilesWithSources(configDir, defaults, explicitEmpty, warn, true)
}

// LoadFilesWithSourcesRawReadOnly reads file layers without expanding
// environment references or changing permissions or contents.
func LoadFilesWithSourcesRawReadOnly(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}) (map[string]any, map[string]ConfigSource, error) {
	return loadFilesWithSourcesMode(configDir, defaults, explicitEmpty, nil, true, false, false, false, nil)
}

func loadFilesWithSources(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string), rejectInvalidFile bool) (map[string]any, map[string]ConfigSource, error) {
	return loadFilesWithSourcesMode(configDir, defaults, explicitEmpty, warn, rejectInvalidFile, true, true, true, nil)
}

func loadFilesWithSourcesMode(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, warn func(string), rejectInvalidFile, cleanupUnknown, enforcePermissions, expandEnvironment bool, shadowed map[string]struct{}) (map[string]any, map[string]ConfigSource, error) {
	serverFile := filepath.Join(configDir, "server.yml")
	merged := cloneMap(defaults)
	sources := make(map[string]ConfigSource)
	markConfigSources(defaults, "", sources, ConfigSource{Kind: "default"})
	if err := mergeConfigFile(&merged, defaults, serverFile, false, cleanupUnknown, explicitEmpty, sources, warn, rejectInvalidFile, enforcePermissions, shadowed, expandEnvironment); err != nil {
		return nil, nil, err
	}

	dropInDir := filepath.Join(configDir, "server.d")
	if enforcePermissions {
		if err := enforcePrivatePath(dropInDir, 0o700, true, warn); err != nil {
			return nil, nil, err
		}
	}
	entries, err := os.ReadDir(dropInDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, fmt.Errorf("reading configuration drop-in directory: %w", err)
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
		filePath := filepath.Join(dropInDir, name)
		if err := mergeConfigFile(&merged, defaults, filePath, false, cleanupUnknown, explicitEmpty, sources, warn, rejectInvalidFile, enforcePermissions, shadowed, expandEnvironment); err != nil {
			return nil, nil, err
		}
	}

	if err := mergeConfigFile(&merged, defaults, filepath.Join(configDir, "secrets.yml"), true, false, explicitEmpty, sources, warn, rejectInvalidFile, enforcePermissions, nil, expandEnvironment); err != nil {
		return nil, nil, err
	}
	return merged, sources, nil
}

func expandEnvironmentReferences(value any, lookup func(string) (string, bool)) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			typed[key] = expandEnvironmentReferences(child, lookup)
		}
		return typed
	case []any:
		for index, child := range typed {
			typed[index] = expandEnvironmentReferences(child, lookup)
		}
		return typed
	case string:
		return expandStringReferences(typed, lookup)
	default:
		return value
	}
}

func expandStringReferences(value string, lookup func(string) (string, bool)) string {
	var expanded strings.Builder
	for len(value) > 0 {
		start := strings.Index(value, "${")
		if start < 0 {
			expanded.WriteString(value)
			break
		}
		expanded.WriteString(value[:start])
		end := strings.IndexByte(value[start+2:], '}')
		if end < 0 {
			expanded.WriteString(value[start:])
			break
		}
		end += start + 2
		reference := value[start+2 : end]
		name, fallback, hasFallback := strings.Cut(reference, ":-")
		if name == "" || strings.ContainsAny(name, " \t\r\n{}") {
			expanded.WriteString(value[start : end+1])
		} else if resolved, ok := lookup(name); ok && resolved != "" {
			expanded.WriteString(resolved)
		} else if hasFallback {
			expanded.WriteString(fallback)
		}
		value = value[end+1:]
	}
	return expanded.String()
}

// LoadEffective applies the every-start environment and CLI layers above file configuration.
func LoadEffective(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string)) (map[string]any, error) {
	values, _, err := LoadEffectiveWithSources(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn)
	return values, err
}

// LoadEffectiveWithSources merges every configuration layer and reports winning sources.
func LoadEffectiveWithSources(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string)) (map[string]any, map[string]ConfigSource, error) {
	return loadEffectiveWithSources(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn, false)
}

// LoadEffectiveWithSourcesReadOnly merges settings without cleaning the files.
func LoadEffectiveWithSourcesReadOnly(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string)) (map[string]any, map[string]ConfigSource, error) {
	return loadEffectiveWithSourcesOptions(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn, false, false, false)
}

// LoadEffectiveWithSourcesStrict rejects bad file layers and applies overlays
// only after all file layers have loaded successfully.
func LoadEffectiveWithSourcesStrict(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string)) (map[string]any, map[string]ConfigSource, error) {
	return loadEffectiveWithSources(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn, true)
}

// LoadEffectiveWithSourcesStrictForReload rejects invalid configuration snapshots.
func LoadEffectiveWithSourcesStrictForReload(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string)) (map[string]any, map[string]ConfigSource, error) {
	return loadEffectiveWithSourcesOptions(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn, true, true, true)
}

func loadEffectiveWithSources(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string), rejectInvalidFile bool) (map[string]any, map[string]ConfigSource, error) {
	return loadEffectiveWithSourcesMode(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn, rejectInvalidFile, true)
}

func loadEffectiveWithSourcesMode(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string), rejectInvalidFile, cleanupUnknown bool) (map[string]any, map[string]ConfigSource, error) {
	return loadEffectiveWithSourcesOptions(configDir, defaults, explicitEmpty, environmentOverrides, flagOverrides, warn, rejectInvalidFile, cleanupUnknown, true)
}

func loadEffectiveWithSourcesOptions(configDir string, defaults map[string]any, explicitEmpty map[string]struct{}, environmentOverrides map[string]any, flagOverrides map[string]any, warn func(string), rejectInvalidFile, cleanupUnknown, enforcePermissions bool) (map[string]any, map[string]ConfigSource, error) {
	validEnvironment := validateConfigLayer(defaults, environmentOverrides, "", nil, nil, "environment", explicitEmpty, func(string) {})
	validFlags := validateConfigLayer(defaults, flagOverrides, "", nil, nil, "command-line flags", explicitEmpty, func(string) {})
	shadowed := make(map[string]struct{})
	collectConfigLeafKeys(validEnvironment, "", shadowed)
	collectConfigLeafKeys(validFlags, "", shadowed)
	var merged map[string]any
	var sources map[string]ConfigSource
	var err error
	if rejectInvalidFile {
		merged, sources, err = loadFilesWithSourcesMode(configDir, defaults, explicitEmpty, warn, true, cleanupUnknown, enforcePermissions, true, shadowed)
	} else {
		merged, sources, err = loadFilesWithSourcesMode(configDir, defaults, explicitEmpty, warn, false, cleanupUnknown, enforcePermissions, true, shadowed)
	}
	if err != nil {
		return nil, nil, err
	}
	mergeMapWithSource(merged, validateConfigLayer(defaults, environmentOverrides, "", nil, nil, "environment", explicitEmpty, warn), "", explicitEmpty, sources, ConfigSource{Kind: "environment"})
	mergeMapWithSource(merged, validateConfigLayer(defaults, flagOverrides, "", nil, nil, "command-line flags", explicitEmpty, warn), "", explicitEmpty, sources, ConfigSource{Kind: "flag"})
	return merged, sources, nil
}

func collectConfigLeafKeys(values map[string]any, prefix string, keys map[string]struct{}) {
	for key, value := range values {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if nested, ok := value.(map[string]any); ok {
			collectConfigLeafKeys(nested, fullKey, keys)
			continue
		}
		keys[fullKey] = struct{}{}
	}
}

func removeShadowedConfigValues(values map[string]any, prefix string, shadowed map[string]struct{}) {
	for key, value := range values {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if _, exists := shadowed[fullKey]; exists {
			delete(values, key)
			continue
		}
		if nested, ok := value.(map[string]any); ok {
			removeShadowedConfigValues(nested, fullKey, shadowed)
			if len(nested) == 0 {
				delete(values, key)
			}
		}
	}
}

func mergeConfigFile(target *map[string]any, schema map[string]any, filePath string, secretsOnly, cleanupUnknown bool, explicitEmpty map[string]struct{}, sources map[string]ConfigSource, warn func(string), rejectInvalidFile, enforcePermissions bool, shadowed map[string]struct{}, expandEnvironment bool) error {
	if enforcePermissions {
		if err := enforcePrivatePath(filePath, 0o600, false, warn); err != nil {
			return err
		}
	}
	contents, err := os.ReadFile(filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading configuration file %q: %w", filePath, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil {
		if rejectInvalidFile {
			return fmt.Errorf("configuration file %q cannot be parsed: %w", filePath, err)
		}
		warnConfig(warn, fmt.Sprintf("ignoring invalid configuration file %q: %v", filePath, err))
		return nil
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		if rejectInvalidFile {
			return fmt.Errorf("configuration file %q must contain one YAML mapping", filePath)
		}
		warnConfig(warn, fmt.Sprintf("ignoring invalid configuration file %q", filePath))
		return nil
	}
	if !secretsOnly && removeUnknownConfigNodes(document.Content[0], schema) && cleanupUnknown {
		_ = persistUnknownConfigCleanup(filePath, document.Content[0])
	}
	lines := make(map[string]int)
	duplicates := make(map[string]struct{})
	scalarSeen := make(map[string]struct{})
	mappingSeen := make(map[string]struct{})
	layer, err := decodeConfigMapping(document.Content[0], "", lines, duplicates, scalarSeen, mappingSeen)
	if err != nil {
		if rejectInvalidFile {
			return fmt.Errorf("configuration file %q cannot be decoded: %w", filePath, err)
		}
		warnConfig(warn, fmt.Sprintf("ignoring invalid configuration file %q: %v", filePath, err))
		return nil
	}
	if !secretsOnly && len(shadowed) > 0 {
		removeShadowedConfigValues(layer, "", shadowed)
		for key := range shadowed {
			delete(duplicates, key)
		}
	}
	if secretsOnly {
		layer = filterSecrets(layer, "", lines, filePath, warn)
	}
	if rejectInvalidFile {
		if key, ok := firstStructuralMismatch(schema, layer, "", explicitEmpty); ok {
			return fmt.Errorf("configuration file %q has the wrong container type for %q", filePath, key)
		}
	}
	if expandEnvironment {
		layer = expandEnvironmentReferences(layer, os.LookupEnv).(map[string]any)
	}
	validated := validateConfigLayer(schema, layer, "", lines, duplicates, filePath, explicitEmpty, warn)
	kind := "file"
	if secretsOnly {
		kind = "secrets"
	}
	mergeMapWithSource(*target, validated, "", explicitEmpty, sources, ConfigSource{Kind: kind, Name: filePath})
	return nil
}

func removeUnknownConfigNodes(mapping *yaml.Node, schema map[string]any) bool {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return false
	}
	changed := false
	for index := 0; index+1 < len(mapping.Content); {
		keyNode := mapping.Content[index]
		valueNode := mapping.Content[index+1]
		definition, known := schema[keyNode.Value]
		if !known {
			removeUnknownYAMLPair(mapping, index)
			changed = true
			continue
		}
		if childSchema, ok := definition.(map[string]any); ok && len(childSchema) > 0 && valueNode.Kind == yaml.MappingNode {
			if removeUnknownConfigNodes(valueNode, childSchema) {
				changed = true
			}
		}
		index += 2
	}
	return changed
}

func removeUnknownYAMLPair(mapping *yaml.Node, index int) {
	keyNode := mapping.Content[index]
	valueNode := mapping.Content[index+1]
	comments := strings.TrimSpace(strings.Join([]string{keyNode.HeadComment, keyNode.LineComment, valueNode.HeadComment, valueNode.LineComment, valueNode.FootComment}, "\n"))
	if comments != "" {
		if index+2 < len(mapping.Content) {
			nextKey := mapping.Content[index+2]
			nextKey.HeadComment = strings.TrimSpace(comments + "\n" + nextKey.HeadComment)
		} else if index > 0 {
			previousValue := mapping.Content[index-1]
			previousValue.FootComment = strings.TrimSpace(previousValue.FootComment + "\n" + comments)
		} else {
			mapping.FootComment = strings.TrimSpace(mapping.FootComment + "\n" + comments)
		}
	}
	mapping.Content = append(mapping.Content[:index], mapping.Content[index+2:]...)
}

func firstStructuralMismatch(schema, incoming map[string]any, prefix string, explicitEmpty map[string]struct{}) (string, bool) {
	for key, value := range incoming {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if value == nil || isEmptyConfigValue(value) && !isExplicitEmpty(fullKey, explicitEmpty) {
			continue
		}
		definition, known := schema[key]
		if !known {
			continue
		}
		actualMap, actualIsMap := value.(map[string]any)
		definitionMap, definitionIsMap := definition.(map[string]any)
		if actualIsMap && !definitionIsMap {
			return fullKey, true
		}
		if !actualIsMap && definitionIsMap && value != nil {
			return fullKey, true
		}
		if actualIsMap && definitionIsMap && len(definitionMap) > 0 {
			if mismatch, ok := firstStructuralMismatch(definitionMap, actualMap, fullKey, explicitEmpty); ok {
				return mismatch, true
			}
		}
	}
	return "", false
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

func mergeMapWithSource(target, incoming map[string]any, prefix string, explicitEmpty map[string]struct{}, sources map[string]ConfigSource, source ConfigSource) {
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
				if sources != nil {
					sources[fullKey] = source
				}
				continue
			}
			targetMap, ok := target[key].(map[string]any)
			if !ok {
				targetMap = make(map[string]any)
			}
			mergeMapWithSource(targetMap, incomingMap, fullKey, explicitEmpty, sources, source)
			target[key] = targetMap
			continue
		}
		target[key] = cloneValue(value)
		if sources != nil {
			sources[fullKey] = source
		}
	}
}

func markConfigSources(values map[string]any, prefix string, sources map[string]ConfigSource, source ConfigSource) {
	for key, value := range values {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if nested, ok := value.(map[string]any); ok && len(nested) > 0 {
			markConfigSources(nested, fullKey, sources, source)
			continue
		}
		sources[fullKey] = source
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
	if ok {
		return true
	}
	for pattern := range explicitEmpty {
		wildcard := strings.IndexByte(pattern, '*')
		if wildcard < 0 {
			continue
		}
		prefix, suffix := pattern[:wildcard], pattern[wildcard+1:]
		if strings.HasPrefix(key, prefix) && strings.HasSuffix(key, suffix) {
			middle := strings.TrimSuffix(strings.TrimPrefix(key, prefix), suffix)
			if middle != "" && !strings.Contains(middle, ".") {
				return true
			}
		}
	}
	return false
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

func decodeConfigMapping(node *yaml.Node, prefix string, lines map[string]int, duplicates, scalarSeen, mappingSeen map[string]struct{}) (map[string]any, error) {
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("configuration value at %q is not a mapping", prefix)
	}
	output := make(map[string]any)
	for index := 0; index+1 < len(node.Content); index += 2 {
		keyNode, valueNode := node.Content[index], node.Content[index+1]
		if keyNode.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("configuration key at line %d is not a string", keyNode.Line)
		}
		localKey := keyNode.Value
		key := localKey
		if prefix != "" {
			key = prefix + "." + key
		}
		lines[key] = keyNode.Line
		if valueNode.Kind == yaml.MappingNode {
			if _, found := scalarSeen[key]; found {
				duplicates[key] = struct{}{}
			}
			mappingSeen[key] = struct{}{}
			nested, err := decodeConfigMapping(valueNode, key, lines, duplicates, scalarSeen, mappingSeen)
			if err != nil {
				return nil, err
			}
			if previous, ok := output[localKey].(map[string]any); ok {
				mergeParsedMaps(previous, nested)
				output[localKey] = previous
			} else {
				output[localKey] = nested
			}
			continue
		}
		if _, found := scalarSeen[key]; found {
			duplicates[key] = struct{}{}
		}
		if _, found := mappingSeen[key]; found {
			duplicates[key] = struct{}{}
		}
		scalarSeen[key] = struct{}{}
		var value any
		if err := valueNode.Decode(&value); err != nil {
			return nil, fmt.Errorf("decoding setting %q at line %d: %w", key, valueNode.Line, err)
		}
		output[keyNode.Value] = value
	}
	return output, nil
}

func mergeParsedMaps(target, incoming map[string]any) {
	for key, value := range incoming {
		if nested, ok := value.(map[string]any); ok {
			if existing, ok := target[key].(map[string]any); ok {
				mergeParsedMaps(existing, nested)
				continue
			}
		}
		target[key] = value
	}
}

func validateConfigLayer(schema, incoming map[string]any, prefix string, lines map[string]int, duplicates map[string]struct{}, source string, explicitEmpty map[string]struct{}, warn func(string)) map[string]any {
	accepted := make(map[string]any, len(incoming))
	for key, value := range incoming {
		fullKey := key
		if prefix != "" {
			fullKey = prefix + "." + key
		}
		if _, duplicate := duplicates[fullKey]; duplicate {
			warnInvalidConfig(warn, source, lines[fullKey], fullKey, "duplicate setting")
			continue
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
				validated, valid := validateOpenConfigMap(fullKey, actualMap, lines, source, warn)
				if valid {
					accepted[key] = validated
				}
			} else {
				accepted[key] = validateConfigLayer(definitionMap, actualMap, fullKey, lines, duplicates, source, explicitEmpty, warn)
			}
			continue
		}
		validated, valid := validateFlexibleConfigValue(fullKey, definition, value)
		if !valid {
			validated, valid = validateConfigValue(definition, value)
		}
		if valid {
			valid = validateConfigSetting(fullKey, validated)
		}
		if !valid {
			warnInvalidConfig(warn, source, lines[fullKey], fullKey, "wrong value type or invalid value")
			continue
		}
		validated, valid = validateListConfigValue(fullKey, validated, lines, source, warn)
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
		return actual, ok && configListMatches(expected, actual)
	case map[string]any:
		actual, ok := value.(map[string]any)
		return actual, ok
	default:
		return value, reflect.TypeOf(expected) == reflect.TypeOf(value)
	}
	return nil, false
}

func configListMatches(expected, actual []any) bool {
	if len(expected) == 0 || expected[0] == nil {
		return true
	}
	for _, item := range actual {
		switch expectedItem := expected[0].(type) {
		case map[string]any:
			if _, ok := item.(map[string]any); !ok {
				return false
			}
		case string:
			if _, ok := item.(string); !ok {
				return false
			}
		case bool:
			if _, ok := item.(bool); !ok {
				return false
			}
		case int:
			switch item.(type) {
			case int, int64:
			default:
				return false
			}
		case float64:
			switch item.(type) {
			case int, int64, float64:
			default:
				return false
			}
		default:
			if reflect.TypeOf(expectedItem) != reflect.TypeOf(item) {
				return false
			}
		}
	}
	return true
}

func validateFlexibleConfigValue(key string, definition, value any) (any, bool) {
	if key == "update.defer" {
		_, err := ParseBoundedDuration(value, 24*time.Hour, 365*24*time.Hour)
		return value, err == nil
	}
	if isBrandingContentBodyKey(key) {
		if body, ok := value.(string); ok {
			return body, true
		}
		if localized, ok := value.(map[string]any); ok && stringMapValues(localized) {
			return cloneValue(localized), true
		}
	}
	if key == "branding.tagline" {
		if text, ok := value.(string); ok {
			return text, true
		}
		if localized, ok := value.(map[string]any); ok && stringMapValues(localized) {
			return cloneValue(localized), true
		}
	}
	if key == "web.cors" {
		if origins, ok := value.([]any); ok && configListMatches([]any{""}, origins) {
			return cloneValue(origins), true
		}
	}
	if key == "terminal.color" || key == "terminal.emoji" {
		if enabled, ok := value.(bool); ok {
			return strconv.FormatBool(enabled), true
		}
		if text, ok := value.(string); ok && (key == "terminal.color" && strings.EqualFold(strings.TrimSpace(text), "auto") || validBooleanText(text)) {
			return text, true
		}
	}
	if key == "logging.compress" {
		if enabled, ok := value.(bool); ok {
			return strconv.FormatBool(enabled), true
		}
		if text, ok := value.(string); ok && (text == "" || validBooleanText(text)) {
			return text, true
		}
	}
	if key == "server.port" {
		if port, ok := value.(int); ok {
			return port, validPortNumber(port)
		}
		if port, ok := value.(int64); ok {
			return port, port >= 1 && port <= 65535
		}
	}
	if key == "limit.max_active_requests" {
		if count, ok := value.(int); ok {
			return count, count > 0
		}
	}
	return nil, false
}

func validateOpenConfigMap(key string, value map[string]any, lines map[string]int, source string, warn func(string)) (map[string]any, bool) {
	if key == "branding.content" {
		return validateBrandingContent(value, lines, source, warn), true
	}
	if key == "branding.tagline" || key == "seo.meta_tags" || key == "ssl.letsencrypt.dns.credentials" {
		if stringMapValues(value) {
			return cloneValue(value).(map[string]any), true
		}
		warnInvalidConfig(warn, source, lines[key], key, "wrong value type or invalid value")
		return nil, false
	}
	if key == "geoip.content_restrictions" || key == "geoip.presets" {
		for name, raw := range value {
			values, ok := raw.([]any)
			if !ok || !configListMatches([]any{""}, values) {
				warnInvalidConfig(warn, source, lines[key+"."+name], key+"."+name, "wrong value type or invalid value")
				return nil, false
			}
		}
		return cloneValue(value).(map[string]any), true
	}
	return cloneValue(value).(map[string]any), true
}

func validateBrandingContent(value map[string]any, lines map[string]int, source string, warn func(string)) map[string]any {
	accepted := make(map[string]any, len(value))
	for name, raw := range value {
		prefix := "branding.content." + name
		if name != "header" && name != "about" && name != "privacy" && name != "terms" && name != "footer" {
			warnInvalidConfig(warn, source, lines[prefix], prefix, "unknown setting")
			continue
		}
		fields, ok := raw.(map[string]any)
		if !ok {
			warnInvalidConfig(warn, source, lines[prefix], prefix, "wrong value type or invalid value")
			continue
		}
		validFields := make(map[string]any, len(fields))
		for field, fieldValue := range fields {
			fullKey := prefix + "." + field
			switch field {
			case "format":
				format, ok := fieldValue.(string)
				if ok && (format == "md" || format == "html" || format == "txt") && ((name != "header" && name != "footer") || format == "html") {
					validFields[field] = format
				} else {
					warnInvalidConfig(warn, source, lines[fullKey], fullKey, "wrong value type or invalid value")
				}
			case "body":
				if body, ok := fieldValue.(string); ok {
					validFields[field] = body
				} else if localized, ok := fieldValue.(map[string]any); ok && stringMapValues(localized) {
					validFields[field] = cloneValue(localized)
				} else {
					warnInvalidConfig(warn, source, lines[fullKey], fullKey, "wrong value type or invalid value")
				}
			default:
				warnInvalidConfig(warn, source, lines[fullKey], fullKey, "unknown setting")
			}
		}
		accepted[name] = validFields
	}
	return accepted
}

func stringMapValues(value map[string]any) bool {
	for _, item := range value {
		if _, ok := item.(string); !ok {
			return false
		}
	}
	return true
}

func isBrandingContentBodyKey(key string) bool {
	parts := strings.Split(key, ".")
	return len(parts) == 4 && parts[0] == "branding" && parts[1] == "content" && parts[3] == "body"
}

func validateListConfigValue(key string, value any, lines map[string]int, source string, warn func(string)) (any, bool) {
	if key == "compliance.standards" {
		allowed := map[string]struct{}{
			"gdpr": {}, "ccpa": {}, "hipaa": {}, "soc2": {}, "pci_dss": {}, "iso27001": {},
			"fedramp": {}, "lgpd": {}, "pipeda": {}, "appi": {}, "pdpa_th": {}, "pdpa_sg": {},
		}
		entries, ok := value.([]any)
		if !ok {
			return nil, false
		}
		seen := make(map[string]struct{}, len(entries))
		for _, raw := range entries {
			standard, ok := raw.(string)
			if !ok {
				return nil, false
			}
			if _, ok := allowed[standard]; !ok {
				return nil, false
			}
			if _, ok := seen[standard]; ok {
				return nil, false
			}
			seen[standard] = struct{}{}
		}
		return value, true
	}
	if key == "notify.email.events" {
		allowed := map[string]struct{}{
			"backup_failed": {}, "ssl_expiring": {}, "ssl_renewal_failed": {}, "security_alert": {},
			"scheduler_error": {}, "update_installed": {}, "update_failed": {}, "update_staged": {},
			"maintenance_entered": {}, "maintenance_recovered": {}, "startup": {}, "shutdown": {},
			"backup_complete": {}, "ssl_renewed": {}, "update_available": {}, "ip_blocked": {},
		}
		entries, ok := value.([]any)
		if !ok {
			return nil, false
		}
		seen := make(map[string]struct{}, len(entries))
		for _, raw := range entries {
			event, ok := raw.(string)
			if !ok {
				return nil, false
			}
			if _, ok := allowed[event]; !ok {
				return nil, false
			}
			if _, ok := seen[event]; ok {
				return nil, false
			}
			seen[event] = struct{}{}
		}
		return value, true
	}
	if key == "proxy.trusted" {
		entries, ok := value.([]any)
		if !ok {
			return nil, false
		}
		for _, entry := range entries {
			text, ok := entry.(string)
			if !ok || !validIPOrCIDR(text) {
				return nil, false
			}
		}
		return value, true
	}
	if key != "security.allowlist" && key != "security.ip_block.addresses" {
		return value, true
	}
	entryLabel := "allowlist"
	if key == "security.ip_block.addresses" {
		entryLabel = "blocked IP"
	}
	entries, ok := value.([]any)
	if !ok {
		return nil, false
	}
	accepted := make([]any, 0, len(entries))
	for _, item := range entries {
		if text, ok := item.(string); ok {
			if validIPOrCIDR(text) {
				accepted = append(accepted, text)
			} else {
				warnInvalidConfig(warn, source, lines[key], key, "invalid "+entryLabel+" entry")
			}
			continue
		}
		entry, ok := item.(map[string]any)
		if !ok {
			warnInvalidConfig(warn, source, lines[key], key, "invalid "+entryLabel+" entry")
			continue
		}
		cidr, ok := entry["cidr"].(string)
		if !ok || !validIPOrCIDR(cidr) {
			warnInvalidConfig(warn, source, lines[key], key, "invalid "+entryLabel+" entry")
			continue
		}
		valid := true
		for field, raw := range entry {
			if field != "cidr" && field != "description" {
				valid = false
				break
			}
			if field == "description" {
				if _, ok := raw.(string); !ok {
					valid = false
					break
				}
			}
		}
		if valid {
			accepted = append(accepted, cloneValue(entry))
		} else {
			warnInvalidConfig(warn, source, lines[key], key, "invalid "+entryLabel+" entry")
		}
	}
	return accepted, true
}

func validIPOrCIDR(value string) bool {
	value = strings.TrimSpace(value)
	if net.ParseIP(value) != nil {
		return true
	}
	_, _, err := net.ParseCIDR(value)
	return err == nil
}

func validBooleanText(value string) bool {
	_, err := ParseBool(value)
	return err == nil
}

func validateConfigSetting(key string, value any) bool {
	if parts := strings.Split(key, "."); len(parts) == 4 && parts[0] == "branding" && parts[1] == "content" && parts[3] == "format" {
		format, ok := value.(string)
		if !ok || format != "md" && format != "html" && format != "txt" {
			return false
		}
		if (parts[2] == "header" || parts[2] == "footer") && format != "html" {
			return false
		}
	}
	if values, ok := configEnums[key]; ok {
		text, ok := value.(string)
		if !ok {
			return false
		}
		if text != "" || !isExplicitEmpty(key, ExplicitEmptyKeys()) {
			if _, allowed := values[text]; !allowed {
				return false
			}
		}
	}
	if bounds, ok := configRanges[key]; ok {
		number, ok := numericConfigValue(value)
		if !ok || number < bounds.minimum || number > bounds.maximum {
			return false
		}
	}
	if values, ok := configIntegerEnums[key]; ok {
		number, ok := numericConfigValue(value)
		if !ok {
			return false
		}
		if _, allowed := values[int64(number)]; !allowed || number != float64(int64(number)) {
			return false
		}
	}
	if bounds, ok := configDurationRanges[key]; ok {
		var duration time.Duration
		var err error
		if key == "update.defer" {
			duration, err = ParseBoundedDuration(value, 24*time.Hour, bounds.maximum)
		} else {
			text, ok := value.(string)
			if !ok {
				return false
			}
			duration, err = ParseDuration(text, 0)
		}
		if err != nil || duration < bounds.minimum || duration > bounds.maximum {
			return false
		}
	}
	if key == "security.reports.retention" {
		var text string
		switch actual := value.(type) {
		case string:
			text = actual
		case int:
			text = strconv.Itoa(actual)
		case int64:
			text = strconv.FormatInt(actual, 10)
		default:
			return false
		}
		_, err := ParseDuration(text, 24*time.Hour)
		return err == nil
	}
	if key == "server.port" {
		return validPortSetting(value)
	}
	if key == "server.address" {
		text, ok := value.(string)
		if !ok {
			return false
		}
		text = strings.Trim(text, "[]")
		return text == "::" || text == "0.0.0.0" || net.ParseIP(text) != nil
	}
	if key == "server.base_path" {
		text, ok := value.(string)
		if !ok {
			return false
		}
		if key == "server.base_path" && (text == "" || text == "/") {
			return true
		}
		_, err := NormalizePath(text)
		return err == nil
	}
	if key == "logging.audit_log.file" {
		text, ok := value.(string)
		if !ok || len(text) < 1 || len(text) > 64 || !validAuditFilename(text) || strings.HasSuffix(text, ".anchor") {
			return false
		}
		switch text {
		case "server.log", "access.log", "error.log", "security.log", "debug.log":
			return false
		}
	}
	if key == "privacy.data.sharing" {
		entries, ok := value.([]any)
		if !ok {
			return false
		}
		for _, item := range entries {
			entry, ok := item.(map[string]any)
			if !ok || len(entry) != 3 {
				return false
			}
			for _, field := range []string{"condition", "when", "data"} {
				if _, ok := entry[field].(string); !ok {
					return false
				}
			}
		}
	}
	if key == "logging.retention" || key == "logging.audit_log.retention" {
		if count, ok := value.(int); ok {
			return count >= 0
		}
		text, ok := value.(string)
		return ok && validRetentionValue(text)
	}
	if key == "backup.retention.max_size" {
		text, ok := value.(string)
		return ok && validRetentionValue(text)
	}
	if key == "branding.accent" {
		text, ok := value.(string)
		if !ok || text == "" {
			return ok
		}
		if len(text) != 7 || text[0] != '#' {
			return false
		}
		for _, character := range text[1:] {
			if (character < '0' || character > '9') && (character < 'A' || character > 'F') && (character < 'a' || character > 'f') {
				return false
			}
		}
	}
	if key == "terminal.color" {
		text, ok := value.(string)
		return ok && (strings.EqualFold(strings.TrimSpace(text), "auto") || validBooleanText(text))
	}
	return true
}

type numericRange struct {
	minimum float64
	maximum float64
}

var configEnums = map[string]map[string]struct{}{
	"provider.type":                 enumSet("openai-compatible", "anthropic-compatible"),
	"server.mode":                   enumSet("production", "development", "debug"),
	"db.cache.type":                 enumSet("none", "memory", "valkey", "redis"),
	"db.driver":                     enumSet("sqlite", "libsql"),
	"logging.level":                 enumSet("debug", "info", "warn", "error"),
	"logging.access_log.format":     enumSet("apache", "apache_common", "nginx", "json", "custom"),
	"logging.security_log.format":   enumSet("fail2ban", "syslog", "cef", "json", "text"),
	"logging.syslog.transport":      enumSet("udp", "tcp", "tls"),
	"logging.syslog.facility":       enumSet("kern", "user", "mail", "daemon", "auth", "syslog", "lpr", "news", "uucp", "cron", "authpriv", "ftp", "local0", "local1", "local2", "local3", "local4", "local5", "local6", "local7"),
	"db.cache.tls.mode":             enumSet("off", "require", "verify-ca", "verify-full"),
	"ssl.min_version":               enumSet("TLS1.2", "TLS1.3"),
	"ssl.letsencrypt.challenge":     enumSet("http-01", "tls-alpn-01", "dns-01"),
	"web.csp.mode":                  enumSet("enforce", "report-only", "off"),
	"geoip.unknown":                 enumSet("allow", "block"),
	"analytics.provider":            enumSet("google", "matomo", "piwik", "owa", "fathom", "plausible", "umami", "simple", "cloudflare", "none"),
	"seo.twitter.card":              enumSet("summary", "summary_large_image"),
	"page.contact.captcha.provider": enumSet("simple", "recaptcha", "hcaptcha"),
	"notify.email.smtp.tls.mode":    enumSet("auto", "starttls", "tls", "none"),
	"branding.theme":                enumSet("dark", "light", "auto"),
}

var configRanges = map[string]numericRange{
	"compression.level":               {minimum: 0, maximum: 9},
	"web.headers.nel_sample_rate":     {minimum: 0, maximum: 1},
	"web.csp.reports_sample_rate":     {minimum: 0, maximum: 1},
	"url_detection.min_samples":       {minimum: 1, maximum: 1000},
	"backup.retention.daily":          {minimum: 1, maximum: 365},
	"backup.retention.weekly":         {minimum: 0, maximum: 52},
	"backup.retention.monthly":        {minimum: 0, maximum: 12},
	"backup.retention.yearly":         {minimum: 0, maximum: 10},
	"limit.rate.read.requests":        {minimum: 1, maximum: 1_000_000},
	"limit.rate.write.requests":       {minimum: 1, maximum: 1_000_000},
	"limit.rate.health.requests":      {minimum: 1, maximum: 1_000_000},
	"limit.rate.token_ops.requests":   {minimum: 1, maximum: 1_000_000},
	"limit.rate.auth_failures.per_ip": {minimum: 1, maximum: 1_000_000},
	"limit.rate.upload.requests":      {minimum: 1, maximum: 1_000_000},
	"limit.rate.per_client_max":       {minimum: 1, maximum: 1_000_000},
	"notify.email.smtp.port":          {minimum: 1, maximum: 65535},
}

var configIntegerEnums map[string]map[int64]struct{}

var configDurationRanges = map[string]struct {
	minimum time.Duration
	maximum time.Duration
}{
	"url_detection.sample_window": {minimum: time.Minute, maximum: 24 * time.Hour},
	"provider.timeout":            {minimum: time.Millisecond, maximum: 10 * time.Minute},
	"update.defer":                {minimum: 0, maximum: 365 * 24 * time.Hour},
}

func enumSet(values ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(values))
	for _, value := range values {
		set[value] = struct{}{}
	}
	return set
}

func numericConfigValue(value any) (float64, bool) {
	switch actual := value.(type) {
	case int:
		return float64(actual), true
	case int64:
		return float64(actual), true
	case float64:
		return actual, true
	default:
		return 0, false
	}
}

func validPortNumber(port int) bool {
	return port >= 1 && port <= 65535
}

func validPortSetting(value any) bool {
	switch port := value.(type) {
	case int:
		return validPortNumber(port)
	case int64:
		return port >= 1 && port <= 65535
	case string:
		if port == "" || port == "{random}" {
			return true
		}
		parts := strings.Split(port, ",")
		if len(parts) == 0 || len(parts) > 2 {
			return false
		}
		for _, part := range parts {
			parsed, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil || !validPortNumber(parsed) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func validRetentionValue(value string) bool {
	if value == "none" || value == "forever" {
		return true
	}
	if len(value) == 0 {
		return false
	}
	index := 0
	for index < len(value) && value[index] >= '0' && value[index] <= '9' {
		index++
	}
	if index == 0 {
		return false
	}
	if index == len(value) {
		return true
	}
	return index == len(value)-1 && strings.ContainsRune("dwm", rune(value[index]))
}

func validAuditFilename(value string) bool {
	for _, character := range value {
		if character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '.' || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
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
		if fullKey == "ssl.letsencrypt.dns.credentials" {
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
	if strings.Contains(key, ".token.") || strings.Contains(key, ".webhooks.") || key == "metric.loki.push_token" || key == "metric.loki.status_token" || key == "metric.loki.user" || key == "metric.loki.password" {
		return true
	}
	if key == "security.encryption_key" || key == "security.encryption_key_version" || key == "ssl.letsencrypt.dns.credentials" {
		return true
	}
	if key == "db.url" || key == "db.cache.url" {
		text, ok := value.(string)
		if !ok {
			return false
		}
		parsed, err := url.Parse(text)
		if err != nil {
			return strings.Contains(text, "@") || hasCredentialQueryName(text)
		}
		if parsed.User != nil {
			return true
		}
		query := parsed.Query()
		for name := range query {
			switch strings.ToLower(name) {
			case "token", "access_token", "auth", "auth_token", "authtoken", "jwt", "password", "pwd", "api_key", "apikey", "secret":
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

// IsSecretConfigValue reports whether a configuration value must be masked in
// operator-facing output.
func IsSecretConfigValue(key string, value any) bool {
	return isSecretConfigKey(key, value)
}

func hasCredentialQueryName(value string) bool {
	queryIndex := strings.IndexByte(value, '?')
	if queryIndex < 0 {
		return false
	}
	query := value[queryIndex+1:]
	for _, parameter := range strings.Split(query, "&") {
		name, _, _ := strings.Cut(parameter, "=")
		switch strings.ToLower(name) {
		case "token", "access_token", "auth", "auth_token", "authtoken", "jwt", "password", "pwd", "api_key", "apikey", "secret":
			return true
		}
	}
	return false
}
