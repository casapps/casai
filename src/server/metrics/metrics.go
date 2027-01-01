package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	servercache "github.com/casapps/casai/src/server/cache"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/shirou/gopsutil/v3/cpu"
	"github.com/shirou/gopsutil/v3/disk"
	"github.com/shirou/gopsutil/v3/mem"
)

var (
	uuidPathPattern    = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	securityIDPattern  = regexp.MustCompile(`sec_[0-9a-f]{16}`)
	failureCodePattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)
)

type Options struct {
	Version        string
	Commit         string
	BuildDate      string
	IncludeSystem  bool
	IncludeRuntime bool
	DataDirectory  string
	DatabaseStats  func() (open, inUse int)
	ActiveSessions func() (int, error)
	BusinessCounts func() (users, active, tokens int64, err error)
}

type LokiStatus struct {
	Enabled         bool       `json:"enabled"`
	State           string     `json:"state"`
	QueueDepth      int        `json:"queue_depth"`
	LastSuccessAt   *time.Time `json:"last_success_at"`
	LastFailureCode *string    `json:"last_failure_code"`
}

type AccessEvent struct {
	Time      time.Time
	RemoteIP  string
	Method    string
	Path      string
	Query     string
	Status    int
	Bytes     int
	UserAgent string
	RequestID string
	Latency   time.Duration
}

type Metrics struct {
	registry          *prometheus.Registry
	started           time.Time
	options           Options
	mu                sync.RWMutex
	loki              LokiStatus
	accessLog         func(AccessEvent)
	clientIP          func(*http.Request) string
	lastNumGC         uint32
	lastPauseNs       uint64
	lastSystemCollect time.Time

	appInfo           *prometheus.GaugeVec
	appUptime         prometheus.Gauge
	appStart          prometheus.Gauge
	httpRequests      *prometheus.CounterVec
	httpDuration      *prometheus.HistogramVec
	httpRequest       *prometheus.HistogramVec
	httpResponse      *prometheus.HistogramVec
	httpActive        prometheus.Gauge
	dbQueries         *prometheus.CounterVec
	dbDuration        *prometheus.HistogramVec
	dbOpen            prometheus.Gauge
	dbInUse           prometheus.Gauge
	dbErrors          *prometheus.CounterVec
	dbBusy            prometheus.Counter
	dbWriteWait       prometheus.Histogram
	authAttempts      *prometheus.CounterVec
	authSessions      prometheus.Gauge
	cacheHits         *prometheus.CounterVec
	cacheMisses       *prometheus.CounterVec
	cacheEvictions    *prometheus.CounterVec
	cacheSize         *prometheus.GaugeVec
	cacheBytes        *prometheus.GaugeVec
	schedulerTotal    *prometheus.CounterVec
	schedulerDuration *prometheus.HistogramVec
	schedulerRunning  *prometheus.GaugeVec
	schedulerLastRun  *prometheus.GaugeVec
	systemCPU         prometheus.Gauge
	systemMemoryPct   prometheus.Gauge
	systemMemoryUsed  prometheus.Gauge
	systemMemoryTotal prometheus.Gauge
	systemDiskPct     *prometheus.GaugeVec
	systemDiskUsed    *prometheus.GaugeVec
	systemDiskTotal   *prometheus.GaugeVec
	goRoutines        prometheus.Gauge
	goMemAlloc        prometheus.Gauge
	goMemSys          prometheus.Gauge
	goGCRuns          prometheus.Counter
	goGCPause         prometheus.Counter
	rateRequests      *prometheus.CounterVec
	rateBlocked       *prometheus.CounterVec
	usersTotal        prometheus.Gauge
	usersActive       prometheus.Gauge
	apiTokensActive   prometheus.Gauge
	remoteLogDropped  *prometheus.CounterVec
}

