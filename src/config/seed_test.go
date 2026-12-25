package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeedInitOnlyEnvironmentRunsOnlyWhenNoBaseConfigExists(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "secrets.yml"), "server:\n  token: existing-token\n")
	values := map[string]string{
		"APPLICATION_NAME": "Seeded title",
		"SMTP_PASSWORD":    "secret-value",
	}
	getenv := func(name string) string { return values[name] }
	if err := SeedInitOnlyEnvironment(configDir, getenv, nil); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "title: Seeded title") {
		t.Fatalf("server.yml does not contain the seeded title: %s", base)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secrets), "password: secret-value") || !strings.Contains(string(secrets), "token: existing-token") {
		t.Fatalf("secrets.yml lost existing data or the seeded password: %s", secrets)
	}
	values["APPLICATION_NAME"] = "Changed later"
	if err := SeedInitOnlyEnvironment(configDir, getenv, nil); err != nil {
		t.Fatal(err)
	}
	base, err = os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(base), "Changed later") {
		t.Fatalf("init-only environment changed an existing config: %s", base)
	}
}

func TestEnsureBaseConfigFileCreatesPrivateDefaultFile(t *testing.T) {
	configDir := t.TempDir()
	if err := EnsureBaseConfigFile(configDir); err != nil {
		t.Fatal(err)
	}
	filePath := filepath.Join(configDir, "server.yml")
	contents, err := os.ReadFile(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), baseConfigHeader) || !strings.HasSuffix(string(contents), "{}\n") {
		t.Fatalf("new base config content is incomplete: %s", contents)
	}
	info, err := os.Stat(filePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("new base config mode = %o, want 600", info.Mode().Perm())
	}
}

func TestSeedInitOnlyEnvironmentDoesNotSeedOverLegacyConfig(t *testing.T) {
	configDir := t.TempDir()
	writeConfigFile(t, filepath.Join(configDir, "server.yaml"), "branding:\n  title: Existing\n")
	if err := SeedInitOnlyEnvironment(configDir, func(string) string { return "New" }, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("seed created server.yml beside legacy config: %v", err)
	}
}

func TestSeedInitOnlyEnvironmentCreatesFirstRunMarkerForSecretOnlySeed(t *testing.T) {
	configDir := t.TempDir()
	if err := SeedInitOnlyEnvironment(configDir, func(name string) string {
		if name == "SMTP_PASSWORD" {
			return "secret-value"
		}
		return ""
	}, nil); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), baseConfigHeader) {
		t.Fatalf("server.yml lacks its required header: %s", base)
	}
}

func TestSeedInitOnlyEnvironmentSeedsDatabaseAndCacheConnections(t *testing.T) {
	configDir := t.TempDir()
	values := map[string]string{
		"DATABASE_URL":   "libsql://db.example.test?authToken=private-token",
		"DB_TYPE":        "sqlite",
		"CACHE_TYPE":     "redis",
		"CACHE_HOST":     "cache.internal",
		"CACHE_PORT":     "6380",
		"CACHE_DB":       "2",
		"CACHE_USER":     "worker",
		"CACHE_PASSWORD": "cache-secret",
	}
	var warnings []string
	if err := SeedInitOnlyEnvironment(configDir, func(name string) string { return values[name] }, func(message string) {
		warnings = append(warnings, message)
	}); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"driver: libsql", "url: libsql://db.example.test", "type: redis", "host: cache.internal", "port: 6380", "db: 2", "username: worker"} {
		if !strings.Contains(string(base), expected) {
			t.Errorf("server.yml missing %q:\n%s", expected, base)
		}
	}
	if strings.Contains(string(base), "cache-secret") || strings.Contains(string(base), "private-token") {
		t.Fatalf("connection credentials leaked into server.yml: %s", base)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secrets), "token: private-token") || !strings.Contains(string(secrets), "password: cache-secret") {
		t.Fatalf("secrets.yml missing seeded credentials: %s", secrets)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "DB_TYPE") || strings.Contains(warnings[0], "private-token") {
		t.Fatalf("warnings = %#v, want one redacted precedence warning", warnings)
	}
}

func TestConnectionURLWithMalformedEscapeStillStaysSecret(t *testing.T) {
	if !isSecretConfigKey("cache.url", "redis://user:secret@cache.invalid/%ZZ") {
		t.Fatal("malformed URL with userinfo was not classified as a secret")
	}
}

func TestConnectionURLDriverSelection(t *testing.T) {
	for _, test := range []struct {
		url  string
		want string
	}{
		{url: "/data/db/server.db", want: "sqlite"},
		{url: "file:///data/db/server.db", want: "sqlite"},
		{url: "libsql://db.example.test", want: "libsql"},
		{url: "https://127.0.0.1/db", want: "libsql"},
		{url: "Server=database;Password=secret", want: ""},
	} {
		if got := databaseDriverForURL(test.url); got != test.want {
			t.Errorf("databaseDriverForURL(%q) = %q, want %q", test.url, got, test.want)
		}
	}
}

func TestSeedInitOnlyEnvironmentSeedsSeparateDatabaseSettings(t *testing.T) {
	configDir := t.TempDir()
	values := map[string]string{"DB_TYPE": "libsql", "DB_HOST": "db.example.test", "DB_TOKEN": "db-secret"}
	if err := SeedInitOnlyEnvironment(configDir, func(name string) string { return values[name] }, nil); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(base), "driver: libsql") || !strings.Contains(string(base), "url: libsql://db.example.test") {
		t.Fatalf("server.yml lacks separate database settings: %s", base)
	}
	secrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secrets), "token: db-secret") {
		t.Fatalf("secrets.yml lacks database token: %s", secrets)
	}
}
