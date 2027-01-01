package server

import (
	"context"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/cache"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/security"
)

func TestEnsureSystemUserTokenCreatesAndReusesCLIFile(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "cli")
	paths := config.CLIPaths{ConfigDir: directory, ConfigFile: filepath.Join(directory, "cli.yml")}
	generated := 0
	generate := func() (string, error) {
		generated++
		return "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV", nil
	}
	first, err := ensureSystemUserToken(paths, generate)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ensureSystemUserToken(paths, generate)
	if err != nil {
		t.Fatal(err)
	}
	if first != second || generated != 1 {
		t.Fatalf("token changed or regenerated: first matches second=%t, generated=%d", first == second, generated)
	}
	info, err := os.Stat(filepath.Join(directory, "user.token"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("user.token permissions = %04o, want 0600", info.Mode().Perm())
	}
}

func TestConfiguredSecretValuesFindsNestedCredentials(t *testing.T) {
	values := map[string]any{
		"metrics": map[string]any{"loki": map[string]any{"token": map[string]any{"push": "loki-token"}, "tenant": "team-a"}},
		"db":      map[string]any{"password": "db-password"},
	}
	secrets := configuredSecretValues(values)
	if len(secrets) != 2 || !hasConfiguredSecret(secrets, "loki-token") || !hasConfiguredSecret(secrets, "db-password") {
		t.Fatalf("configured secrets = %#v", secrets)
	}
}

func TestOperatorNotificationWebhookEventsMatchAuditEvents(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		resolve func(string) (string, bool)
	}{
		{"lifecycle startup", "startup", "server.started", lifecycleWebhookEvent},
		{"lifecycle shutdown", "shutdown", "server.stopped", lifecycleWebhookEvent},
		{"maintenance entered", "maintenance_entered", "server.maintenance_entered", maintenanceWebhookEvent},
		{"maintenance recovered", "maintenance_recovered", "server.maintenance_exited", maintenanceWebhookEvent},
		{"self healing exhausted", "self_healing_exhausted", "server.self_healing_exhausted", maintenanceWebhookEvent},
		{"configured IP block", "IP blocked", "security.ip_blocked", securityWebhookEvent},
		{"request flood", "Request flood", "abuse.request_flood", securityWebhookEvent},
		{"API abuse", "API abuse", "abuse.api_abuse", securityWebhookEvent},
		{"certificate expiring", "ssl_expiring", "ssl.expiring", sslWebhookEvent},
		{"certificate renewed", "ssl_renewed", "ssl.renewed", sslWebhookEvent},
		{"certificate renewal failed", "ssl_renewal_failed", "ssl.renewal_failed", sslWebhookEvent},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := test.resolve(test.input)
			if !ok || got != test.want {
				t.Fatalf("webhook event = (%q, %t), want (%q, true)", got, ok, test.want)
			}
		})
	}
}

func TestSyslogTLSFilesStayInsideConfigSSLDirectory(t *testing.T) {
	configDirectory := t.TempDir()
	sslDirectory := filepath.Join(configDirectory, "ssl")
	if err := os.MkdirAll(sslDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sslDirectory, "collector-ca.pem")
	if err := os.WriteFile(file, []byte("certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resolved, err := syslogTLSFilePath(configDirectory, "collector-ca.pem"); err != nil || resolved != file {
		t.Fatalf("syslog TLS path = %q, err=%v", resolved, err)
	}
	if _, err := syslogTLSFilePath(configDirectory, "../outside.pem"); err == nil {
		t.Fatal("syslog TLS path traversal was accepted")
	}
}

func TestConfiguredLokiURLUsesCanonicalOptionalEndpoint(t *testing.T) {
	for _, test := range []struct {
		name    string
		values  map[string]any
		wantURL string
	}{
		{name: "empty", values: map[string]any{"metric": map[string]any{"loki": map[string]any{"url": ""}}}},
		{name: "unset", values: map[string]any{}},
		{name: "configured", values: map[string]any{"metric": map[string]any{"loki": map[string]any{"url": " https://logs.example.test/loki/api/v1/push "}}}, wantURL: "https://logs.example.test/loki/api/v1/push"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := configuredLokiURL(test.values)
			if got != test.wantURL {
				t.Fatalf("configuredLokiURL() = %q, want %q", got, test.wantURL)
			}
		})
	}
}

