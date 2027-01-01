package config

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const baseConfigHeader = "# Base configuration. Files in server.d/ override it, credentials are in secrets.yml; see docs/configuration.md."

// EnsureBaseConfigFile creates the empty base file on a server's first start.
func EnsureBaseConfigFile(configDir string) error {
	current := filepath.Join(configDir, "server.yml")
	if _, err := os.Lstat(current); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking configuration file: %w", err)
	}
	return atomicWritePrivate(current, []byte(baseConfigHeader+"\n{}\n"))
}

// SeedInitOnlyEnvironment saves init-only environment settings on the first run.
func SeedInitOnlyEnvironment(configDir string, getenv func(string) string, warn func(string)) error {
	current := filepath.Join(configDir, "server.yml")
	if _, err := os.Lstat(current); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("checking configuration file: %w", err)
	}
	settings := []struct {
		variable string
		key      string
		secret   bool
	}{
		{"APPLICATION_NAME", "branding.title", false},
		{"APPLICATION_TAGLINE", "branding.tagline", false},
		{"SMTP_HOST", "notify.email.smtp.host", false},
		{"SMTP_PORT", "notify.email.smtp.port", false},
		{"SMTP_USERNAME", "notify.email.smtp.user", false},
		{"SMTP_TLS", "notify.email.smtp.tls.mode", false},
		{"SMTP_PASSWORD", "notify.email.smtp.password", true},
		{"SMTP_FROM_NAME", "notify.email.from.name", false},
		{"SMTP_FROM_EMAIL", "notify.email.from.address", false},
	}
	baseValues := make(map[string]any)
	secretValues := make(map[string]any)
	databaseURL := getenv("DATABASE_URL")
	cacheURL := getenv("CACHE_URL")
	for _, setting := range settings {
		value := getenv(setting.variable)
		if value == "" {
			continue
		}
		var seededValue any = value
		if setting.variable == "SMTP_PORT" {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				warnConfig(warn, "ignoring invalid init-only variable SMTP_PORT")
				continue
			}
			seededValue = parsed
		}
		target := baseValues
		if setting.secret {
			target = secretValues
		}
		setSeedValue(target, setting.key, seededValue)
	}
	ignored := make([]string, 0)
	if databaseURL != "" {
		seedDatabaseURL(baseValues, secretValues, databaseURL, &ignored)
		if driver := databaseDriverForURL(databaseURL); driver != "" {
			setSeedValue(baseValues, "db.driver", driver)
		} else {
			ignored = append(ignored, "DATABASE_URL")
		}
		for _, name := range []string{"DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
			if getenv(name) != "" {
				ignored = append(ignored, name)
			}
		}
	} else {
		seedDatabaseFields(baseValues, secretValues, getenv, &ignored)
	}
	if cacheURL != "" {
		setSeedURL(baseValues, secretValues, "db.cache.url", cacheURL)
		if cacheType := cacheTypeForURL(cacheURL); cacheType != "" {
			setSeedValue(baseValues, "db.cache.type", cacheType)
		} else {
			ignored = append(ignored, "CACHE_URL")
		}
		for _, name := range []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
			if getenv(name) != "" {
				ignored = append(ignored, name)
			}
		}
	} else {
		seedCacheFields(baseValues, secretValues, getenv, &ignored)
	}
	if len(ignored) > 0 {
		sort.Strings(ignored)
		warnConfig(warn, "ignoring or rejecting init-only connection variables: "+strings.Join(ignored, ", "))
	}
	if len(baseValues) == 0 && len(secretValues) == 0 {
		return nil
	}
	if len(secretValues) > 0 {
		if err := writeSeedValues(filepath.Join(configDir, "secrets.yml"), secretValues); err != nil {
			return fmt.Errorf("writing first-run secrets: %w", err)
		}
	}
	if err := writeSeedFile(current, baseValues, baseConfigHeader); err != nil {
		return fmt.Errorf("writing first-run configuration: %w", err)
	}
	return nil
}