func New(options Options) *Metrics {
	metrics := &Metrics{registry: prometheus.NewRegistry(), started: time.Now(), options: options, loki: LokiStatus{State: "disabled"}}
	metrics.appInfo = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_app_info", Help: "Application build information."}, []string{"version", "commit", "build_date", "go_version"})
	metrics.appUptime = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_app_uptime_seconds", Help: "Application uptime in seconds."})
	metrics.appStart = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_app_start_timestamp", Help: "Unix timestamp when the application started."})
	metrics.httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_http_requests_total", Help: "Total HTTP requests processed."}, []string{"method", "path", "status"})
	metrics.httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "casai_http_request_duration_seconds", Help: "HTTP request duration in seconds.", Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}}, []string{"method", "path"})
	metrics.httpRequest = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "casai_http_request_size_bytes", Help: "HTTP request size in bytes.", Buckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}}, []string{"method", "path"})
	metrics.httpResponse = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "casai_http_response_size_bytes", Help: "HTTP response size in bytes.", Buckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}}, []string{"method", "path"})
	metrics.httpActive = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_http_active_requests", Help: "Number of HTTP requests currently in progress."})
	metrics.dbQueries = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_db_queries_total", Help: "Total database queries."}, []string{"operation", "table"})
	metrics.dbDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "casai_db_query_duration_seconds", Help: "Database query duration in seconds.", Buckets: []float64{.0001, .0005, .001, .005, .01, .05, .1, .5, 1}}, []string{"operation", "table"})
	metrics.dbOpen = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_db_connections_open", Help: "Number of open database connections."})
	metrics.dbInUse = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_db_connections_in_use", Help: "Number of database connections in use."})
	metrics.dbErrors = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_db_errors_total", Help: "Total database errors."}, []string{"operation", "error_type"})
	metrics.dbBusy = prometheus.NewCounter(prometheus.CounterOpts{Name: "casai_db_busy_total", Help: "SQLite writes retried after a busy or locked error."})
	metrics.dbWriteWait = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "casai_db_write_wait_seconds", Help: "Time waiting for the database write handle and file lock.", Buckets: []float64{.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}})
	metrics.authAttempts = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_auth_attempts_total", Help: "Total authentication attempts."}, []string{"method", "status"})
	metrics.authSessions = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_auth_sessions_active", Help: "Number of active authentication sessions."})
	if options.ActiveSessions != nil {
		metrics.authSessions.Set(math.NaN())
	}
	metrics.cacheHits = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_cache_hits_total", Help: "Total cache hits."}, []string{"cache"})
	metrics.cacheMisses = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_cache_misses_total", Help: "Total cache misses."}, []string{"cache"})
	metrics.cacheEvictions = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_cache_evictions_total", Help: "Total cache evictions."}, []string{"cache"})
	metrics.cacheSize = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_cache_size", Help: "Current number of cache items."}, []string{"cache"})
	metrics.cacheBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_cache_bytes", Help: "Current cache size in bytes."}, []string{"cache"})
	metrics.schedulerTotal = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_scheduler_tasks_total", Help: "Total scheduled task executions."}, []string{"task", "status"})
	metrics.schedulerDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "casai_scheduler_task_duration_seconds", Help: "Scheduled task duration in seconds.", Buckets: []float64{.1, .5, 1, 5, 10, 30, 60, 300, 600}}, []string{"task"})
	metrics.schedulerRunning = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_scheduler_tasks_running", Help: "Number of scheduled task instances currently running."}, []string{"task"})
	metrics.schedulerLastRun = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_scheduler_last_run_timestamp", Help: "Unix timestamp of the last scheduled task run."}, []string{"task"})
	metrics.systemCPU = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_system_cpu_usage_percent", Help: "System CPU usage percentage."})
	metrics.systemMemoryPct = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_system_memory_usage_percent", Help: "System memory usage percentage."})
	metrics.systemMemoryUsed = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_system_memory_used_bytes", Help: "System memory used in bytes."})
	metrics.systemMemoryTotal = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_system_memory_total_bytes", Help: "Total system memory in bytes."})
	metrics.systemDiskPct = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_system_disk_usage_percent", Help: "System disk usage percentage."}, []string{"path"})
	metrics.systemDiskUsed = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_system_disk_used_bytes", Help: "System disk used in bytes."}, []string{"path"})
	metrics.systemDiskTotal = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "casai_system_disk_total_bytes", Help: "Total system disk capacity in bytes."}, []string{"path"})
	metrics.goRoutines = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_go_goroutines", Help: "Number of current goroutines."})
	metrics.goMemAlloc = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_go_mem_alloc_bytes", Help: "Bytes allocated and in use on the heap."})
	metrics.goMemSys = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_go_mem_sys_bytes", Help: "Bytes obtained from the system by the Go runtime."})
	metrics.goGCRuns = prometheus.NewCounter(prometheus.CounterOpts{Name: "casai_go_gc_runs_total", Help: "Total Go garbage collection runs."})
	metrics.goGCPause = prometheus.NewCounter(prometheus.CounterOpts{Name: "casai_go_gc_pause_total_seconds", Help: "Total time spent in Go garbage collection pauses."})
	metrics.rateRequests = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_ratelimit_requests_total", Help: "Total rate-limited requests."}, []string{"limit", "status"})
	metrics.rateBlocked = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_ratelimit_blocked_total", Help: "Requests blocked by a rate limiter."}, []string{"limit"})
	metrics.usersTotal = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_users_total", Help: "Total registered users."})
	metrics.usersActive = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_users_active", Help: "Users active in the last 24 hours."})
	metrics.apiTokensActive = prometheus.NewGauge(prometheus.GaugeOpts{Name: "casai_api_tokens_active", Help: "Number of active API tokens."})
	metrics.remoteLogDropped = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "casai_remote_log_dropped_events_total", Help: "Log events dropped because a remote delivery queue was full."}, []string{"sink"})

	collectors := []prometheus.Collector{metrics.appInfo, metrics.appUptime, metrics.appStart, metrics.httpRequests, metrics.httpDuration, metrics.httpRequest, metrics.httpResponse, metrics.httpActive,
		metrics.dbQueries, metrics.dbDuration, metrics.dbOpen, metrics.dbInUse, metrics.dbErrors, metrics.dbBusy, metrics.dbWriteWait, metrics.authAttempts, metrics.authSessions,
		metrics.cacheHits, metrics.cacheMisses, metrics.cacheEvictions, metrics.cacheSize, metrics.cacheBytes, metrics.schedulerTotal, metrics.schedulerDuration, metrics.schedulerRunning, metrics.schedulerLastRun,
		metrics.rateRequests, metrics.rateBlocked, metrics.usersTotal, metrics.usersActive, metrics.apiTokensActive, metrics.remoteLogDropped}
	if options.IncludeSystem {
		collectors = append(collectors, metrics.systemCPU, metrics.systemMemoryPct, metrics.systemMemoryUsed, metrics.systemMemoryTotal, metrics.systemDiskPct, metrics.systemDiskUsed, metrics.systemDiskTotal)
	}
	if options.IncludeRuntime {
		collectors = append(collectors, metrics.goRoutines, metrics.goMemAlloc, metrics.goMemSys, metrics.goGCRuns, metrics.goGCPause)
	}
	for _, collector := range collectors {
		metrics.registry.MustRegister(collector)
	}
	if options.BusinessCounts != nil {
		metrics.usersTotal.Set(math.NaN())
		metrics.usersActive.Set(math.NaN())
		metrics.apiTokensActive.Set(math.NaN())
	}
	metrics.appInfo.WithLabelValues(options.Version, options.Commit, options.BuildDate, runtime.Version()).Set(1)
	metrics.appStart.Set(float64(metrics.started.Unix()))
	for _, operation := range []string{"select", "insert", "update", "delete"} {
		metrics.dbQueries.WithLabelValues(operation, "unknown")
		metrics.dbDuration.WithLabelValues(operation, "unknown")
		for _, errorType := range []string{"connection", "timeout", "constraint", "duplicate", "other"} {
			metrics.dbErrors.WithLabelValues(operation, errorType)
		}
	}
	for _, method := range []string{"password", "api_token", "operator", "metrics", "bearer", "other"} {
		for _, status := range []string{"success", "failure"} {
			metrics.authAttempts.WithLabelValues(method, status)
		}
	}
	for _, name := range []string{"items", "config", "rate_limit", "sessions", "users", "api", "other"} {
		metrics.cacheHits.WithLabelValues(name)
		metrics.cacheMisses.WithLabelValues(name)
		metrics.cacheEvictions.WithLabelValues(name)
		metrics.cacheSize.WithLabelValues(name)
		metrics.cacheBytes.WithLabelValues(name)
	}
	metrics.schedulerTotal.WithLabelValues("other", "success")
	metrics.schedulerTotal.WithLabelValues("other", "error")
	metrics.schedulerDuration.WithLabelValues("other")
	metrics.schedulerRunning.WithLabelValues("other")
	metrics.schedulerLastRun.WithLabelValues("other")
	for _, limit := range []string{"global", "per_ip", "per_user", "per_endpoint"} {
		metrics.rateRequests.WithLabelValues(limit, "allowed")
		metrics.rateRequests.WithLabelValues(limit, "limited")
		metrics.rateBlocked.WithLabelValues(limit)
	}
	return metrics
}

