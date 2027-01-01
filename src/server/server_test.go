package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/web"
)

func TestAuditUserAgentMiddlewareAddsRequestContext(t *testing.T) {
	seen := ""
	source := ""
	handler := auditUserAgentMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		seen = database.AuditUserAgentFromContext(request.Context())
		source = database.AuditSourceFromContext(request.Context())
	}))
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/action", nil)
	request.Header.Set("User-Agent", "client/2.0")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if seen != "client/2.0" || source != "api" {
		t.Fatalf("audit request context = (%q, %q), want (client/2.0, api)", seen, source)
	}
}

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

func TestProductionMiddlewareOrderAndRequestIDReuse(t *testing.T) {
	const operator = "adm_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	const requestID = "00000000-0000-4000-8000-000000000001"
	var order []string
	var innerRequestID string
	wrap := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				order = append(order, name)
				next.ServeHTTP(writer, request)
			})
		}
	}
	options := web.Options{
		MetricsMiddleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				if got := api.RequestID(request.Context()); got != requestID || request.Header.Get("X-Request-ID") != requestID {
					t.Errorf("logging received request ID %q and header %q", got, request.Header.Get("X-Request-ID"))
				}
				order = append(order, "logging")
				next.ServeHTTP(writer, request)
			})
		},
		SecurityHeadersFor: func(*http.Request) http.Header {
			order = append(order, "security-headers")
			return http.Header{"X-Test-Security": []string{"present"}}
		},
		AllowlistMiddleware: wrap("allowlist"),
		BlocklistMiddleware: wrap("blocklist"),
		RateLimitMiddleware: wrap("rate-limit"),
		GeoIPMiddleware:     wrap("geoip"),
		AuthenticationResult: func(_ string, status string) {
			if status == "success" {
				order = append(order, "authentication")
			}
		},
		AuthenticationAttempt: func(request *http.Request, _ bool) (bool, int) {
			innerRequestID = api.RequestID(request.Context())
			return false, 0
		},
	}
	handler := NewHandlerWithOptions(false, auth.NewAuthenticator(operator, nil), options)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	request.Header.Set("X-Request-ID", requestID)
	request.Header.Set("Authorization", "Bearer "+operator)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	want := []string{"logging", "security-headers", "allowlist", "blocklist", "rate-limit", "geoip", "authentication"}
	if response.Code != http.StatusOK || response.Header().Get("X-Request-ID") != requestID || response.Header().Get("X-Test-Security") != "present" {
		t.Fatalf("response = %d headers %#v", response.Code, response.Header())
	}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("production middleware order = %#v, want %#v", order, want)
	}
	if innerRequestID != requestID {
		t.Fatalf("API middleware replaced request ID with %q, want the validated ID %q", innerRequestID, requestID)
	}
}

func TestProductionMiddlewareAttachesRequestIDToNormalizationAndPathErrors(t *testing.T) {
	const requestID = "00000000-0000-4000-8000-000000000001"
	var logged int
	handler := NewHandlerWithOptions(false, nil, web.Options{
		SecurityHeadersFor: func(*http.Request) http.Header {
			return http.Header{"X-Test-Security": []string{"present"}}
		},
		ReportingHeadersFor: func(*http.Request) http.Header {
			return http.Header{"Reporting-Endpoints": []string{`default="https://example.test/reports"`}}
		},
		MetricsMiddleware: func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				logged++
				if api.RequestID(request.Context()) != requestID {
					t.Errorf("logging did not receive request ID: %q", api.RequestID(request.Context()))
				}
				next.ServeHTTP(writer, request)
			})
		},
	})
	for _, test := range []struct {
		name     string
		method   string
		path     string
		status   int
		location string
	}{
		{name: "normalization redirect", method: http.MethodPost, path: "/api/v1/server/healthz/?source=test", status: http.StatusPermanentRedirect, location: "/api/v1/server/healthz?source=test"},
		{name: "traversal rejection", method: http.MethodGet, path: "/api/v1/%2e%2e/secret", status: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("X-Request-ID", requestID)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status || response.Header().Get("X-Request-ID") != requestID {
				t.Fatalf("response = %d headers %#v, want status %d and request ID", response.Code, response.Header(), test.status)
			}
			if test.location != "" && response.Header().Get("Location") != test.location {
				t.Fatalf("Location = %q, want %q", response.Header().Get("Location"), test.location)
			}
			if response.Header().Get("X-Test-Security") != "present" || response.Header().Get("Reporting-Endpoints") == "" {
				t.Errorf("early response omitted security or reporting headers: %#v", response.Header())
			}
		})
	}
	if logged != 2 {
		t.Fatalf("logging ran %d times, want once for each early response", logged)
	}
}