// InitOnlyConnectionValues returns the database and cache values that first
// run seeding would save, without writing configuration files.
func InitOnlyConnectionValues(getenv func(string) string, warn func(string)) (map[string]any, map[string]any) {
	baseValues := make(map[string]any)
	secretValues := make(map[string]any)
	ignored := make([]string, 0)
	databaseURL := getenv("DATABASE_URL")
	cacheURL := getenv("CACHE_URL")
	if databaseURL != "" {
		seedDatabaseURL(baseValues, secretValues, databaseURL, &ignored)
		if driver := databaseDriverForURL(databaseURL); driver != "" {
			setSeedValue(baseValues, "db.driver", driver)
		} else {
			ignored = append(ignored, "DATABASE_URL")
		}
		for _, name := range []string{"DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
			if getenv(name) != "" {
				ignored = append(ignored, name)
			}
		}
	} else {
		seedDatabaseFields(baseValues, secretValues, getenv, &ignored)
	}
	if cacheURL != "" {
		setSeedURL(baseValues, secretValues, "db.cache.url", cacheURL)
		if cacheType := cacheTypeForURL(cacheURL); cacheType != "" {
			setSeedValue(baseValues, "db.cache.type", cacheType)
		} else {
			ignored = append(ignored, "CACHE_URL")
		}
		for _, name := range []string{"CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD"} {
			if getenv(name) != "" {
				ignored = append(ignored, name)
			}
		}
	} else {
		seedCacheFields(baseValues, secretValues, getenv, &ignored)
	}
	if len(ignored) > 0 {
		sort.Strings(ignored)
		warnConfig(warn, "ignoring or rejecting init-only connection variables: "+strings.Join(ignored, ", "))
	}
	return baseValues, secretValues
}

func writeSeedValues(filePath string, values map[string]any) error {
	for key, value := range values {
		nested, ok := value.(map[string]any)
		if ok {
			if err := writeSeedValuesAtPath(filePath, key, nested); err != nil {
				return err
			}
			continue
		}
		if err := WriteConfigValue(filePath, key, value, ""); err != nil {
			return err
		}
	}
	return nil
}

func writeSeedValuesAtPath(filePath, prefix string, values map[string]any) error {
	for key, value := range values {
		dottedKey := prefix + "." + key
		if nested, ok := value.(map[string]any); ok {
			if err := writeSeedValuesAtPath(filePath, dottedKey, nested); err != nil {
				return err
			}
			continue
		}
		if err := WriteConfigValue(filePath, dottedKey, value, ""); err != nil {
			return err
		}
	}
	return nil
}

func seedDatabaseURL(baseValues, secretValues map[string]any, value string, warnings *[]string) {
	if strings.HasPrefix(strings.ToLower(value), "libsql://") {
		parsed, err := url.Parse(value)
		if err == nil {
			query := parsed.Query()
			for _, name := range []string{"authToken", "auth_token", "jwt"} {
				if token := query.Get(name); token != "" {
					setSeedValue(secretValues, "db.token", token)
					break
				}
			}
			if len(query) > 0 {
				for name := range query {
					if name != "authToken" && name != "auth_token" && name != "jwt" {
						*warnings = append(*warnings, name)
					}
				}
				parsed.RawQuery = ""
				parsed.ForceQuery = false
				value = parsed.String()
			}
		}
	}
	setSeedURL(baseValues, secretValues, "db.url", value)
}

func databaseDriverForURL(value string) string {
	scheme, _, ok := strings.Cut(strings.ToLower(value), ":")
	if !ok {
		if !strings.Contains(value, "=") {
			return "sqlite"
		}
		return ""
	}
	switch scheme {
	case "libsql", "http", "https":
		return "libsql"
	case "file", "sqlite", "sqlite3":
		return "sqlite"
	default:
		return ""
	}
}