func (metrics *Metrics) PrometheusHandler() http.Handler {
	return promhttp.HandlerFor(metrics, promhttp.HandlerOpts{EnableOpenMetrics: false})
}

func (metrics *Metrics) Gather() ([]*dto.MetricFamily, error) {
	metrics.appUptime.Set(time.Since(metrics.started).Seconds())
	if metrics.options.DatabaseStats != nil {
		open, inUse := metrics.options.DatabaseStats()
		metrics.dbOpen.Set(float64(max(open, 0)))
		metrics.dbInUse.Set(float64(max(inUse, 0)))
	}
	if metrics.options.ActiveSessions != nil {
		if count, err := metrics.options.ActiveSessions(); err == nil {
			metrics.authSessions.Set(float64(max(count, 0)))
		}
	}
	if metrics.options.BusinessCounts != nil {
		if users, active, tokens, err := metrics.options.BusinessCounts(); err == nil {
			metrics.SetBusinessCounts(users, active, tokens)
		}
	}
	if metrics.options.IncludeSystem {
		metrics.collectSystem()
	}
	if metrics.options.IncludeRuntime {
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		metrics.goRoutines.Set(float64(runtime.NumGoroutine()))
		metrics.goMemAlloc.Set(float64(memory.HeapAlloc))
		metrics.goMemSys.Set(float64(memory.Sys))
		metrics.mu.Lock()
		if memory.NumGC >= metrics.lastNumGC {
			metrics.goGCRuns.Add(float64(memory.NumGC - metrics.lastNumGC))
		}
		if memory.PauseTotalNs >= metrics.lastPauseNs {
			metrics.goGCPause.Add(float64(memory.PauseTotalNs-metrics.lastPauseNs) / float64(time.Second))
		}
		metrics.lastNumGC = memory.NumGC
		metrics.lastPauseNs = memory.PauseTotalNs
		metrics.mu.Unlock()
	}
	return metrics.registry.Gather()
}