func TestSecurityHeadersFollowAI11DefaultsAndCSPMode(t *testing.T) {
	t.Setenv("DOMAIN", "casai.example.com,alias.example.net")
	request := httptest.NewRequest(http.MethodGet, "https://casai.example.com/server/about", nil)
	publicURLs := func(*http.Request) []string {
		return []string{"https://casai.example.com", "https://alias.example.net"}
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
	for _, directive := range []string{"default-src 'self'", "script-src 'self'", "frame-ancestors 'self'", "upgrade-insecure-requests", "report-to default", "report-uri /api/v1/server/reports/csp"} {
		if !strings.Contains(policy, directive) {
			t.Errorf("CSP omitted %q: %s", directive, policy)
		}
	}
	for _, origin := range []string{"https://alias.example.net", "https://casai.example.com"} {
		if !strings.Contains(policy, origin) {
			t.Errorf("CSP connect-src omitted %q: %s", origin, policy)
		}
	}
	if got := securityHeadersFor(request, publicURLs, map[string]any{"web": map[string]any{"csp": map[string]any{"enabled": true, "mode": "report-only", "reports_enabled": false}}}); got.Get("Content-Security-Policy-Report-Only") == "" || got.Get("Content-Security-Policy") != "" || strings.Contains(got.Get("Content-Security-Policy-Report-Only"), "report-uri") {
		t.Fatalf("report-only CSP settings were not applied: %#v", got)
	}
	if got := securityHeadersFor(request, publicURLs, map[string]any{"web": map[string]any{"headers": map[string]any{"origin_agent_cluster": false}}}); got.Get("Origin-Agent-Cluster") != "" {
		t.Fatalf("Origin-Agent-Cluster should be omitted when disabled: %#v", got)
	}
	if got := securityHeadersFor(request, publicURLs, nil); got.Get("Origin-Agent-Cluster") != "?1" {
		t.Fatalf("Origin-Agent-Cluster default = %q, want ?1", got.Get("Origin-Agent-Cluster"))
	}
}

func TestContactCaptchaCSPIsProviderAndPageScoped(t *testing.T) {
	values := map[string]any{"page": map[string]any{"contact": map[string]any{"captcha": map[string]any{
		"provider": "recaptcha", "site_key": "public-site-key", "secret_key": "private-secret",
	}}}}
	contactRequest := httptest.NewRequest(http.MethodGet, "https://casai.example.test/server/contact", nil)
	policy := securityHeadersFor(contactRequest, nil, values).Get("Content-Security-Policy")
	for _, directive := range []string{
		"script-src 'self' https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/",
		"frame-src 'self' https://www.google.com/recaptcha/ https://www.gstatic.com/recaptcha/",
	} {
		if !strings.Contains(policy, directive) {
			t.Errorf("configured reCAPTCHA policy omitted %q: %s", directive, policy)
		}
	}
	connectDirective := strings.Split(strings.SplitN(policy, "connect-src ", 2)[1], ";")[0]
	for _, origin := range []string{"https://www.google.com/recaptcha/", "https://www.gstatic.com/recaptcha/"} {
		if !strings.Contains(connectDirective, origin) {
			t.Errorf("configured reCAPTCHA connect-src omitted %q: %s", origin, policy)
		}
	}
	otherRequest := httptest.NewRequest(http.MethodGet, "https://casai.example.test/server/privacy", nil)
	if otherPolicy := securityHeadersFor(otherRequest, nil, values).Get("Content-Security-Policy"); strings.Contains(otherPolicy, "google.com") || strings.Contains(otherPolicy, "gstatic.com") {
		t.Fatalf("reCAPTCHA hosts leaked to a page without the widget: %s", otherPolicy)
	}
	values["page"].(map[string]any)["contact"].(map[string]any)["captcha"].(map[string]any)["provider"] = "hcaptcha"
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
	securityEventLogger(path, "json", nil)("security.browser_report", "ip", "192.0.2.10", "route", "nel", "report_count", 2)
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

func TestHealthUnversionedAliasMatchesCanonicalResponse(t *testing.T) {
	handler := NewHandler()
	requestID := "00000000-0000-4000-8000-000000000002"
	canonicalRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	canonicalRequest.Header.Set("X-Request-ID", requestID)
	canonical := httptest.NewRecorder()
	handler.ServeHTTP(canonical, canonicalRequest)
	aliasRequest := httptest.NewRequest(http.MethodGet, "/api/healthz", nil)
	aliasRequest.Header.Set("X-Request-ID", requestID)
	alias := httptest.NewRecorder()
	handler.ServeHTTP(alias, aliasRequest)
	if alias.Code != canonical.Code || !reflect.DeepEqual(alias.Header(), canonical.Header()) || alias.Body.String() != canonical.Body.String() {
		t.Fatalf("health alias differs: canonical=%d %#v %q; alias=%d %#v %q", canonical.Code, canonical.Header(), canonical.Body.String(), alias.Code, alias.Header(), alias.Body.String())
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

func TestCORSDefaultPreflightUsesRegisteredRouteMethods(t *testing.T) {
	handler := NewHandler()
	request := httptest.NewRequest(http.MethodOptions, "/api/v1/server/healthz", nil)
	request.Header.Set("Origin", "https://outside.example.test")
	request.Header.Set("Access-Control-Request-Method", http.MethodGet)
	request.Header.Set("Access-Control-Request-Headers", "authorization")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("known-route preflight status = %d, want 204", response.Code)
	}
	if response.Header().Get("Access-Control-Allow-Origin") != "*" || response.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("wildcard CORS headers = %#v", response.Header())
	}
	if response.Header().Get("Access-Control-Allow-Methods") != "GET, HEAD, OPTIONS" {
		t.Fatalf("health preflight methods = %q", response.Header().Get("Access-Control-Allow-Methods"))
	}
	if response.Header().Get("Access-Control-Allow-Headers") != corsAllowedHeaders || response.Header().Get("Access-Control-Max-Age") != "86400" {
		t.Fatalf("preflight header policy = %#v", response.Header())
	}
	if response.Body.Len() != 0 {
		t.Fatalf("preflight body = %q, want empty", response.Body.String())
	}
}

func TestCORSListPolicyAddsDomainAndRejectsUnknownRouteOrMethod(t *testing.T) {
	t.Setenv("DOMAIN", "domain.example.com")
	handler := NewHandlerWithOptions(false, nil, web.Options{CORSPolicy: "https://listed.example.test", CORSConfigured: true})
	preflight := func(path, origin, method string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodOptions, path, nil)
		request.Header.Set("Origin", origin)
		request.Header.Set("Access-Control-Request-Method", method)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	listed := preflight("/api/v1/server/healthz", "https://listed.example.test", http.MethodGet)
	if listed.Code != http.StatusNoContent || listed.Header().Get("Access-Control-Allow-Origin") != "https://listed.example.test" || listed.Header().Get("Access-Control-Allow-Credentials") != "true" || !strings.Contains(listed.Header().Get("Vary"), "Origin") {
		t.Fatalf("listed-origin preflight = %d %#v", listed.Code, listed.Header())
	}
	domain := preflight("/api/v1/server/healthz", "https://domain.example.com", http.MethodGet)
	if domain.Code != http.StatusNoContent || domain.Header().Get("Access-Control-Allow-Origin") != "https://domain.example.com" {
		t.Fatalf("DOMAIN additive preflight = %d %#v", domain.Code, domain.Header())
	}
	private := NewHandlerWithOptions(false, nil, web.Options{CORSPolicy: "http://127.0.0.1:8080", CORSConfigured: true})
	privateRequest := httptest.NewRequest(http.MethodOptions, "/api/v1/server/healthz", nil)
	privateRequest.Header.Set("Origin", "http://127.0.0.1:8080")
	privateRequest.Header.Set("Access-Control-Request-Method", http.MethodGet)
	privateResponse := httptest.NewRecorder()
	private.ServeHTTP(privateResponse, privateRequest)
	if privateResponse.Code != http.StatusNoContent || privateResponse.Header().Get("Access-Control-Allow-Origin") != "http://127.0.0.1:8080" {
		t.Fatalf("explicit private origin = %d %#v", privateResponse.Code, privateResponse.Header())
	}
	unknown := preflight("/not-registered", "https://listed.example.test", http.MethodGet)
	if unknown.Code != http.StatusNotFound || unknown.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unknown-route preflight = %d %#v", unknown.Code, unknown.Header())
	}
	wrongMethod := preflight("/api/v1/server/healthz", "https://listed.example.test", http.MethodDelete)
	if wrongMethod.Code != http.StatusMethodNotAllowed || wrongMethod.Header().Get("Access-Control-Allow-Origin") != "" || wrongMethod.Header().Get("Allow") != "GET, HEAD, OPTIONS" {
		t.Fatalf("unsupported-method preflight = %d %#v", wrongMethod.Code, wrongMethod.Header())
	}
	denied := preflight("/api/v1/server/healthz", "https://unlisted.example.test", http.MethodGet)
	if denied.Code != http.StatusForbidden || denied.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("unlisted-origin preflight = %d %#v", denied.Code, denied.Header())
	}
	malformed := preflight("/api/v1/server/healthz", "null", http.MethodGet)
	if malformed.Code != http.StatusForbidden || malformed.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("malformed-origin preflight = %d %#v", malformed.Code, malformed.Header())
	}
}

