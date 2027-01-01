package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// WriteConfigValue atomically changes one YAML setting while retaining other nodes and comments.
func WriteConfigValue(filePath, dottedKey string, value any, newFileHeader string) error {
	return WriteConfigValues(filePath, map[string]any{dottedKey: value}, newFileHeader)
}

// WriteConfigValues atomically changes multiple YAML settings while retaining other nodes and comments.
func WriteConfigValues(filePath string, values map[string]any, newFileHeader string) error {
	if len(values) == 0 {
		return errors.New("configuration values are required")
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := validateConfigDottedKey(key); err != nil {
			return err
		}
	}
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}

	contents, err := os.ReadFile(filePath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("reading configuration file: %w", err)
	}
	document := &yaml.Node{Kind: yaml.DocumentNode}
	if len(contents) == 0 {
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
		if newFileHeader != "" && os.IsNotExist(err) {
			document.Content[0].HeadComment = strings.TrimPrefix(newFileHeader, "# ")
		}
	} else if err := yaml.Unmarshal(contents, document); err != nil {
		return fmt.Errorf("parsing configuration file: %w", err)
	}
	if len(document.Content) == 0 {
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map", HeadComment: document.HeadComment}}
		document.HeadComment = ""
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("configuration document must contain a YAML mapping")
	}
	for _, key := range keys {
		valueBytes, err := yaml.Marshal(values[key])
		if err != nil {
			return fmt.Errorf("encoding configuration value: %w", err)
		}
		var encodedValue yaml.Node
		if err := yaml.Unmarshal(valueBytes, &encodedValue); err != nil {
			return fmt.Errorf("decoding configuration value: %w", err)
		}
		if len(encodedValue.Content) != 1 {
			return errors.New("configuration value did not encode as one YAML node")
		}
		if err := setYAMLNode(document.Content[0], strings.Split(key, "."), encodedValue.Content[0]); err != nil {
			return err
		}
	}

	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(document.Content[0]); err != nil {
		return fmt.Errorf("encoding configuration file: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("finishing configuration file: %w", err)
	}
	return atomicWritePrivate(filePath, output.Bytes())
}

// ReplaceConfigValues atomically replaces a file with only the supplied dotted
// settings, which is used when an installation reset keeps connection values.
func ReplaceConfigValues(filePath string, values map[string]any) error {
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}
	nested := make(map[string]any)
	for key, value := range values {
		if err := validateConfigDottedKey(key); err != nil {
			return err
		}
		setDefaultValue(nested, strings.Split(key, "."), value)
	}
	contents, err := yaml.Marshal(nested)
	if err != nil {
		return fmt.Errorf("encoding replacement configuration: %w", err)
	}
	return atomicWritePrivate(filePath, contents)
}

func validateConfigDottedKey(dottedKey string) error {
	segments := strings.Split(dottedKey, ".")
	if !validConfigKeyDepth(dottedKey, len(segments)) {
		return errors.New("invalid configuration key")
	}
	for _, segment := range segments {
		if segment == "" || strings.ContainsAny(segment, " \t\r\n") {
			return errors.New("invalid configuration key")
		}
	}
	return nil
}

// WriteEffectiveConfigValue updates the file that supplies a key, with credentials in secrets.yml.
func WriteEffectiveConfigValue(configDir, dottedKey string, value any, source ConfigSource) error {
	if dottedKey == "server.spec_version" {
		return errors.New("server.spec_version is recorded state and cannot be edited as a setting")
	}
	if isDNSCredentialSetting(dottedKey) && dnsCredentialValueChanges(configDir, dottedKey, value) {
		if err := invalidateDNSCredentialValidation(); err != nil {
			return fmt.Errorf("clearing DNS credential validation before configuration change: %w", err)
		}
	}
	if strings.HasPrefix(dottedKey, "ssl.letsencrypt.dns.credentials.") && !strings.HasSuffix(dottedKey, ".DNSUPDATE_TSIG_FILE") {
		if raw, ok := value.(string); ok && !strings.HasPrefix(raw, encryptedValuePrefix) {
			values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), nil)
			if err != nil {
				return err
			}
			key, err := loadOrCreateEncryptionKey(configDir, values)
			if err != nil {
				return err
			}
			encoded, err := encryptConfigSecret(key, raw)
			if err != nil {
				return fmt.Errorf("encrypting DNS credential %s failed", strings.TrimPrefix(dottedKey, "ssl.letsencrypt.dns.credentials."))
			}
			value = encryptedValuePrefix + encoded
		}
	}
	return writeEffectiveConfigValue(configDir, dottedKey, value, source)
}

