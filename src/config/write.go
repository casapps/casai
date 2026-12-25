package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// WriteConfigValue atomically changes one YAML setting while retaining other nodes and comments.
func WriteConfigValue(filePath, dottedKey string, value any, newFileHeader string) error {
	segments := strings.Split(dottedKey, ".")
	if dottedKey == "" || len(segments) > 4 {
		return errors.New("invalid configuration key")
	}
	for _, segment := range segments {
		if segment == "" || strings.ContainsAny(segment, " \t\r\n") {
			return errors.New("invalid configuration key")
		}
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
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return errors.New("configuration document must contain a YAML mapping")
	}

	valueBytes, err := yaml.Marshal(value)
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
	if err := setYAMLNode(document.Content[0], segments, encodedValue.Content[0]); err != nil {
		return err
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