func (metrics *Metrics) collectSystem() {
	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	if time.Since(metrics.lastSystemCollect) < 10*time.Second {
		return
	}
	metrics.lastSystemCollect = time.Now()
	if values, err := cpu.Percent(0, false); err == nil && len(values) > 0 {
		metrics.systemCPU.Set(values[0])
	}
	if memory, err := mem.VirtualMemory(); err == nil {
		metrics.systemMemoryPct.Set(memory.UsedPercent)
		metrics.systemMemoryUsed.Set(float64(memory.Used))
		metrics.systemMemoryTotal.Set(float64(memory.Total))
	}
	if metrics.options.DataDirectory != "" {
		if usage, err := disk.Usage(metrics.options.DataDirectory); err == nil {
			metrics.systemDiskPct.WithLabelValues(metrics.options.DataDirectory).Set(usage.UsedPercent)
			metrics.systemDiskUsed.WithLabelValues(metrics.options.DataDirectory).Set(float64(usage.Used))
			metrics.systemDiskTotal.WithLabelValues(metrics.options.DataDirectory).Set(float64(usage.Total))
		}
	}
}

func (metrics *Metrics) SetDatabaseConnections(open, inUse int) {
	metrics.dbOpen.Set(float64(max(open, 0)))
	metrics.dbInUse.Set(float64(max(inUse, 0)))
}

func (metrics *Metrics) RecordDatabase(operation, table string, duration time.Duration, err error) {
	operation = normalizeOperation(operation)
	table = normalizeTable(table)
	metrics.dbQueries.WithLabelValues(operation, table).Inc()
	metrics.dbDuration.WithLabelValues(operation, table).Observe(max(duration.Seconds(), 0))
	if err != nil {
		metrics.dbErrors.WithLabelValues(operation, classifyDatabaseError(err)).Inc()
	}
}

func (metrics *Metrics) RecordSQL(query string, duration time.Duration, err error) {
	operation, table := sqlLabels(query)
	metrics.RecordDatabase(operation, table, duration, err)
}

func (metrics *Metrics) RecordDatabaseBusy() { metrics.dbBusy.Inc() }

func (metrics *Metrics) RecordDatabaseError() {
	metrics.dbErrors.WithLabelValues("update", "other").Inc()
}

func (metrics *Metrics) ObserveDatabaseWriteWait(duration time.Duration) {
	metrics.dbWriteWait.Observe(max(duration.Seconds(), 0))
}