func TestCORSActualMethodAndDisabledPolicy(t *testing.T) {
	handler := NewHandlerWithOptions(false, nil, web.Options{CORSPolicy: "https://allowed.example.test", CORSConfigured: true})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/healthz", nil)
	request.Header.Set("Origin", "https://allowed.example.test")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Access-Control-Allow-Origin") != "https://allowed.example.test" || response.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("actual unsupported method = %d %#v", response.Code, response.Header())
	}
	disabled := NewHandlerWithOptions(false, nil, web.Options{CORSPolicy: "", CORSConfigured: true})
	preflight := httptest.NewRequest(http.MethodOptions, "/api/v1/server/healthz", nil)
	preflight.Header.Set("Origin", "https://allowed.example.test")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodGet)
	response = httptest.NewRecorder()
	disabled.ServeHTTP(response, preflight)
	if response.Header().Get("Access-Control-Allow-Origin") != "" || response.Header().Get("Access-Control-Allow-Methods") != "" {
		t.Fatalf("disabled CORS emitted headers: %#v", response.Header())
	}
}

func TestCORSLearnedTrustedOriginAndLivePolicy(t *testing.T) {
	previousLearner := currentOriginLearner()
	learner, err := NewOriginLearner(newMemoryOriginStore(), nil, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := learner.Observe(context.Background(), true, "learned.example.com:8443", "http", time.Now().UTC()); err != nil || !stored {
		t.Fatalf("trusted origin observation = (%t, %v), want persisted origin", stored, err)
	}
	setOriginLearner(learner)
	t.Cleanup(func() { setOriginLearner(previousLearner) })

	policy := ""
	handler := NewHandlerWithOptions(false, nil, web.Options{CORSPolicyFor: func(*http.Request) string { return policy }})
	request := httptest.NewRequest(http.MethodOptions, "/api/v1/server/healthz", nil)
	request.Header.Set("Origin", "http://learned.example.com:8443")
	request.Header.Set("Access-Control-Request-Method", http.MethodGet)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("empty live policy emitted CORS: %#v", response.Header())
	}
	policy = "remote"
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || response.Header().Get("Access-Control-Allow-Origin") != "http://learned.example.com:8443" || response.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatalf("learned trusted origin preflight = %d %#v", response.Code, response.Header())
	}
}

