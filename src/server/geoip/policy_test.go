package geoip

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

func TestCompileAllowlistAndBypassContext(t *testing.T) {
	prefixes, failures := CompileAllowlist([]string{"192.0.2.0/24", "2001:db8::1", "bad"})
	if len(prefixes) != 2 || len(failures) != 1 {
		t.Fatalf("compiled %d prefixes and %d failures", len(prefixes), len(failures))
	}
	var reached bool
	handler := AllowlistMiddleware(prefixes, http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		reached = IsAllowlisted(request.Context())
	}))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "192.0.2.9:8080"
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if !reached {
		t.Fatal("allowlisted address was not marked in request context")
	}
	if IsAllowlisted(context.Background()) {
		t.Fatal("ordinary context was treated as allowlisted")
	}
}

func TestCountryPolicyUsesAllowlistPrecedence(t *testing.T) {
	policy := Policy{AllowCountries: []string{"US", "CA"}, DenyCountries: []string{"CA"}}
	if countryBlocked("US", policy) || !countryBlocked("GB", policy) {
		t.Fatal("country allowlist did not take precedence")
	}
	if got := ParseCountryList([]any{" us ", "CA"}); !reflect.DeepEqual(got, []string{"US", "CA"}) {
		t.Fatalf("parsed countries = %v", got)
	}
	if err := ValidatePolicy(Policy{UnknownBehavior: "deny"}); err == nil {
		t.Fatal("invalid unknown behavior was accepted")
	}
	if err := ValidatePolicy(Policy{DenyCountries: []string{"USA"}}); err == nil {
		t.Fatal("invalid country code was accepted")
	}
}

func TestGeoIPMiddlewareSkipsPrivateAddressesAndAllowlistedClients(t *testing.T) {
	manager, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = manager.Close() }()
	called := 0
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called++ })
	handler := GeoIPMiddleware(manager, func() Policy { return Policy{UnknownBehavior: "block"} }, next, nil)
	for _, remote := range []string{"127.0.0.1:4000", "10.0.0.2:4000", "[::1]:4000"} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.RemoteAddr = remote
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	if called != 3 {
		t.Fatalf("private/internal requests reached next handler %d times", called)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "8.8.8.8:4000"
	request = request.WithContext(withAllowlisted(request))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if called != 4 {
		t.Fatalf("allowlisted request did not bypass GeoIP: calls=%d", called)
	}
}

func withAllowlisted(request *http.Request) context.Context {
	return context.WithValue(request.Context(), allowlistedKey{}, true)
}

func TestRequestIPUnmapsIPv4MappedAddress(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "[::ffff:192.0.2.10]:443"
	want := netip.MustParseAddr("192.0.2.10")
	if got := requestIP(request); got != want {
		t.Fatalf("requestIP() = %s, want %s", got, want)
	}
}

