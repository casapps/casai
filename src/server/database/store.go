package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	servermetrics "github.com/casapps/casai/src/server/metrics"
	"github.com/tursodatabase/libsql-client-go/libsql"
)

const (
	defaultMaxOpen  = 25
	defaultMaxIdle  = 5
	writeTimeout    = 10 * time.Second
	maxWriteTimeout = 5 * time.Minute
	remoteTimeout   = 30 * time.Second
	readTimeout     = 5 * time.Second
)

var ErrDatabaseSync = errors.New("database mirror synchronization is in progress")

// Config selects the database driver and its connection pool.
type Config struct {
	Driver              string
	URL                 string
	Token               string
	Path                string
	MirrorPath          string
	MirrorMaxAge        time.Duration
	MirrorSyncInterval  time.Duration
	MirrorEncryptionKey []byte
	metricsRef          *metricsRef
	MaxOpen             int
	MaxIdle             int
	MaxLifetime         time.Duration
	MaxIdleTime         time.Duration
}

// ReadQuerier exposes only parameterized read operations.
type ReadQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) ReadRow
}

type ReadRow interface{ Scan(...any) error }

// Store owns the database handles and applies the SQLite single-writer rules.
type Store struct {
	mu                    sync.Mutex
	writeDB               *sql.DB
	readDB                *sql.DB
	mirrorWriteDB         *sql.DB
	mirrorReadDB          *sql.DB
	mirrorPath            string
	mirrorMaxAge          time.Duration
	mirrorSyncInterval    time.Duration
	mirrorEncryptionKey   []byte
	mirrorState           string
	mirrorDirty           bool
	mirrorSyncing         bool
	degradedSince         time.Time
	lastOutage            time.Duration
	lastReplayed          int
	lastConflicts         int
	recoveryPending       bool
	driver                string
	path                  string
	namespace             string
	metrics               *servermetrics.Metrics
	metricsRef            *metricsRef
	config                *Config
	closed                bool
	writeFailure          func(error)
	mirrorDegradedHandler func(context.Context, error)
	auditMu               sync.Mutex
	auditSink             func(AuditEntry) (string, error)
	auditSeen             map[int64]struct{}
}

// Open creates a pooled database store. SQLite requires an absolute local path;
// libsql requires a remote URL and receives its token separately.
func Open(ctx context.Context, cfg Config) (*Store, error) {
	return openStore(ctx, cfg, "server")
}

// OpenUserStore opens the SQLite user database or the remote usr_ namespace.
func OpenUserStore(ctx context.Context, cfg Config) (*Store, error) {
	return openStore(ctx, cfg, "user")
}

// OpenRecovering returns a store handle even when its initial connection fails.
// Operations retry opening the same configured database and apply its schema.
func OpenRecovering(ctx context.Context, cfg Config) (*Store, error) {
	return openRecovering(ctx, cfg, "server")
}

// OpenUserStoreRecovering returns a reconnectable handle for users.db.
func OpenUserStoreRecovering(ctx context.Context, cfg Config) (*Store, error) {
	return openRecovering(ctx, cfg, "user")
}

func openRecovering(ctx context.Context, cfg Config, namespace string) (*Store, error) {
	driver, err := normalizeDriver(cfg.Driver)
	if err != nil {
		return nil, err
	}
	cfg.Driver = driver
	if cfg.metricsRef == nil {
		cfg.metricsRef = &metricsRef{}
	}
	if driver == "libsql" && cfg.MirrorPath == "" && cfg.Path != "" {
		cfg.MirrorPath = filepath.Join(filepath.Dir(cfg.Path), "cache.db")
	}
	if cfg.MirrorMaxAge <= 0 {
		cfg.MirrorMaxAge = time.Hour
	}
	if cfg.MirrorSyncInterval <= 0 {
		cfg.MirrorSyncInterval = 30 * time.Second
	}
	store := &Store{driver: driver, namespace: namespace, config: &cfg, mirrorPath: cfg.MirrorPath, mirrorMaxAge: cfg.MirrorMaxAge, mirrorSyncInterval: cfg.MirrorSyncInterval, mirrorEncryptionKey: append([]byte(nil), cfg.MirrorEncryptionKey...), metricsRef: cfg.metricsRef}
	if driver == "sqlite" {
		path, pathErr := sqlitePath(cfg)
		if pathErr != nil {
			return store, pathErr
		}
		store.path = path
	}
	if err := store.reconnect(ctx); err != nil {
		if driver != "libsql" || !isConnectionFailure(err) {
			return store, err
		}
		if mirrorErr := store.openMirror(ctx); mirrorErr != nil {
			return store, errors.Join(err, mirrorErr)
		}
		if !store.mirrorIsReady(ctx) || store.isMirrorDirty() {
			return store, err
		}
		store.mu.Lock()
		store.mirrorState = "degraded"
		if store.degradedSince.IsZero() {
			store.degradedSince = time.Now().UTC()
			_, _ = store.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_state SET degraded_since = ? WHERE id = 1", store.degradedSince.Format(time.RFC3339Nano))
		}
		store.mu.Unlock()
	}
	return store, nil
}

