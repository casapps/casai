package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/web"
)

func TestNewHandlerHealthRoutes(t *testing.T) {
	for _, route := range []string{"/server/healthz", "/api/v1/server/healthz"} {
		t.Run(route, func(t *testing.T) {
			response := httptest.NewRecorder()
			NewHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
			}
			if route == "/api/v1/server/healthz" && response.Body.String() != "{\"status\":\"ok\"}\n" {
				t.Fatalf("API body = %q, want health JSON", response.Body.String())
			}
			if route == "/server/healthz" && !strings.Contains(response.Body.String(), "<html") {
				t.Fatalf("page body = %q, want HTML", response.Body.String())
			}
		})
	}
}

func TestAuthCheckRequiresBearerAndReturnsOnlyIdentityKind(t *testing.T) {
	const operator = "adm_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	handler := NewHandlerWithAuthenticator(false, auth.NewAuthenticator(operator, nil))
	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous auth check status = %d, want 401", unauthorized.Code)
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("Authorization", "Bearer "+operator)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "{\n  \"ok\": true,\n  \"data\": {\n    \"kind\": \"operator\"\n  }\n}\n" {
		t.Fatalf("authenticated auth check = %d %q", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), operator) {
		t.Fatal("auth check response echoed the bearer token")
	}
}

func TestBrowserReportEndpointMediaRateAndSafeLogging(t *testing.T) {
	var loggedEvent string
	var loggedAttributes []any
	handler := NewHandlerWithOptions(false, nil, web.Options{
		ReportsRateLimitPerMinute: 60,
		ReportsRateLimitBurst:     1,
		ReportLog: func(event string, attributes ...any) {
			loggedEvent = event
			loggedAttributes = append([]any(nil), attributes...)
		},
	})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/csp", strings.NewReader(`{"csp-report":{"blocked-uri":"https://example.test/path?token=secret","violated-directive":"script-src"}}`))
	request.RemoteAddr = "192.0.2.7:1234"
	request.Header.Set("Content-Type", "application/csp-report")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
		t.Fatalf("report response = %d %q, want empty 204", response.Code, response.Body.String())
	}
	if loggedEvent != "security.csp_violation" || strings.Contains(strings.Join(anyStrings(loggedAttributes), " "), "secret") {
		t.Fatalf("unsafe or missing report log: %q %#v", loggedEvent, loggedAttributes)
	}

	limitedRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/default", strings.NewReader(`[]`))
	limitedRequest.RemoteAddr = "192.0.2.7:1235"
	limitedRequest.Header.Set("Content-Type", "application/reports+json")
	limited := httptest.NewRecorder()
	handler.ServeHTTP(limited, limitedRequest)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" {
		t.Fatalf("second report response = %d %#v", limited.Code, limited.Header())
	}
	if loggedEvent != "security.rate_limit_exceeded" {
		t.Fatalf("rate limit event = %q, want security.rate_limit_exceeded", loggedEvent)
	}

	wrongMedia := httptest.NewRecorder()
	badRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/nel", strings.NewReader(`[]`))
	badRequest.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(wrongMedia, badRequest)
	if wrongMedia.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("unsupported report media status = %d, want 415", wrongMedia.Code)
	}
	malformed := httptest.NewRecorder()
	malformedRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/error", strings.NewReader("not-json"))
	malformedRequest.RemoteAddr = "198.51.100.2:1234"
	malformedRequest.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(malformed, malformedRequest)
	if malformed.Code != http.StatusNoContent || malformed.Body.Len() != 0 {
		t.Fatalf("supported report media response = %d %q", malformed.Code, malformed.Body.String())
	}
}

