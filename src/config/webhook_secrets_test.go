package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestEnsureContactWebhookSecretsPersistsOnlyConfiguredTransports(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverPath, []byte("contact:\n  admin:\n    webhooks:\n      generic: https://hooks.example.test/admin\n  security:\n    webhooks:\n      slack: https://hooks.example.test/security\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	generated, err := EnsureContactWebhookSecrets(configDir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"contact.admin.webhooks.generic_secret",
		"contact.security.webhooks.slack_secret",
	}
	if len(generated) != len(want) {
		t.Fatalf("generated keys = %#v, want %v", generated, want)
	}
	for _, key := range want {
		found := false
		for _, actual := range generated {
			found = found || actual == key
		}
		if !found {
			t.Errorf("generated keys %#v do not include %s", generated, key)
		}
	}

	secretPath := filepath.Join(configDir, "secrets.yml")
	info, err := os.Stat(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secrets.yml mode = %04o, want 0600", info.Mode().Perm())
	}
	contents, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "https://hooks.example.test") {
		t.Fatalf("webhook URLs were copied into secrets.yml: %s", contents)
	}
	secretPattern := regexp.MustCompile(`(?m)^\s+(generic_secret|slack_secret): ([a-f0-9]{64})$`)
	if found := secretPattern.FindAllStringSubmatch(string(contents), -1); len(found) != 2 {
		t.Fatalf("generated webhook secrets are missing or malformed: %s", contents)
	}

	generatedAgain, err := EnsureContactWebhookSecrets(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(generatedAgain) != 0 {
		t.Fatalf("second startup generated duplicate secrets: %#v", generatedAgain)
	}
}

func TestEnsureContactWebhookSecretsDoesNothingWithoutConfiguredURLs(t *testing.T) {
	if generated, err := EnsureContactWebhookSecrets(t.TempDir()); err != nil || len(generated) != 0 {
		t.Fatalf("unconfigured webhook secrets = %#v, error %v", generated, err)
	}
}

func TestEnsureContactWebhookSecretsWriteFailureNamesFileAndKeys(t *testing.T) {
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("contact:\n  admin:\n    webhooks:\n      generic: https://hooks.example.test/admin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(configDir, "secrets.yml")
	if err := os.Mkdir(secretPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureContactWebhookSecrets(configDir); err == nil || !strings.Contains(err.Error(), secretPath) || !strings.Contains(err.Error(), "contact.{role}.webhooks.{transport}_secret") {
		t.Fatalf("secret write failure = %v, want file and key names", err)
	}
}
