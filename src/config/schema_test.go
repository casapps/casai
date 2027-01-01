package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/casapps/casai/src/common/i18n"
)

func TestConfigurationDefaultsCoverCanonicalAIKeyReference(t *testing.T) {
	spec, err := os.ReadFile(filepath.Join("..", "..", "AI.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(spec)
	idea, err := os.ReadFile(filepath.Join("..", "..", "IDEA.md"))
	if err != nil {
		t.Fatal(err)
	}
	hasBuildFeature := strings.Contains(string(idea), "builds.")
	hasOwnerResources := strings.Contains(string(idea), "owner-managed resources")
	hasAdminFeature := strings.Contains(string(idea), "server admin")
	hasSMTPListener := strings.Contains(string(idea), "SMTP listener")
	start := strings.Index(text, "### Configuration Key Reference")
	end := strings.Index(text, "### Project-Defined Values")
	if start < 0 || end <= start {
		t.Fatal("AI.md configuration key reference boundaries were not found")
	}
	keyPattern := regexp.MustCompile("^\\| `([^`]+)` \\|")
	defaults := make(map[string]struct{}, len(configurationDefaults))
	for _, entry := range configurationDefaults {
		defaults[entry.key] = struct{}{}
	}
	for lineNumber, line := range strings.Split(text[start:end], "\n") {
		match := keyPattern.FindStringSubmatch(line)
		if len(match) != 2 {
			continue
		}
		key := match[1]
		if strings.Contains(key, "{") || key == "server.admin_path" || strings.HasPrefix(key, "mfa.") || strings.HasPrefix(key, "maps.") {
			continue
		}
		if strings.HasPrefix(key, "builds.") && !hasBuildFeature || strings.HasPrefix(key, "session.") && !hasAdminFeature || strings.HasPrefix(key, "token.") && !hasOwnerResources || key == "contact.postmaster.email" && !hasSMTPListener {
			continue
		}
		if _, found := defaults[key]; !found {
			t.Errorf("AI.md key reference line %d defines %q without a built-in schema entry", lineNumber+1, key)
		}
	}
}

func TestDefaultValuesCoversKeyReference(t *testing.T) {
	seen := make(map[string]struct{}, len(configurationDefaults))
	for _, entry := range configurationDefaults {
		if _, exists := seen[entry.key]; exists {
			t.Errorf("duplicate configuration default for %s", entry.key)
		}
		seen[entry.key] = struct{}{}
	}
	defaults := DefaultValues()
	if valueAtPath(defaults, "server.spec_version") != "202701010244" {
		t.Fatalf("server.spec_version default = %#v", valueAtPath(defaults, "server.spec_version"))
	}
	if _, exists := defaults["server"].(map[string]any)["admin_path"]; exists {
		t.Fatal("optional PART 28 admin_path is present without IDEA.md enabling that feature")
	}
	if deny, ok := valueAtPath(defaults, "web.robots.deny").([]any); !ok || len(deny) != 0 {
		t.Fatalf("web.robots.deny default = %#v, want an empty list", valueAtPath(defaults, "web.robots.deny"))
	}
	for _, key := range []string{"scheduler.i2p_health.enabled", "scheduler.i2p_health.schedule", "scheduler.tor_health.enabled", "scheduler.tor_health.schedule", "tor.enabled", "tor.contact_email", "tor.binary", "tor.expose", "tor.use_network", "i2p.expose", "i2p.binary", "i2p.sam_address", "geoip.tor_behavior", "update.min_version.cli", "token.cookie_expiry", "token.idle_retention", "token.max_linked", "contact.postmaster.email", "session.admin.idle_timeout", "session.user.idle_timeout"} {
		if valueAtPath(defaults, key) != nil {
			t.Errorf("unsupported optional setting %q is present", key)
		}
	}
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"token.cookie_expiry", "token.idle_retention", "token.max_linked", "contact.postmaster.email", "session.admin.idle_timeout", "session.user.idle_timeout"} {
		if strings.Contains(string(docs), "`"+key+"`") {
			t.Errorf("unsupported optional setting %q is documented", key)
		}
	}
	if valueAtPath(defaults, "server.mode") != "production" {
		t.Fatalf("server.mode default = %#v, want production", valueAtPath(defaults, "server.mode"))
	}
	for key, want := range map[string]any{
		"data.nvd.url":             "https://nvd.nist.gov/feeds/json/cve/2.0",
		"data.trivy.enabled":       false,
		"data.trivy.url":           "ghcr.io/aquasecurity/trivy-db:2",
		"db.cache.type":            "memory",
		"db.cache.user":            "",
		"db.cache.tls.mode":        "",
		"logging.level":            "",
		"logging.retention":        0,
		"logging.audit_log.format": "ocsf",
		"terminal.color":           "auto",
		"terminal.emoji":           "",
	} {
		if got := valueAtPath(defaults, key); got != want {
			t.Errorf("%s default = %#v, want %#v", key, got, want)
		}
	}
	for _, key := range []string{"data.cve.source", "data.trivy.source", "cache.type", "cache.url", "cache.username", "log.level", "log.dir", "output.color", "output.emoji", "db.cache.path", "db.cache.sync_interval", "db.cache.max_age"} {
		if got := valueAtPath(defaults, key); got != nil {
			t.Errorf("noncanonical config key %q has a default: %#v", key, got)
		}
	}
	if valueAtPath(defaults, "server.address") != "private" {
		t.Fatalf("server.address default = %#v, want private", valueAtPath(defaults, "server.address"))
	}
	if valueAtPath(defaults, "web.enabled") != true || valueAtPath(defaults, "domains.enabled") != true || valueAtPath(defaults, "domains.max") != 50 {
		t.Fatalf("web defaults = enabled:%#v custom:%#v max:%#v", valueAtPath(defaults, "web.enabled"), valueAtPath(defaults, "domains.enabled"), valueAtPath(defaults, "domains.max"))
	}
	if valueAtPath(defaults, "server.port") != "{random}" {
		t.Fatalf("server.port default = %#v, want {random}", valueAtPath(defaults, "server.port"))
	}
	if valueAtPath(defaults, "compression.level") != 5 {
		t.Fatalf("compression.level default = %#v, want 5", valueAtPath(defaults, "compression.level"))
	}
	if valueAtPath(defaults, "terminal.emoji") != "" || valueAtPath(defaults, "scheduler.geoip_update.schedule") != "{random}" {
		t.Fatalf("unset or randomized defaults were not represented: emoji=%#v schedule=%#v", valueAtPath(defaults, "terminal.emoji"), valueAtPath(defaults, "scheduler.geoip_update.schedule"))
	}
	sharing, ok := valueAtPath(defaults, "privacy.data.sharing").([]any)
	if !ok || len(sharing) != 3 {
		t.Fatalf("privacy.data.sharing default = %#v, want three entries", valueAtPath(defaults, "privacy.data.sharing"))
	}
	content, ok := valueAtPath(defaults, "branding.content").(map[string]any)
	if !ok || len(content) != 5 {
		t.Fatalf("branding.content default = %#v, want five named pages", valueAtPath(defaults, "branding.content"))
	}
	if valueAtPath(defaults, "branding.content.header.format") != "html" || valueAtPath(defaults, "branding.content.about.format") != "md" {
		t.Fatalf("branding.content format defaults are wrong: %#v", content)
	}

	defaults["server"].(map[string]any)["mode"] = "debug"
	if fresh := DefaultValues(); valueAtPath(fresh, "server.mode") != "production" {
		t.Fatal("DefaultValues returned shared mutable state")
	}
}

func TestFixedBuiltInTasksHaveNoOperatorConfiguration(t *testing.T) {
	defaults := DefaultValues()
	for _, key := range []string{
		"scheduler.log_rotation.enabled", "scheduler.log_rotation.schedule",
		"scheduler.token_cleanup.enabled", "scheduler.token_cleanup.schedule",
		"scheduler.ssl_renewal.enabled", "scheduler.ssl_renewal.schedule",
		"scheduler.healthcheck_self.enabled", "scheduler.healthcheck_self.schedule",
		"scheduler.cookie_key_rotation.schedule", "scheduler.keyserver_retry.enabled",
		"scheduler.keyserver_retry.schedule", "scheduler.database_check.enabled",
		"scheduler.database_check.schedule", "scheduler.disk_check.enabled",
		"scheduler.disk_check.schedule", "scheduler.security_cleanup.enabled",
		"scheduler.security_cleanup.schedule", "scheduler.ip_block_cleanup.enabled",
		"scheduler.ip_block_cleanup.schedule", "scheduler.health_probe.enabled",
		"scheduler.health_probe.schedule", "scheduler.public_ip_refresh.schedule",
	} {
		if valueAtPath(defaults, key) != nil {
			t.Errorf("fixed built-in task configuration %q is present", key)
		}
	}
}

func TestAvailableLanguageDefaultDerivesFromRegistry(t *testing.T) {
	want := make([]string, 0, len(i18n.Languages()))
	for _, language := range i18n.Languages() {
		want = append(want, language.Code)
	}
	gotValue := valueAtPath(DefaultValues(), "i18n.available_languages")
	got, ok := gotValue.([]any)
	if !ok {
		t.Fatalf("i18n.available_languages default has type %T", gotValue)
	}
	codes := make([]string, 0, len(got))
	for _, value := range got {
		code, ok := value.(string)
		if !ok {
			t.Fatalf("i18n.available_languages contains %T", value)
		}
		codes = append(codes, code)
	}
	if !reflect.DeepEqual(codes, want) {
		t.Fatalf("i18n.available_languages default = %#v, want registry codes %#v", codes, want)
	}
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	defaultList := "[" + strings.Join(want, ", ") + "]"
	if !strings.Contains(string(docs), "| `i18n.available_languages` | list | `"+defaultList+"` |") {
		t.Fatalf("configuration docs do not show registry default %s", defaultList)
	}
}

func TestExplicitEmptyKeysIncludesDocumentedDynamicBody(t *testing.T) {
	keys := ExplicitEmptyKeys()
	for _, key := range []string{"server.base_path", "web.cors", "branding.content.*.body"} {
		if _, ok := keys[key]; !ok {
			t.Errorf("explicit empty key %q is missing", key)
		}
	}
	if !isExplicitEmpty("branding.content.about.body", keys) {
		t.Fatal("dynamic branding body did not match the explicit-empty rule")
	}
}

func TestDefaultValuesAreStableAcrossCalls(t *testing.T) {
	if first, second := DefaultValues(), DefaultValues(); !reflect.DeepEqual(first, second) {
		t.Fatal("DefaultValues returned different trees across calls")
	}
}

func TestDefaultDataParsesStructuredValues(t *testing.T) {
	for _, entry := range configurationDefaults {
		value, err := parseDefaultValue(entry.value)
		if err != nil {
			t.Errorf("parse default %s: %v", entry.key, err)
			continue
		}
		if strings.HasPrefix(entry.value, "[") {
			if _, ok := value.([]any); !ok {
				t.Errorf("default %s parsed as %T, want a list", entry.key, value)
			}
		}
		if entry.value == "{}" {
			if _, ok := value.(map[string]any); !ok {
				t.Errorf("default %s parsed as %T, want a map", entry.key, value)
			}
		}
	}
}

func valueAtPath(values map[string]any, dotted string) any {
	var current any = values
	for _, part := range strings.Split(dotted, ".") {
		mapping, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = mapping[part]
	}
	return current
}