func TestReportLimiterRefillsContinuouslyAndCSPModernFieldsAreSanitized(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	limiter := newReportLimiter()
	limiter.now = func() time.Time { return now }
	if allowed, _ := limiter.allow("192.0.2.9", 60, 1); !allowed {
		t.Fatal("full report bucket rejected its initial request")
	}
	if allowed, _ := limiter.allow("192.0.2.9", 60, 1); allowed {
		t.Fatal("empty report bucket accepted a request")
	}
	now = now.Add(time.Second)
	if allowed, _ := limiter.allow("192.0.2.9", 60, 1); !allowed {
		t.Fatal("report bucket did not refill at one token per second")
	}

	blocked, directive := cspLogFields([]byte(`[{"body":{"blockedURL":"https://`+"user:pass"+`@example.test/path?token=secret","effectiveDirective":"script-src"}}]`), "application/reports+json")
	if blocked != "https://example.test/path" || directive != "script-src" {
		t.Fatalf("sanitized modern CSP fields = %q, %q", blocked, directive)
	}
}

func TestReportingHeadersUseConfiguredOriginAndNELSettings(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://request.example.test/server/about", nil)
	publicURLs := func(*http.Request) []string { return []string{"https://configured.example.test"} }
	headers := reportingHeadersFor(request, publicURLs, map[string]any{
		"web": map[string]any{"headers": map[string]any{
			"nel_enabled": true, "nel_max_age_seconds": 3600,
			"nel_include_subdomains": false, "nel_sample_rate": 0.25,
		}},
	})
	if got := headers.Get("Reporting-Endpoints"); got != `default="https://configured.example.test/api/v1/server/reports/default", nel="https://configured.example.test/api/v1/server/reports/nel"` {
		t.Fatalf("Reporting-Endpoints = %q", got)
	}
	if !strings.Contains(headers.Get("Report-To"), `"group":"default"`) || !strings.Contains(headers.Get("Report-To"), `"group":"nel"`) {
		t.Fatalf("Report-To = %q", headers.Get("Report-To"))
	}
	if got := headers.Get("NEL"); got != `{"report_to":"nel","max_age":3600,"include_subdomains":false,"failure_fraction":0.25}` {
		t.Fatalf("NEL = %q", got)
	}

	disabled := reportingHeadersFor(request, publicURLs, map[string]any{"web": map[string]any{"headers": map[string]any{"nel_enabled": false}}})
	if disabled.Get("NEL") != "" || disabled.Get("Reporting-Endpoints") == "" || disabled.Get("Report-To") == "" {
		t.Fatalf("disabled NEL headers = %#v", disabled)
	}
	if got := reportingHeadersFor(request, nil, nil); len(got) != 0 {
		t.Fatalf("headers without a safe public origin = %#v", got)
	}
}

func TestReportingHeadersApplyToPagesAndAPIResponses(t *testing.T) {
	handler := NewHandlerWithOptions(false, nil, web.Options{
		ReportingHeadersFor: func(*http.Request) http.Header {
			return http.Header{"Reporting-Endpoints": []string{`default="https://example.test/api/v1/server/reports/default"`}}
		},
		SecurityHeadersFor: func(request *http.Request) http.Header {
			return securityHeadersFor(request, nil, nil)
		},
	})
	for _, route := range []string{"/server/about", "/api/v1/server/healthz"} {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, route, nil)
		request.Header.Set("X-Request-ID", "00000000-0000-4000-8000-000000000001")
		handler.ServeHTTP(response, request)
		if response.Header().Get("Reporting-Endpoints") == "" {
			t.Errorf("GET %s omitted Reporting-Endpoints", route)
		}
		if response.Header().Get("X-Content-Type-Options") != "nosniff" || response.Header().Get("Content-Security-Policy") == "" || response.Header().Get("X-Request-ID") != request.Header.Get("X-Request-ID") {
			t.Errorf("GET %s omitted required security or request ID headers: %#v", route, response.Header())
		}
	}
}