// EnsureAvailable retries connection and idempotent schema initialization.
func (s *Store) EnsureAvailable(ctx context.Context) error {
	if s == nil {
		return errors.New("database unavailable")
	}
	return s.ensureConnected(ctx)
}

func (s *Store) reconnect(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("database store is closed")
	}
	if s.writeDB != nil && s.readDB != nil {
		return nil
	}
	if s.config == nil {
		return errors.New("database reconnect configuration is unavailable")
	}
	backend, err := openStore(ctx, *s.config, s.namespace)
	if err != nil {
		return err
	}
	s.writeDB = backend.writeDB
	s.readDB = backend.readDB
	s.mirrorWriteDB = backend.mirrorWriteDB
	s.mirrorReadDB = backend.mirrorReadDB
	s.mirrorState = backend.mirrorState
	s.mirrorDirty = backend.mirrorDirty
	s.mirrorMaxAge = backend.mirrorMaxAge
	s.mirrorSyncInterval = backend.mirrorSyncInterval
	s.mirrorEncryptionKey = append([]byte(nil), backend.mirrorEncryptionKey...)
	s.degradedSince = backend.degradedSince
	s.lastOutage = backend.lastOutage
	s.lastReplayed = backend.lastReplayed
	s.lastConflicts = backend.lastConflicts
	s.recoveryPending = backend.recoveryPending
	s.path = backend.path
	backend.writeDB = nil
	backend.readDB = nil
	backend.mirrorWriteDB = nil
	backend.mirrorReadDB = nil
	return nil
}

func (s *Store) ensureConnected(ctx context.Context) error {
	if s == nil {
		return errors.New("database unavailable")
	}
	return s.reconnect(ctx)
}

func openStore(ctx context.Context, cfg Config, namespace string) (*Store, error) {
	driver, err := normalizeDriver(cfg.Driver)
	if err != nil {
		return nil, err
	}
	cfg.Driver = driver
	if cfg.metricsRef == nil {
		cfg.metricsRef = &metricsRef{}
	}
	maxOpen := cfg.MaxOpen
	if maxOpen <= 0 {
		maxOpen = defaultMaxOpen
	}
	maxIdle := cfg.MaxIdle
	if maxIdle <= 0 {
		maxIdle = defaultMaxIdle
	}
	if maxIdle > maxOpen {
		maxIdle = maxOpen
	}

	if driver == "libsql" {
		if cfg.MirrorPath == "" && cfg.Path != "" {
			cfg.MirrorPath = filepath.Join(filepath.Dir(cfg.Path), "cache.db")
		}
		if cfg.MirrorMaxAge <= 0 {
			cfg.MirrorMaxAge = time.Hour
		}
		if cfg.MirrorSyncInterval <= 0 {
			cfg.MirrorSyncInterval = 30 * time.Second
		}
		if cfg.URL == "" {
			return nil, errors.New("libsql driver requires a remote url")
		}
		connector, err := newLibSQLConnector(cfg.URL, cfg.Token)
		if err != nil {
			return nil, err
		}
		db := sql.OpenDB(instrumentConnector{base: connector, metrics: cfg.metricsRef})
		configurePool(db, maxOpen, maxIdle, cfg.MaxLifetime, cfg.MaxIdleTime)
		if err := ping(ctx, db); err != nil {
			_ = db.Close()
			return nil, err
		}
		store := &Store{writeDB: db, readDB: db, driver: driver, namespace: namespace, mirrorPath: cfg.MirrorPath, mirrorMaxAge: cfg.MirrorMaxAge, mirrorSyncInterval: cfg.MirrorSyncInterval, mirrorEncryptionKey: append([]byte(nil), cfg.MirrorEncryptionKey...), config: &cfg, metricsRef: cfg.metricsRef}
		if err := store.EnsureSchema(ctx); err != nil {
			_ = store.Close()
			return nil, err
		}
		if err := store.openMirror(ctx); err != nil {
			_ = store.Close()
			return nil, err
		}
		if err := store.syncMirrorFull(ctx); err != nil {
			_ = store.Close()
			return nil, fmt.Errorf("initial remote database mirror sync: %w", err)
		}
		return store, nil
	}

	path, err := sqlitePath(cfg)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("secure database directory: %w", err)
	}
	base := sqliteDSN(path)
	writeDB, err := openInstrumentedSQLite(base+"&_txlock=immediate", cfg.metricsRef)
	if err != nil {
		return nil, fmt.Errorf("open sqlite write pool: %w", err)
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	writeDB.SetConnMaxLifetime(0)
	readDB, err := openInstrumentedSQLite(base+"&_pragma=query_only(1)", cfg.metricsRef)
	if err != nil {
		_ = writeDB.Close()
		return nil, fmt.Errorf("open sqlite read pool: %w", err)
	}
	readDB.SetMaxOpenConns(maxOpen)
	readDB.SetMaxIdleConns(maxIdle)
	readDB.SetConnMaxLifetime(cfg.MaxLifetime)
	readDB.SetConnMaxIdleTime(cfg.MaxIdleTime)

	store := &Store{writeDB: writeDB, readDB: readDB, driver: driver, path: path, namespace: namespace, metricsRef: cfg.metricsRef}
	if err := ping(ctx, writeDB); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := checkWAL(ctx, writeDB, path); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := ping(ctx, readDB); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := store.EnsureSchema(ctx); err != nil {
		_ = store.Close()
		return nil, err
	}
	return store, nil
}