func writeEffectiveConfigValue(configDir, dottedKey string, value any, source ConfigSource) error {
	if err := validateWritableConfigKey(dottedKey); err != nil {
		return err
	}
	if err := validateEffectiveConfigValue(dottedKey, value); err != nil {
		return err
	}
	if source.Kind == "environment" || source.Kind == "flag" {
		return fmt.Errorf("configuration key %q is read-only because its source is %s", dottedKey, source.Kind)
	}
	secret := isConfigCredential(dottedKey, value)
	if secret && source.Kind == "secrets" {
		path := filepath.Join(configDir, "secrets.yml")
		if err := WriteConfigValue(path, dottedKey, value, ""); err != nil {
			return fmt.Errorf("writing configuration source %q: %w", path, err)
		}
		return nil
	}
	if secret && source.Kind == "file" {
		if source.Name == "" {
			return fmt.Errorf("configuration source for %q has no file path", dottedKey)
		}
		if err := preflightConfigSourceWrite(source.Name); err != nil {
			return fmt.Errorf("configuration source %q is not writable: %w", source.Name, err)
		}
		if err := ensureConfigBackup(source.Name); err != nil {
			return fmt.Errorf("backing up credential source %q: %w", source.Name, err)
		}
		secretPath := filepath.Join(configDir, "secrets.yml")
		if err := WriteConfigValue(secretPath, dottedKey, value, ""); err != nil {
			return fmt.Errorf("writing credential to %q: %w", secretPath, err)
		}
		if err := RemoveConfigValue(source.Name, dottedKey); err != nil {
			return fmt.Errorf("credential saved in secrets.yml but could not be removed from %q: %w", source.Name, err)
		}
		return nil
	}
	if secret {
		if source.Kind != "default" {
			return fmt.Errorf("cannot write credential %q from source %q", dottedKey, source.Kind)
		}
		secretPath := filepath.Join(configDir, "secrets.yml")
		if err := WriteConfigValue(secretPath, dottedKey, value, ""); err != nil {
			return fmt.Errorf("writing credential to %q: %w", secretPath, err)
		}
		return nil
	}
	if source.Kind == "secrets" {
		return fmt.Errorf("cannot write non-credential key %q to secrets.yml", dottedKey)
	}
	if source.Kind == "file" {
		if source.Name == "" {
			return fmt.Errorf("configuration source for %q has no file path", dottedKey)
		}
		if err := WriteConfigValue(source.Name, dottedKey, value, ""); err != nil {
			return fmt.Errorf("writing configuration source %q: %w", source.Name, err)
		}
		return nil
	}
	if source.Kind == "default" {
		const header = "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md."
		path := filepath.Join(configDir, "server.yml")
		if err := WriteConfigValue(path, dottedKey, value, header); err != nil {
			return fmt.Errorf("writing configuration source %q: %w", path, err)
		}
		return nil
	}
	return fmt.Errorf("cannot write configuration key %q from source %q", dottedKey, source.Kind)
}

func validateEffectiveConfigValue(dottedKey string, value any) error {
	input := make(map[string]any)
	setDefaultValue(input, strings.Split(dottedKey, "."), value)
	validated := validateConfigLayer(DefaultValues(), input, "", nil, nil, "write", ExplicitEmptyKeys(), func(string) {})
	if !hasConfigPath(validated, strings.Split(dottedKey, ".")) {
		return fmt.Errorf("invalid value for configuration key %q", dottedKey)
	}
	return nil
}