func TestSecurityHeadersFollowAI11DefaultsAndCSPMode(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "https://casai.example.test/server/about", nil)
	publicURLs := func(*http.Request) []string {
		return []string{"https://casai.example.test", "https://alias.example.test"}
	}
	headers := securityHeadersFor(request, publicURLs, nil)
	for name, want := range map[string]string{
		"X-Content-Type-Options":            "nosniff",
		"X-Frame-Options":                   "SAMEORIGIN",
		"X-XSS-Protection":                  "1; mode=block",
		"Referrer-Policy":                   "strict-origin-when-cross-origin",
		"X-Permitted-Cross-Domain-Policies": "none",
		"Origin-Agent-Cluster":              "?1",
		"Cross-Origin-Opener-Policy":        "unsafe-none",
		"Cross-Origin-Embedder-Policy":      "unsafe-none",
		"Cross-Origin-Resource-Policy":      "cross-origin",
		"Permissions-Policy":                permissionsPolicy,
	} {
		if got := headers.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	policy := headers.Get("Content-Security-Policy")
	for _, directive := range []string{"default-src 'self'", "script-src 'self'", "connect-src 'self' https://casai.example.test https://alias.example.test", "frame-ancestors 'self' https://casai.example.test https://alias.example.test", "upgrade-insecure-requests", "report-to default", "report-uri /api/v1/server/reports/csp"} {
		if !strings.Contains(policy, directive) {
			t.Errorf("CSP omitted %q: %s", directive, policy)
		}
	}
	if got := securityHeadersFor(request, publicURLs, map[string]any{"web": map[string]any{"csp": map[string]any{"enabled": true, "mode": "report-only", "reports_enabled": false}}}); got.Get("Content-Security-Policy-Report-Only") == "" || got.Get("Content-Security-Policy") != "" || strings.Contains(got.Get("Content-Security-Policy-Report-Only"), "report-uri") {
		t.Fatalf("report-only CSP settings were not applied: %#v", got)
	}
	if got := securityHeadersFor(request, publicURLs, map[string]any{"web": map[string]any{"headers": map[string]any{"origin_agent_cluster": false}}}); got.Get("Origin-Agent-Cluster") != "?1" {
		t.Fatalf("mandatory Origin-Agent-Cluster header was disabled: %#v", got)
	}
}

func TestContactCaptchaCSPIsProviderAndPageScoped(t *testing.T) {
	values := map[string]any{"page": map[string]any{"contact": map[string]any{
		"captcha": "recaptcha", "captcha_site_key": "public-site-key", "captcha_secret_key": "private-secret",
	}}}
	contactRequest := httptest.NewRequest(http.MethodGet, "https://casai.example.test/server/contact", nil)
	policy := securityHeadersFor(contactRequest, nil, values).Get("Content-Security-Policy")
	for _, directive := range []string{
		"script-src 'self' https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/",
		"frame-src 'self' https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/",
		"connect-src 'self' https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/",
	} {
		if !strings.Contains(policy, directive) {
			t.Errorf("configured reCAPTCHA policy omitted %q: %s", directive, policy)
		}
	}
	otherRequest := httptest.NewRequest(http.MethodGet, "https://casai.example.test/server/privacy", nil)
	if otherPolicy := securityHeadersFor(otherRequest, nil, values).Get("Content-Security-Policy"); strings.Contains(otherPolicy, "google.com") || strings.Contains(otherPolicy, "gstatic.com") {
		t.Fatalf("reCAPTCHA hosts leaked to a page without the widget: %s", otherPolicy)
	}
	values["page"].(map[string]any)["contact"].(map[string]any)["captcha"] = "hcaptcha"
	hcaptchaPolicy := securityHeadersFor(contactRequest, nil, values).Get("Content-Security-Policy")
	if !strings.Contains(hcaptchaPolicy, "https://hcaptcha.com https://*.hcaptcha.com") || strings.Contains(hcaptchaPolicy, "google.com") {
		t.Fatalf("hCaptcha policy did not remain provider-specific: %s", hcaptchaPolicy)
	}
}