func TestResolveClientIPTrustedProxyChain(t *testing.T) {
	trusted, failures := CompileTrustedProxies([]string{"198.51.100.0/24"}, netip.MustParseAddr("10.0.0.4"))
	if len(failures) != 0 {
		t.Fatalf("trusted proxy config errors = %v", failures)
	}
	tests := []struct {
		name, remote, forwarded, want string
	}{
		{"untrusted peer ignores headers", "203.0.113.4:80", "198.51.100.4", "203.0.113.4"},
		{"nearest untrusted hop", "10.0.0.4:80", "203.0.113.4, 198.51.100.7", "203.0.113.4"},
		{"trusted chain resolves leftmost", "10.0.0.4:80", "10.0.0.8, 10.0.0.9", "10.0.0.8"},
		{"invalid hop falls back to peer", "10.0.0.4:80", "203.0.113.4, unknown", "10.0.0.4"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.RemoteAddr = test.remote
			request.Header.Set("X-Forwarded-For", test.forwarded)
			if got := ResolveClientIP(request, trusted, "auto").String(); got != test.want {
				t.Fatalf("ResolveClientIP() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestResolveClientIPForwardedAndPinnedHeader(t *testing.T) {
	trusted, _ := CompileTrustedProxies(nil, netip.Addr{})
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.1.2.3:443"
	request.Header.Set("Forwarded", `for="[2001:db8::5]:4711";proto=https`)
	if got := ResolveClientIP(request, trusted, "auto"); got != netip.MustParseAddr("2001:db8::5") {
		t.Fatalf("Forwarded client IP = %s", got)
	}
	request.Header.Set("X-Real-IP", "192.0.2.10:80")
	if got := ResolveClientIP(request, trusted, "X-Real-IP"); got != netip.MustParseAddr("192.0.2.10") {
		t.Fatalf("pinned client IP = %s", got)
	}
}

func TestClientIPMiddlewareCapturesPeerAndResolvedAddress(t *testing.T) {
	trusted, failures := CompileTrustedProxies([]string{"203.0.113.0/24"}, netip.Addr{})
	if len(failures) != 0 {
		t.Fatalf("trusted proxy config errors = %v", failures)
	}
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "203.0.113.9:443"
	request.Header.Set("X-Forwarded-For", "198.51.100.7")
	called := false
	handler := ClientIPMiddleware(trusted, "auto", http.HandlerFunc(func(_ http.ResponseWriter, got *http.Request) {
		called = true
		if peer := OriginalPeer(got); peer != "203.0.113.9:443" {
			t.Errorf("original peer = %q", peer)
		}
		if address := ClientAddress(got); address != netip.MustParseAddr("198.51.100.7") {
			t.Errorf("resolved client address = %s", address)
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if !called {
		t.Fatal("next handler was not called")
	}
	if OriginalPeer(nil) != "" || ClientAddress(nil).IsValid() {
		t.Fatal("nil request helpers returned an address")
	}
}

func TestClientIPMiddlewareForInvalidSettingAndPolicyValues(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.0.0.4:443"
	request.Header.Set("X-Forwarded-For", "198.51.100.8")
	var client netip.Addr
	ClientIPMiddlewareFor(func() []netip.Prefix { return []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")} }, func() string { return "Bad Header" }, http.HandlerFunc(func(_ http.ResponseWriter, got *http.Request) {
		client = ClientAddress(got)
	})).ServeHTTP(httptest.NewRecorder(), request)
	if client != netip.MustParseAddr("198.51.100.8") {
		t.Fatalf("invalid configured header did not fall back to auto: %s", client)
	}
	if validHeaderName("X-Forwarded-For") == false || validHeaderName("bad header") || validHeaderName(strings.Repeat("x", 65)) {
		t.Fatal("header-name validation returned an unexpected result")
	}

	entries := ParseAllowlistValues([]any{"192.0.2.1", map[string]any{"cidr": "198.51.100.0/24"}, map[string]any{"description": "ignored"}, 3})
	if !reflect.DeepEqual(entries, []string{"192.0.2.1", "198.51.100.0/24"}) {
		t.Fatalf("parsed allowlist entries = %v", entries)
	}
	policy := PolicyFromValues(map[string]any{
		"security": map[string]any{"allowlist": []any{map[string]any{"cidr": "192.0.2.0/24"}}},
		"geoip":    map[string]any{"unknown_behavior": " BLOCK ", "allow_countries": []any{" us "}, "deny_countries": []string{"ca"}},
	})
	if policy.UnknownBehavior != "block" || !reflect.DeepEqual(policy.AllowCountries, []string{"US"}) || !reflect.DeepEqual(policy.DenyCountries, []string{"CA"}) || len(policy.Allowlist) != 1 {
		t.Fatalf("policy from values = %#v", policy)
	}
	if len(PolicyFromValues(nil).Allowlist) != 0 || len(anySlice("not a list")) != 0 || valueAtPath(map[string]any{"key": "value"}, "missing.child") != nil {
		t.Fatal("invalid policy values were not safely ignored")
	}
}

func TestWriteForbiddenUsesNoStoreAndDefaultMessage(t *testing.T) {
	response := httptest.NewRecorder()
	writeForbidden(response, "")
	if response.Code != http.StatusForbidden || response.Header().Get("Cache-Control") != "no-store" || !strings.Contains(response.Body.String(), "Forbidden") {
		t.Fatalf("forbidden response = %d %#v %q", response.Code, response.Header(), response.Body.String())
	}
}
