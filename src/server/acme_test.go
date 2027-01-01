package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-acme/lego/v5/challenge/tlsalpn01"
)

func TestACMEHTTP01HandlerServesOnlyMatchingChallenge(t *testing.T) {
	manager := &acmeManager{
		settings: acmeSettings{challenge: "http-01"},
		http:     map[string]challengeValue{"token-value": {domain: "app.example.test", value: "key-authorization"}},
	}
	called := false
	handler := manager.HTTPHandler(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		called = true
		writer.WriteHeader(http.StatusNotFound)
	}))
	request := httptest.NewRequest(http.MethodGet, "http://app.example.test/.well-known/acme-challenge/token-value", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if called || response.Code != http.StatusOK || response.Body.String() != "key-authorization" {
		t.Fatalf("matching challenge response = %d %q, passed through=%t", response.Code, response.Body.String(), called)
	}
	request = httptest.NewRequest(http.MethodGet, "http://other.example.test/.well-known/acme-challenge/token-value", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if !called || response.Code != http.StatusNotFound {
		t.Fatalf("non-matching challenge was not passed through: status %d", response.Code)
	}
	called = false
	request = httptest.NewRequest(http.MethodHead, "http://app.example.test/.well-known/acme-challenge/token-value", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if called || response.Code != http.StatusOK || response.Body.Len() != 0 || response.Header().Get("Content-Length") != "17" {
		t.Fatalf("matching challenge HEAD response = %d %q, content length %q, passed through=%t", response.Code, response.Body.String(), response.Header().Get("Content-Length"), called)
	}
	request = httptest.NewRequest(http.MethodPost, "http://app.example.test/.well-known/acme-challenge/token-value", nil)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("challenge POST response = %d, Allow %q", response.Code, response.Header().Get("Allow"))
	}
}

func TestDNSProviderConfigurationErrorReportsOnlyVariableNames(t *testing.T) {
	err := dnsProviderConfigurationError("cloudflare", errors.New("missing CF_API_TOKEN; rejected value must-not-be-shown"))
	message := err.Error()
	if !strings.Contains(message, "CF_API_TOKEN") || strings.Contains(message, "must-not-be-shown") {
		t.Fatalf("DNS provider configuration error = %q", message)
	}
}

func TestNewACMEManagerValidatesAndNormalizesSettings(t *testing.T) {
	if manager, err := newACMEManager(acmeSettings{}); err != nil || manager != nil {
		t.Fatalf("disabled manager = %#v, %v", manager, err)
	}
	for _, settings := range []acmeSettings{
		{enabled: true, challenge: "unknown", domains: []string{"app.example.test"}},
		{enabled: true, challenge: "http-01"},
		{enabled: true, challenge: "http-01", domains: []string{"https://app.example.test"}},
		{enabled: true, challenge: "http-01", domains: []string{"*.example.test", "*.EXAMPLE.TEST"}},
		{enabled: true, challenge: "dns-01", domains: []string{"app.example.test"}},
		{enabled: true, challenge: "dns-01", domains: []string{"app.example.test"}, dnsProvider: "missing-provider"},
	} {
		if _, err := newACMEManager(settings); err == nil {
			t.Errorf("newACMEManager accepted %#v", settings)
		}
	}
	tooMany := make([]string, 101)
	for index := range tooMany {
		tooMany[index] = "host" + strings.Repeat("a", index%10) + "-" + string(rune('a'+index%26)) + ".example.test"
	}
	if _, err := newACMEManager(acmeSettings{enabled: true, challenge: "http-01", domains: tooMany}); err == nil {
		t.Fatal("newACMEManager accepted more than 100 domains")
	}
	manager, err := newACMEManager(acmeSettings{enabled: true, challenge: "http-01", domains: []string{"APP.Example.Test."}})
	if err != nil || manager.settings.domains[0] != "app.example.test" {
		t.Fatalf("normalized manager = %#v, %v", manager, err)
	}
}

func TestACMEClientConfigAppliesBuildUserAgentAndStagingDirectory(t *testing.T) {
	configuration := acmeClientConfig(&acmeUser{}, acmeSettings{userAgent: "casai/1.2.3", staging: true})
	if configuration.UserAgent != "casai/1.2.3" {
		t.Fatalf("ACME user agent = %q, want build user agent", configuration.UserAgent)
	}
	if configuration.CADirURL != letsEncryptStagingDirectoryURL {
		t.Fatalf("ACME staging directory = %q, want %q", configuration.CADirURL, letsEncryptStagingDirectoryURL)
	}
	production := acmeClientConfig(&acmeUser{}, acmeSettings{userAgent: "casai/1.2.3"})
	if production.UserAgent != "casai/1.2.3" || production.CADirURL != "https://acme-v02.api.letsencrypt.org/directory" {
		t.Fatalf("production ACME config = %#v", production)
	}
}

func TestACMEManagerReconfigurePreservesCertificateAndSchedulesDomainRenewal(t *testing.T) {
	manager, err := newACMEManager(acmeSettings{
		enabled: true, challenge: "http-01", domains: []string{"app.example.test"},
		configDir: t.TempDir(), fqdn: "app.example.test", email: "first@example.test",
	})
	if err != nil {
		t.Fatal(err)
	}
	certificate := &tls.Certificate{Leaf: &x509.Certificate{NotAfter: time.Now().Add(90 * 24 * time.Hour)}}
	manager.cert = certificate
	if err := manager.Reconfigure(acmeSettings{
		enabled: true, challenge: "tls-alpn-01", domains: []string{"next.example.test"},
		configDir: manager.settings.configDir, fqdn: "app.example.test", email: "next@example.test",
	}); err != nil {
		t.Fatal(err)
	}
	manager.settingsMu.RLock()
	settings := cloneACMESettings(manager.settings)
	needsRenewal := manager.renewalRequired
	manager.settingsMu.RUnlock()
	if settings.challenge != "tls-alpn-01" || settings.email != "next@example.test" || len(settings.domains) != 1 || settings.domains[0] != "next.example.test" {
		t.Fatalf("reconfigured ACME settings = %#v", settings)
	}
	if !needsRenewal {
		t.Fatal("domain change did not schedule certificate renewal")
	}
	if manager.currentCertificate() != certificate {
		t.Fatal("reconfiguration replaced the active certificate before renewal")
	}
}

func TestACMEManagerRejectsInvalidReloadAndCanDisableRenewal(t *testing.T) {
	manager, err := newACMEManager(acmeSettings{
		enabled: true, challenge: "http-01", domains: []string{"app.example.test"}, configDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	certificate := &tls.Certificate{Leaf: &x509.Certificate{NotAfter: time.Now().Add(90 * 24 * time.Hour)}}
	manager.cert = certificate
	if err := manager.Reconfigure(acmeSettings{enabled: true, challenge: "invalid", domains: []string{"app.example.test"}}); err == nil {
		t.Fatal("invalid challenge reload was accepted")
	}
	if err := manager.Reconfigure(acmeSettings{enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RenewCertificate(context.Background()); err != nil {
		t.Fatalf("disabled ACME renewal returned %v", err)
	}
	if manager.currentCertificate() != certificate {
		t.Fatal("disabling ACME discarded the active certificate")
	}
}

func TestACMEChallengeLifecycleAndCertificateFallback(t *testing.T) {
	manager, err := newACMEManager(acmeSettings{enabled: true, challenge: "http-01", domains: []string{"app.example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Present(context.Background(), "APP.Example.Test", "token", "key-auth"); err != nil {
		t.Fatal(err)
	}
	if manager.http["token"] != (challengeValue{domain: "app.example.test", value: "key-auth"}) {
		t.Fatalf("HTTP challenge stored incorrectly: %#v", manager.http)
	}
	if err := manager.CleanUp(context.Background(), "app.example.test", "token", "key-auth"); err != nil || len(manager.http) != 0 {
		t.Fatalf("HTTP challenge cleanup = %#v, %v", manager.http, err)
	}
	if _, err := manager.GetCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Fatal("certificate lookup succeeded without an active certificate")
	}
	manager, err = newACMEManager(acmeSettings{enabled: true, challenge: "tls-alpn-01", domains: []string{"app.example.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Present(context.Background(), "app.example.test", "token", "key-auth.example.test"); err != nil {
		t.Fatal(err)
	}
	certificate, err := manager.GetCertificate(&tls.ClientHelloInfo{ServerName: "APP.EXAMPLE.TEST", SupportedProtos: []string{tlsalpn01.ACMETLS1Protocol}})
	if err != nil || certificate == nil {
		t.Fatalf("TLS-ALPN challenge certificate = %#v, %v", certificate, err)
	}
	if err := manager.CleanUp(context.Background(), "app.example.test", "token", "key-auth.example.test"); err != nil || len(manager.alpn) != 0 {
		t.Fatalf("TLS-ALPN challenge cleanup = %#v, %v", manager.alpn, err)
	}
	manager.settings.challenge = "dns-01"
	if err := manager.Present(context.Background(), "app.example.test", "token", "key-auth"); err == nil {
		t.Fatal("DNS challenge was accepted without a configured provider")
	}
	if err := (*acmeManager)(nil).EnsureCertificate(context.Background()); err != nil {
		t.Fatalf("nil manager EnsureCertificate = %v", err)
	}
}

func TestACMELoadUserReusesPrivateAccountAndRejectsInvalidState(t *testing.T) {
	manager := &acmeManager{settings: acmeSettings{configDir: t.TempDir(), email: "admin@example.test"}}
	keyPath := filepath.Join(manager.settings.configDir, "ssl", "letsencrypt", "account.key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("not a private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.loadUser(context.Background(), cloneACMESettings(manager.settings)); err == nil || !strings.Contains(err.Error(), "account key is invalid") {
		t.Fatalf("invalid account key error = %v", err)
	}
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0o600); err != nil {
		t.Fatal(err)
	}
	accountPath := filepath.Join(filepath.Dir(keyPath), "account.json")
	if err := os.WriteFile(accountPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.loadUser(context.Background(), cloneACMESettings(manager.settings)); err == nil || !strings.Contains(err.Error(), "registration is invalid") {
		t.Fatalf("invalid stored registration error = %v", err)
	}
}

func TestACMELoadUserRejectsUnprotectedAccountKey(t *testing.T) {
	manager := &acmeManager{settings: acmeSettings{configDir: t.TempDir(), email: "admin@example.test"}}
	keyPath := filepath.Join(manager.settings.configDir, "ssl", "letsencrypt", "account.key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: encoded}), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.loadUser(context.Background(), cloneACMESettings(manager.settings)); err == nil || !strings.Contains(err.Error(), "mode 0600") {
		t.Fatalf("unprotected account key error = %v", err)
	}
}

func TestRenewalNoticeLimiterRepeatsAfterDayAndResetsOnSuccess(t *testing.T) {
	limiter := &renewalNoticeLimiter{}
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	if !limiter.CanSend(now) {
		t.Fatal("first renewal failure notice was suppressed")
	}
	limiter.MarkAttempted(now)
	if limiter.CanSend(now.Add(23 * time.Hour)) {
		t.Fatal("renewal notice repeated before 24 hours")
	}
	if !limiter.CanSend(now.Add(24 * time.Hour)) {
		t.Fatal("renewal notice remained suppressed after 24 hours")
	}
	limiter.Reset()
	if !limiter.CanSend(now.Add(time.Hour)) {
		t.Fatal("successful renewal did not reset failure notice suppression")
	}
}

func TestRenewalNoticeLimiterSuppressesRetryAfterFailedSendAttempt(t *testing.T) {
	limiter := &renewalNoticeLimiter{}
	attemptedAt := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	limiter.MarkAttempted(attemptedAt)
	if limiter.CanSend(attemptedAt.Add(time.Hour)) {
		t.Fatal("failed SMTP attempt did not consume the renewal notice window")
	}
}

func TestACMERenewalRecordsAttemptFailureWithoutExposingDetails(t *testing.T) {
	root := t.TempDir()
	blockedPath := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blockedPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	type attemptState struct {
		at   time.Time
		code *string
	}
	var states []attemptState
	var failures []acmeRenewalFailure
	manager := &acmeManager{
		settings: acmeSettings{
			enabled: true, challenge: "http-01", domains: []string{"app.example.test"},
			configDir: filepath.Join(blockedPath, "config"), fqdn: "app.example.test",
		},
		onAttemptState: func(_ context.Context, at time.Time, code *string) error {
			var copied *string
			if code != nil {
				value := *code
				copied = &value
			}
			states = append(states, attemptState{at: at, code: copied})
			return nil
		},
		onRenewalFailed: func(_ context.Context, failure acmeRenewalFailure) error {
			failures = append(failures, failure)
			return nil
		},
	}
	if err := manager.RenewCertificate(context.Background()); err == nil {
		t.Fatal("RenewCertificate() succeeded with an unusable account directory")
	}
	if len(states) != 2 || states[0].at.IsZero() || states[0].code != nil || states[1].at != states[0].at || states[1].code == nil || *states[1].code == "" {
		t.Fatalf("attempt states = %#v", states)
	}
	if len(failures) != 1 || failures[0].fqdn != "app.example.test" || failures[0].errorCode != *states[1].code || failures[0].expiresAt != nil {
		t.Fatalf("renewal failure events = %#v", failures)
	}
}

func TestACMECertificateRequestErrorKeepsOnlyFailureClass(t *testing.T) {
	providerError := errors.New("too many requests for DNS token super-secret-value")
	requestError := acmeRequestError{class: acmeErrorClass(providerError)}
	if got := acmeErrorClass(requestError); got != "rate_limited" {
		t.Fatalf("ACME error class = %q, want rate_limited", got)
	}
	if strings.Contains(requestError.Error(), "super-secret-value") || strings.Contains(requestError.Error(), providerError.Error()) {
		t.Fatalf("safe ACME error exposed provider details: %q", requestError.Error())
	}
}