func TestCSPReportLoggingHonorsEnabledAndSampleRate(t *testing.T) {
	if sampleCSPReport(func() float64 { return 0 }) {
		t.Fatal("zero CSP sample rate logged a report")
	}
	if !sampleCSPReport(func() float64 { return 1 }) {
		t.Fatal("full CSP sample rate dropped a report")
	}
	if !sampleCSPReport(func() float64 { return 2 }) {
		t.Fatal("invalid CSP sample rate did not fall back to full sampling")
	}
	var logged bool
	options := web.Options{
		CSPReportsEnabled: func() bool { return false },
		ReportLog:         func(string, ...any) { logged = true },
	}
	handler := NewHandlerWithOptions(false, nil, options)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/reports/csp", strings.NewReader(`{"csp-report":{"violated-directive":"script-src"}}`))
	request.Header.Set("Content-Type", "application/csp-report")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || logged {
		t.Fatalf("disabled CSP reporting response = %d, logged=%v", response.Code, logged)
	}
}

func TestSecurityEventLoggerAppendsPrivateJSONEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "security.log")
	securityEventLogger(path, nil)("security.browser_report", "ip", "192.0.2.10", "route", "nel", "report_count", 2)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal(data, &entry); err != nil {
		t.Fatalf("security event is not JSON: %v", err)
	}
	if entry["event"] != "security.browser_report" || entry["route"] != "nel" || entry["ip"] != "192.0.2.10" || entry["report_count"] != float64(2) {
		t.Fatalf("security event fields = %#v", entry)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("security log mode = %o, want 600", info.Mode().Perm())
	}
}

func anyStrings(values []any) []string {
	strings := make([]string, 0, len(values))
	for _, value := range values {
		strings = append(strings, fmt.Sprint(value))
	}
	return strings
}

func TestRootHealthAliasIsOptIn(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	defaultResponse := httptest.NewRecorder()
	NewHandler().ServeHTTP(defaultResponse, request)
	if defaultResponse.Code != http.StatusNotFound {
		t.Fatalf("default root alias status = %d, want %d", defaultResponse.Code, http.StatusNotFound)
	}

	aliasResponse := httptest.NewRecorder()
	NewHandlerWithRootHealthAlias(true).ServeHTTP(aliasResponse, request)
	if aliasResponse.Code != http.StatusOK {
		t.Fatalf("enabled root alias status = %d, want %d", aliasResponse.Code, http.StatusOK)
	}
	if !strings.Contains(aliasResponse.Body.String(), "<html") {
		t.Fatalf("enabled root alias body = %q, want same HTML page", aliasResponse.Body.String())
	}
}

func TestHealthRouteRejectsUnsupportedMethod(t *testing.T) {
	response := httptest.NewRecorder()
	NewHandler().ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/server/healthz", nil))
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
	if got := response.Header().Get("Allow"); got != "GET, HEAD" {
		t.Fatalf("Allow = %q, want %q", got, "GET, HEAD")
	}
}

func TestHealthPayloadNegotiatesAcrossMachineRoutes(t *testing.T) {
	options := web.Options{
		HealthJSONFor:       func() any { return map[string]string{"status": "maintenance"} },
		HealthStatusCodeFor: func() int { return http.StatusServiceUnavailable },
	}
	handler := NewHandlerWithOptions(true, nil, options)
	for _, route := range []string{"/server/healthz", "/healthz", "/api/v1/server/healthz", "/api/healthz"} {
		request := httptest.NewRequest(http.MethodGet, route, nil)
		if route == "/server/healthz" || route == "/healthz" {
			request.Header.Set("Accept", "application/json")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusServiceUnavailable {
			t.Errorf("GET %s status = %d, want %d", route, response.Code, http.StatusServiceUnavailable)
		}
		var body struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body.Status != "maintenance" {
			t.Errorf("GET %s body = %q, want shared health payload", route, response.Body.String())
		}
	}
}

func TestOpenAPIRouteReflectsRegisteredPageAndHealthRoutes(t *testing.T) {
	response := httptest.NewRecorder()
	NewHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET OpenAPI returned %d: %s", response.Code, response.Body.String())
	}
	if response.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("OpenAPI Content-Type = %q", response.Header().Get("Content-Type"))
	}
	for _, route := range []string{"/api/v1/server/healthz", "/api/v1/server/about", "/api/v1/server/help/mcp", "/api/v1/server/security", "/api/v1/server/security/policy", "/api/v1/server/security/thanks", "/api/v1/server/auth/check", "/api/v1/server/reports/{name}"} {
		if !strings.Contains(response.Body.String(), route) {
			t.Errorf("OpenAPI document omitted registered route %q", route)
		}
	}
	for _, mediaType := range []string{"application/csp-report", "application/json", "application/reports+json"} {
		if !strings.Contains(response.Body.String(), mediaType) {
			t.Errorf("OpenAPI document omitted report request media type %q", mediaType)
		}
	}
	if !strings.Contains(response.Body.String(), `"BearerAuth"`) || !strings.Contains(response.Body.String(), `"requestBody"`) {
		t.Fatal("OpenAPI document omitted bearer or report request-body contract")
	}
}