func hasConfiguredSecret(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestParseBackupEmailTemplateSubstitutesConfiguredValues(t *testing.T) {
	content := "Subject: {app_name} backup {filename}\n---\nFailure for {fqdn}: {error}\n{app_url}\n"
	subject, body, err := parseBackupEmailTemplate(content, map[string]string{
		"app_name": "casai", "filename": "nightly.tar.gz", "fqdn": "backup.example.test",
		"error": "permission denied", "app_url": "https://backup.example.test/server",
	})
	if err != nil {
		t.Fatal(err)
	}
	if subject != "casai backup nightly.tar.gz" {
		t.Fatalf("subject = %q", subject)
	}
	wantBody := "Failure for backup.example.test: permission denied\nhttps://backup.example.test/server\n"
	if body != wantBody {
		t.Fatalf("body = %q, want %q", body, wantBody)
	}
}

func TestParseBackupEmailTemplateRejectsUnknownVariablesAndHeaderInjection(t *testing.T) {
	variables := map[string]string{"app_name": "casai"}
	for _, content := range []string{
		"Subject: {unknown}\n---\nbody\n",
		"Subject: {app_name}\n---\n{unknown}\n",
		"Subject: {app_name}\nInjected: value\n---\nbody\n",
	} {
		if _, _, err := parseBackupEmailTemplate(content, variables); err == nil {
			t.Fatalf("parseBackupEmailTemplate(%q) succeeded", content)
		}
	}
}

func TestRenderBackupEmailTemplateLoadsOverrideAndUsesLocalizedFallback(t *testing.T) {
	configDirectory := t.TempDir()
	variables := map[string]string{"app_name": "casai", "filename": "daily.tar.gz"}
	defaultSubject := "Translated default subject"
	defaultBody := "Translated default body"
	subject, body, err := renderBackupEmailTemplate(configDirectory, "backup_complete", defaultSubject, defaultBody, variables)
	if err != nil || subject != defaultSubject || body != defaultBody+"\n" {
		t.Fatalf("missing override fallback = (%q, %q, %v)", subject, body, err)
	}
	templateDirectory := filepath.Join(configDirectory, "template", "email")
	if err := os.MkdirAll(templateDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	content := "Subject: {app_name}: {filename}\n---\nCustom body for {filename}.\n"
	if err := os.WriteFile(filepath.Join(templateDirectory, "backup_complete"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	subject, body, err = renderBackupEmailTemplate(configDirectory, "backup_complete", defaultSubject, defaultBody, variables)
	if err != nil {
		t.Fatal(err)
	}
	if subject != "casai: daily.tar.gz" || body != "Custom body for daily.tar.gz.\n" {
		t.Fatalf("rendered override = (%q, %q)", subject, body)
	}
}

func TestRenderBackupEmailTemplateRejectsUnconfiguredServerAdminTemplate(t *testing.T) {
	if _, _, err := renderBackupEmailTemplate(t.TempDir(), "admin_welcome", "subject", "body", nil); err == nil {
		t.Fatal("server-admin template rendered without the optional server-admin feature")
	}
}

func TestBackupNoticeFileDetails(t *testing.T) {
	filename, size := backupNoticeFileDetails("filename=casai_backup.tar.gz size=123 encrypted=true verification=passed")
	if filename != "casai_backup.tar.gz" || size != "123 bytes" {
		t.Fatalf("details = (%q, %q)", filename, size)
	}
}

func TestPrivacyPageDataUsesConfiguredValues(t *testing.T) {
	values := map[string]any{
		"privacy": map[string]any{
			"data": map[string]any{
				"sold":             true,
				"stored_on_server": false,
				"sharing": []any{map[string]any{
					"condition": "analytics", "when": "visitor opts in", "data": "page views",
				}},
			},
			"retention": map[string]any{
				"period": "30 days", "export_available": true, "deletion_available": false,
			},
			"cookies": map[string]any{"preferences_enabled": false, "analytics_enabled": true},
			"consent": map[string]any{"message": "not sold", "message_sold": "may be sold"},
			"third_party": map[string]any{"services": []any{map[string]any{
				"name": "Metrics", "purpose": "analytics", "data_sent": "page views", "policy_url": "https://example.test/privacy",
			}}},
		},
		"analytics": map[string]any{"provider": "plausible"},
		"contact": map[string]any{
			"dpo":     map[string]any{"name": "Privacy Team", "email": ""},
			"general": map[string]any{"email": "privacy@example.test"},
		},
	}

	got := privacyPageDataFromValues(values)
	if !got.Sold || got.StoredOnServer || got.PreferencesCookiesEnabled || !got.AnalyticsCookiesEnabled {
		t.Fatalf("privacy flags = sold:%t stored:%t preferences:%t analytics:%t", got.Sold, got.StoredOnServer, got.PreferencesCookiesEnabled, got.AnalyticsCookiesEnabled)
	}
	if !got.AnalyticsEnabled || got.TrackingType != "plausible" || got.Retention != "30 days" || !got.RetentionExportAvailable || got.RetentionDeletionAvailable {
		t.Fatalf("privacy runtime values = %#v", got)
	}
	if got.DPOName != "Privacy Team" || got.DPOEmail != "privacy@example.test" || got.ConsentMessageIfSold != "may be sold" || got.OptOutURL != "/server/privacy#ccpa-opt-out" {
		t.Fatalf("privacy contact and consent values = %#v", got)
	}
	if len(got.Sharing) != 1 || got.Sharing[0].Condition != "analytics" || len(got.ThirdParties) != 1 || got.ThirdParties[0].Name != "Metrics" {
		t.Fatalf("privacy sharing entries = %#v / %#v", got.Sharing, got.ThirdParties)
	}
}

func TestParsePorts(t *testing.T) {
	tests := []struct {
		value string
		want  []int
		bad   bool
	}{
		{value: "80", want: []int{80}},
		{value: "64000,443", want: []int{64000, 443}},
		{value: "0", bad: true},
		{value: "65536", bad: true},
		{value: "80,443,8443", bad: true},
		{value: "abc", bad: true},
	}
	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			got, err := parsePorts(test.value)
			if test.bad {
				if err == nil {
					t.Fatalf("parsePorts(%q) succeeded, want an error", test.value)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parsePorts(%q) = %v, want %v", test.value, got, test.want)
			}
		})
	}
}

func TestResolveSettingsPrecedence(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  address: 127.0.0.1\n  port: 64010\n")
	settings, err := resolveSettings(startupOverrides{
		configDir:  configDir,
		address:    "0.0.0.0",
		port:       "64020",
		addressSet: true,
		portSet:    true,
	}, "127.0.0.2", "64015", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "0.0.0.0" {
		t.Fatalf("address = %q, want CLI override", settings.address)
	}
	if !reflect.DeepEqual(settings.ports, []int{64020}) {
		t.Fatalf("ports = %v, want CLI override", settings.ports)
	}
	if settings.persist {
		t.Fatal("CLI port override must not be persisted")
	}

	settings, err = resolveSettings(startupOverrides{configDir: configDir}, "127.0.0.2", "64015", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "127.0.0.2" || !reflect.DeepEqual(settings.ports, []int{64015}) {
		t.Fatalf("environment settings = %#v, want LISTEN and PORT overrides", settings)
	}
	if settings.persist {
		t.Fatal("PORT override must not be persisted")
	}

	settings, err = resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "127.0.0.1" || !reflect.DeepEqual(settings.ports, []int{64010}) {
		t.Fatalf("file settings = %#v, want server.yml values", settings)
	}
	if settings.persist {
		t.Fatal("configured port must not be persisted again")
	}
}

func TestResolveSettingsDefaultsAndInvalidEnvironment(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64011\n")
	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "not-an-ip", "0", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "private" || !reflect.DeepEqual(settings.ports, []int{64011}) {
		t.Fatalf("settings = %#v, want lower file/default values after invalid environment", settings)
	}

	settings, err = resolveSettings(startupOverrides{configDir: t.TempDir()}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "private" || len(settings.ports) != 0 || !settings.persist {
		t.Fatalf("native defaults = %#v, want random port pending persistence", settings)
	}

	settings, err = resolveSettings(startupOverrides{configDir: t.TempDir()}, "", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if settings.address != "private" || !reflect.DeepEqual(settings.ports, []int{80}) || !settings.persist {
		t.Fatalf("container defaults = %#v, want persisted port 80", settings)
	}
}

func TestResolveSettingsReadsRootHealthAlias(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "healthz:\n  root_alias: true\n")

	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.rootHealthAlias {
		t.Fatal("healthz.root_alias = true did not enable the root alias")
	}

	settings, err = resolveSettings(startupOverrides{configDir: t.TempDir()}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.rootHealthAlias {
		t.Fatal("default healthz.root_alias unexpectedly enabled the root alias")
	}
}

func TestResolveSettingsDirectoryPrecedenceAndDatabaseDirectory(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "data:\n  dir: /srv/from-file\ncache:\n  dir: /srv/cache-file\n")
	t.Setenv("DATA_DIR", "/srv/from-env")
	t.Setenv("CACHE_DIR", "/srv/cache-env")
	t.Setenv("DATABASE_DIR", "/srv/sqlite-files")
	settings, err := resolveSettings(startupOverrides{
		configDir: configDir,
		dataDir:   "/srv/from-flag",
		dataSet:   true,
	}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if settings.directories.Data != "/srv/from-flag" {
		t.Fatalf("data directory = %q, want flag override", settings.directories.Data)
	}
	if settings.directories.Cache != "/srv/cache-env" {
		t.Fatalf("cache directory = %q, want environment override", settings.directories.Cache)
	}
	if settings.databaseDir != "/srv/sqlite-files" {
		t.Fatalf("database directory = %q, want DATABASE_DIR", settings.databaseDir)
	}
}

func TestReadConfigSettingsAppliesOrderedDropIns(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  address: 127.0.0.1\n  port: 64010\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-first.yml"), "server:\n  port: 64011\n")
	writeServerConfig(t, filepath.Join(dropInDir, "20-last.yaml"), "server:\n  address: 0.0.0.0\n  port: 64012\n")
	address, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if address != "0.0.0.0" || !reflect.DeepEqual(ports, []int{64012}) || !set {
		t.Fatalf("settings = (%q, %v, %v), want final ordered drop-in", address, ports, set)
	}
}

func TestConfiguredPublicURLsExcludesLoopbackAndIgnoresServerFQDN(t *testing.T) {
	t.Setenv("DOMAIN", "")
	settings := serverSettings{
		values: map[string]any{"server": map[string]any{"fqdn": "untrusted.example.test"}},
		ports:  []int{64123},
	}
	publicURLs := configuredPublicURLs(settings)
	if publicURLs == nil {
		t.Fatal("configuredPublicURLs returned nil without a configured origin")
	}
	request := httptest.NewRequest("GET", "http://localhost:64123/", nil)
	urls := publicURLs(request)
	for _, candidate := range urls {
		if strings.Contains(candidate, "localhost") || strings.Contains(candidate, "127.0.0.1") || strings.Contains(candidate, "[::1]") || strings.Contains(candidate, "untrusted.example.test") {
			t.Errorf("unsafe origin was included: %q", candidate)
		}
	}
}

func TestAuditMirrorCutoffUsesConfiguredRetentionRules(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		policy  any
		values  map[string]any
		want    time.Time
		forever bool
	}{
		{policy: "none", want: now.AddDate(0, 0, -90)},
		{policy: "14d", want: now.AddDate(0, 0, -14)},
		{policy: "2w", want: now.AddDate(0, 0, -14)},
		{policy: "3m", want: now.AddDate(0, -3, 0)},
		{policy: "none", values: map[string]any{"compliance": map[string]any{"hipaa": true}}, want: now.AddDate(-6, 0, 0)},
		{policy: "forever", forever: true},
	} {
		got, forever := auditMirrorCutoff(test.policy, test.values, now)
		if forever != test.forever || !forever && !got.Equal(test.want) {
			t.Errorf("auditMirrorCutoff(%v) = (%s, %t), want (%s, %t)", test.policy, got, forever, test.want, test.forever)
		}
	}
}

func TestStartupValueAndCacheSettingsHelpers(t *testing.T) {
	values := map[string]any{"db": map[string]any{"cache": map[string]any{"type": "redis", "port": "6380", "timeout": "3s"}}}
	if integerValueAtPath(values, "db.cache.port", 6379) != 6380 || integerValueAtPath(values, "db.cache.missing", 7) != 7 {
		t.Fatal("integer configuration parsing returned an unexpected value")
	}
	if durationValueAtPath(values, "db.cache.timeout", time.Second) != 3*time.Second || durationValueAtPath(values, "db.cache.invalid", time.Second) != time.Second {
		t.Fatal("duration configuration parsing returned an unexpected value")
	}
	if !configuredExternalCache(values) || configuredExternalCache(map[string]any{"db": map[string]any{"cache": map[string]any{"type": "memory"}}}) {
		t.Fatal("external cache detection returned an unexpected value")
	}
	settings, err := cacheSettingsFrom(values, "/etc/casapps/casai")
	if err != nil || settings.Port != 6380 || settings.Timeout != 3*time.Second || settings.TTL != time.Hour {
		t.Fatalf("cache settings = %+v, %v", settings, err)
	}
	unsafe := map[string]any{"db": map[string]any{"cache": map[string]any{"tls": map[string]any{"ca": "../../outside.pem"}}}}
	if _, err := cacheSettingsFrom(unsafe, "/etc/casapps/casai"); err == nil {
		t.Fatal("cache TLS path traversal was accepted")
	}
	if !originLearningSettingsChanged([]string{"server.port", "url_detection.learning"}) || originLearningSettingsChanged([]string{"server.port", "db.cache.type"}) {
		t.Fatal("URL learning reload detection returned an unexpected value")
	}
}

func TestStartupBlocklistAndRateLimitConfiguration(t *testing.T) {
	valid := map[string]any{"id": "known-domains", "type": "domain", "url": "https://example.test/list.txt"}
	sources, invalid := blocklistSources([]any{
		valid,
		map[string]any{"id": "known-domains", "type": "domain", "url": "https://duplicate.test/list.txt"},
		"invalid",
		map[string]any{"id": "missing-fields"},
		map[string]any{"id": "bad-url", "type": "domain", "url": "file:///etc/passwd"},
	})
	if len(sources) != 1 || sources[0].ID != "known-domains" || !sources[0].Enabled || len(invalid) != 4 {
		t.Fatalf("blocklist sources = %+v, invalid = %v", sources, invalid)
	}

	limits := configuredRateLimits(map[string]any{
		"limit": map[string]any{"rate": map[string]any{
			"read":  map[string]any{"requests": 17},
			"write": map[string]any{"requests": 0},
		}},
	})
	defaults := security.DefaultLimits()
	if limits.ReadRequests != 17 || limits.ReadWindow != defaults.ReadWindow || limits.WriteRequests != defaults.WriteRequests || limits.WriteWindow != defaults.WriteWindow {
		t.Fatalf("configured limits = %+v", limits)
	}
}

func TestOpenConfiguredCacheFallsBackByBackendKind(t *testing.T) {
	internal, degraded, err := openConfiguredCache(cache.Config{Type: "unsupported", Prefix: "test"})
	if err == nil || degraded || internal == nil {
		t.Fatalf("internal fallback = (%T, %t, %v)", internal, degraded, err)
	}
	if err := internal.Close(); err != nil {
		t.Fatal(err)
	}

	external, degraded, err := openConfiguredCache(cache.Config{Type: "redis", URL: "://invalid", Prefix: "test"})
	if err == nil || !degraded || external == nil {
		t.Fatalf("external fallback = (%T, %t, %v)", external, degraded, err)
	}
	if err := external.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeStartsServesAndShutsDownOnContextCancellation(t *testing.T) {
	reservation, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := reservation.Addr().(*net.TCPAddr).Port
	if err := reservation.Close(); err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	overrides := startupOverrides{
		serverScope: "user",
		configDir:   filepath.Join(root, "config"),
		address:     "127.0.0.1",
		port:        fmt.Sprint(port),
		dataDir:     filepath.Join(root, "data"),
		cacheDir:    filepath.Join(root, "cache"),
		logDir:      filepath.Join(root, "log"),
		backupDir:   filepath.Join(root, "backup"),
		addressSet:  true,
		portSet:     true,
		dataSet:     true,
		cacheSet:    true,
		logSet:      true,
		backupSet:   true,
	}
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan error, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		finished <- runWithRuntimeContext(ctx, overrides, nil)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(12 * time.Second):
			t.Error("server goroutine did not finish during test cleanup")
		}
	}()

	client := &http.Client{Timeout: 500 * time.Millisecond}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d/server/healthz", port)
	deadline := time.Now().Add(10 * time.Second)
	var response *http.Response
	for time.Now().Before(deadline) {
		response, err = client.Get(endpoint)
		if err == nil {
			break
		}
		select {
		case runErr := <-finished:
			cancel()
			t.Fatalf("server exited before becoming ready: %v", runErr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	if err != nil {
		cancel()
		t.Fatalf("server did not become ready: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		cancel()
		t.Fatalf("GET /server/healthz returned %d", response.StatusCode)
	}
	if err := response.Body.Close(); err != nil {
		t.Errorf("close health response: %v", err)
	}
	cancel()
	select {
	case runErr := <-finished:
		if runErr != nil {
			t.Fatalf("server shutdown returned an error: %v", runErr)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("server did not shut down after context cancellation")
	}
}

func TestStartupBackgroundWorkIsCanceledAndJoined(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	stopped := make(chan struct{})
	var workers sync.WaitGroup
	startStartupWork(ctx, &workers, time.Minute, func(workContext context.Context) error {
		close(started)
		<-workContext.Done()
		close(stopped)
		return workContext.Err()
	}, nil)
	select {
	case <-started:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("startup work did not start")
	}
	cancel()
	done := make(chan struct{})
	go func() {
		workers.Wait()
		close(done)
	}()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("startup work did not observe cancellation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("startup work was not joined")
	}
}

func TestConfigureOriginLearnerTracksEnabledSetting(t *testing.T) {
	configureOriginLearner(nil, serverSettings{})
	if currentOriginLearner() != nil {
		t.Fatal("nil store retained a URL learner")
	}
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	configureOriginLearner(store, serverSettings{values: map[string]any{"url_detection": map[string]any{"learning": false, "min_samples": 2, "sample_window": "3m"}}})
	learner := currentOriginLearner()
	if learner == nil || learner.enabled || learner.threshold != 2 || learner.window != 3*time.Minute {
		t.Fatalf("configured origin learner = %+v", learner)
	}
}

func TestCleanupRetiredPGPKeyUsesExactFileAndRetentionWindow(t *testing.T) {
	root := t.TempDir()
	securityDirectory := filepath.Join(root, "security")
	if err := os.Mkdir(securityDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(securityDirectory, "pgp.priv.old.asc.enc")
	if err := os.WriteFile(path, []byte("encrypted-old-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, now.Add(-31*24*time.Hour), now.Add(-31*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := cleanupRetiredPGPKey(context.Background(), root, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired retired key remains: %v", err)
	}
	if err := os.WriteFile(path, []byte("encrypted-new-old-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, now.Add(-29*24*time.Hour), now.Add(-29*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := cleanupRetiredPGPKey(context.Background(), root, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("unexpired retired key was removed: %v", err)
	}
}

func TestReadConfigSettingsEnforcesPrivateFileAndDropInModes(t *testing.T) {
	configDir := t.TempDir()
	serverFile := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(serverFile, []byte("server:\n  port: 64012\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := readConfigSettings(configDir); err != nil {
		t.Fatal(err)
	}
	serverInfo, err := os.Stat(serverFile)
	if err != nil {
		t.Fatal(err)
	}
	if got := serverInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("server.yml mode = %o, want 600", got)
	}
	dropInInfo, err := os.Stat(dropInDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dropInInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("server.d mode = %o, want 700", got)
	}
}

func TestOpenRandomListenerUses64xxxRange(t *testing.T) {
	listener, port, err := openRandomListener("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			t.Errorf("closing random listener: %v", err)
		}
	}()
	if port < 64000 || port > 64999 {
		t.Fatalf("random port = %d, outside 64000-64999", port)
	}
	if got := listener.Addr().(*net.TCPAddr).Port; got != port {
		t.Fatalf("listener port = %d, selected port = %d", got, port)
	}
}

func TestOpenListenersReportsOccupiedPort(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := occupied.Close(); err != nil {
			t.Errorf("closing occupied listener: %v", err)
		}
	}()
	port := occupied.Addr().(*net.TCPAddr).Port
	_, err = openListeners("127.0.0.1", []int{port})
	if err == nil || !strings.Contains(err.Error(), "listening on") {
		t.Fatalf("openListeners() error = %v, want a clear bind error", err)
	}
}

func TestListenerBindErrorExplainsPrivilegedPorts(t *testing.T) {
	err := listenerBindError("::", 80, syscall.EACCES)
	for _, expected := range []string{"requires elevated privileges", "explicit port >=1024", "service privileges"} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("listenerBindError() = %q, missing %q", err, expected)
		}
	}
	ordinary := listenerBindError("::", 64000, syscall.EACCES)
	if strings.Contains(ordinary.Error(), "elevated privileges") {
		t.Fatalf("ordinary port error was described as a privileged-port failure: %v", ordinary)
	}
}

func TestParseStartupArgsRecognizesOverrides(t *testing.T) {
	got, err := parseStartupArgs([]string{"--server", "user", "--config", "/tmp/casai", "--address=127.0.0.1", "--port", "64001,443"})
	if err != nil {
		t.Fatal(err)
	}
	want := startupOverrides{
		serverScope: "user",
		configDir:   "/tmp/casai",
		address:     "127.0.0.1",
		port:        "64001,443",
		addressSet:  true,
		portSet:     true,
	}
	if got != want {
		t.Fatalf("parseStartupArgs() = %#v, want %#v", got, want)
	}
}

func TestParseStartupArgsRecognizesDebugAndModePrecedenceInputs(t *testing.T) {
	for _, test := range []struct {
		args     []string
		mode     string
		modeSet  bool
		debug    bool
		debugSet bool
	}{
		{args: []string{"--mode", "debug"}, mode: "debug", modeSet: true},
		{args: []string{"--mode=development", "--debug"}, mode: "development", modeSet: true, debug: true, debugSet: true},
		{args: []string{"--debug=false"}, debugSet: true},
	} {
		got, err := parseStartupArgs(test.args)
		if err != nil {
			t.Fatalf("parseStartupArgs(%v): %v", test.args, err)
		}
		if got.mode != test.mode || got.modeSet != test.modeSet || got.debug != test.debug || got.debugSet != test.debugSet {
			t.Errorf("parseStartupArgs(%v) mode/debug = %q/%t, %t/%t", test.args, got.mode, got.modeSet, got.debug, got.debugSet)
		}
	}
	if _, err := parseStartupArgs([]string{"--mode", "test"}); err == nil {
		t.Fatal("parseStartupArgs accepted an unsupported mode")
	}
	if _, err := parseStartupArgs([]string{"--debug=maybe"}); err == nil {
		t.Fatal("parseStartupArgs accepted a non-boolean debug value")
	}
}

func TestStartupHelpUsesExplicitLocaleBeforeSystemLocale(t *testing.T) {
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LANG", "it_IT.UTF-8")
	if got := startupHelpLanguage([]string{"--lang", "fr", "--server", "user", "--help"}); got != "fr" {
		t.Fatalf("startupHelpLanguage() = %q, want fr", got)
	}
	if got := startupHelpLanguage([]string{"--help"}); got != "de" {
		t.Fatalf("startupHelpLanguage() = %q, want LC_ALL language de", got)
	}
	help := startupHelpText("casai", "fr")
	if !strings.Contains(help, "Utilisation:") || !strings.Contains(help, "--debug[=BOOL]") {
		t.Fatalf("server help was not localized or omitted debug flags:\n%s", help)
	}
}

func TestUndeclaredAgentServerModeIsUsageError(t *testing.T) {
	if err := Run([]string{"--server", "agent"}); ExitCode(err) != 2 {
		t.Fatalf("Run(agent) error = %v, exit = %d; want usage exit 2", err, ExitCode(err))
	}
}

func TestParseStartupArgsRejectsLegacyServerCommandAndUnknownScope(t *testing.T) {
	for _, args := range [][]string{{"server"}, {"serve"}, {"--server", "remote"}, {"--server"}} {
		if _, err := parseStartupArgs(args); err == nil {
			t.Errorf("parseStartupArgs(%v) succeeded, want usage error", args)
		}
	}
}

func writeServerConfig(t *testing.T, filePath, contents string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatalf("writing config %s: %v", filePath, err)
	}
}

func TestMalformedDropInLeavesEarlierServerPort(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  port: 64010\n")
	writeServerConfig(t, filepath.Join(dropInDir, "10-bad.yml"), "server:\n  port: invalid\n")
	address, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if address != "" || !reflect.DeepEqual(ports, []int{64010}) || !set {
		t.Fatalf("settings = (%q, %v, %v), want previous valid layer", address, ports, set)
	}
}

func TestInvalidAddressDoesNotDiscardValidPortFromSameLayer(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  address: 8080\n  port: 64014\n")
	address, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if address != "" || !set || !reflect.DeepEqual(ports, []int{64014}) {
		t.Fatalf("settings = (%q, %v, %v), want invalid address skipped and port retained", address, ports, set)
	}
}

func TestSaveSelectedPortPersistsAndCreatesPrivateConfig(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "new-config")
	if err := saveSelectedPort(configDir, 64015, config.ConfigSource{Kind: "default"}); err != nil {
		t.Fatal(err)
	}
	_, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !set || !reflect.DeepEqual(ports, []int{64015}) {
		t.Fatalf("persisted ports = %v (set=%v), want [64015]", ports, set)
	}
	info, err := os.Stat(filepath.Join(configDir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("server.yml permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestServerConfigPortCanBeString(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), fmt.Sprintf("server:\n  port: %q\n", "64013,443"))
	_, ports, set, err := readConfigSettings(configDir)
	if err != nil {
		t.Fatal(err)
	}
	if !set || !reflect.DeepEqual(ports, []int{64013, 443}) {
		t.Fatalf("ports = %v (set=%v), want configured port pair", ports, set)
	}
}

func TestServerConfigEmptyPortSelectsAndPersistsRandomPort(t *testing.T) {
	configDir := t.TempDir()
	writeServerConfig(t, filepath.Join(configDir, "server.yml"), "server:\n  port: ''\n")
	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(settings.ports) != 0 || !settings.persist {
		t.Fatalf("settings = %#v, want random port selection persisted", settings)
	}
}

func TestRandomPortPersistsToTheEffectiveDropIn(t *testing.T) {
	configDir := t.TempDir()
	dropInDir := filepath.Join(configDir, "server.d")
	if err := os.Mkdir(dropInDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dropInFile := filepath.Join(dropInDir, "10-listener.yml")
	writeServerConfig(t, dropInFile, "server:\n  # Select a random port on startup.\n  port: ''\n")
	settings, err := resolveSettings(startupOverrides{configDir: configDir}, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !settings.persist || settings.portSource.Name != dropInFile {
		t.Fatalf("port settings = %#v, want persistence to the effective drop-in", settings)
	}
	if err := saveSelectedPort(configDir, 64017, settings.portSource); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(dropInFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), "port: 64017") || !strings.Contains(string(contents), "# Select a random port on startup.") {
		t.Fatalf("effective drop-in was not updated while preserving its comment: %s", contents)
	}
	if _, err := os.Stat(filepath.Join(configDir, "server.yml")); !os.IsNotExist(err) {
		t.Fatalf("random port was written to server.yml instead of its source: %v", err)
	}
}

func TestServerConfigRandomPortMarkerSelectsRandomPort(t *testing.T) {
	ports, err := parsePortValue("{random}")
	if err != nil || len(ports) != 0 {
		t.Fatalf("parsePortValue({random}) = %v, %v; want no fixed ports", ports, err)
	}
}

func TestExplicitServerDirectiveSelectsRequestedScope(t *testing.T) {
	got, err := parseStartupArgs([]string{"--server", "system"})
	if err != nil {
		t.Fatal(err)
	}
	if got.serverScope != "system" {
		t.Fatalf("server scope = %q, want system", got.serverScope)
	}
}

func TestPrepareServerDirectoriesCreatesPrivateUserPaths(t *testing.T) {
	root := t.TempDir()
	paths := config.Directories{
		Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"),
		Log: filepath.Join(root, "log"), Backup: filepath.Join(root, "backup"),
	}
	if err := prepareServerDirectories(serverSettings{serverScope: "user", directories: paths}); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{paths.Data, paths.Cache, paths.Log, paths.Backup} {
		info, err := os.Stat(directory)
		if err != nil {
			t.Fatalf("stat %s: %v", directory, err)
		}
		if !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Errorf("directory %s mode = %04o, want directory mode 0700", directory, info.Mode().Perm())
		}
	}
}

func TestPrepareServerDirectoriesFailsForRequiredWrongType(t *testing.T) {
	root := t.TempDir()
	dataFile := filepath.Join(root, "data")
	if err := os.WriteFile(dataFile, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := prepareServerDirectories(serverSettings{serverScope: "user", directories: config.Directories{
		Data: dataFile, Cache: filepath.Join(root, "cache"), Log: filepath.Join(root, "log"), Backup: filepath.Join(root, "backup"),
	}})
	if err == nil || !strings.Contains(err.Error(), dataFile) {
		t.Fatalf("prepareServerDirectories() error = %v, want path-specific wrong-type error", err)
	}
}

func TestPrepareServerDirectoriesAllowsUnavailableBackupPath(t *testing.T) {
	root := t.TempDir()
	backupFile := filepath.Join(root, "backup")
	if err := os.WriteFile(backupFile, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := config.Directories{
		Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"),
		Log: filepath.Join(root, "log"), Backup: backupFile,
	}
	if err := prepareServerDirectories(serverSettings{serverScope: "user", directories: paths}); err != nil {
		t.Fatalf("backup path failure stopped server directory setup: %v", err)
	}
	if _, err := os.Stat(filepath.Join(paths.Data, "backup")); !os.IsNotExist(err) {
		t.Fatalf("backup fallback was created at startup: %v", err)
	}
}

func TestNewRuntimePGPManagerUsesInstallationAndReportKeys(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.InitializeAppSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{
		directories: config.Directories{Config: filepath.Join(t.TempDir(), "config")},
		values: map[string]any{
			"security": map[string]any{"encryption_key": base64.StdEncoding.EncodeToString(make([]byte, 32))},
			"branding": map[string]any{"title": "casai"},
			"contact":  map[string]any{"security": map[string]any{"email": "security@{fqdn}"}},
		},
	}
	manager, err := newRuntimePGPManager(context.Background(), settings, store, "example.test")
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, algorithm, err := manager.EncryptSecurityReport(context.Background(), []byte("sensitive report"), "")
	if err != nil || algorithm != "aes-256-gcm" || len(ciphertext) == 0 {
		t.Fatalf("runtime report encryption algorithm=%q ciphertext=%t err=%v", algorithm, len(ciphertext) > 0, err)
	}
}

func TestEnsureMetricsTokensPersistsIndependentServiceCredentials(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "server")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Config: configDir}, values: config.DefaultValues(), sources: make(map[string]config.ConfigSource)}
	if err := ensureMetricsTokens(&settings); err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool)
	for _, key := range []string{"metric.prometheus.token", "metric.grafana.token", "metric.loki.status_token"} {
		token := stringValueAtPath(settings.values, key, "")
		kind, _, err := auth.ParseToken(token)
		if err != nil || kind != auth.KindMetrics {
			t.Fatalf("%s token kind=%q error=%v", key, kind, err)
		}
		if seen[token] {
			t.Fatalf("metrics service token was reused for %s", key)
		}
		seen[token] = true
	}
	contents, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{
		stringValueAtPath(settings.values, "metric.prometheus.token", ""),
		stringValueAtPath(settings.values, "metric.grafana.token", ""),
		stringValueAtPath(settings.values, "metric.loki.status_token", ""),
	} {
		if !strings.Contains(string(contents), token) {
			t.Fatal("generated metrics token was not persisted in secrets.yml")
		}
	}
}

func TestStartupHelpTextUsesRuntimeBinaryName(t *testing.T) {
	got := StartupHelpText("casai-renamed")
	if !strings.HasPrefix(got, "Usage: casai-renamed --server ") {
		t.Fatalf("StartupHelpText() = %q", got)
	}
	if got := StartupHelpText(""); !strings.HasPrefix(got, "Usage: casai --server ") {
		t.Fatalf("StartupHelpText() fallback = %q", got)
	}
}

func TestResolveServerTimeZoneUsesProcessTZAndSafeFallback(t *testing.T) {
	zone := resolveServerTimeZone(func(key string) string {
		if key == "TZ" {
			return "Pacific/Honolulu"
		}
		return ""
	}, nil)
	if zone.String() != "Pacific/Honolulu" {
		t.Fatalf("server timezone = %q, want Pacific/Honolulu", zone)
	}
	warnings := 0
	zone = resolveServerTimeZone(func(string) string { return "invalid-zone" }, func(string) { warnings++ })
	if zone.String() != "America/New_York" || warnings != 1 {
		t.Fatalf("invalid TZ result = %q with %d warnings", zone, warnings)
	}
}