func newLibSQLConnector(rawURL, token string) (driver.Connector, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil {
		return nil, errors.New("libsql driver requires a valid remote url")
	}
	if parsed.Scheme != "libsql" && parsed.Scheme != "https" && parsed.Scheme != "http" {
		return nil, errors.New("libsql url scheme must be libsql, https, or http")
	}
	for key := range parsed.Query() {
		switch strings.ToLower(key) {
		case "auth_token", "authtoken", "jwt", "tls":
			return nil, errors.New("libsql credentials and tls options must not be included in the url")
		}
	}
	options := make([]libsql.Option, 0, 1)
	if token != "" {
		options = append(options, libsql.WithAuthToken(token))
	}
	return libsql.NewConnector(rawURL, options...)
}

func normalizeDriver(driver string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(driver)) {
	case "", "sqlite", "sqlite2", "sqlite3":
		return "sqlite", nil
	case "libsql", "turso":
		return "libsql", nil
	default:
		return "", fmt.Errorf("unsupported database driver %q", driver)
	}
}

func sqlitePath(cfg Config) (string, error) {
	path := cfg.Path
	if cfg.URL != "" {
		parsed, err := url.Parse(cfg.URL)
		if err != nil {
			return "", fmt.Errorf("parse sqlite url: %w", err)
		}
		if parsed.Scheme == "" && filepath.IsAbs(cfg.URL) {
			path = cfg.URL
		} else if parsed.Scheme != "file" || parsed.Host != "" && parsed.Host != "localhost" {
			return "", errors.New("sqlite url must be a local file url")
		} else {
			path = parsed.Path
			if path == "" {
				path = parsed.Opaque
			}
		}
	}
	if path == "" {
		return "", errors.New("sqlite database path is required")
	}
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve sqlite path: %w", err)
	}
	return path, nil
}

func sqliteDSN(path string) string {
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String() + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
}

func configurePool(db *sql.DB, maxOpen, maxIdle int, maxLifetime, maxIdleTime time.Duration) {
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxIdle)
	db.SetConnMaxLifetime(maxLifetime)
	db.SetConnMaxIdleTime(maxIdleTime)
}

func ping(parent context.Context, db *sql.DB) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("database ping failed: %w", err)
	}
	return nil
}

func checkWAL(ctx context.Context, db *sql.DB, path string) error {
	queryCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	var mode string
	if err := db.QueryRowContext(queryCtx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return fmt.Errorf("read sqlite journal mode for %s: %w", path, err)
	}
	if !strings.EqualFold(mode, "wal") {
		return fmt.Errorf("sqlite WAL mode unavailable for %s (journal mode %q)", path, mode)
	}
	return nil
}