func TestOpenAPIUnversionedAliasMatchesCanonicalResponse(t *testing.T) {
	handler := NewHandler()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	canonical := httptest.NewRecorder()
	handler.ServeHTTP(canonical, request)
	alias := httptest.NewRecorder()
	handler.ServeHTTP(alias, httptest.NewRequest(http.MethodGet, "/api/swagger", nil))
	if alias.Code != canonical.Code {
		t.Fatalf("alias status = %d, canonical status = %d", alias.Code, canonical.Code)
	}
	if alias.Header().Get("Content-Type") != canonical.Header().Get("Content-Type") {
		t.Fatalf("alias Content-Type = %q, canonical Content-Type = %q", alias.Header().Get("Content-Type"), canonical.Header().Get("Content-Type"))
	}
	if alias.Body.String() != canonical.Body.String() {
		t.Fatal("OpenAPI alias response body differs from its canonical route")
	}
}

func TestPublicPageAPIRoutesAreMounted(t *testing.T) {
	handler := NewHandler()
	for _, path := range []string{"about", "help", "help/mcp", "privacy", "terms", "dpo", "security", "security/policy", "security/thanks"} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/server/"+path, nil)
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Errorf("GET /api/v1/server/%s returned %d: %s", path, response.Code, response.Body.String())
		}
	}
}

func TestProjectAdminNetworkRoutesAreAbsent(t *testing.T) {
	handler := NewHandler()
	for _, route := range []string{
		"/api/v1/server/administration/network/geoip",
		"/api/v1/server/administration/network/blocklists",
		"/api/v1/server/administration/network/blocklists/stats",
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, route, nil))
		if response.Code != http.StatusNotFound {
			t.Errorf("GET %s returned %d, want 404", route, response.Code)
		}
	}
}