func (metrics *Metrics) RecordAuthentication(method, status string) {
	if method != "password" && method != "api_token" && method != "operator" && method != "metrics" && method != "bearer" {
		method = "other"
	}
	if status != "success" && status != "failure" {
		status = "failure"
	}
	metrics.authAttempts.WithLabelValues(method, status).Inc()
}

func (metrics *Metrics) InstrumentCache(inner servercache.Store, name string) servercache.Store {
	if inner == nil {
		return nil
	}
	return &instrumentedCache{inner: inner, metrics: metrics, name: normalizeCacheName(name)}
}

type instrumentedCache struct {
	inner         servercache.Store
	metrics       *Metrics
	name          string
	mu            sync.Mutex
	lastEvictions uint64
}

func (cache *instrumentedCache) Get(ctx context.Context, key string) ([]byte, error) {
	value, err := cache.inner.Get(ctx, key)
	if cache.metrics != nil && (err == nil || errors.Is(err, servercache.ErrMiss)) {
		if err == nil {
			cache.metrics.cacheHits.WithLabelValues(cache.name).Inc()
		} else {
			cache.metrics.cacheMisses.WithLabelValues(cache.name).Inc()
		}
		cache.updateSize()
	}
	return value, err
}

func (cache *instrumentedCache) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	err := cache.inner.Set(ctx, key, value, ttl)
	if err == nil {
		cache.updateSize()
	}
	return err
}

func (cache *instrumentedCache) Delete(ctx context.Context, key string) error {
	err := cache.inner.Delete(ctx, key)
	if err == nil {
		cache.updateSize()
	}
	return err
}

func (cache *instrumentedCache) Ping(ctx context.Context) error { return cache.inner.Ping(ctx) }
func (cache *instrumentedCache) Close() error                   { return cache.inner.Close() }

func (cache *instrumentedCache) UsingFallback() bool {
	fallbackState, ok := cache.inner.(interface{ UsingFallback() bool })
	return ok && fallbackState.UsingFallback()
}

func (cache *instrumentedCache) Increment(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	counter, ok := cache.inner.(servercache.CounterStore)
	if !ok {
		return 0, errors.New("cache counter is unavailable")
	}
	return counter.Increment(ctx, key, ttl)
}

func (cache *instrumentedCache) updateSize() {
	if cache.metrics == nil {
		return
	}
	stats, ok := cache.inner.(interface{ Stats() (int64, int64) })
	if !ok {
		return
	}
	items, bytes := stats.Stats()
	cache.metrics.cacheSize.WithLabelValues(cache.name).Set(float64(max(items, 0)))
	cache.metrics.cacheBytes.WithLabelValues(cache.name).Set(float64(max(bytes, 0)))
	if evictions, ok := cache.inner.(interface{ Evictions() uint64 }); ok {
		current := evictions.Evictions()
		cache.mu.Lock()
		if current > cache.lastEvictions {
			cache.metrics.cacheEvictions.WithLabelValues(cache.name).Add(float64(current - cache.lastEvictions))
		}
		cache.lastEvictions = current
		cache.mu.Unlock()
	}
}

func (metrics *Metrics) WrapScheduler(task string, handler func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		started := time.Now()
		metrics.RecordSchedulerStart(task)
		var resultErr error
		defer func() {
			if recovered := recover(); recovered != nil {
				metrics.RecordSchedulerEnd(task, time.Since(started), errors.New("scheduled task panicked"))
				panic(recovered)
			}
			metrics.RecordSchedulerEnd(task, time.Since(started), resultErr)
		}()
		resultErr = handler(ctx)
		return resultErr
	}
}

func (metrics *Metrics) RecordCache(name string, hit, eviction bool, size, bytes int64) {
	name = normalizeCacheName(name)
	if hit {
		metrics.cacheHits.WithLabelValues(name).Inc()
	} else {
		metrics.cacheMisses.WithLabelValues(name).Inc()
	}
	if eviction {
		metrics.cacheEvictions.WithLabelValues(name).Inc()
	}
	metrics.cacheSize.WithLabelValues(name).Set(float64(max(size, 0)))
	metrics.cacheBytes.WithLabelValues(name).Set(float64(max(bytes, 0)))
}

func (metrics *Metrics) RecordSchedulerStart(task string) {
	task = normalizeTask(task)
	metrics.schedulerRunning.WithLabelValues(task).Inc()
}

