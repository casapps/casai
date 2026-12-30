package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDNSCredentialsEncryptsAndMigratesPlaintext(t *testing.T) {
	configDir := t.TempDir()
	key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "security:\n  encryption_key: "+key+"\n  encryption_key_version: 1\n")
	serverPath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, serverPath, "ssl:\n  letsencrypt:\n    dns_credentials:\n      CF_DNS_API_TOKEN: secret-value\n")
	credentials, err := LoadDNSCredentials(configDir, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if credentials["CF_DNS_API_TOKEN"] != "secret-value" {
		t.Fatalf("credential value = %q", credentials["CF_DNS_API_TOKEN"])
	}
	serverContents, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverContents), "secret-value") {
		t.Fatal("plaintext credential remained in server.yml")
	}
	secretContents, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secretContents), "enc:v1:") || strings.Contains(string(secretContents), "secret-value") {
		t.Fatal("credential was not encrypted in secrets.yml")
	}
}

func TestLoadDNSCredentialsRejectsUnreadableCiphertext(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "security:\n  encryption_key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\nssl:\n  letsencrypt:\n    dns_credentials:\n      CF_DNS_API_TOKEN: enc:v1:invalid\n")
	if _, err := LoadDNSCredentials(configDir, func(string) {}); err == nil {
		t.Fatal("LoadDNSCredentials accepted invalid ciphertext")
	}
}

func TestDNSCredentialWritesInvalidateValidation(t *testing.T) {
	configDir := t.TempDir()
	if err := EnsureEncryptionKey(configDir); err != nil {
		t.Fatal(err)
	}
	called := 0
	SetDNSCredentialChangeHook(func() error {
		called++
		return nil
	})
	t.Cleanup(func() { SetDNSCredentialChangeHook(nil) })
	if err := WriteEffectiveConfigValue(configDir, "ssl.letsencrypt.dns_provider", "cloudflare", ConfigSource{Kind: "default"}); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("DNS validation invalidation calls = %d, want 1", called)
	}
	if err := WriteEffectiveConfigValue(configDir, "ssl.letsencrypt.dns_credentials.CF_DNS_API_TOKEN", "sensitive-value", ConfigSource{Kind: "default"}); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(contents), "sensitive-value") || !strings.Contains(string(contents), "enc:v1:") {
		t.Fatal("direct DNS credential write did not use encrypted storage")
	}
}