func TestSecurityPageContractsDescribePublishedJSONShapes(t *testing.T) {
	overview := pageRouteContract("security", true).Responses["200"].Schema.Properties["data"]
	for _, field := range []string{"contacts", "expires", "pgp", "policy_url", "thanks_url"} {
		found := false
		for _, required := range overview.Required {
			if required == field {
				found = true
			}
		}
		if !found {
			t.Errorf("security API contract does not require %q", field)
		}
	}
	if overview.Properties["report_url"].Type != "string" || !overview.Properties["report_url"].Nullable {
		t.Errorf("security report_url schema = %#v", overview.Properties["report_url"])
	}
	for _, field := range []string{"policy_url", "thanks_url"} {
		if !overview.Properties[field].Nullable {
			t.Errorf("security %s must allow null when no public origin resolves", field)
		}
	}
	pgp := overview.Properties["pgp"].Properties
	if !pgp["url"].Nullable || !pgp["fingerprint"].Nullable {
		t.Errorf("security PGP key metadata must allow null when no key is available: %#v", pgp)
	}
	fields, err := api.BuildGraphQLFields([]api.Route{{Path: "/api/v1/server/security", Method: http.MethodGet, Handler: http.NotFoundHandler(), HeadHandler: http.NotFoundHandler(), Contract: pageRouteContract("security", true)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || strings.Contains(fields[0].Result.Definition, "policyUrl: String!") || strings.Contains(fields[0].Result.Definition, "url: String!") {
		t.Errorf("nullable security URLs became non-null GraphQL fields: %#v", fields)
	}
	policy := pageRouteContract("security/policy", true).Responses["200"].Schema.Properties["data"]
	if policy.Properties["policy"].Type != "string" {
		t.Errorf("security policy schema = %#v", policy.Properties["policy"])
	}
	thanks := pageRouteContract("security/thanks", true).Responses["200"].Schema.Properties["data"]
	if thanks.Properties["entries"].Items == nil || thanks.Properties["entries"].Items.Properties["date"].Format != "date" {
		t.Errorf("security thanks schema = %#v", thanks.Properties["entries"])
	}
}

func TestPublicPageContractsDescribeTheirEnvelopeAndGraphQLRead(t *testing.T) {
	contract := pageRouteContract("about", true)
	schema := contract.Responses["200"].Schema
	if schema.Properties["ok"].Type != "boolean" || schema.Properties["data"].Properties["title"].Type != "string" {
		t.Fatalf("about response schema does not describe its success envelope: %#v", schema)
	}
	fields, err := api.BuildGraphQLFields([]api.Route{{Path: "/api/v1/server/about", Method: http.MethodGet, Handler: http.NotFoundHandler(), HeadHandler: http.NotFoundHandler(), Contract: contract}})
	if err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields[0].Name != "about" || fields[0].Result.Expression != "AboutPageData" {
		t.Fatalf("about GraphQL projection = %#v", fields)
	}
	contact := pageRouteContract("contact", true)
	contactFields, err := api.BuildGraphQLFields([]api.Route{{Path: "/api/v1/server/contact", Method: http.MethodGet, Handler: http.NotFoundHandler(), HeadHandler: http.NotFoundHandler(), Contract: contact}})
	if err != nil {
		t.Fatal(err)
	}
	if contact.GraphQLSkip != "Stateful" || len(contactFields) != 0 {
		t.Fatalf("stateful contact page was exposed in GraphQL: skip=%q fields=%#v", contact.GraphQLSkip, contactFields)
	}
}

func TestMCPRootAliasUsesTheAPIRegistryAndRequiresAuthentication(t *testing.T) {
	handler := NewHandler()
	get := httptest.NewRecorder()
	handler.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if get.Code != http.StatusMethodNotAllowed || get.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("GET /mcp result = %d %q", get.Code, get.Header().Get("Content-Type"))
	}
	post := httptest.NewRecorder()
	handler.ServeHTTP(post, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)))
	if post.Code != http.StatusUnauthorized || !strings.Contains(post.Body.String(), `"error":{"code":-32001`) {
		t.Fatalf("unauthenticated POST /mcp result = %d %s", post.Code, post.Body.String())
	}
}

func TestGraphQLServerRouteAndAliasDispatchPublicAPIRead(t *testing.T) {
	handler := NewHandler()
	paths := []string{"/api/v1/server/graphql", "/api/graphql"}
	var canonical *httptest.ResponseRecorder
	for _, route := range paths {
		request := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"query":"{ apiRoot { name api } }"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Request-ID", "graphql-route-parity")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"name": "casai"`) {
			t.Fatalf("POST %s returned %d: %s", route, response.Code, response.Body.String())
		}
		if canonical == nil {
			canonical = response
			continue
		}
		if response.Code != canonical.Code || response.Body.String() != canonical.Body.String() {
			t.Fatalf("GraphQL alias response differs from canonical: %d %s", response.Code, response.Body.String())
		}
	}
}

