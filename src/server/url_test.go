package server

import (
	"crypto/tls"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestBuildURLUsesOwnHostAndStripsDefaultPort(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.com")
	setURLResolver(serverSettings{ports: []int{443}, values: map[string]any{"ssl": map[string]any{"enabled": true}}})
	request := httptest.NewRequest("GET", "https://app.example.com:443/server/security", nil)
	if got := BuildURL(request, "/server/security"); got != "https://app.example.com/server/security" {
		t.Fatalf("BuildURL() = %q", got)
	}
}

func TestBuildURLTrustsForwardedOriginOnlyFromConfiguredProxy(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.com")
	settings := serverSettings{
		ports: []int{8080},
		values: map[string]any{
			"proxy": map[string]any{"trusted": []any{"192.0.2.0/24"}},
		},
	}
	setURLResolver(settings)
	trusted := httptest.NewRequest("GET", "http://internal:8080/docs", nil)
	trusted.RemoteAddr = "192.0.2.18:43100"
	trusted.Header.Set("X-Forwarded-Host", "public.example.com:8443")
	trusted.Header.Set("X-Forwarded-Proto", "https")
	trusted.Header.Set("X-Forwarded-Prefix", "/edge")
	if got := BuildURL(trusted, "/docs"); got != "https://public.example.com:8443/edge/docs" {
		t.Fatalf("trusted BuildURL() = %q", got)
	}

	untrusted := httptest.NewRequest("GET", "http://attacker.example.com:8080/docs", nil)
	untrusted.RemoteAddr = "198.51.100.7:43100"
	untrusted.Header.Set("X-Forwarded-Host", "forged.example.com")
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	if got := BuildURL(untrusted, "/docs"); got != "http://app.example.com:8080/docs" {
		t.Fatalf("untrusted BuildURL() = %q", got)
	}
}

func TestBuildURLRejectsUntrustedHostHeader(t *testing.T) {
	t.Setenv("DOMAIN", "safe.example.com")
	setURLResolver(serverSettings{ports: []int{64000}})
	request := httptest.NewRequest("GET", "http://evil.example.com:64000/path", nil)
	request.RemoteAddr = "203.0.113.22:4567"
	if got := BuildURL(request, "/path"); got != "http://safe.example.com:64000/path" {
		t.Fatalf("BuildURL() copied untrusted Host: %q", got)
	}
}

func TestBuildURLRejectsIPAddressDomainOverrideAndLeavesUnresolvedPathRelative(t *testing.T) {
	t.Setenv("DOMAIN", "2001:db8::8")
	if hosts, invalid := domainHostsForMode(os.Getenv("DOMAIN"), "production"); len(hosts) != 0 || !invalid {
		t.Fatalf("IPv6 DOMAIN hosts = %#v, invalid=%t; want rejected", hosts, invalid)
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
	t.Setenv("DOMAIN", "app.example.com")
	setURLResolver(serverSettings{ports: []int{8080}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:42000"
	request.Header.Set("X-Forwarded-Host", "public.example.com:8443")
	request.Header.Set("X-Forwarded-Proto", "http")
	request.Header.Set("X-Forwarded-Ssl", "on")
	request.Header.Set("X-Url-Scheme", "https")
	request.Header.Set("Front-End-Https", "on")
	request.Header.Set("X-Forwarded-Port", "9443")
	request.Header.Set("X-Real-Port", "9553")
	if got := BuildURL(request, "/path"); got != "http://public.example.com:9443/path" {
		t.Fatalf("BuildURL() = %q, want first scheme and port headers", got)
	}
}

func TestBuildURLTLSBeatsTrustedDefaultAndPortHeaderOverridesHost(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.com")
	setURLResolver(serverSettings{ports: []int{8080}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:42000"
	request.TLS = &tls.ConnectionState{}
	request.Header.Set("X-Forwarded-Host", "public.example.com:8443")
	request.Header.Set("X-Forwarded-Port", "443")
	if got := BuildURL(request, "/path"); got != "https://public.example.com/path" {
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

func TestDomainHostsFollowModeValidationAndKeepDevelopmentLoopbackOrigin(t *testing.T) {
	if hosts, invalid := domainHostsForMode("safe.example.com,bad.example.test,192.0.2.4", "production"); !invalid || len(hosts) != 1 || hosts[0] != "safe.example.com" {
		t.Fatalf("production DOMAIN hosts = %#v, invalid=%t", hosts, invalid)
	}
	if hosts, invalid := domainHostsForMode("localhost,app.test,casai", "development"); invalid || len(hosts) != 3 {
		t.Fatalf("development DOMAIN hosts = %#v, invalid=%t", hosts, invalid)
	}
	t.Setenv("DOMAIN", "localhost,app.test")
	setURLResolver(serverSettings{ports: []int{8080}, values: map[string]any{"server": map[string]any{"mode": "development"}}})
	activeURLResolver.RLock()
	resolver := activeURLResolver.value
	activeURLResolver.RUnlock()
	if _, ok := resolver.ownHosts["localhost"]; !ok || resolver.fallback != "app.test" {
		t.Fatalf("development own hosts=%#v fallback=%q", resolver.ownHosts, resolver.fallback)
	}
}

func TestDomainNormalizationPrecedesValidation(t *testing.T) {
	hosts, invalid, cleaned := domainHostsForModeDetailed("https://MyApp.com:8443/path?q=1#section,myapp.com,ftp://bad.example.com", "production")
	if !invalid || len(hosts) != 1 || hosts[0] != "myapp.com" {
		t.Fatalf("normalized DOMAIN hosts = %#v, invalid=%t", hosts, invalid)
	}
	if len(cleaned) != 2 || cleaned[0] != `"https://MyApp.com:8443/path?q=1#section" -> "myapp.com"` || cleaned[1] != `"myapp.com" -> duplicate ignored` {
		t.Fatalf("cleaned DOMAIN entries = %#v", cleaned)
	}
	if _, valid := validatedSystemHostname("https://HOST.example.com:8443/path", "production"); !valid {
		t.Fatal("system hostname did not use the specified host normalizer")
	}
	if _, valid := validatedSystemHostname("192.0.2.8", "development"); valid {
		t.Fatal("system hostname IP literal was accepted")
	}
}

func TestBuildURLUsesForwardedPrefixFallbacksAndRejectsTraversal(t *testing.T) {
	t.Setenv("DOMAIN", "app.example.com")
	setURLResolver(serverSettings{ports: []int{8080}})
	request := httptest.NewRequest("GET", "http://internal:8080/path", nil)
	request.RemoteAddr = "127.0.0.1:42000"
	request.Header.Set("X-Forwarded-Path", "/edge")
	if got := BuildURL(request, "/path"); got != "http://app.example.com:8080/edge/path" {
		t.Fatalf("BuildURL() = %q, want forwarded path fallback", got)
	}
	request.Header.Set("X-Forwarded-Path", "/edge/../evil")
	if got := BuildURL(request, "/path"); got != "http://app.example.com:8080/path" {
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
