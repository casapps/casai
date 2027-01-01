package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	servercache "github.com/casapps/casai/src/server/cache"
	dto "github.com/prometheus/client_model/go"
)

type fallbackStateCache struct {
	servercache.Store
	fallback bool
}

func (cache fallbackStateCache) UsingFallback() bool { return cache.fallback }

func TestInstrumentedCacheForwardsFallbackState(t *testing.T) {
	for _, want := range []bool{false, true} {
		inner := fallbackStateCache{fallback: want}
		wrapped := New(Options{}).InstrumentCache(inner, "rate_limit")
		state, ok := wrapped.(interface{ UsingFallback() bool })
		if !ok {
			t.Fatal("instrumented cache does not expose fallback state")
		}
		if got := state.UsingFallback(); got != want {
			t.Fatalf("instrumented fallback state = %t, want %t", got, want)
		}
	}
}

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

func TestRecordDatabaseErrorExportsBoundedErrorLabels(t *testing.T) {
	metrics := New(Options{})
	metrics.RecordDatabaseError()
	response := httptest.NewRecorder()
	metrics.PrometheusHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(response.Body.String(), `casai_db_errors_total{error_type="other",operation="update"} 1`) {
		t.Fatalf("database error metric missing: %s", response.Body.String())
	}
}

func TestGatherRefreshesActiveSessionGaugeAndKeepsLastValueOnReadError(t *testing.T) {
	readFails := false
	metrics := New(Options{ActiveSessions: func() (int, error) {
		if readFails {
			return 0, errors.New("database unavailable")
		}
		return 3, nil
	}})
	first, err := metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if got := metricGaugeValue(t, first, "casai_auth_sessions_active"); got != 3 {
		t.Fatalf("active session gauge = %v, want 3", got)
	}
	readFails = true
	second, err := metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if got := metricGaugeValue(t, second, "casai_auth_sessions_active"); got != 3 {
		t.Fatalf("active session gauge after read error = %v, want prior known value 3", got)
	}
}

func TestActiveSessionGaugeRemainsUnknownUntilFirstSuccessfulRead(t *testing.T) {
	metrics := New(Options{ActiveSessions: func() (int, error) {
		return 0, errors.New("database unavailable")
	}})
	families, err := metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	value := metricGaugeValue(t, families, "casai_auth_sessions_active")
	if !math.IsNaN(value) {
		t.Fatalf("active session gauge on first failed read = %v, want NaN for unknown", value)
	}
}

func TestGatherRefreshesBusinessGaugesAndKeepsLastValuesOnReadError(t *testing.T) {
	readFails := false
	metrics := New(Options{BusinessCounts: func() (int64, int64, int64, error) {
		if readFails {
			return 0, 0, 0, errors.New("database unavailable")
		}
		return 12, 4, 7, nil
	}})
	first, err := metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"casai_users_total":       12,
		"casai_users_active":      4,
		"casai_api_tokens_active": 7,
	} {
		if got := metricGaugeValue(t, first, name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	readFails = true
	second, err := metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"casai_users_total":       12,
		"casai_users_active":      4,
		"casai_api_tokens_active": 7,
	} {
		if got := metricGaugeValue(t, second, name); got != want {
			t.Errorf("%s after database failure = %v, want prior value %v", name, got, want)
		}
	}
}

func TestBusinessGaugesRemainUnknownUntilFirstSuccessfulRead(t *testing.T) {
	metrics := New(Options{BusinessCounts: func() (int64, int64, int64, error) {
		return 0, 0, 0, errors.New("database unavailable")
	}})
	families, err := metrics.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"casai_users_total", "casai_users_active", "casai_api_tokens_active"} {
		if value := metricGaugeValue(t, families, name); !math.IsNaN(value) {
			t.Errorf("%s on first failed read = %v, want unknown", name, value)
		}
	}
}

func metricGaugeValue(t *testing.T, families []*dto.MetricFamily, name string) float64 {
	t.Helper()
	for _, family := range families {
		if family.GetName() == name && len(family.Metric) > 0 {
			return family.Metric[0].GetGauge().GetValue()
		}
	}
	t.Fatalf("metric %q was not gathered", name)
	return 0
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

func TestSchedulerPanicStillClosesMetricsRun(t *testing.T) {
	metrics := New(Options{})
	handler := metrics.WrapScheduler("health_probe", func(context.Context) error { panic("task failure") })
	func() {
		defer func() { _ = recover() }()
		_ = handler(context.Background())
	}()
	response := httptest.NewRecorder()
	metrics.PrometheusHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/server/metrics/prometheus", nil))
	body := response.Body.String()
	for _, expected := range []string{
		`casai_scheduler_tasks_running{task="health_probe"} 0`,
		`casai_scheduler_tasks_total{status="error",task="health_probe"} 1`,
		`casai_scheduler_task_duration_seconds_count{task="health_probe"} 1`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("scheduler panic metrics omitted %q", expected)
		}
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
	panels, _ := dashboard["panels"].([]any)
	if response.Code != http.StatusOK || dashboard["schemaVersion"] != float64(42) || dashboard["title"] != "casai" || len(panels) < 40 {
		t.Fatalf("Grafana dashboard response = %d %#v", response.Code, dashboard)
	}
	queries := make([]string, 0, len(panels))
	for _, rawPanel := range panels {
		panel, _ := rawPanel.(map[string]any)
		targets, _ := panel["targets"].([]any)
		for _, rawTarget := range targets {
			target, _ := rawTarget.(map[string]any)
			if expression, ok := target["expr"].(string); ok {
				queries = append(queries, expression)
			}
		}
	}
	for _, metric := range []string{"casai_app_info", "casai_http_request_size_bytes", "casai_db_queries_total", "casai_auth_sessions_active", "casai_cache_evictions_total", "casai_scheduler_last_run_timestamp", "casai_system_disk_total_bytes", "casai_go_gc_pause_total_seconds", "casai_ratelimit_blocked_total", "casai_users_total", "casai_api_tokens_active", "casai_remote_log_dropped_events_total"} {
		found := false
		for _, query := range queries {
			if strings.Contains(query, metric) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("Grafana dashboard omitted exported metric %q", metric)
		}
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
