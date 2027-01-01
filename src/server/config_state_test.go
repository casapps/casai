package server

import (
	"errors"
	"reflect"
	"testing"

	"github.com/casapps/casai/src/config"
)

func TestConfigStateAppliesLiveValuesAndRetainsRestartValues(t *testing.T) {
	initial := config.ReloadEvent{
		Values: map[string]any{
			"web": map[string]any{"cors": "*"},
			"db":  map[string]any{"url": "file:old.db"},
		},
		Sources: map[string]config.ConfigSource{
			"web.cors": {Kind: "file", Name: "server.yml"},
			"db.url":   {Kind: "file", Name: "server.yml"},
		},
	}
	state, err := NewConfigState(initial)
	if err != nil {
		t.Fatal(err)
	}
	result, err := state.Apply(config.ReloadEvent{
		Values: map[string]any{
			"web": map[string]any{"cors": "https://new.example.test"},
			"db":  map[string]any{"url": "file:new.db"},
		},
		Sources: map[string]config.ConfigSource{
			"web.cors": {Kind: "file", Name: "server.d/10-web.yml"},
			"db.url":   {Kind: "secrets", Name: "secrets.yml"},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Snapshot.Values["web"].(map[string]any)["cors"]; got != "https://new.example.test" {
		t.Fatalf("live CORS value = %#v", got)
	}
	if got := result.Snapshot.Values["db"].(map[string]any)["url"]; got != "file:old.db" {
		t.Fatalf("active database URL = %#v, want original restart-required value", got)
	}
	if got := result.Snapshot.Sources["db.url"].Name; got != "server.yml" {
		t.Fatalf("active database source = %q, want original source", got)
	}
	if !reflect.DeepEqual(result.LiveChanged, []string{"web.cors"}) {
		t.Fatalf("live changes = %v", result.LiveChanged)
	}
	if !reflect.DeepEqual(result.RestartRequired, []string{"db.url"}) || !result.PendingRestart {
		t.Fatalf("restart status = keys %v, pending %t", result.RestartRequired, result.PendingRestart)
	}
}

func TestConfigStateRejectsErrorWithoutReplacingSnapshot(t *testing.T) {
	state := newTestConfigState(t)
	before := state.Snapshot()
	_, err := state.Apply(config.ReloadEvent{
		Values:  map[string]any{"web": map[string]any{"cors": "https://partial.example.test"}},
		Sources: map[string]config.ConfigSource{"web.cors": {Kind: "file", Name: "server.yml"}},
	}, errors.New("bad configuration file"))
	if err == nil {
		t.Fatal("Apply accepted a rejected reload")
	}
	if got := state.Snapshot(); !reflect.DeepEqual(got, before) {
		t.Fatalf("rejected reload changed active configuration: %#v", got)
	}
}

func TestConfigStateSnapshotsDoNotExposeMutableInternalMaps(t *testing.T) {
	state := newTestConfigState(t)
	first := state.Snapshot()
	first.Values["web"].(map[string]any)["cors"] = "mutated"
	first.Sources["web.cors"] = config.ConfigSource{Kind: "flag"}
	second := state.Snapshot()
	if got := second.Values["web"].(map[string]any)["cors"]; got != "*" {
		t.Fatalf("caller mutation changed active CORS value: %#v", got)
	}
	if got := second.Sources["web.cors"].Kind; got != "default" {
		t.Fatalf("caller mutation changed source kind: %q", got)
	}
}

func TestConfigStateClearsPendingRestartWhenConfigurationReverts(t *testing.T) {
	state := newTestConfigState(t)
	changed := config.ReloadEvent{
		Values:  map[string]any{"web": map[string]any{"cors": "*"}, "db": map[string]any{"url": "file:new.db"}},
		Sources: map[string]config.ConfigSource{"web.cors": {Kind: "default"}, "db.url": {Kind: "file", Name: "server.yml"}},
	}
	if result, err := state.Apply(changed, nil); err != nil || !result.PendingRestart {
		t.Fatalf("changed restart setting: result=%#v err=%v", result, err)
	}
	reverted := config.ReloadEvent{
		Values:  map[string]any{"web": map[string]any{"cors": "*"}, "db": map[string]any{"url": "file:old.db"}},
		Sources: map[string]config.ConfigSource{"web.cors": {Kind: "default"}, "db.url": {Kind: "file", Name: "server.yml"}},
	}
	result, err := state.Apply(reverted, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.PendingRestart || len(result.RestartRequired) != 0 {
		t.Fatalf("reverted config retained restart warning: %#v", result)
	}
}

func TestConfigStateReportsPendingRestartKeys(t *testing.T) {
	state := newTestConfigState(t)
	_, err := state.Apply(config.ReloadEvent{
		Values:  map[string]any{"web": map[string]any{"cors": "https://new.example.test"}, "db": map[string]any{"url": "file:new.db"}},
		Sources: map[string]config.ConfigSource{"web.cors": {Kind: "file", Name: "server.yml"}, "db.url": {Kind: "file", Name: "server.yml"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := state.PendingRestart(); !reflect.DeepEqual(got, []string{"db.url"}) {
		t.Fatalf("pending restart keys = %v, want [db.url]", got)
	}
}

func TestRestartRequiredConfigKeysMatchSpec(t *testing.T) {
	for _, key := range []string{
		"server.port", "server.address", "server.mode", "server.daemonize", "server.pid_file", "web.enabled",
		"data.dir", "cache.dir", "logging.dir", "backup.dir", "db.url", "db.pool.max_open",
		"ssl.cert", "ssl.enabled", "logging.audit_log.group", "logging.audit_log.file",
	} {
		if !isRestartRequiredConfigKey(key) {
			t.Errorf("%q should require restart", key)
		}
	}
	for _, key := range []string{"logging.level", "web.cors", "ssl.letsencrypt.enabled", "notify.email.smtp.host", "limit.rate.read.requests"} {
		if isRestartRequiredConfigKey(key) {
			t.Errorf("%q should be live-reloadable", key)
		}
	}
}

func TestGracefulReloadConfigKeysMatchSpec(t *testing.T) {
	for _, key := range []string{"logging.error_log.file", "logging.access_log.file", "logging.audit_log.format", "server.base_path", "limit.timeout.read", "limit.timeout.write"} {
		if !isGracefulReloadConfigKey(key) {
			t.Errorf("%q should require graceful reload", key)
		}
	}
	for _, key := range []string{"logging.level", "logging.dir", "logging.audit_log.file", "logging.audit_log.group", "web.cors", "server.port", "db.url"} {
		if isGracefulReloadConfigKey(key) {
			t.Errorf("%q should not require graceful reload", key)
		}
	}
}

func TestConfigStateKeepsAuditFileChangePendingForRestart(t *testing.T) {
	state, err := NewConfigState(config.ReloadEvent{
		Values:  map[string]any{"logging": map[string]any{"audit_log": map[string]any{"file": "audit.log"}}},
		Sources: map[string]config.ConfigSource{"logging.audit_log.file": {Kind: "default"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := state.Apply(config.ReloadEvent{
		Values:  map[string]any{"logging": map[string]any{"audit_log": map[string]any{"file": "events.log"}}},
		Sources: map[string]config.ConfigSource{"logging.audit_log.file": {Kind: "file", Name: "server.yml"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result.RestartRequired, []string{"logging.audit_log.file"}) || len(result.GracefulReloadRequired) != 0 {
		t.Fatalf("audit file change classification = restart %v, graceful %v", result.RestartRequired, result.GracefulReloadRequired)
	}
}

func newTestConfigState(t *testing.T) *ConfigState {
	t.Helper()
	state, err := NewConfigState(config.ReloadEvent{
		Values:  map[string]any{"web": map[string]any{"cors": "*"}, "db": map[string]any{"url": "file:old.db"}},
		Sources: map[string]config.ConfigSource{"web.cors": {Kind: "default"}, "db.url": {Kind: "default"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}
