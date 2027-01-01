package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

var builtInContactRoles = [...]string{"admin", "security", "abuse", "general"}
var builtInWebhookTransports = [...]string{"telegram", "discord", "slack", "generic"}

// EnsureContactWebhookSecrets creates missing signing secrets for configured
// outbound contact webhooks and returns the keys it generated.
func EnsureContactWebhookSecrets(configDir string) ([]string, error) {
	values, err := LoadFiles(configDir, DefaultValues(), ExplicitEmptyKeys(), nil)
	if err != nil {
		return nil, fmt.Errorf("loading contact webhook settings from %s for contact.{role}.webhooks.{transport}_secret: %w", filepath.Join(configDir, "secrets.yml"), err)
	}
	generatedValues := make(map[string]any)
	for _, role := range builtInContactRoles {
		for _, transport := range builtInWebhookTransports {
			urlKey := "contact." + role + ".webhooks." + transport
			webhookURL, _ := lookupConfigValueAtPath(values, urlKey).(string)
			if strings.TrimSpace(webhookURL) == "" {
				continue
			}
			secretKey := urlKey + "_secret"
			secret, _ := lookupConfigValueAtPath(values, secretKey).(string)
			if secret != "" {
				continue
			}
			secretBytes := make([]byte, 32)
			if _, err := rand.Read(secretBytes); err != nil {
				return nil, fmt.Errorf("generating contact webhook secret %s: %w", secretKey, err)
			}
			generatedValues[secretKey] = hex.EncodeToString(secretBytes)
		}
	}
	if len(generatedValues) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(generatedValues))
	for key := range generatedValues {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	secretPath := filepath.Join(configDir, "secrets.yml")
	if err := WriteConfigValues(secretPath, generatedValues, ""); err != nil {
		return nil, fmt.Errorf("persisting contact webhook secrets to %s for keys %s: %w", secretPath, strings.Join(keys, ", "), err)
	}
	return keys, nil
}
