package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
)

func TestScheduledFailureNoticeLimitIsPerTaskAndResetsOnSuccess(t *testing.T) {
	now := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	sent := make([]string, 0)
	runtime := &Runtime{options: RuntimeOptions{
		Now: func() time.Time { return now },
		Notify: func(_ context.Context, event, _, _ string) error {
			sent = append(sent, event)
			return nil
		},
	}}
	failure := errors.New("backup failed")
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err != nil {
		t.Fatal(err)
	}
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err != nil {
		t.Fatal(err)
	}
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_hourly", failure); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 {
		t.Fatalf("notices after repeated task failures = %d, want 2", len(sent))
	}
	now = now.Add(24 * time.Hour)
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err != nil {
		t.Fatal(err)
	}
	runtime.resetFailureNotice("backup_daily")
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 4 {
		t.Fatalf("notices after interval and success reset = %d, want 4", len(sent))
	}
}

func TestScheduledFailureNoticeConsumesWindowBeforeFailedSend(t *testing.T) {
	now := time.Date(2026, time.December, 28, 12, 0, 0, 0, time.UTC)
	attempts := 0
	runtime := &Runtime{options: RuntimeOptions{
		Now: func() time.Time { return now },
		Notify: func(context.Context, string, string, string) error {
			attempts++
			return errors.New("SMTP unavailable")
		},
	}}
	failure := errors.New("backup failed")
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err == nil {
		t.Fatal("first failed notification attempt returned nil")
	}
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err != nil {
		t.Fatalf("suppressed notification returned error: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("notification attempts inside failure window = %d, want 1", attempts)
	}
	now = now.Add(24 * time.Hour)
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", failure); err == nil {
		t.Fatal("notification attempt after failure window returned nil")
	}
	if attempts != 2 {
		t.Fatalf("notification attempts after window = %d, want 2", attempts)
	}
}

func TestScheduledFailureNoticeDoesNotConsumeWindowWhenUnavailable(t *testing.T) {
	runtime := &Runtime{}
	if err := runtime.notifyScheduledFailure(context.Background(), "backup_daily", errors.New("backup failed")); err != nil {
		t.Fatalf("unavailable notification returned error: %v", err)
	}
	if len(runtime.failureNotices) != 0 {
		t.Fatalf("unavailable notification consumed failure window: %#v", runtime.failureNotices)
	}
}

func TestBackupFailureNotificationWaitsForAuditRecord(t *testing.T) {
	fixture := newRuntimeFixture(t)
	notified := false
	runtime := &Runtime{options: RuntimeOptions{
		Store: fixture.store,
		Notify: func(ctx context.Context, _, _, _ string) error {
			notified = true
			return fixture.store.Read(ctx, func(query database.ReadQuerier) error {
				var count int
				if err := query.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = ?", "backup.failed").Scan(&count); err != nil {
					return err
				}
				if count != 1 {
					return errors.New("backup failure audit record was not visible before notification")
				}
				return nil
			})
		},
	}}
	if err := runtime.recordAndNotifyFailure(context.Background(), "", errors.New("backup failed"), "error=backup failed", false); err == nil {
		t.Fatal("recordAndNotifyFailure() returned nil for a failed backup")
	}
	if !notified {
		t.Fatal("backup failure was not notified after audit persistence")
	}
}

func TestBackupAuditFailureSuppressesNotification(t *testing.T) {
	notified := false
	runtime := &Runtime{options: RuntimeOptions{
		Notify: func(context.Context, string, string, string) error {
			notified = true
			return nil
		},
	}}
	if err := runtime.recordAndNotifyFailure(context.Background(), "", errors.New("backup failed"), "error=backup failed", false); err == nil {
		t.Fatal("recordAndNotifyFailure() returned nil without an audit store")
	}
	if notified {
		t.Fatal("backup failure notification was sent before its audit record persisted")
	}
}