// Read bounds a read callback and never exposes the underlying pool.
func (s *Store) Read(ctx context.Context, fn func(ReadQuerier) error) error {
	if fn == nil {
		return errors.New("database read callback is nil")
	}
	if err := s.ensureConnected(ctx); err != nil {
		if s.driver != "libsql" || !s.mirrorIsReady(ctx) {
			return err
		}
		if s.isMirrorDirty() {
			return err
		}
		s.switchToMirror(ctx, err)
	}
	if s.driver == "libsql" {
		if s.isDegraded() {
			return s.readFrom(ctx, s.mirrorReadDB, fn)
		}
		if !s.isMirrorDirty() && s.mirrorReadDB != nil && s.mirrorIsFresh(ctx) {
			if err := s.readFrom(ctx, s.mirrorReadDB, fn); err == nil {
				return nil
			} else if !isConnectionFailure(err) {
				return err
			} else {
				s.switchToMirror(ctx, err)
				return s.readFrom(ctx, s.mirrorReadDB, fn)
			}
		}
	}
	err := s.readFrom(ctx, s.readDB, fn)
	if err != nil && s.driver == "libsql" && isConnectionFailure(err) {
		if s.isMirrorDirty() {
			return err
		}
		s.switchToMirror(ctx, err)
		return s.readFrom(ctx, s.mirrorReadDB, fn)
	}
	return err
}

func (s *Store) readFrom(ctx context.Context, db *sql.DB, fn func(ReadQuerier) error) error {
	if db == nil {
		return errors.New("database read handle is unavailable")
	}
	queryCtx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	return fn(readQuerier{ctx: queryCtx, db: db})
}

type readQuerier struct {
	ctx context.Context
	db  *sql.DB
}

func (q readQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	if ctx == nil {
		ctx = q.ctx
	}
	if _, ok := ctx.Deadline(); !ok {
		ctx = q.ctx
	}
	return q.db.QueryContext(ctx, query, args...)
}

func (q readQuerier) QueryRowContext(ctx context.Context, query string, args ...any) ReadRow {
	if ctx == nil {
		ctx = q.ctx
	}
	if _, ok := ctx.Deadline(); !ok {
		ctx = q.ctx
	}
	return readRow{row: q.db.QueryRowContext(ctx, query, args...)}
}

type readRow struct{ row *sql.Row }

func (row readRow) Scan(destination ...any) error {
	return row.row.Scan(destination...)
}

// Write runs a short transaction and retries SQLite busy/locked failures.
func (s *Store) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	transactionTimeout := writeTimeout
	if s.driver == "libsql" {
		transactionTimeout = remoteTimeout
	}
	return s.writeWithTimeout(ctx, transactionTimeout, fn)
}

// WriteWithTimeout runs one transaction with a bounded extended deadline.
func (s *Store) WriteWithTimeout(ctx context.Context, timeout time.Duration, fn func(*sql.Tx) error) error {
	if timeout <= 0 || timeout > maxWriteTimeout {
		return errors.New("database transaction timeout is outside the allowed range")
	}
	return s.writeWithTimeout(ctx, timeout, fn)
}

func (s *Store) writeWithTimeout(ctx context.Context, transactionTimeout time.Duration, fn func(*sql.Tx) error) error {
	if fn == nil {
		return errors.New("database write callback is nil")
	}
	if s.driver == "libsql" && s.isMirrorSyncing() {
		return ErrDatabaseSync
	}
	if s.driver == "libsql" && s.isDegraded() {
		return s.writeMirrorOnce(ctx, fn)
	}
	writeCtx, cancel := context.WithTimeout(ctx, transactionTimeout)
	defer cancel()
	attempts := 1
	if s.driver == "sqlite" {
		attempts = 5
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		lastErr = s.writeOnce(writeCtx, fn)
		if lastErr != nil && s.driver == "libsql" && !s.isDegraded() && isConnectionFailure(lastErr) {
			s.switchToMirror(ctx, lastErr)
			if s.isDegraded() {
				lastErr = s.writeMirrorOnce(writeCtx, fn)
			}
		}
		if lastErr == nil && s.driver == "libsql" && !s.isDegraded() {
			if syncErr := s.syncMirrorFull(writeCtx); syncErr != nil {
				s.setMirrorDirty(writeCtx)
			}
		}
		if s.driver != "sqlite" || !isBusy(lastErr) || attempt == attempts-1 {
			s.notifyWriteFailure(lastErr)
			return lastErr
		}
		if s.metrics != nil {
			s.metrics.RecordDatabaseBusy()
		}
		delay, err := retryDelay(attempt)
		if err != nil {
			return err
		}
		timer := time.NewTimer(delay)
		select {
		case <-writeCtx.Done():
			timer.Stop()
			return writeCtx.Err()
		case <-timer.C:
		}
	}
	return lastErr
}

