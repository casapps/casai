package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/support"
)

type healthProject struct {
	Name        string `json:"name"`
	Tagline     string `json:"tagline"`
	Description string `json:"description"`
}

type healthBuild struct {
	Commit string `json:"commit"`
	Date   string `json:"date"`
}

type healthCache struct {
	Fallback bool `json:"fallback"`
}

type healthDatabase struct {
	Fallback bool `json:"fallback"`
}

type healthFeatures struct {
	GeoIP    string         `json:"geoip"`
	Cache    healthCache    `json:"cache"`
	Database healthDatabase `json:"database"`
}

type healthChecks struct {
	Database   string
	Cache      string
	Disk       string
	Scheduler  string
	Additional map[string]string
	Order      []string `json:"-"`
}

func (checks healthChecks) MarshalJSON() ([]byte, error) {
	var output strings.Builder
	output.WriteString(`{"database":`)
	writeJSONString(&output, checks.Database)
	output.WriteString(`,"cache":`)
	writeJSONString(&output, checks.Cache)
	output.WriteString(`,"disk":`)
	writeJSONString(&output, checks.Disk)
	output.WriteString(`,"scheduler":`)
	writeJSONString(&output, checks.Scheduler)
	keys := append([]string(nil), checks.Order...)
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		seen[key] = struct{}{}
	}
	extra := make([]string, 0, len(checks.Additional))
	for key := range checks.Additional {
		if _, ok := seen[key]; !ok {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	keys = append(keys, extra...)
	for _, key := range keys {
		output.WriteByte(',')
		writeJSONString(&output, key)
		output.WriteByte(':')
		writeJSONString(&output, checks.Additional[key])
	}
	output.WriteByte('}')
	return []byte(output.String()), nil
}

type healthStats struct {
	RequestsTotal int64 `json:"requests_total"`
	Requests24h   int64 `json:"requests_24h"`
	ActiveConns   int   `json:"active_connections"`
}

type healthSelfHealing struct {
	Enabled     bool    `json:"enabled"`
	Exhausted   bool    `json:"exhausted"`
	Attempts    int     `json:"attempts"`
	LastAttempt *string `json:"last_attempt"`
	NextAttempt *string `json:"next_attempt"`
}

type healthMaintenance struct {
	Reason      string            `json:"reason"`
	Message     string            `json:"message"`
	Since       string            `json:"since"`
	SelfHealing healthSelfHealing `json:"self_healing"`
}

type healthResponse struct {
	Project         healthProject      `json:"project"`
	Status          string             `json:"status"`
	PendingRestart  bool               `json:"pending_restart,omitempty"`
	RestartReason   []string           `json:"restart_reason,omitempty"`
	DegradedReasons []string           `json:"degraded_reasons,omitempty"`
	Maintenance     *healthMaintenance `json:"maintenance,omitempty"`
	Version         string             `json:"version"`
	GoVersion       string             `json:"go_version"`
	Build           healthBuild        `json:"build"`
	Uptime          string             `json:"uptime"`
	Mode            string             `json:"mode"`
	Timestamp       time.Time          `json:"timestamp"`
	Features        healthFeatures     `json:"features"`
	Checks          healthChecks       `json:"checks"`
	Stats           healthStats        `json:"stats"`
}

type HealthProbe func(context.Context) (string, error)

type HealthProbeFuncs struct {
	Database       func(context.Context) error
	DatabaseStatus HealthProbe
	Cache          func(context.Context) error
	CacheExternal  bool
	Disk           func(context.Context) error
	Scheduler      func(context.Context) error
}

type HealthSnapshot struct {
	Checks        healthChecks
	CacheFallback bool
	Status        string
}

type healthRegistration struct {
	key      string
	critical bool
	probe    HealthProbe
}

type HealthMonitor struct {
	mu            sync.RWMutex
	refreshMu     sync.Mutex
	probes        HealthProbeFuncs
	registrations []healthRegistration
	snapshot      HealthSnapshot
}

var healthKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:_[a-z0-9]+)*$`)

func NewHealthMonitor(probes HealthProbeFuncs) *HealthMonitor {
	return &HealthMonitor{
		probes: probes,
		snapshot: HealthSnapshot{Checks: healthChecks{
			Database: "error", Cache: "error", Disk: "error", Scheduler: "error",
			Additional: make(map[string]string),
		}, Status: "unhealthy"},
	}
}

func (monitor *HealthMonitor) Register(key string, critical bool, probe HealthProbe) error {
	if !healthKeyPattern.MatchString(key) || probe == nil || key == "database" || key == "cache" || key == "disk" || key == "scheduler" {
		return errors.New("invalid health check registration")
	}
	monitor.mu.Lock()
	defer monitor.mu.Unlock()
	for _, entry := range monitor.registrations {
		if entry.key == key {
			return errors.New("duplicate health check registration")
		}
	}
	monitor.registrations = append(monitor.registrations, healthRegistration{key: key, critical: critical, probe: probe})
	return nil
}

func (monitor *HealthMonitor) Refresh(ctx context.Context) HealthSnapshot {
	monitor.refreshMu.Lock()
	defer monitor.refreshMu.Unlock()
	checks := healthChecks{Additional: make(map[string]string)}
	if monitor.probes.DatabaseStatus != nil {
		checks.Database = runRegisteredProbe(ctx, monitor.probes.DatabaseStatus)
	} else {
		checks.Database = runCoreProbe(ctx, monitor.probes.Database, 2*time.Second)
	}
	checks.Cache = runCoreProbe(ctx, monitor.probes.Cache, time.Second)
	checks.Disk = runCoreProbe(ctx, monitor.probes.Disk, 2*time.Second)
	checks.Scheduler = runCoreProbe(ctx, monitor.probes.Scheduler, 2*time.Second)

	monitor.mu.RLock()
	registrations := append([]healthRegistration(nil), monitor.registrations...)
	monitor.mu.RUnlock()
	criticalFailure := false
	for _, entry := range registrations {
		status := runRegisteredProbe(ctx, entry.probe)
		checks.Additional[entry.key] = status
		checks.Order = append(checks.Order, entry.key)
		if entry.critical && status == "error" {
			criticalFailure = true
		}
	}

	fallback := monitor.probes.CacheExternal && checks.Cache == "error"
	status := aggregateHealthStatus(checks, fallback, criticalFailure)
	snapshot := HealthSnapshot{Checks: checks, CacheFallback: fallback, Status: status}
	monitor.mu.Lock()
	monitor.snapshot = snapshot
	monitor.mu.Unlock()
	return cloneHealthSnapshot(snapshot)
}

func (monitor *HealthMonitor) Snapshot() HealthSnapshot {
	monitor.mu.RLock()
	defer monitor.mu.RUnlock()
	return cloneHealthSnapshot(monitor.snapshot)
}

func runCoreProbe(parent context.Context, probe func(context.Context) error, timeout time.Duration) string {
	if probe == nil {
		return "error"
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if err := probe(ctx); err != nil {
		return "error"
	}
	return "ok"
}

func runRegisteredProbe(parent context.Context, probe HealthProbe) (status string) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	defer func() {
		if recover() != nil {
			status = "error"
		}
	}()
	status, err := probe(ctx)
	if err != nil || (status != "ok" && status != "degraded" && status != "error") {
		return "error"
	}
	return status
}

func aggregateHealthStatus(checks healthChecks, cacheFallback, criticalDatasetFailure bool) string {
	if checks.Database == "error" || checks.Disk == "error" || criticalDatasetFailure {
		return "unhealthy"
	}
	if checks.Database == "degraded" {
		return "degraded"
	}
	if checks.Cache == "error" {
		return "degraded"
	}
	if checks.Scheduler != "ok" {
		return "degraded"
	}
	for _, status := range checks.Additional {
		if status != "ok" {
			return "degraded"
		}
	}
	return "healthy"
}

func cloneHealthSnapshot(snapshot HealthSnapshot) HealthSnapshot {
	additional := make(map[string]string, len(snapshot.Checks.Additional))
	for key, value := range snapshot.Checks.Additional {
		additional[key] = value
	}
	snapshot.Checks.Additional = additional
	snapshot.Checks.Order = append([]string(nil), snapshot.Checks.Order...)
	return snapshot
}

type healthStatsCollector struct {
	mu             sync.Mutex
	requestsTotal  int64
	requestsByHour map[int64]int64
	connections    map[net.Conn]struct{}
}

func newHealthStatsCollector() *healthStatsCollector {
	return &healthStatsCollector{requestsByHour: make(map[int64]int64), connections: make(map[net.Conn]struct{})}
}

func (collector *healthStatsCollector) trackRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !isHealthProbePath(request.URL.Path) {
			collector.recordRequest(time.Now().UTC())
		}
		next.ServeHTTP(writer, request)
	})
}

func (collector *healthStatsCollector) recordRequest(now time.Time) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	hour := now.UTC().Unix() / 3600
	collector.requestsTotal++
	collector.requestsByHour[hour]++
	for bucket := range collector.requestsByHour {
		if bucket < hour-23 {
			delete(collector.requestsByHour, bucket)
		}
	}
}

func (collector *healthStatsCollector) connectionState(connection net.Conn, state http.ConnState) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	switch state {
	case http.StateActive:
		collector.connections[connection] = struct{}{}
	case http.StateIdle, http.StateClosed, http.StateHijacked:
		delete(collector.connections, connection)
	}
}

func (collector *healthStatsCollector) snapshot() healthStats {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	hour := time.Now().UTC().Unix() / 3600
	var recent int64
	for bucket, count := range collector.requestsByHour {
		if bucket >= hour-23 {
			recent += count
		}
	}
	return healthStats{RequestsTotal: collector.requestsTotal, Requests24h: recent, ActiveConns: len(collector.connections)}
}

type persistedHealthStats struct {
	RequestsTotal int64
	Hourly        map[int64]int64
}

func (collector *healthStatsCollector) restore(state persistedHealthStats) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	collector.requestsTotal = max(state.RequestsTotal, 0)
	collector.requestsByHour = make(map[int64]int64, len(state.Hourly))
	currentHour := time.Now().UTC().Unix() / 3600
	for hour, count := range state.Hourly {
		if count > 0 && hour >= currentHour-23 && hour <= currentHour {
			collector.requestsByHour[hour] = count
		}
	}
}

func (collector *healthStatsCollector) persistenceSnapshot() persistedHealthStats {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	hour := time.Now().UTC().Unix() / 3600
	hourly := make(map[int64]int64, len(collector.requestsByHour))
	for bucket, count := range collector.requestsByHour {
		if bucket >= hour-23 && bucket <= hour {
			hourly[bucket] = count
		}
	}
	return persistedHealthStats{RequestsTotal: collector.requestsTotal, Hourly: hourly}
}

func isHealthProbePath(path string) bool {
	if path == "/server/healthz" || path == "/healthz" || path == "/server/metrics" {
		return true
	}
	return strings.HasPrefix(path, "/api/") && (strings.HasSuffix(path, "/healthz") || strings.HasSuffix(path, "/healthz.txt"))
}

func newHealthResponseProvider(settings serverSettings, databaseErr error, startedAt time.Time) func() any {
	response := healthResponse{
		Project: healthProject{
			Name:        stringValueAtPath(settings.values, "branding.title", "casai"),
			Tagline:     stringValueAtPath(settings.values, "branding.tagline", ""),
			Description: stringValueAtPath(settings.values, "branding.description", ""),
		},
		Version:   support.Version,
		GoVersion: runtime.Version(),
		Build:     healthBuild{Commit: support.CommitID, Date: support.BuildDate},
		Mode:      stringValueAtPath(settings.values, "server.mode", "production"),
		Features:  healthFeatures{GeoIP: "active", Cache: healthCache{Fallback: false}},
		Checks:    healthChecks{Cache: "ok", Scheduler: "error"},
	}
	if databaseErr != nil {
		response.Status = "maintenance"
		response.Checks.Database = "error"
		response.Checks.Disk = "error"
		since := startedAt.UTC().Format(time.RFC3339)
		response.Maintenance = &healthMaintenance{
			Reason:  "database_connection",
			Message: "The database is unavailable.",
			Since:   since,
			SelfHealing: healthSelfHealing{
				Enabled: false,
			},
		}
	} else {
		response.Status = "degraded"
		response.Checks.Database = "ok"
		response.Checks.Disk = "ok"
		response.DegradedReasons = []string{"scheduler_unavailable"}
	}
	return func() any {
		current := response
		current.Timestamp = time.Now().UTC()
		current.Uptime = formatHealthUptime(time.Since(startedAt))
		return current
	}
}

func healthStatusCode(value any) int {
	response, ok := value.(healthResponse)
	if !ok {
		return http.StatusOK
	}
	switch response.Status {
	case "unhealthy", "maintenance", "shutting_down":
		return http.StatusServiceUnavailable
	default:
		return http.StatusOK
	}
}

func formatHealthUptime(value time.Duration) string {
	if value < 0 {
		value = 0
	}
	if value < time.Minute {
		return formatHealthUnit(int64(value/time.Second), "s")
	}
	minutes := int64(value / time.Minute)
	days := minutes / 1440
	minutes %= 1440
	hours := minutes / 60
	minutes %= 60
	parts := make([]string, 0, 3)
	if days > 0 {
		parts = append(parts, formatHealthUnit(days, "d"))
	}
	if hours > 0 {
		parts = append(parts, formatHealthUnit(hours, "h"))
	}
	if minutes > 0 {
		parts = append(parts, formatHealthUnit(minutes, "m"))
	}
	return strings.Join(parts, " ")
}

func formatHealthUnit(value int64, unit string) string {
	return strconv.FormatInt(value, 10) + unit
}

func writeJSONString(output *strings.Builder, value string) {
	encoded, _ := json.Marshal(value)
	output.Write(encoded)
}