func TestRuntimeCreatesScheduledAndManualArchivesAndReadManager(t *testing.T) {
	fixture := newRuntimeFixture(t)
	now := time.Date(2026, time.December, 28, 2, 0, 0, 0, time.UTC)
	var notices []string
	runtime, err := NewRuntime(RuntimeOptions{
		Primary: fixture.backup, ConfigDir: fixture.config, DataDir: fixture.data, CacheDir: fixture.cache,
		Project: "casai", InternalName: "casai", AppVersion: "1.0.0", SourceDriver: "sqlite",
		DatabasePath: fixture.dbPath, Store: fixture.store, Retention: RetentionPolicy{MaxBackups: 5},
		Values:      map[string]any{"restore": map[string]any{"max_archive_size": "2GB", "max_expanded_size": "3GB"}},
		Now:         func() time.Time { return now },
		VolumeStats: func(string) (int64, int64, error) { return 1 << 40, 1 << 39, nil },
		Notify:      func(_ context.Context, event, _, _ string) error { notices = append(notices, event); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.RunDaily(context.Background()); err != nil {
		t.Fatalf("daily backup: %v", err)
	}
	if err := runtime.RunHourly(context.Background()); err != nil {
		t.Fatalf("hourly backup: %v", err)
	}
	manual, err := runtime.CreateManual(context.Background(), true, true)
	if err != nil || manual.Type != "full" || manual.Filename == "" {
		t.Fatalf("manual backup = %+v, %v", manual, err)
	}
	manager, err := runtime.ReadManager(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if manager.options.Limits.MaxArchiveSize != 2<<30 || manager.options.Limits.MaxExpandedSize != 3<<30 {
		t.Fatalf("manager restore limits = %#v", manager.options.Limits)
	}
	archives, err := manager.List(context.Background())
	if err != nil || len(archives) < 3 {
		t.Fatalf("archives = %d, %v", len(archives), err)
	}
	if err := runtime.SyncBack(); err != nil {
		t.Fatalf("sync backups: %v", err)
	}
	if len(notices) != 3 {
		t.Fatalf("backup notices = %v", notices)
	}
}

func TestRuntimeSyncBackContextHonorsCancellation(t *testing.T) {
	fixture := newRuntimeFixture(t)
	runtime, err := NewRuntime(RuntimeOptions{
		Primary: fixture.backup, ConfigDir: fixture.config, DataDir: fixture.data, CacheDir: fixture.cache,
		Project: "casai", InternalName: "casai", AppVersion: "1.0.0", SourceDriver: "sqlite",
		DatabasePath: fixture.dbPath, Store: fixture.store,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runtime.SyncBackContext(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("SyncBackContext() = %v, want context.Canceled", err)
	}
}

func TestRuntimeRejectsInvalidSettingsAndReportsComplianceFailures(t *testing.T) {
	if _, err := NewRuntime(RuntimeOptions{}); err == nil {
		t.Fatal("incomplete runtime settings were accepted")
	}
	fixture := newRuntimeFixture(t)
	now := time.Date(2026, time.December, 28, 2, 0, 0, 0, time.UTC)
	var notices []string
	runtime, err := NewRuntime(RuntimeOptions{
		Primary: fixture.backup, ConfigDir: fixture.config, DataDir: fixture.data, CacheDir: fixture.cache,
		Project: "casai", InternalName: "casai", AppVersion: "1.0.0", SourceDriver: "sqlite",
		DatabasePath: fixture.dbPath, Store: fixture.store, Compliance: true, DiskThreshold: 101,
		CurrentValues: func() map[string]any {
			return map[string]any{
				"backup":     map[string]any{"retention": map[string]any{"max_backups": 0}},
				"compliance": map[string]any{"standards": []any{"gdpr"}},
			}
		},
		Now:    func() time.Time { return now },
		Notify: func(_ context.Context, event, _, _ string) error { notices = append(notices, event); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if runtime.options.DiskThreshold != 90 {
		t.Fatalf("invalid disk threshold = %d, want default 90", runtime.options.DiskThreshold)
	}
	if err := runtime.RunDaily(context.Background()); err == nil || !containsError(err, "compliance mode") {
		t.Fatalf("daily compliance failure = %v", err)
	}
	if err := runtime.RunHourly(context.Background()); err == nil || !containsError(err, "compliance mode") {
		t.Fatalf("hourly compliance failure = %v", err)
	}
	if _, err := runtime.CreateManual(context.Background(), false, false); err == nil || !containsError(err, "compliance mode") {
		t.Fatalf("manual compliance failure = %v", err)
	}
	if len(notices) != 3 {
		t.Fatalf("failure notices = %v", notices)
	}
	if runtime.options.Retention.MaxBackups != 1 {
		t.Fatalf("invalid configured max_backups = %d, want 1", runtime.options.Retention.MaxBackups)
	}
	if _, err := runtime.ReadManager(context.Background()); err != nil {
		t.Fatalf("read manager after compliance failure: %v", err)
	}
	if err := (*Runtime)(nil).SyncBack(); err == nil {
		t.Fatal("nil runtime sync succeeded")
	}
}

func TestRuntimeCanceledRunsRecordFailuresAndThrottleNotices(t *testing.T) {
	fixture := newRuntimeFixture(t)
	now := time.Date(2026, time.December, 28, 2, 0, 0, 0, time.UTC)
	notices := 0
	runtime, err := NewRuntime(RuntimeOptions{
		Primary: fixture.backup, ConfigDir: fixture.config, DataDir: fixture.data, CacheDir: fixture.cache,
		Project: "casai", InternalName: "casai", AppVersion: "1.0.0", SourceDriver: "sqlite",
		DatabasePath: fixture.dbPath, Store: fixture.store, Retention: RetentionPolicy{MaxBackups: 3},
		Now:    func() time.Time { return now },
		Notify: func(context.Context, string, string, string) error { notices++; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := runtime.RunDaily(canceled); err == nil {
		t.Fatal("canceled daily backup succeeded")
	}
	if err := runtime.RunDaily(canceled); err == nil {
		t.Fatal("repeated canceled daily backup succeeded")
	}
	if notices != 1 {
		t.Fatalf("repeated daily failure notices = %d, want 1", notices)
	}
	if _, err := runtime.CreateManual(canceled, false, false); err == nil {
		t.Fatal("canceled manual backup succeeded")
	}
	if notices != 2 {
		t.Fatalf("manual failure notices = %d, want 2", notices)
	}
	if err := runtime.notify(context.Background(), "unused", "unused", "unused"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.recordEvent(context.Background(), "test", "info", "details"); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	if err := runtime.RunHourly(canceled); err == nil {
		t.Fatal("canceled hourly backup succeeded")
	}
	if notices != 4 {
		t.Fatalf("hourly failure notices = %d, want 4", notices)
	}
}

type runtimeFixture struct {
	config string
	data   string
	cache  string
	backup string
	dbPath string
	store  *database.Store
}

func newRuntimeFixture(t *testing.T) runtimeFixture {
	t.Helper()
	root := t.TempDir()
	fixture := runtimeFixture{
		config: filepath.Join(root, "config"), data: filepath.Join(root, "data"),
		cache: filepath.Join(root, "cache"), backup: filepath.Join(root, "backup"),
	}
	for _, directory := range []string{fixture.config, fixture.data, fixture.cache, fixture.backup} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fixture.config, "server.yml"), []byte("server:\n  port: 8080\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fixture.dbPath = filepath.Join(fixture.data, "server.db")
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: fixture.dbPath})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.InitializeAppSecrets(context.Background()); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	fixture.store = store
	t.Cleanup(func() { _ = store.Close() })
	return fixture
}

func containsError(err error, text string) bool {
	return err != nil && strings.Contains(err.Error(), text)
}