func cacheTypeForURL(value string) string {
	scheme, _, ok := strings.Cut(strings.ToLower(value), ":")
	if !ok {
		return ""
	}
	switch scheme {
	case "valkey", "valkeys":
		return "valkey"
	case "redis", "rediss":
		return "redis"
	case "unix":
		return "valkey"
	default:
		return ""
	}
}

func setSeedURL(baseValues, secretValues map[string]any, key, value string) {
	target := baseValues
	if isSecretConfigKey(key, any(value)) {
		target = secretValues
	}
	setSeedValue(target, key, value)
}

func seedDatabaseFields(baseValues, secretValues map[string]any, getenv func(string) string, warnings *[]string) {
	driver := strings.ToLower(strings.TrimSpace(getenv("DB_TYPE")))
	if driver != "" {
		setSeedValue(baseValues, "db.driver", driver)
	}
	host := strings.TrimSpace(getenv("DB_HOST"))
	if host != "" {
		if driver == "" && (filepath.IsAbs(host) || strings.HasPrefix(strings.ToLower(host), "file:")) {
			driver = "sqlite"
		} else if driver == "" {
			*warnings = append(*warnings, "DB_TYPE")
			host = ""
		}
		if host != "" && driver == "libsql" && !strings.Contains(host, "://") {
			host = "libsql://" + host
		}
		if host != "" {
			setSeedValue(baseValues, "db.url", host)
		}
	}
	if token := getenv("DB_TOKEN"); token != "" && driver == "libsql" {
		setSeedValue(secretValues, "db.token", token)
	} else if getenv("DB_TOKEN") != "" {
		*warnings = append(*warnings, "DB_TOKEN")
	}
	for _, name := range []string{"DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		if getenv(name) != "" {
			*warnings = append(*warnings, name)
		}
	}
}

func seedCacheFields(baseValues, secretValues map[string]any, getenv func(string) string, warnings *[]string) {
	fields := []struct {
		variable string
		key      string
		numeric  bool
		secret   bool
	}{
		{"CACHE_TYPE", "db.cache.type", false, false},
		{"CACHE_HOST", "db.cache.host", false, false},
		{"CACHE_PORT", "db.cache.port", true, false},
		{"CACHE_DB", "db.cache.db", true, false},
		{"CACHE_USER", "db.cache.user", false, false},
		{"CACHE_PASSWORD", "db.cache.password", false, true},
	}
	for _, field := range fields {
		value := getenv(field.variable)
		if value == "" {
			continue
		}
		if field.numeric {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				*warnings = append(*warnings, field.variable)
				continue
			}
			setSeedValue(baseValues, field.key, parsed)
			continue
		}
		target := baseValues
		if field.secret {
			target = secretValues
		}
		setSeedValue(target, field.key, value)
	}
	if getenv("CACHE_HOST") != "" && getenv("CACHE_TYPE") == "" {
		setSeedValue(baseValues, "db.cache.type", "valkey")
	}
}

func setSeedValue(target map[string]any, dottedKey string, value any) {
	segments := strings.Split(dottedKey, ".")
	current := target
	for _, segment := range segments[:len(segments)-1] {
		nested, ok := current[segment].(map[string]any)
		if !ok {
			nested = make(map[string]any)
			current[segment] = nested
		}
		current = nested
	}
	current[segments[len(segments)-1]] = value
}

func writeSeedFile(filePath string, values map[string]any, header string) error {
	var contents bytes.Buffer
	if header != "" {
		contents.WriteString(header)
		contents.WriteByte('\n')
	}
	if len(values) == 0 {
		contents.WriteString("{}\n")
	} else {
		encoder := yaml.NewEncoder(&contents)
		encoder.SetIndent(2)
		if err := encoder.Encode(values); err != nil {
			return fmt.Errorf("encoding first-run configuration: %w", err)
		}
		if err := encoder.Close(); err != nil {
			return fmt.Errorf("finishing first-run configuration: %w", err)
		}
	}
	return atomicWritePrivate(filePath, contents.Bytes())
}
