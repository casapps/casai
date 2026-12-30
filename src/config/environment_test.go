package config

import (
	"reflect"
	"testing"
)

func TestEnvironmentOverridesUsesEveryStartKeys(t *testing.T) {
	values := map[string]string{
		"PORT":                   "64580",
		"LISTEN":                 "127.0.0.1",
		"DOMAIN":                 "casai.example",
		"DATA_DIR":               "/srv/casai/data",
		"LOG_DIR":                "/srv/casai/log",
		"CACHE_DIR":              "/srv/casai/cache",
		"BACKUP_DIR":             "/srv/casai/backup",
		"CONFIG_DIR":             "/ignored/config",
		"DATABASE_DIR":           "/ignored/database",
		"MODE":                   "devel",
		"CASAI_OUTPUT_COLOR":     "off",
		"CASAI_OUTPUT_EMOJI":     "no",
		"CASAI_PROVIDER_API_KEY": "provider-secret",
		"DATABASE_URL":           "sqlite:///ignored.db",
		"CASAI_UNRELATED_VALUE":  "ignored",
	}
	got := EnvironmentOverrides(func(key string) string { return values[key] }, "casai", func(string) {})
	want := map[string]any{
		"server":   map[string]any{"port": "64580", "address": "127.0.0.1", "fqdn": "casai.example", "mode": "development"},
		"data":     map[string]any{"dir": "/srv/casai/data"},
		"log":      map[string]any{"dir": "/srv/casai/log"},
		"cache":    map[string]any{"dir": "/srv/casai/cache"},
		"backup":   map[string]any{"dir": "/srv/casai/backup"},
		"output":   map[string]any{"color": "off", "emoji": "no"},
		"provider": map[string]any{"api_key": "provider-secret"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("EnvironmentOverrides() = %#v, want %#v", got, want)
	}
}

func TestEnvironmentOverridesInvalidModeFallsThrough(t *testing.T) {
	var warnings []string
	got := EnvironmentOverrides(func(key string) string {
		if key == "MODE" {
			return "unexpected"
		}
		return ""
	}, "casai", func(message string) {
		warnings = append(warnings, message)
	})
	if len(got) != 0 {
		t.Fatalf("EnvironmentOverrides() = %#v, want no override", got)
	}
	if len(warnings) != 1 {
		t.Fatalf("got %d warnings, want one", len(warnings))
	}
}

func TestEnvironmentOverridesServerModeIsInvalidApplicationMode(t *testing.T) {
	var warnings []string
	got := EnvironmentOverrides(func(key string) string {
		if key == "MODE" {
			return "server"
		}
		return ""
	}, "casai", func(message string) {
		warnings = append(warnings, message)
	})
	if len(got) != 0 || len(warnings) != 1 {
		t.Fatalf("invalid MODE yielded overrides %#v and warnings %v", got, warnings)
	}
}