func (metrics *Metrics) RecordSchedulerEnd(task string, duration time.Duration, err error) {
	task = normalizeTask(task)
	metrics.schedulerRunning.WithLabelValues(task).Dec()
	metrics.schedulerDuration.WithLabelValues(task).Observe(max(duration.Seconds(), 0))
	metrics.schedulerLastRun.WithLabelValues(task).SetToCurrentTime()
	status := "success"
	if err != nil {
		status = "error"
	}
	metrics.schedulerTotal.WithLabelValues(task, status).Inc()
}

func (metrics *Metrics) RecordRateLimit(limit string, blocked bool) {
	if limit != "global" && limit != "per_ip" && limit != "per_user" && limit != "per_endpoint" {
		limit = "global"
	}
	status := "allowed"
	if blocked {
		status = "limited"
		metrics.rateBlocked.WithLabelValues(limit).Inc()
	}
	metrics.rateRequests.WithLabelValues(limit, status).Inc()
}

func (metrics *Metrics) SetBusinessCounts(users, active, tokens int64) {
	metrics.usersTotal.Set(float64(max(users, 0)))
	metrics.usersActive.Set(float64(max(active, 0)))
	metrics.apiTokensActive.Set(float64(max(tokens, 0)))
}

func normalizeOperation(operation string) string {
	switch strings.ToLower(operation) {
	case "select", "insert", "update", "delete":
		return strings.ToLower(operation)
	default:
		return "select"
	}
}

func normalizeTable(table string) string {
	table = strings.ToLower(strings.Trim(table, "`\"[]"))
	if table == "" {
		return "unknown"
	}
	for _, character := range table {
		if character != '_' && (character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return "unknown"
		}
	}
	return table
}

func classifyDatabaseError(err error) string {
	if err == nil {
		return "other"
	}
	message := strings.ToLower(err.Error())
	switch {
	case strings.Contains(message, "timeout"), strings.Contains(message, "deadline exceeded"):
		return "timeout"
	case strings.Contains(message, "unique constraint"), strings.Contains(message, "already exists"):
		return "duplicate"
	case strings.Contains(message, "constraint"):
		return "constraint"
	case strings.Contains(message, "connection"), strings.Contains(message, "database is closed"):
		return "connection"
	default:
		return "other"
	}
}

func sqlLabels(query string) (operation, table string) {
	fields := strings.Fields(strings.ToLower(query))
	if len(fields) == 0 {
		return "select", "unknown"
	}
	operation = fields[0]
	if operation == "replace" {
		operation = "insert"
	}
	if operation != "select" && operation != "insert" && operation != "update" && operation != "delete" {
		return "select", "unknown"
	}
	for index, field := range fields {
		if (operation == "select" || operation == "delete") && field == "from" && index+1 < len(fields) {
			table = fields[index+1]
			break
		}
		if operation == "insert" && field == "into" && index+1 < len(fields) {
			table = fields[index+1]
			break
		}
		if operation == "update" && index == 0 && len(fields) > 1 {
			table = fields[1]
			break
		}
	}
	table = strings.Trim(table, "`\"[]();,")
	if dot := strings.LastIndexByte(table, '.'); dot >= 0 {
		table = table[dot+1:]
	}
	return normalizeOperation(operation), normalizeTable(table)
}

func normalizeCacheName(name string) string {
	switch name {
	case "items", "config", "rate_limit", "sessions", "users", "api":
		return name
	default:
		return "other"
	}
}

func normalizeTask(task string) string {
	if len(task) == 0 || len(task) > 64 {
		return "other"
	}
	for _, character := range task {
		if character != '_' && character != '-' && (character < 'a' || character > 'z') && (character < '0' || character > '9') {
			return "other"
		}
	}
	return task
}

func (metrics *Metrics) PrometheusMetrics() *prometheus.Registry { return metrics.registry }

func (metrics *Metrics) SetLokiStatus(status LokiStatus) {
	if status.QueueDepth < 0 {
		status.QueueDepth = 0
	}
	if status.State != "disabled" && status.State != "idle" && status.State != "sending" && status.State != "error" {
		status.State = "error"
	}
	if status.LastSuccessAt != nil {
		value := status.LastSuccessAt.UTC().Truncate(time.Second)
		status.LastSuccessAt = &value
	}
	if status.LastFailureCode != nil && !failureCodePattern.MatchString(*status.LastFailureCode) {
		status.LastFailureCode = nil
	}
	metrics.mu.Lock()
	metrics.loki = status
	metrics.mu.Unlock()
}

func (metrics *Metrics) SetAccessLogger(log func(AccessEvent)) {
	metrics.mu.Lock()
	metrics.accessLog = log
	metrics.mu.Unlock()
}