func TestMetricsEndpointsUseServiceScopedBearerTokensAndAliases(t *testing.T) {
	const (
		operator  = "adm_0123456789ABCDEFGHIJKLMNOPQRSTUV"
		promToken = "mtr_0123456789ABCDEFGHIJKLMNOPQRSTUV"
		grafToken = "mtr_ABCDEFGHIJKLMNOPQRSTUV0123456789"
		lokiToken = "mtr_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	)
	authenticator := auth.NewAuthenticator(operator, nil,
		auth.StaticCredential{Kind: auth.KindMetrics, Subject: "prometheus", Scope: auth.ScopeRead, Raw: promToken},
		auth.StaticCredential{Kind: auth.KindMetrics, Subject: "grafana", Scope: auth.ScopeRead, Raw: grafToken},
		auth.StaticCredential{Kind: auth.KindMetrics, Subject: "loki", Scope: auth.ScopeRead, Raw: lokiToken},
	)
	options := web.Options{
		MetricsEnabled: true, MetricsRootEnabled: true,
		MetricsPrometheus: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "text/plain; version=0.0.4")
			_, _ = writer.Write([]byte("prometheus"))
		}),
		MetricsGrafana: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"title":"grafana"}`))
		}),
		MetricsLoki: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"state":"idle"}`))
		}),
	}
	handler := NewHandlerWithOptions(false, authenticator, options)
	for _, test := range []struct{ path, token, want string }{
		{"/server/metrics", promToken, "prometheus"},
		{"/server/metrics/prometheus", promToken, "prometheus"},
		{"/server/metrics/grafana", grafToken, "grafana"},
		{"/server/metrics/loki", lokiToken, "idle"},
		{"/api/v1/server/metrics", promToken, "prometheus"},
		{"/api/v1/server/metrics/prometheus", promToken, "prometheus"},
		{"/api/v1/server/metrics/grafana", grafToken, "grafana"},
		{"/api/v1/server/metrics/loki", lokiToken, "idle"},
		{"/api/metrics", promToken, "prometheus"},
		{"/api/metrics/prometheus", promToken, "prometheus"},
		{"/api/metrics/grafana", grafToken, "grafana"},
		{"/api/metrics/loki", lokiToken, "idle"},
		{"/metrics", promToken, "prometheus"},
		{"/metrics/prometheus", promToken, "prometheus"},
		{"/metrics/grafana", grafToken, "grafana"},
		{"/metrics/loki", lokiToken, "idle"},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Authorization", "Bearer "+test.token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.want) {
			t.Errorf("%s returned %d %q", test.path, response.Code, response.Body.String())
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/server/metrics/grafana", nil)
	request.Header.Set("Authorization", "Bearer "+promToken)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("Prometheus token accessed Grafana route: %d", response.Code)
	}
	queryOnly := httptest.NewRecorder()
	handler.ServeHTTP(queryOnly, httptest.NewRequest(http.MethodGet, "/metrics?token="+promToken, nil))
	if queryOnly.Code != http.StatusUnauthorized {
		t.Fatalf("query token authentication returned %d, want 401", queryOnly.Code)
	}
}

func TestMetricsRootAliasCanBeDisabledAndMetricsCanBeUnauthenticatedOnlyBySetting(t *testing.T) {
	options := web.Options{MetricsEnabled: true, MetricsRootEnabled: false, MetricsAllowUnauthenticated: true, MetricsPrometheus: http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) { _, _ = writer.Write([]byte("prometheus")) })}
	handler := NewHandlerWithOptions(false, nil, options)
	for _, test := range []struct {
		path string
		want int
	}{{"/server/metrics", http.StatusOK}, {"/metrics", http.StatusNotFound}, {"/api/v1/server/metrics", http.StatusOK}, {"/api/metrics", http.StatusOK}} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
		if response.Code != test.want {
			t.Errorf("%s status = %d, want %d", test.path, response.Code, test.want)
		}
	}
	disabled := NewHandlerWithOptions(false, nil, web.Options{MetricsEnabled: false, MetricsRootEnabled: true, MetricsPrometheus: options.MetricsPrometheus})
	response := httptest.NewRecorder()
	disabled.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/metrics", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("disabled metrics route status = %d, want 404", response.Code)
	}
}
