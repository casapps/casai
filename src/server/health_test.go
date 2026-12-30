package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHealthStatsCollectorUsesTwentyFourHourWindow(t *testing.T) {
	collector := newHealthStatsCollector()
	now := time.Now().UTC()
	collector.recordRequest(now.Add(-25 * time.Hour))
	collector.recordRequest(now.Add(-time.Hour))

	stats := collector.snapshot()
	if stats.RequestsTotal != 2 {
		t.Fatalf("requests_total = %d, want 2", stats.RequestsTotal)
	}
	if stats.Requests24h != 1 {
		t.Fatalf("requests_24h = %d, want 1", stats.Requests24h)
	}
}

func TestHealthStatsCollectorRestoresAndPersistsHourlyCounts(t *testing.T) {
	collector := newHealthStatsCollector()
	currentHour := time.Now().UTC().Unix() / 3600
	collector.restore(persistedHealthStats{
		RequestsTotal: 8,
		Hourly:        map[int64]int64{currentHour - 24: 9, currentHour - 2: 3, currentHour: 2},
	})
	if got := collector.snapshot(); got.RequestsTotal != 8 || got.Requests24h != 5 {
		t.Fatalf("restored stats = %+v, want total 8 and last 24 hours 5", got)
	}
	persisted := collector.persistenceSnapshot()
	if persisted.RequestsTotal != 8 || persisted.Hourly[currentHour-24] != 0 {
		t.Fatalf("persistence snapshot = %+v, stale hour must be absent", persisted)
	}
}

func TestHealthStatsCollectorSkipsHealthAndMetricsRequests(t *testing.T) {
	collector := newHealthStatsCollector()
	handler := collector.trackRequests(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, path := range []string{"/server/healthz", "/healthz", "/api/v1/server/healthz", "/api/healthz", "/server/metrics"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if got := collector.snapshot().RequestsTotal; got != 0 {
		t.Fatalf("requests_total after excluded paths = %d, want 0", got)
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/server/status", nil))
	if got := collector.snapshot().RequestsTotal; got != 1 {
		t.Fatalf("requests_total after normal request = %d, want 1", got)
	}
}

func TestHealthStatsCollectorTracksConnections(t *testing.T) {
	collector := newHealthStatsCollector()
	connection, peer := net.Pipe()
	t.Cleanup(func() {
		_ = connection.Close()
		_ = peer.Close()
	})

	collector.connectionState(connection, http.StateActive)
	if stats := collector.snapshot(); stats.ActiveConns != 1 {
		t.Fatalf("active_connections = %d, want 1", stats.ActiveConns)
	}
	collector.connectionState(connection, http.StateIdle)
	if stats := collector.snapshot(); stats.ActiveConns != 0 {
		t.Fatalf("active_connections = %d, want 0", stats.ActiveConns)
	}
}

func TestHealthMonitorCachesProbesAndPreservesRegistrationOrder(t *testing.T) {
	monitor := NewHealthMonitor(HealthProbeFuncs{
		Database:  func(context.Context) error { return nil },
		Cache:     func(context.Context) error { return nil },
		Disk:      func(context.Context) error { return nil },
		Scheduler: func(context.Context) error { return nil },
	})
	for _, key := range []string{"geoip_country", "blocklist_ads"} {
		if err := monitor.Register(key, false, func(context.Context) (string, error) { return "ok", nil }); err != nil {
			t.Fatal(err)
		}
	}
	refreshed := monitor.Refresh(context.Background())
	if refreshed.Status != "healthy" {
		t.Fatalf("refreshed status = %q, want healthy", refreshed.Status)
	}
	if got := refreshed.Checks.Order; len(got) != 2 || got[0] != "geoip_country" || got[1] != "blocklist_ads" {
		t.Fatalf("registered check order = %v", got)
	}
	refreshed.Checks.Additional["geoip_country"] = "error"
	if got := monitor.Snapshot().Checks.Additional["geoip_country"]; got != "ok" {
		t.Fatalf("mutating returned snapshot changed cached check to %q", got)
	}
}

func TestHealthMonitorMarksOptionalCacheFallbackDegraded(t *testing.T) {
	monitor := NewHealthMonitor(HealthProbeFuncs{
		Database:      func(context.Context) error { return nil },
		Cache:         func(context.Context) error { return errors.New("unavailable") },
		CacheExternal: true,
		Disk:          func(context.Context) error { return nil },
		Scheduler:     func(context.Context) error { return nil },
	})
	snapshot := monitor.Refresh(context.Background())
	if snapshot.Status != "degraded" || !snapshot.CacheFallback || snapshot.Checks.Cache != "error" {
		t.Fatalf("cache fallback snapshot = %+v", snapshot)
	}
}

func TestHealthMonitorCriticalDatasetFailureIsUnhealthy(t *testing.T) {
	monitor := NewHealthMonitor(HealthProbeFuncs{
		Database:  func(context.Context) error { return nil },
		Cache:     func(context.Context) error { return nil },
		Disk:      func(context.Context) error { return nil },
		Scheduler: func(context.Context) error { return nil },
	})
	if err := monitor.Register("core_data", true, func(context.Context) (string, error) { return "error", nil }); err != nil {
		t.Fatal(err)
	}
	if got := monitor.Refresh(context.Background()).Status; got != "unhealthy" {
		t.Fatalf("status = %q, want unhealthy", got)
	}
}

func TestHealthMonitorRejectsDuplicateAndInvalidChecks(t *testing.T) {
	monitor := NewHealthMonitor(HealthProbeFuncs{})
	probe := func(context.Context) (string, error) { return "ok", nil }
	if err := monitor.Register("geoip_country", false, probe); err != nil {
		t.Fatal(err)
	}
	if err := monitor.Register("geoip_country", false, probe); err == nil {
		t.Fatal("duplicate registration succeeded")
	}
	if err := monitor.Register("../secrets", false, probe); err == nil {
		t.Fatal("unstable key registration succeeded")
	}
}

func TestHealthStatusCodeMatchesStatusContract(t *testing.T) {
	for _, test := range []struct {
		status string
		want   int
	}{
		{status: "healthy", want: http.StatusOK},
		{status: "degraded", want: http.StatusOK},
		{status: "restart_required", want: http.StatusOK},
		{status: "unhealthy", want: http.StatusServiceUnavailable},
		{status: "maintenance", want: http.StatusServiceUnavailable},
		{status: "shutting_down", want: http.StatusServiceUnavailable},
	} {
		if got := healthStatusCode(healthResponse{Status: test.status}); got != test.want {
			t.Errorf("healthStatusCode(%q) = %d, want %d", test.status, got, test.want)
		}
	}
}

func TestFormatHealthUptimeUsesCompactDaysHoursAndMinutes(t *testing.T) {
	for _, test := range []struct {
		value time.Duration
		want  string
	}{
		{value: 2*24*time.Hour + 5*time.Hour + 30*time.Minute + 45*time.Second, want: "2d 5h 30m"},
		{value: 45 * time.Second, want: "45s"},
	} {
		if got := formatHealthUptime(test.value); got != test.want {
			t.Errorf("formatHealthUptime(%s) = %q, want %q", test.value, got, test.want)
		}
	}
}

func TestCheckHealthDiskRemovesProbeFile(t *testing.T) {
	directory := t.TempDir()
	if err := checkHealthDisk(context.Background(), directory); err != nil {
		t.Fatalf("disk health probe failed: %v", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("disk health probe left %d files", len(entries))
	}
	if err := checkHealthDisk(context.Background(), filepath.Join(directory, "missing")); err == nil {
		t.Fatal("disk health probe accepted a missing data directory")
	}
}