func (metrics *Metrics) SetClientIPResolver(resolve func(*http.Request) string) {
	metrics.mu.Lock()
	metrics.clientIP = resolve
	metrics.mu.Unlock()
}

func (metrics *Metrics) RecordLokiDropped() { metrics.RecordRemoteLogDropped("loki") }

func (metrics *Metrics) RecordRemoteLogDropped(sink string) {
	if sink != "loki" && sink != "syslog" {
		sink = "other"
	}
	metrics.remoteLogDropped.WithLabelValues(sink).Inc()
}

func (metrics *Metrics) LokiStatusHandler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			writer.Header().Set("Allow", "GET, HEAD")
			http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		metrics.mu.RLock()
		status := metrics.loki
		metrics.mu.RUnlock()
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		if request.Method != http.MethodHead {
			_ = json.NewEncoder(writer).Encode(status)
		}
	})
}

func (metrics *Metrics) GrafanaHandler() http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet && request.Method != http.MethodHead {
			writer.Header().Set("Allow", "GET, HEAD")
			http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.Header().Set("Cache-Control", "no-store")
		if request.Method != http.MethodHead {
			_ = json.NewEncoder(writer).Encode(grafanaDashboard())
		}
	})
}

func (metrics *Metrics) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		started := time.Now()
		method := normalizeMethod(request.Method)
		path := NormalizePath(request.URL.Path)
		if request.ContentLength > 0 {
			metrics.httpRequest.WithLabelValues(method, path).Observe(float64(request.ContentLength))
		}
		metrics.httpActive.Inc()
		defer metrics.httpActive.Dec()
		measured := &responseWriter{ResponseWriter: writer, status: http.StatusOK}
		next.ServeHTTP(measured, request)
		metrics.httpRequests.WithLabelValues(method, path, strconv.Itoa(measured.status)).Inc()
		latency := time.Since(started)
		metrics.httpDuration.WithLabelValues(method, path).Observe(latency.Seconds())
		metrics.httpResponse.WithLabelValues(method, path).Observe(float64(measured.size))
		metrics.mu.RLock()
		accessLog := metrics.accessLog
		clientIP := metrics.clientIP
		metrics.mu.RUnlock()
		if accessLog != nil {
			remoteIP, _, _ := net.SplitHostPort(request.RemoteAddr)
			if clientIP != nil {
				remoteIP = clientIP(request)
			}
			accessLog(AccessEvent{Time: time.Now().UTC(), RemoteIP: remoteIP, Method: request.Method, Path: request.URL.Path, Query: request.URL.RawQuery, Status: measured.status, Bytes: measured.size, UserAgent: request.UserAgent(), RequestID: measured.Header().Get("X-Request-ID"), Latency: latency})
		}
	})
}

func NormalizePath(path string) string {
	path = uuidPathPattern.ReplaceAllString(path, ":id")
	path = securityIDPattern.ReplaceAllString(path, ":id")
	segments := strings.Split(path, "/")
	for index, segment := range segments {
		if segment != "" && allDigits(segment) {
			segments[index] = ":id"
		}
	}
	return strings.Join(segments, "/")
}

func allDigits(value string) bool {
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return value != ""
}

func normalizeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, http.MethodHead:
		return method
	default:
		return "OTHER"
	}
}

type responseWriter struct {
	http.ResponseWriter
	status        int
	size          int
	statusWritten bool
}

func (writer *responseWriter) WriteHeader(status int) {
	if writer.statusWritten || status < 100 || status >= 600 {
		return
	}
	writer.statusWritten = true
	writer.status = status
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *responseWriter) Write(data []byte) (int, error) {
	if !writer.statusWritten {
		writer.WriteHeader(http.StatusOK)
	}
	count, err := writer.ResponseWriter.Write(data)
	writer.size += count
	return count, err
}

func (writer *responseWriter) Unwrap() http.ResponseWriter { return writer.ResponseWriter }

