package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDNSCredentialsMovesAndEncryptsPlaintext(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	original := "ssl:\n  letsencrypt:\n    dns:\n      credentials:\n        CF_DNS_API_TOKEN: secret-value\n"
	writeConfigFile(t, serverPath, original)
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
		t.Fatalf("server.yml retained the credential: %s", serverContents)
	}
	secretContents, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secretContents), "secret-value") || !strings.Contains(string(secretContents), "enc:v1:") {
		t.Fatalf("DNS credential was not encrypted in secrets.yml: %s", secretContents)
	}
}

func TestMoveOperatorCredentialsToSecrets(t *testing.T) {
	configDir := t.TempDir()
	serverPath := filepath.Join(configDir, "server.yml")
	writeConfigFile(t, serverPath, "provider:\n  api_key: provider-secret\n")
	if err := MoveOperatorCredentialsToSecrets(configDir, func(string) {}); err != nil {
		t.Fatal(err)
	}
	serverContents, err := os.ReadFile(serverPath)
	if err != nil {
		t.Fatal(err)
	}
	secretContents, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(serverContents), "provider-secret") || !strings.Contains(string(secretContents), "provider-secret") {
		t.Fatalf("credential hand-off failed: server=%s secrets=%s", serverContents, secretContents)
	}
}

func TestLoadDNSCredentialsRejectsUnreadableCiphertext(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "security:\n  encryption_key: AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\nssl:\n  letsencrypt:\n    dns:\n      credentials:\n        CF_DNS_API_TOKEN: enc:v1:invalid\n")
	if _, err := LoadDNSCredentials(configDir, func(string) {}); err == nil {
		t.Fatal("LoadDNSCredentials accepted invalid ciphertext")
	}
}

func TestResolveDNSCredentialsDecryptsSnapshotWithoutRewritingFiles(t *testing.T) {
	key := make([]byte, 32)
	encrypted, err := encryptConfigSecret(key, "secret-value")
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{
		"security": map[string]any{"encryption_key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="},
		"ssl": map[string]any{"letsencrypt": map[string]any{
			"dns": map[string]any{"provider": "cloudflare", "credentials": map[string]any{"CF_DNS_API_TOKEN": encryptedValuePrefix + encrypted, "DNSUPDATE_TSIG_KEY": "operator-key", "DNSUPDATE_TSIG_SECRET": "plain-secret"}},
		}},
	}
	credentials, err := ResolveDNSCredentials(t.TempDir(), values)
	if err != nil {
		t.Fatal(err)
	}
	if credentials["CF_DNS_API_TOKEN"] != "secret-value" || credentials["DNSUPDATE_TSIG_ALGORITHM"] != "hmac-sha256." {
		t.Fatalf("resolved credentials omit decrypted/default values: %#v", credentials)
	}
	if values["ssl"].(map[string]any)["letsencrypt"].(map[string]any)["dns"].(map[string]any)["credentials"].(map[string]any)["CF_DNS_API_TOKEN"] != encryptedValuePrefix+encrypted {
		t.Fatal("snapshot resolver mutated encrypted configuration")
	}
}

func TestResolveDNSCredentialsFailsClosedForInvalidCiphertext(t *testing.T) {
	values := map[string]any{
		"security": map[string]any{"encryption_key": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="},
		"ssl": map[string]any{"letsencrypt": map[string]any{
			"dns": map[string]any{"credentials": map[string]any{"CF_DNS_API_TOKEN": encryptedValuePrefix + "invalid"}},
		}},
	}
	if _, err := ResolveDNSCredentials(t.TempDir(), values); err == nil {
		t.Fatal("snapshot resolver accepted invalid encrypted DNS credentials")
	}
}

func TestResolveDNSCredentialsReadsTSIGFileWithoutWritingConfig(t *testing.T) {
	configDir := t.TempDir()
	credentialDir := filepath.Join(configDir, "ssl")
	if err := os.MkdirAll(credentialDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(credentialDir, "tsig.key")
	writeConfigFile(t, keyFile, "key \"acme-key\" { algorithm hmac-sha256.; secret \"secret-value\"; };\n")
	values := map[string]any{
		"ssl": map[string]any{"letsencrypt": map[string]any{
			"dns": map[string]any{"credentials": map[string]any{"DNSUPDATE_TSIG_FILE": "tsig.key"}},
		}},
	}
	credentials, err := ResolveDNSCredentials(configDir, values)
	if err != nil {
		t.Fatal(err)
	}
	if credentials["DNSUPDATE_TSIG_KEY"] != "acme-key" || credentials["DNSUPDATE_TSIG_SECRET"] != "secret-value" {
		t.Fatalf("TSIG file credentials = %#v", credentials)
	}
	if len(values["ssl"].(map[string]any)["letsencrypt"].(map[string]any)["dns"].(map[string]any)["credentials"].(map[string]any)) != 1 {
		t.Fatal("TSIG file resolution mutated the configuration snapshot")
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
	if err := WriteEffectiveConfigValue(configDir, "ssl.letsencrypt.dns.provider", "cloudflare", ConfigSource{Kind: "default"}); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("DNS validation invalidation calls = %d, want 1", called)
	}
	if err := WriteEffectiveConfigValue(configDir, "ssl.letsencrypt.dns.credentials.CF_DNS_API_TOKEN", "sensitive-value", ConfigSource{Kind: "default"}); err != nil {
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
