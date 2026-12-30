package server

import (
	"crypto/tls"
	"net/http/httptest"
	"testing"
	"time"
)

func TestBuildURLUsesOwnHostAndStripsDefaultPort(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.test")
	setURLResolver(serverSettings{ports: []int{443}, values: map[string]any{"ssl": map[string]any{"enabled": true}}})
	request := httptest.NewRequest("GET", "https://app.example.test:443/server/security", nil)
	if got := BuildURL(request, "/server/security"); got != "https://app.example.test/server/security" {
		t.Fatalf("BuildURL() = %q", got)
	}
}

func TestBuildURLTrustsForwardedOriginOnlyFromConfiguredProxy(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.test")
	settings := serverSettings{
		ports: []int{8080},
		values: map[string]any{
			"proxy": map[string]any{"trusted": []any{"192.0.2.0/24"}},
		},
	}
	setURLResolver(settings)
	trusted := httptest.NewRequest("GET", "http://internal:8080/docs", nil)
	trusted.RemoteAddr = "192.0.2.18:43100"
	trusted.Header.Set("X-Forwarded-Host", "public.example.test:8443")
	trusted.Header.Set("X-Forwarded-Proto", "https")
	trusted.Header.Set("X-Forwarded-Prefix", "/edge")
	if got := BuildURL(trusted, "/docs"); got != "https://public.example.test:8443/edge/docs" {
		t.Fatalf("trusted BuildURL() = %q", got)
	}

	untrusted := httptest.NewRequest("GET", "http://attacker.example.test:8080/docs", nil)
	untrusted.RemoteAddr = "198.51.100.7:43100"
	untrusted.Header.Set("X-Forwarded-Host", "forged.example.test")
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := BuildURL(untrusted, "/docs"); got != "http://app.example.test:8080/docs" {
		t.Fatalf("untrusted BuildURL() = %q", got)
	}
}

func TestBuildURLRejectsUntrustedHostHeader(t *testing.T) {
	t.Setenv("DOMAIN", "safe.example.test")
	setURLResolver(serverSettings{ports: []int{64000}})
	request := httptest.NewRequest("GET", "http://evil.example.test:64000/path", nil)
	request.RemoteAddr = "203.0.113.22:4567"
	if got := BuildURL(request, "/path"); got != "http://safe.example.test:64000/path" {
		t.Fatalf("BuildURL() copied untrusted Host: %q", got)
	}
}

func TestBuildURLBracketsIPv6AndLeavesUnresolvedPathRelative(t *testing.T) {
	t.Setenv("DOMAIN", "2001:db8::8")
	setURLResolver(serverSettings{ports: []int{443}, values: map[string]any{"ssl": map[string]any{"enabled": true}}})
	if got := BuildURL(nil, "/server/security"); got != "https://[2001:db8::8]/server/security" {
		t.Fatalf("IPv6 BuildURL() = %q", got)
	}
	t.Setenv("DOMAIN", "")
	resolver := &urlResolver{ownHosts: make(map[string]struct{})}
	activeURLResolver.Lock()
	activeURLResolver.value = resolver
	activeURLResolver.Unlock()
	if got := BuildURL(nil, "/relative"); got != "/relative" {
		t.Fatalf("unresolved BuildURL() = %q, want relative path", got)
	}
}

func TestProxyHeaderResolutionPriorityAndHostPort(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.test")
	setURLResolver(serverSettings{ports: []int{8080}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:42000"
	request.Header.Set("X-Forwarded-Host", "public.example.test:8443")
	request.Header.Set("X-Forwarded-Proto", "http")
	request.Header.Set("X-Forwarded-Ssl", "on")
	request.Header.Set("X-Url-Scheme", "https")
	request.Header.Set("Front-End-Https", "on")
	request.Header.Set("X-Forwarded-Port", "9443")
	request.Header.Set("X-Real-Port", "9553")
	if got := BuildURL(request, "/path"); got != "http://public.example.test:9443/path" {
		t.Fatalf("BuildURL() = %q, want first scheme and port headers", got)
	}
}

func TestBuildURLTLSBeatsTrustedDefaultAndPortHeaderOverridesHost(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.test")
	setURLResolver(serverSettings{ports: []int{8080}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:42000"
	request.TLS = &tls.ConnectionState{}
	request.Header.Set("X-Forwarded-Host", "public.example.test:8443")
	request.Header.Set("X-Forwarded-Port", "443")
	if got := BuildURL(request, "/path"); got != "https://public.example.test/path" {
		t.Fatalf("BuildURL() = %q, want TLS and default-port stripping", got)
	}
}

func TestNormalizeDomainEntry(t *testing.T) {
	for input, expected := range map[string]string{
		"https://MyApp.com:8443/path?q=1#fragment": "myapp.com",
		"myapp.com.:8080/path":                     "myapp.com",
		"myapp.com?campaign=one#section":           "myapp.com",
		"http://[2001:db8::8]:8443/path":           "2001:db8::8",
	} {
		got, ok := normalizeDomainEntry(input)
		if !ok || got != expected {
			t.Errorf("normalizeDomainEntry(%q) = %q, %v; want %q, true", input, got, ok, expected)
		}
	}
	for _, input := range []string{"ftp://example.com", "https://user@example.com", "", "bad host"} {
		if got, ok := normalizeDomainEntry(input); ok {
			t.Errorf("normalizeDomainEntry(%q) = %q, true; want invalid", input, got)
		}
	}
}

func TestBuildURLUsesForwardedPrefixFallbacksAndRejectsTraversal(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.test")
	setURLResolver(serverSettings{ports: []int{8080}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:42000"
	request.Header.Set("X-Forwarded-Path", "/edge")
	if got := BuildURL(request, "/path"); got != "http://app.example.test:8080/edge/path" {
		t.Fatalf("BuildURL() = %q, want forwarded path fallback", got)
	}
	request.Header.Set("X-Forwarded-Path", "/edge/../evil")
	if got := BuildURL(request, "/path"); got != "http://app.example.test:8080/path" {
		t.Fatalf("BuildURL() = %q, want invalid prefix ignored", got)
	}
}

func TestTrustedProxyLearningPersistsOriginSchemeAndPort(t *testing.T) {
	t.Setenv("DOMAIN", "example.org")
	store := newMemoryOriginStore()
	learner, err := NewOriginLearner(store, []string{"example.org"}, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	setOriginLearner(learner)
	t.Cleanup(func() { setOriginLearner(nil) })
	setURLResolver(serverSettings{ports: []int{8080}, values: map[string]any{"proxy": map[string]any{"trusted": []any{"127.0.0.0/8"}}}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:43000"
	request.Header.Set("X-Forwarded-Host", "api.example.org")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-Port", "8443")
	if got := BuildURL(request, "/path"); got != "https://api.example.org:8443/path" {
		t.Fatalf("BuildURL() = %q, want learned forwarded origin", got)
	}
	if got, want := GetWildcardDomain(), "*.example.org"; got != want {
		t.Fatalf("GetWildcardDomain() = %q, want %q", got, want)
	}
	if got, want := BuildStartupURL("/start"); !want || got != "https://example.org:8443/start" {
		t.Fatalf("BuildStartupURL() = (%q, %t), want (https://example.org:8443/start, true)", got, want)
	}
}