func grafanaDashboard() map[string]any {
	panels := make([]map[string]any, 0, 41)
	for index, item := range []struct{ title, metric, kind string }{
		{"Application info", "casai_app_info", "stat"},
		{"Application uptime", "casai_app_uptime_seconds", "timeseries"},
		{"Application start", "casai_app_start_timestamp", "stat"},
		{"HTTP requests", "rate(casai_http_requests_total[5m])", "timeseries"},
		{"HTTP latency p95", "histogram_quantile(0.95, sum by (le) (rate(casai_http_request_duration_seconds_bucket[5m])))", "timeseries"},
		{"HTTP request bytes", "sum(rate(casai_http_request_size_bytes_sum[5m]))", "timeseries"},
		{"HTTP response bytes", "sum(rate(casai_http_response_size_bytes_sum[5m]))", "timeseries"},
		{"HTTP active requests", "casai_http_active_requests", "timeseries"},
		{"Database queries", "rate(casai_db_queries_total[5m])", "timeseries"},
		{"Database query latency p95", "histogram_quantile(0.95, sum by (le) (rate(casai_db_query_duration_seconds_bucket[5m])))", "timeseries"},
		{"Database connections open", "casai_db_connections_open", "timeseries"},
		{"Database connections in use", "casai_db_connections_in_use", "timeseries"},
		{"Database errors", "rate(casai_db_errors_total[5m])", "timeseries"},
		{"Database busy retries", "rate(casai_db_busy_total[5m])", "timeseries"},
		{"Database write wait p95", "histogram_quantile(0.95, rate(casai_db_write_wait_seconds_bucket[5m]))", "timeseries"},
		{"Authentication attempts", "rate(casai_auth_attempts_total[5m])", "timeseries"},
		{"Active authentication sessions", "casai_auth_sessions_active", "stat"},
		{"Cache hits", "rate(casai_cache_hits_total[5m])", "timeseries"},
		{"Cache misses", "rate(casai_cache_misses_total[5m])", "timeseries"},
		{"Cache evictions", "rate(casai_cache_evictions_total[5m])", "timeseries"},
		{"Cache items", "casai_cache_size", "timeseries"},
		{"Cache bytes", "casai_cache_bytes", "timeseries"},
		{"Scheduler runs", "rate(casai_scheduler_tasks_total[5m])", "timeseries"},
		{"Scheduler duration p95", "histogram_quantile(0.95, sum by (le) (rate(casai_scheduler_task_duration_seconds_bucket[5m])))", "timeseries"},
		{"Scheduler tasks running", "casai_scheduler_tasks_running", "timeseries"},
		{"Scheduler last run", "casai_scheduler_last_run_timestamp", "timeseries"},
		{"System CPU", "casai_system_cpu_usage_percent", "gauge"},
		{"System memory usage", "casai_system_memory_usage_percent", "gauge"},
		{"System memory used", "casai_system_memory_used_bytes", "timeseries"},
		{"System memory total", "casai_system_memory_total_bytes", "timeseries"},
		{"System disk usage", "casai_system_disk_usage_percent", "timeseries"},
		{"System disk used", "casai_system_disk_used_bytes", "timeseries"},
		{"System disk total", "casai_system_disk_total_bytes", "timeseries"},
		{"Go goroutines", "casai_go_goroutines", "timeseries"},
		{"Go allocated memory", "casai_go_mem_alloc_bytes", "timeseries"},
		{"Go system memory", "casai_go_mem_sys_bytes", "timeseries"},
		{"Go GC runs", "rate(casai_go_gc_runs_total[5m])", "timeseries"},
		{"Go GC pause time", "rate(casai_go_gc_pause_total_seconds[5m])", "timeseries"},
		{"Rate limit requests", "rate(casai_ratelimit_requests_total[5m])", "timeseries"},
		{"Rate limit blocked", "rate(casai_ratelimit_blocked_total[5m])", "timeseries"},
		{"Users", "casai_users_total", "stat"},
		{"Active users", "casai_users_active", "stat"},
		{"Active API tokens", "casai_api_tokens_active", "stat"},
		{"Remote log drops", "rate(casai_remote_log_dropped_events_total[5m])", "timeseries"},
	} {
		panels = append(panels, map[string]any{"id": index + 1, "title": item.title, "type": item.kind, "datasource": map[string]any{"type": "prometheus", "uid": "${datasource}"}, "targets": []any{map[string]any{"expr": item.metric, "refId": "A"}}, "gridPos": map[string]int{"h": 8, "w": 12, "x": (index % 2) * 12, "y": (index / 2) * 8}})
	}
	return map[string]any{"title": "casai", "uid": "casai-overview", "schemaVersion": 42, "version": 1, "panels": panels, "templating": map[string]any{"list": []any{map[string]any{"name": "datasource", "type": "datasource", "query": "prometheus", "current": map[string]any{"text": "Prometheus", "value": "${DS_PROMETHEUS}"}}}}}
}