func hasConfigPath(values map[string]any, segments []string) bool {
	if len(segments) == 0 {
		return false
	}
	current := values
	for _, segment := range segments[:len(segments)-1] {
		nested, ok := current[segment].(map[string]any)
		if !ok {
			return false
		}
		current = nested
	}
	_, ok := current[segments[len(segments)-1]]
	return ok
}

// RemoveConfigValue atomically removes one YAML setting while preserving other nodes and comments.
func RemoveConfigValue(filePath, dottedKey string) error {
	if err := validateWritableConfigKey(dottedKey); err != nil {
		return err
	}
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}
	contents, err := os.ReadFile(filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading configuration file: %w", err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(contents, &document); err != nil {
		return fmt.Errorf("parsing configuration file: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("configuration document must contain a YAML mapping")
	}
	segments := strings.Split(dottedKey, ".")
	removed, err := removeYAMLNode(document.Content[0], segments)
	if err != nil {
		return err
	}
	if !removed {
		return nil
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(document.Content[0]); err != nil {
		return fmt.Errorf("encoding configuration file: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("finishing configuration file: %w", err)
	}
	return atomicWritePrivate(filePath, output.Bytes())
}

func validateConfigWriteTarget(filePath string) error {
	info, err := os.Lstat(filePath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("checking configuration write target: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("configuration symlink targets are read-only")
	}
	if !info.Mode().IsRegular() {
		return errors.New("configuration write target is not a regular file")
	}
	return nil
}

func preflightConfigSourceWrite(filePath string) error {
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}
	if _, err := os.Stat(filePath); err != nil {
		return err
	}
	return preflightConfigDestinationWrite(filePath)
}

func preflightConfigDestinationWrite(filePath string) error {
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(filePath), ".casai-config-check-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	if err := temporary.Chmod(0o600); err != nil {
		closeErr := temporary.Close()
		removeErr := os.Remove(temporaryPath)
		return errors.Join(err, closeErr, removeErr)
	}
	if err := temporary.Close(); err != nil {
		removeErr := os.Remove(temporaryPath)
		return errors.Join(err, removeErr)
	}
	if err := os.Remove(temporaryPath); err != nil {
		return err
	}
	return nil
}

func validateWritableConfigKey(dottedKey string) error {
	segments := strings.Split(dottedKey, ".")
	if !validConfigKeyDepth(dottedKey, len(segments)) {
		return errors.New("invalid configuration key")
	}
	for _, segment := range segments {
		if segment == "" || strings.ContainsAny(segment, " \t\r\n") {
			return errors.New("invalid configuration key")
		}
	}
	return nil
}

func validConfigKeyDepth(dottedKey string, depth int) bool {
	return dottedKey != "" && (depth <= 4 || dottedKey == "notify.email.smtp.tls.mode" || strings.HasPrefix(dottedKey, "ssl.letsencrypt.dns.credentials."))
}

func isConfigCredential(dottedKey string, value any) bool {
	if strings.HasSuffix(dottedKey, ".DNSUPDATE_TSIG_FILE") || dottedKey == "DNSUPDATE_TSIG_FILE" {
		return false
	}
	if strings.HasPrefix(dottedKey, "ssl.letsencrypt.dns.credentials.") {
		return true
	}
	if dottedKey == "ssl.letsencrypt.dns.credentials" {
		return false
	}
	return isSecretConfigKey(dottedKey, value)
}

func removeYAMLNode(mapping *yaml.Node, segments []string) (bool, error) {
	if mapping.Kind != yaml.MappingNode {
		return false, errors.New("configuration key parent is not a YAML mapping")
	}
	for index := 0; index+1 < len(mapping.Content); index += 2 {
		keyNode := mapping.Content[index]
		if keyNode.Tag != "!!str" || keyNode.Value != segments[0] {
			continue
		}
		if len(segments) > 1 {
			return removeYAMLNode(mapping.Content[index+1], segments[1:])
		}
		mapping.Content = append(mapping.Content[:index], mapping.Content[index+2:]...)
		return true, nil
	}
	return false, nil
}

func setYAMLNode(mapping *yaml.Node, segments []string, value *yaml.Node) error {
	if mapping.Kind != yaml.MappingNode {
		return errors.New("configuration key parent is not a YAML mapping")
	}
	for index := 0; index < len(mapping.Content); index += 2 {
		keyNode := mapping.Content[index]
		if keyNode.Tag != "!!str" || keyNode.Value != segments[0] {
			continue
		}
		valueNode := mapping.Content[index+1]
		if len(segments) == 1 {
			value.HeadComment = valueNode.HeadComment
			value.LineComment = valueNode.LineComment
			value.FootComment = valueNode.FootComment
			mapping.Content[index+1] = value
			return nil
		}
		return setYAMLNode(valueNode, segments[1:], value)
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: segments[0]}
	if len(segments) == 1 {
		mapping.Content = append(mapping.Content, keyNode, value)
		return nil
	}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	mapping.Content = append(mapping.Content, keyNode, child)
	return setYAMLNode(child, segments[1:], value)
}

func atomicWritePrivate(filePath string, contents []byte) (returnErr error) {
	directory := filepath.Dir(filePath)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("creating configuration directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".casai-config-*")
	if err != nil {
		return fmt.Errorf("creating configuration staging file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer func() {
		if _, err := os.Lstat(temporaryPath); err == nil {
			if removeErr := os.Remove(temporaryPath); removeErr != nil && returnErr == nil {
				returnErr = fmt.Errorf("removing configuration staging file: %w", removeErr)
			}
		} else if !os.IsNotExist(err) && returnErr == nil {
			returnErr = fmt.Errorf("checking configuration staging file cleanup: %w", err)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return errors.Join(fmt.Errorf("setting configuration file permissions: %w", err), temporary.Close())
	}
	if _, err := temporary.Write(contents); err != nil {
		return errors.Join(fmt.Errorf("writing configuration staging file: %w", err), temporary.Close())
	}
	if err := temporary.Sync(); err != nil {
		return errors.Join(fmt.Errorf("syncing configuration staging file: %w", err), temporary.Close())
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("closing configuration staging file: %w", err)
	}
	if err := os.Rename(temporaryPath, filePath); err != nil {
		return fmt.Errorf("replacing configuration file: %w", err)
	}
	directoryHandle, err := os.Open(directory)
	if err != nil {
		return fmt.Errorf("opening configuration directory for sync: %w", err)
	}
	if err := directoryHandle.Sync(); err != nil {
		return errors.Join(fmt.Errorf("syncing configuration directory: %w", err), directoryHandle.Close())
	}
	if err := directoryHandle.Close(); err != nil {
		return fmt.Errorf("closing configuration directory: %w", err)
	}
	return nil
}

func ensureConfigBackup(filePath string) error {
	info, err := os.Lstat(filePath)
	if err != nil {
		return fmt.Errorf("checking configuration backup source: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("configuration backup source is not a regular file")
	}
	contents, err := os.ReadFile(filePath)
	if err != nil {
		return fmt.Errorf("reading configuration backup source: %w", err)
	}
	if err := atomicWritePrivate(filePath+".bak", contents); err != nil {
		return fmt.Errorf("writing configuration backup: %w", err)
	}
	return nil
}

func persistUnknownConfigCleanup(filePath string, root *yaml.Node) error {
	if err := validateConfigWriteTarget(filePath); err != nil {
		return err
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(root); err != nil {
		return fmt.Errorf("encoding cleaned configuration: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return fmt.Errorf("finishing cleaned configuration: %w", err)
	}
	if err := ensureConfigBackup(filePath); err != nil {
		return err
	}
	return atomicWritePrivate(filePath, output.Bytes())
}
