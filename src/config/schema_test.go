package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestDefaultValuesCoversKeyReference(t *testing.T) {
	if got, want := len(configurationDefaults), 430; got != want {
		t.Fatalf("configuration default entries = %d, want %d", got, want)
	}
	seen := make(map[string]struct{}, len(configurationDefaults))
	for _, entry := range configurationDefaults {
		if _, exists := seen[entry.key]; exists {
			t.Errorf("duplicate configuration default for %s", entry.key)
		}
		seen[entry.key] = struct{}{}
	}
	defaults := DefaultValues()
	if valueAtPath(defaults, "server.admin_path") != "administration" {
		t.Fatal("PART 5 admin path default is missing")
	}
	if deny, ok := valueAtPath(defaults, "web.robots.deny").([]any); !ok || len(deny) != 0 {
		t.Fatalf("web.robots.deny default = %#v, want an empty list", valueAtPath(defaults, "web.robots.deny"))
	}
	for _, key := range []string{"scheduler.i2p_health.enabled", "scheduler.i2p_health.schedule", "scheduler.tor_health.enabled", "scheduler.tor_health.schedule", "tor.enabled", "tor.contact_email", "tor.binary", "tor.expose", "tor.use_network", "i2p.expose", "i2p.binary", "i2p.sam_address", "geoip.tor_behavior", "update.cli_min_version"} {
		if valueAtPath(defaults, key) != nil {
			t.Errorf("unsupported optional setting %q is present", key)
		}
	}
	if valueAtPath(defaults, "server.mode") != "production" {
		t.Fatalf("server.mode default = %#v, want production", valueAtPath(defaults, "server.mode"))
	}
	if valueAtPath(defaults, "server.address") != "private" {
		t.Fatalf("server.address default = %#v, want private", valueAtPath(defaults, "server.address"))
	}
	if valueAtPath(defaults, "web.enabled") != true || valueAtPath(defaults, "web.custom_domains.enabled") != true || valueAtPath(defaults, "web.custom_domains.max") != 50 {
		t.Fatalf("web defaults = enabled:%#v custom:%#v max:%#v", valueAtPath(defaults, "web.enabled"), valueAtPath(defaults, "web.custom_domains.enabled"), valueAtPath(defaults, "web.custom_domains.max"))
	}
	if valueAtPath(defaults, "server.port") != "{random}" {
		t.Fatalf("server.port default = %#v, want {random}", valueAtPath(defaults, "server.port"))
	}
	if valueAtPath(defaults, "compression.level") != 5 {
		t.Fatalf("compression.level default = %#v, want 5", valueAtPath(defaults, "compression.level"))
	}
	if valueAtPath(defaults, "output.emoji") != "" || valueAtPath(defaults, "scheduler.geoip_update.schedule") != "{random}" {
		t.Fatalf("unset or randomized defaults were not represented: emoji=%#v schedule=%#v", valueAtPath(defaults, "output.emoji"), valueAtPath(defaults, "scheduler.geoip_update.schedule"))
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

func TestExplicitEmptyKeysIncludesDocumentedDynamicBody(t *testing.T) {
	keys := ExplicitEmptyKeys()
	for _, key := range []string{"server.baseurl", "web.cors", "branding.content.*.body"} {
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
