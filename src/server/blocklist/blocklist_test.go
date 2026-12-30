package blocklist

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

type blocklistRoundTripFunc func(*http.Request) (*http.Response, error)

func (roundTrip blocklistRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func TestParseIPRulesSkipsUnsafeAndInvalidRanges(t *testing.T) {
	rules, skipped, err := parse("ip", "auto", []byte("# list\n203.0.113.0/24 source\n10.0.0.0/8\ninvalid\n198.51.100.8\n"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if skipped != 2 {
		t.Fatalf("skipped = %d, want 2", skipped)
	}
	if len(rules.prefixes) != 2 || !rules.prefixes[0].Contains(netip.MustParseAddr("203.0.113.7")) {
		t.Fatalf("unexpected prefixes: %#v", rules.prefixes)
	}
}

func TestMiddlewareChecksSubmittedEmailAndURLDomainsAndRestoresBody(t *testing.T) {
	manager, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Configure([]Source{{ID: "domains", Type: "domain", URL: "https://example.test/list", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	manager.sources["domains"].domains = []string{"blocked.example"}
	manager.mu.Unlock()
	called := false
	expectedBody := `{"email":"person@blocked.example"}`
	handler := manager.Middleware(true, "reject", "", true, nil, nil)(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		called = true
		body, readErr := io.ReadAll(request.Body)
		if readErr != nil || !bytes.Equal(body, []byte(expectedBody)) {
			t.Errorf("downstream body=%q err=%v", body, readErr)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodPost, "/submit", bytes.NewBufferString(`{"email":"person@blocked.example"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || called {
		t.Fatalf("status=%d downstream_called=%t", response.Code, called)
	}

	called = false
	request = httptest.NewRequest(http.MethodPost, "/submit", bytes.NewBufferString(`{"email":"person@allowed.example","url":"https://blocked.example/path"}`))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || called {
		t.Fatalf("URL status=%d downstream_called=%t", response.Code, called)
	}

	called = false
	expectedBody = `{"email":"person@allowed.example"}`
	request = httptest.NewRequest(http.MethodPost, "/submit", bytes.NewBufferString(`{"email":"person@allowed.example"}`))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !called {
		t.Fatalf("allowed status=%d downstream_called=%t", response.Code, called)
	}
}

func TestParseHostsFormatExtractsAddresses(t *testing.T) {
	rules, skipped, err := parse("ip", "hosts", []byte("203.0.113.7 blocked.example alias.example\n127.0.0.1 localhost\n"))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if skipped != 1 || len(rules.prefixes) != 1 || !rules.prefixes[0].Contains(netip.MustParseAddr("203.0.113.7")) {
		t.Fatalf("rules=%#v skipped=%d", rules.prefixes, skipped)
	}
}

func TestDomainNormalizationAndWildcardBoundary(t *testing.T) {
	domain, wildcard, ok := normalizeDomain("*.BÜCHER.example.")
	if !ok || !wildcard || domain != "xn--bcher-kva.example" {
		t.Fatalf("normalizeDomain = %q, %t, %t", domain, wildcard, ok)
	}
	manager, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Configure([]Source{{ID: "domains", Type: "domain", URL: "https://example.test/list", Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	manager.sources["domains"].domains = []string{"*.example.test"}
	manager.mu.Unlock()
	if _, ok := manager.MatchDomain("child.example.test"); !ok {
		t.Fatal("wildcard did not match a subdomain")
	}
	if _, ok := manager.MatchDomain("example.test"); ok {
		t.Fatal("wildcard matched the base domain")
	}
}

func TestParseRejectsEmptyAndMalformedLists(t *testing.T) {
	if _, _, err := parse("ip", "plain", []byte(strings.Repeat("invalid\n", 4))); err == nil {
		t.Fatal("expected a list with no valid entries to fail")
	}
}

func TestPublicDestinationRejectsPrivateAndSharedRanges(t *testing.T) {
	for _, value := range []string{"127.0.0.1", "10.1.2.3", "169.254.1.1", "100.64.0.1", "::1", "fd00::1", "fe80::1"} {
		if publicDestination(netip.MustParseAddr(value)) {
			t.Errorf("publicDestination(%s) accepted a non-public address", value)
		}
	}
	for _, value := range []string{"8.8.8.8", "2001:4860:4860::8888"} {
		if !publicDestination(netip.MustParseAddr(value)) {
			t.Errorf("publicDestination(%s) rejected a public address", value)
		}
	}
}

func TestManagerRefreshPersistsAndReportsRules(t *testing.T) {
	updated := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	client := &http.Client{Transport: blocklistRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.Method != http.MethodGet || request.Header.Get("User-Agent") != "casai/blocklist" {
			t.Errorf("unexpected request: %s %#v", request.Method, request.Header)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("203.0.113.0/24\n")), Request: request}, nil
	})}
	manager, err := NewManager(t.TempDir(), client)
	if err != nil {
		t.Fatal(err)
	}
	manager.now = func() time.Time { return updated }
	source := Source{ID: "custom", Type: "ip", Format: "cidr", URL: "https://8.8.8.8/list", Enabled: true}
	if err := manager.Configure([]Source{source}); err != nil {
		t.Fatal(err)
	}
	manager.mu.Lock()
	manager.sources[BuiltInID()].source.Enabled = false
	manager.mu.Unlock()
	if err := manager.Refresh(context.Background(), true); err != nil {
		t.Fatalf("refresh all: %v", err)
	}
	if id, matched := manager.Contains(netip.MustParseAddr("203.0.113.8")); !matched || id != "custom" {
		t.Fatalf("refreshed rule match = %q, %t", id, matched)
	}
	ids, ranges := manager.Check(netip.MustParseAddr("203.0.113.9"))
	if len(ids) != 1 || ids[0] != "custom" || len(ranges) != 1 || ranges[0] != "203.0.113.0/24" {
		t.Fatalf("blocklist check = %v %v", ids, ranges)
	}
	statuses := manager.Statuses()
	found := false
	for _, status := range statuses {
		if status.ID == "custom" {
			found = true
			if status.State != "ok" || status.RuleCount != 1 || status.LastUpdated != updated {
				t.Fatalf("refreshed status = %#v", status)
			}
		}
	}
	if !found || len(manager.Sources()) != 2 {
		t.Fatalf("configured sources or status missing: %#v %#v", manager.Sources(), statuses)
	}
	if err := manager.RefreshSource(context.Background(), "custom", false); err == nil {
		t.Fatal("recent source refresh was not throttled")
	}
	if err := manager.RefreshSource(context.Background(), "custom", true); err != nil {
		t.Fatalf("forced source refresh: %v", err)
	}
	manager.recordBlocked()
	if manager.BlockedLast24Hours() != 1 {
		t.Fatalf("blocked count = %d", manager.BlockedLast24Hours())
	}
	if err := manager.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestManagerRefreshRejectsUnsafeSourcesAndMissingSource(t *testing.T) {
	manager, err := NewManager(t.TempDir(), &http.Client{Transport: blocklistRoundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("unsafe source reached the HTTP transport")
		return nil, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	unsafe := Source{ID: "unsafe", Type: "ip", URL: "https://127.0.0.1/list", Enabled: true}
	if err := manager.Configure([]Source{unsafe}); err != nil {
		t.Fatal(err)
	}
	if err := manager.RefreshSource(context.Background(), "unsafe", true); err == nil {
		t.Fatal("loopback source was refreshed")
	}
	if err := manager.RefreshSource(context.Background(), "missing", true); err == nil {
		t.Fatal("missing source refresh was accepted")
	}
	if err := validateRemoteHost(context.Background(), "127.0.0.1"); err == nil {
		t.Fatal("loopback host passed remote validation")
	}
	if _, err := safeBlocklistDialer(nil)(context.Background(), "tcp", "not-an-address"); err == nil {
		t.Fatal("malformed dial target was accepted")
	}
	if _, err := safeBlocklistDialer(nil)(context.Background(), "tcp", "127.0.0.1:443"); err == nil {
		t.Fatal("loopback dial target was accepted")
	}
	if !publicSuffix("co.uk") || BuiltInID() != "firehol_level1" || ValidateSource(Source{ID: "custom", Type: "other", URL: "https://example.test/list"}) == nil {
		t.Fatal("source helper returned an unexpected result")
	}
	if err := (*Manager)(nil).Refresh(context.Background(), false); err == nil {
		t.Fatal("nil manager refresh was accepted")
	}
	if err := (*Manager)(nil).RefreshSource(context.Background(), "x", false); err == nil {
		t.Fatal("nil manager source refresh was accepted")
	}
}
