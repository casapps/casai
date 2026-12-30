package metrics

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPrometheusHandlerExportsApplicationAndNormalizedHTTPMetrics(t *testing.T) {
	metrics := New(Options{Version: "1.2.3", Commit: "abc123", BuildDate: "2026-12-28", IncludeRuntime: true, IncludeSystem: true})
	endpoint := metrics.Middleware(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte("created"))
	}))
	request := httptest.NewRequest(http.MethodGet, "/server/users/123/01234567-89ab-cdef-0123-456789abcdef", strings.NewReader("request"))
	response := httptest.NewRecorder()
	endpoint.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("instrumented response status = %d, want 201", response.Code)
	}

	scrape := httptest.NewRecorder()
	metrics.PrometheusHandler().ServeHTTP(scrape, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := scrape.Body.String()
	for _, expected := range []string{
		"# TYPE casai_app_info gauge",
		`casai_app_info{build_date="2026-12-28",commit="abc123",go_version=`,
		`version="1.2.3"} 1`,
		`casai_http_requests_total{method="GET",path="/server/users/:id/:id",status="201"} 1`,
		`casai_http_request_size_bytes_count{method="GET",path="/server/users/:id/:id"} 1`,
		`casai_http_response_size_bytes_sum{method="GET",path="/server/users/:id/:id"} 7`,
		"casai_http_active_requests 0",
		"casai_go_goroutines",
		"casai_system_memory_usage_percent",
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("Prometheus exposition omitted %q", expected)
		}
	}
}

func TestLokiStatusHandlerReturnsOnlySafeStatusFields(t *testing.T) {
	metrics := New(Options{})
	when := time.Date(2026, 12, 28, 20, 30, 0, 0, time.FixedZone("offset", -5*60*60))
	metrics.SetLokiStatus(LokiStatus{Enabled: true, State: "sending", QueueDepth: -1, LastSuccessAt: &when, LastFailureCode: stringPointer("https://" + "tenant:secret" + "@example.test")})
	response := httptest.NewRecorder()
	metrics.LokiStatusHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics/loki", nil))
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("Loki status response = %d %q", response.Code, response.Header().Get("Content-Type"))
	}
	var fields map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 5 || fields["enabled"] != true || fields["state"] != "sending" || fields["queue_depth"] != float64(0) || fields["last_failure_code"] != nil || fields["last_success_at"] != "2026-12-29T01:30:00Z" {
		t.Fatalf("unexpected Loki status fields: %#v", fields)
	}
	if strings.Contains(response.Body.String(), "secret") || strings.Contains(response.Body.String(), "tenant") {
		t.Fatalf("Loki status leaked private delivery details: %s", response.Body.String())
	}
}

func TestRecordLokiDroppedExportsDroppedEventCounter(t *testing.T) {
	metrics := New(Options{})
	metrics.RecordLokiDropped()
	metrics.RecordLokiDropped()
	response := httptest.NewRecorder()
	metrics.PrometheusHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil))
	if !strings.Contains(response.Body.String(), `casai_remote_log_dropped_events_total{sink="loki"} 2`) {
		t.Fatalf("dropped-event metric missing or incorrect: %s", response.Body.String())
	}
}

func TestMetricsMiddlewareEmitsAccessEvent(t *testing.T) {
	metrics := New(Options{})
	var event AccessEvent
	metrics.SetAccessLogger(func(record AccessEvent) { event = record })
	handler := metrics.Middleware(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Request-ID", "request-123")
		writer.WriteHeader(http.StatusCreated)
		_, _ = writer.Write([]byte("created"))
	}))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/items/123?view=full", nil)
	request.RemoteAddr = "192.0.2.8:5000"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if event.RemoteIP != "192.0.2.8" || event.Method != http.MethodGet || event.Path != "/api/v1/items/123" || event.Query != "view=full" || event.Status != http.StatusCreated || event.Bytes != 7 || event.RequestID != "request-123" || event.Time.IsZero() {
		t.Fatalf("unexpected access event: %#v", event)
	}
}

func TestGrafanaHandlerReturnsCompleteDashboardEnvelope(t *testing.T) {
	response := httptest.NewRecorder()
	New(Options{}).GrafanaHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics/grafana", nil))
	var dashboard map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &dashboard); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || dashboard["schemaVersion"] != float64(42) || dashboard["title"] != "casai" || len(dashboard["panels"].([]any)) != 7 {
		t.Fatalf("Grafana dashboard response = %d %#v", response.Code, dashboard)
	}
	templating := dashboard["templating"].(map[string]any)
	if len(templating["list"].([]any)) != 1 {
		t.Fatalf("dashboard datasource template missing: %#v", templating)
	}
}

func TestNormalizePathPreservesStableSegments(t *testing.T) {
	for input, expected := range map[string]string{
		"/api/v1/users/25": "/api/v1/users/:id",
		"/server/security/report/sec_abcdef0123456789": "/server/security/report/:id",
		"/users/01234567-89ab-cdef-0123-456789abcdef":  "/users/:id",
	} {
		if got := NormalizePath(input); got != expected {
			t.Errorf("NormalizePath(%q) = %q, want %q", input, got, expected)
		}
	}
}

func stringPointer(value string) *string { return &value }