func TestCanonicalCORSOriginRejectsMalformedValues(t *testing.T) {
	for _, invalid := range []string{"null", "https://example.test/path", "https://example.test?x=1", "https://user@example.test", "https://example.test:99999", "https://*.example.test", "javascript://example.test"} {
		if normalized, ok := canonicalCORSOrigin(invalid); ok {
			t.Errorf("canonicalCORSOrigin(%q) = %q, want invalid", invalid, normalized)
		}
	}
	if normalized, ok := canonicalCORSOrigin("HTTP://127.0.0.1:80"); !ok || normalized != "http://127.0.0.1" {
		t.Fatalf("private/default-port origin canonicalized to (%q, %t)", normalized, ok)
	}
}

func TestCORSMethodPolicyCoversRegisteredAndOptionalRoutes(t *testing.T) {
	emptyHandler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	options := web.Options{
		CORSPolicy:         "https://cors.example.test",
		CORSConfigured:     true,
		ContactEnabled:     true,
		InstanceAction:     emptyHandler,
		MetricsEnabled:     true,
		MetricsRootEnabled: true,
		MetricsPrometheus:  emptyHandler,
		MetricsGrafana:     emptyHandler,
		MetricsLoki:        emptyHandler,
	}
	handler, routes := newHandlerWithRouteInventory(true, nil, options)
	for _, route := range routes {
		path := route.Path
		for strings.Contains(path, "{") {
			start := strings.IndexByte(path, '{')
			end := strings.IndexByte(path[start:], '}')
			if end < 0 {
				t.Fatalf("registered route has an invalid placeholder: %q", route.Path)
			}
			path = path[:start] + "sample" + path[start+end+1:]
		}
		methods := corsRouteMethods(path, routes, options, true)
		if !containsMethod(methods, route.Method) {
			t.Errorf("CORS methods for %s omit registered %s: %v", path, route.Method, methods)
		}
		if route.Method == http.MethodGet && !containsMethod(methods, http.MethodHead) {
			t.Errorf("CORS methods for GET %s omit implicit HEAD: %v", path, methods)
		}
		request := httptest.NewRequest(http.MethodOptions, path, nil)
		request.Header.Set("Origin", "https://cors.example.test")
		request.Header.Set("Access-Control-Request-Method", route.Method)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent || !containsMethod(strings.Split(response.Header().Get("Access-Control-Allow-Methods"), ", "), route.Method) {
			t.Errorf("registered route preflight %s %s = %d %q", route.Method, path, response.Code, response.Header().Get("Access-Control-Allow-Methods"))
		}
		if route.Method == http.MethodGet && !route.StateChangingGet {
			getRequest := httptest.NewRequest(http.MethodGet, path, nil)
			getResponse := httptest.NewRecorder()
			handler.ServeHTTP(getResponse, getRequest)
			headRequest := httptest.NewRequest(http.MethodHead, path, nil)
			headResponse := httptest.NewRecorder()
			handler.ServeHTTP(headResponse, headRequest)
			if headResponse.Code != getResponse.Code {
				t.Errorf("HEAD %s status %d differs from GET status %d", path, headResponse.Code, getResponse.Code)
			}
			if headResponse.Header().Get("Content-Type") != getResponse.Header().Get("Content-Type") {
				t.Errorf("HEAD %s Content-Type %q differs from GET %q", path, headResponse.Header().Get("Content-Type"), getResponse.Header().Get("Content-Type"))
			}
			if headResponse.Body.Len() != 0 || headResponse.Header().Get("Set-Cookie") != "" {
				t.Errorf("HEAD %s emitted body %q or Set-Cookie %q", path, headResponse.Body.String(), headResponse.Header().Get("Set-Cookie"))
			}
		}
	}
	for _, route := range []struct {
		path   string
		method string
	}{
		{"/server/preferences", http.MethodGet},
		{"/server/preferences", http.MethodPost},
		{"/server/preferences/sync", http.MethodPost},
		{"/server/auth/login", http.MethodPost},
		{"/server/auth/logout", http.MethodPost},
		{"/server/consent", http.MethodPost},
		{"/server/ccpa", http.MethodPost},
		{"/server/announcements/dismiss", http.MethodPost},
		{"/server/contact", http.MethodGet},
		{"/server/contact", http.MethodPost},
		{"/server/preferences/sync/import", http.MethodGet},
		{"/server/agent/message", http.MethodPost},
		{"/server/instances/input", http.MethodPost},
		{"/server/instances/stream", http.MethodGet},
		{"/server/metrics/grafana", http.MethodGet},
		{"/metrics/loki", http.MethodGet},
		{"/healthz", http.MethodGet},
	} {
		methods := corsRouteMethods(route.path, routes, options, true)
		if !containsMethod(methods, route.method) {
			t.Errorf("optional route %s methods %v omit %s", route.path, methods, route.method)
		}
		if route.method == http.MethodGet && !containsMethod(methods, http.MethodHead) {
			t.Errorf("optional route %s methods %v omit implicit HEAD", route.path, methods)
		}
		request := httptest.NewRequest(http.MethodOptions, route.path, nil)
		request.Header.Set("Origin", "https://cors.example.test")
		request.Header.Set("Access-Control-Request-Method", route.method)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent || !containsMethod(strings.Split(response.Header().Get("Access-Control-Allow-Methods"), ", "), route.method) {
			t.Errorf("public route preflight %s %s = %d %q", route.method, route.path, response.Code, response.Header().Get("Access-Control-Allow-Methods"))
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

	policy := pageRouteContract("security/policy", true).Responses["200"].Schema.Properties["data"]
	if policy.Properties["policy"].Type != "string" {
		t.Errorf("security policy schema = %#v", policy.Properties["policy"])
	}
	thanks := pageRouteContract("security/thanks", true).Responses["200"].Schema.Properties["data"]
	if thanks.Properties["entries"].Items == nil || thanks.Properties["entries"].Items.Properties["date"].Format != "date" {
		t.Errorf("security thanks schema = %#v", thanks.Properties["entries"])
	}
}

func TestPublicPageContractsDescribeTheirEnvelope(t *testing.T) {
	contract := pageRouteContract("about", true)
	schema := contract.Responses["200"].Schema
	if schema.Properties["ok"].Type != "boolean" || schema.Properties["data"].Properties["title"].Type != "string" {
		t.Fatalf("about response schema does not describe its success envelope: %#v", schema)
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