func (s *Store) writeOnce(ctx context.Context, fn func(*sql.Tx) error) error {
	if err := s.ensureConnected(ctx); err != nil {
		return err
	}
	waitStarted := time.Now()
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if s.metrics != nil {
		s.metrics.ObserveDatabaseWriteWait(time.Since(waitStarted))
	}
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	sink := s.auditSinkForWrite()
	var auditStart int64
	if sink != nil {
		auditStart, err = auditStartID(ctx, tx, s.table("audit_log"))
		if err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	var auditEntries []AuditEntry
	if sink != nil {
		auditEntries, err = collectAuditEntries(ctx, tx, s.table("audit_log"), auditStart)
		if err != nil {
			return err
		}
		for _, entry := range auditEntries {
			auditID, err := s.emitAudit(entry, sink)
			if err != nil {
				return err
			}
			if auditID != "" {
				details := entry.Details
				if details != "" {
					details += " "
				}
				details += "audit_id=" + auditID
				if _, err := tx.ExecContext(ctx, "UPDATE "+s.table("audit_log")+" SET details = ? WHERE id = ?", details, entry.ID); err != nil {
					return fmt.Errorf("store authoritative audit ID in mirror: %w", err)
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if sink != nil {
		s.markAuditSeen(auditEntries)
	}
	return nil
}

func (s *Store) writeMirrorOnce(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.mirrorWriteDB == nil || !s.mirrorIsReady(ctx) {
		return errors.New("database mirror is not ready")
	}
	if s.isMirrorSyncing() {
		return ErrDatabaseSync
	}
	tx, err := s.mirrorWriteDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "UPDATE mirror_control SET enabled = 1 WHERE id = 1"); err != nil {
		return err
	}
	sink := s.auditSinkForWrite()
	var auditStart int64
	if sink != nil {
		auditStart, err = auditStartID(ctx, tx, s.table("audit_log"))
		if err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE mirror_state SET dirty = 1 WHERE id = 1"); err != nil {
		return fmt.Errorf("mark degraded mirror dirty: %w", err)
	}
	var auditEntries []AuditEntry
	if sink != nil {
		auditEntries, err = collectAuditEntries(ctx, tx, s.table("audit_log"), auditStart)
		if err != nil {
			return err
		}
		for _, entry := range auditEntries {
			auditID, emitErr := s.emitAudit(entry, sink)
			if emitErr != nil {
				return emitErr
			}
			if auditID != "" {
				details := entry.Details
				if details != "" {
					details += " "
				}
				details += "audit_id=" + auditID
				if _, err := tx.ExecContext(ctx, "UPDATE "+s.table("audit_log")+" SET details = ? WHERE id = ?", details, entry.ID); err != nil {
					return err
				}
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if sink != nil {
		s.markAuditSeen(auditEntries)
	}
	s.mu.Lock()
	s.mirrorDirty = true
	s.mu.Unlock()
	return nil
}

func (s *Store) isDegraded() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mirrorState == "degraded"
}

func (s *Store) isMirrorSyncing() bool {
	s.mu.Lock()
	local := s.mirrorSyncing
	db := s.mirrorReadDB
	s.mu.Unlock()
	if local {
		return true
	}
	if db == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var syncing int
	if err := db.QueryRowContext(ctx, "SELECT syncing FROM mirror_control WHERE id = 1").Scan(&syncing); err != nil {
		return true
	}
	return syncing != 0
}

func (s *Store) isMirrorDirty() bool {
	s.mu.Lock()
	dirty := s.mirrorDirty
	db := s.mirrorReadDB
	s.mu.Unlock()
	if dirty {
		return true
	}
	if db == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var persisted int
	if err := db.QueryRowContext(ctx, "SELECT dirty FROM mirror_state WHERE id = 1").Scan(&persisted); err != nil {
		return true
	}
	return persisted != 0
}

func (s *Store) switchToMirror(ctx context.Context, cause error) {
	if s == nil || s.driver != "libsql" || s.mirrorReadDB == nil || s.isMirrorDirty() || !s.mirrorIsReady(ctx) {
		return
	}
	s.mu.Lock()
	firstSwitch := s.mirrorState != "degraded"
	if firstSwitch {
		s.mirrorState = "degraded"
		s.degradedSince = time.Now().UTC()
	}
	s.mu.Unlock()
	if firstSwitch && s.mirrorWriteDB != nil {
		stateContext, cancelState := context.WithTimeout(ctx, 5*time.Second)
		if _, err := s.mirrorWriteDB.ExecContext(stateContext, "UPDATE mirror_state SET degraded_since = ? WHERE id = 1", time.Now().UTC().Format(time.RFC3339Nano)); err != nil && s.metrics != nil {
			s.metrics.RecordDatabaseError()
		}
		if err := s.RecordMirrorDegraded(stateContext); err != nil && s.metrics != nil {
			s.metrics.RecordDatabaseError()
		}
		cancelState()
		s.mu.Lock()
		handler := s.mirrorDegradedHandler
		s.mu.Unlock()
		if handler != nil {
			handler(ctx, cause)
		}
	}
}

// SetMirrorDegradedHandler observes the first transition to local mirror service.
func (s *Store) SetMirrorDegradedHandler(handler func(context.Context, error)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.mirrorDegradedHandler = handler
	s.mu.Unlock()
}

// RecordMirrorDegraded records the local transition once in the mirrored audit log.
func (s *Store) RecordMirrorDegraded(ctx context.Context) error {
	if s == nil || s.driver != "libsql" || !s.isDegraded() {
		return nil
	}
	s.mu.Lock()
	since := s.degradedSince
	s.mu.Unlock()
	if since.IsZero() {
		since = time.Now().UTC()
	}
	details := "reason=remote_unreachable since=" + since.UTC().Format(time.RFC3339Nano)
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+s.table("audit_log")+" (level, category, action, details, success) SELECT 'error', 'database', 'db.degraded', ?, 0 WHERE NOT EXISTS (SELECT 1 FROM "+s.table("audit_log")+" WHERE action = 'db.degraded' AND details = ?)", details, details)
		return err
	})
}

// MirrorRecoveryStats returns the last completed degraded interval and its replay outcome.
func (s *Store) MirrorRecoveryStats() (time.Duration, int, int) {
	if s == nil {
		return 0, 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastOutage, s.lastReplayed, s.lastConflicts
}

func isConnectionFailure(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"connection refused", "connection reset", "connection closed", "connection is closed", "connection timeout", "database is closed", "sql: database is closed", "dial tcp", "no such host", "temporary failure", "i/o timeout", "tls handshake timeout", "broken pipe", "unexpected eof", "network is unreachable", "no route to host", "server closed the connection", "http status 502", "http status 503", "http status 504"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func retryDelay(attempt int) (time.Duration, error) {
	limit := big.NewInt(25)
	jitter, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return 0, fmt.Errorf("generate database retry jitter: %w", err)
	}
	return time.Duration(25<<attempt)*time.Millisecond + time.Duration(jitter.Int64())*time.Millisecond, nil
}

func isBusy(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToUpper(err.Error())
	return strings.Contains(message, "SQLITE_BUSY") || strings.Contains(message, "SQLITE_LOCKED") || strings.Contains(message, "DATABASE IS LOCKED")
}

// Close checkpoints WAL before releasing SQLite handles.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	var first error
	if s.driver == "sqlite" && s.writeDB != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := s.writeDB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
		cancel()
		if err != nil {
			first = fmt.Errorf("checkpoint sqlite WAL: %w", err)
		}
	}
	if s.readDB != nil && s.readDB != s.writeDB {
		if err := s.readDB.Close(); err != nil && first == nil {
			first = err
		}
	}
	if s.writeDB != nil {
		if err := s.writeDB.Close(); err != nil && first == nil {
			first = err
		}
	}
	if s.mirrorReadDB != nil && s.mirrorReadDB != s.mirrorWriteDB {
		if err := s.mirrorReadDB.Close(); err != nil && first == nil {
			first = err
		}
	}
	if s.mirrorWriteDB != nil {
		if err := s.mirrorWriteDB.Close(); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// MirrorState reports whether the remote database is ready, degraded, or unavailable.
func (s *Store) MirrorState() string {
	if s == nil || s.driver != "libsql" {
		return "ready"
	}
	s.mu.Lock()
	state := s.mirrorState
	degraded := state == "degraded"
	s.mu.Unlock()
	if degraded {
		return "degraded"
	}
	if s.isMirrorDirty() {
		return "dirty"
	}
	if state == "" {
		return "unavailable"
	}
	return state
}

// MirrorSyncing reports whether full reconciliation currently gates writes.
func (s *Store) MirrorSyncing() bool { return s != nil && s.isMirrorSyncing() }

func (s *Store) mirrorSyncDue(ctx context.Context) bool {
	if s == nil || s.mirrorReadDB == nil {
		return true
	}
	var oldest sql.NullInt64
	if err := s.mirrorReadDB.QueryRowContext(ctx, "SELECT MIN(synced_at) FROM cache_meta").Scan(&oldest); err != nil || !oldest.Valid {
		return true
	}
	interval := s.mirrorSyncInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	return time.Since(time.Unix(oldest.Int64, 0).UTC()) >= interval
}

// CheckRemote probes the primary and completes due mirror synchronization.
func (s *Store) CheckRemote(ctx context.Context) (bool, error) {
	if s == nil {
		return false, errors.New("database unavailable")
	}
	if s.driver != "libsql" {
		return false, s.CheckHealth(ctx)
	}
	wasDegraded := s.isDegraded()
	if err := s.ProbeRemote(ctx); err != nil {
		return false, err
	}
	if wasDegraded || s.mirrorSyncDue(ctx) {
		if err := s.syncMirrorFull(ctx); err != nil {
			return false, err
		}
	}
	s.mu.Lock()
	recovered := wasDegraded || s.recoveryPending
	s.mu.Unlock()
	return recovered, nil
}

// ClaimMirrorRecoveryNotification durably consumes the one recovery notice
// before the caller attempts delivery, so a restart cannot send it twice.
func (s *Store) ClaimMirrorRecoveryNotification(ctx context.Context) (bool, error) {
	if s == nil || s.driver != "libsql" {
		return false, nil
	}
	result, err := s.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_state SET recovery_pending = 0, degraded_since = NULL WHERE id = 1 AND recovery_pending = 1")
	if err != nil {
		return false, err
	}
	claimed, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	s.recoveryPending = false
	s.degradedSince = time.Time{}
	s.mu.Unlock()
	return claimed == 1, nil
}

// AcknowledgeMirrorRecovery clears a shared mirror's notification state from
// another Store handle after the one permitted recovery notice was consumed.
func (s *Store) AcknowledgeMirrorRecovery(ctx context.Context) error {
	if s == nil || s.driver != "libsql" {
		return nil
	}
	if _, err := s.mirrorWriteDB.ExecContext(ctx, "UPDATE mirror_state SET recovery_pending = 0, degraded_since = NULL WHERE id = 1"); err != nil {
		return err
	}
	s.mu.Lock()
	s.recoveryPending = false
	s.degradedSince = time.Time{}
	s.mu.Unlock()
	return nil
}

// ProbeRemote checks the authoritative database without serving a mirror read.
func (s *Store) ProbeRemote(ctx context.Context) error {
	if s == nil {
		return errors.New("database unavailable")
	}
	if s.driver != "libsql" {
		return s.CheckHealth(ctx)
	}
	if err := s.ensureConnected(ctx); err != nil {
		s.switchToMirror(ctx, err)
		return err
	}
	if err := ping(ctx, s.writeDB); err != nil {
		s.switchToMirror(ctx, err)
		return err
	}
	return nil
}

// Path reports the resolved local database path, or an empty string remotely.
func (s *Store) Path() string { return s.path }

func (s *Store) SetMetrics(metrics *servermetrics.Metrics) {
	if s != nil {
		s.metrics = metrics
		if s.metricsRef == nil {
			s.metricsRef = &metricsRef{}
		}
		s.metricsRef.set(metrics)
	}
}

// SetWriteFailureHandler observes completed database write failures.
func (s *Store) SetWriteFailureHandler(handler func(error)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.writeFailure = handler
	s.mu.Unlock()
}

func (s *Store) notifyWriteFailure(err error) {
	if err == nil || s == nil || !isCriticalWriteFailure(err) {
		return
	}
	s.mu.Lock()
	handler := s.writeFailure
	s.mu.Unlock()
	if handler != nil {
		handler(err)
	}
}

func isCriticalWriteFailure(err error) bool {
	message := strings.ToLower(err.Error())
	for _, marker := range []string{
		"database is locked", "database is busy", "database or disk is full", "disk is full", "no space left", "disk i/o", "readonly database", "read-only database",
		"connection refused", "connection reset", "connection closed", "connection is closed", "connection timeout",
		"database unavailable", "database closed", "database is closed", "no such table", "no such column",
		"permission denied", "authentication failed", "unauthorized", "i/o error", "deadline exceeded", "timed out", "timeout", "broken pipe", "unexpected eof",
	} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func (s *Store) ConnectionStats() (open, inUse int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeDB != nil {
		stats := s.writeDB.Stats()
		open += stats.OpenConnections
		inUse += stats.InUse
	}
	if s.readDB != nil && s.readDB != s.writeDB {
		stats := s.readDB.Stats()
		open += stats.OpenConnections
		inUse += stats.InUse
	}
	return open, inUse
}

// HealthStats stores public-safe aggregate request counts across restarts.
type HealthStats struct {
	RequestsTotal int64
	Hourly        map[int64]int64
}

// CheckHealth runs a trivial read on the write and read handles.
func (s *Store) CheckHealth(ctx context.Context) error {
	if err := s.Write(ctx, func(tx *sql.Tx) error {
		var value int
		if err := tx.QueryRowContext(ctx, "SELECT 1").Scan(&value); err != nil {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	return s.Read(ctx, func(db ReadQuerier) error {
		var value int
		return db.QueryRowContext(ctx, "SELECT 1").Scan(&value)
	})
}

// LoadHealthStats returns the persisted lifetime and recent hourly counts.
func (s *Store) LoadHealthStats(ctx context.Context) (HealthStats, error) {
	stats := HealthStats{Hourly: make(map[int64]int64)}
	err := s.Read(ctx, func(db ReadQuerier) error {
		if err := db.QueryRowContext(ctx, "SELECT value FROM "+s.table("health_state")+" WHERE name = ?", "requests_total").Scan(&stats.RequestsTotal); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		rows, err := db.QueryContext(ctx, "SELECT hour, requests FROM "+s.table("health_hourly")+" WHERE hour >= ?", time.Now().UTC().Unix()/3600-23)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var hour, count int64
			if err := rows.Scan(&hour, &count); err != nil {
				return err
			}
			stats.Hourly[hour] = count
		}
		return rows.Err()
	})
	return stats, err
}

// SaveHealthStats replaces the bounded hourly window and lifetime counter atomically.
func (s *Store) SaveHealthStats(ctx context.Context, stats HealthStats) error {
	if stats.RequestsTotal < 0 {
		return errors.New("health request total cannot be negative")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+s.table("health_state")+" (name, value) VALUES (?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value", "requests_total", stats.RequestsTotal); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+s.table("health_hourly")+" WHERE hour < ?", time.Now().UTC().Unix()/3600-23); err != nil {
			return err
		}
		for hour, count := range stats.Hourly {
			if count < 0 {
				return errors.New("health hourly request count cannot be negative")
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+s.table("health_hourly")+" (hour, requests) VALUES (?, ?) ON CONFLICT(hour) DO UPDATE SET requests = excluded.requests", hour, count); err != nil {
				return err
			}
		}
		return nil
	})
}

// SetDNSValidatedAt records a successful DNS-01 certificate issuance in UTC.
func (s *Store) SetDNSValidatedAt(ctx context.Context, validatedAt time.Time) error {
	if s.isDegraded() {
		return errors.New("DNS validation state requires the remote database")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+s.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", "dns_validated_at", validatedAt.UTC().Format(time.RFC3339), validatedAt.UTC().Format(time.RFC3339))
		return err
	})
}

// ClearDNSValidatedAt invalidates the DNS-01 credential validation timestamp.
func (s *Store) ClearDNSValidatedAt(ctx context.Context) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+s.table("app_secrets")+" WHERE name = ?", "dns_validated_at")
		return err
	})
}

// UpdateDNSCredentialFingerprint clears validation when effective DNS settings change.
func (s *Store) UpdateDNSCredentialFingerprint(ctx context.Context, fingerprint string) error {
	if s.isDegraded() {
		return errors.New("DNS credential state requires the remote database")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		var previous string
		err := tx.QueryRowContext(ctx, "SELECT value FROM "+s.table("app_secrets")+" WHERE name = ?", "dns_credentials_fingerprint").Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && previous != fingerprint {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+s.table("app_secrets")+" WHERE name = ?", "dns_validated_at"); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO "+s.table("app_secrets")+" (name, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(name) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at", "dns_credentials_fingerprint", fingerprint, time.Now().UTC().Format(time.RFC3339))
		return err
	})
}

// DNSValidatedAt returns the last successful DNS-01 issuance timestamp.
func (s *Store) DNSValidatedAt(ctx context.Context) (time.Time, bool, error) {
	var value string
	err := s.Read(ctx, func(query ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT value FROM "+s.table("app_secrets")+" WHERE name = ?", "dns_validated_at").Scan(&value)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, false, err
	}
	return parsed.UTC(), true, nil
}
