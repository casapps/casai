package scheduler

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type resultRecorder struct {
	mu      sync.Mutex
	results []Result
}

type blockingTaskLocker struct{}

func (blockingTaskLocker) Acquire(ctx context.Context, _ Task, _ time.Time) (bool, error) {
	<-ctx.Done()
	return false, ctx.Err()
}

func TestManualRunLockAcquisitionHasIndependentTimeout(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	engine.locker = blockingTaskLocker{}
	engine.recordTimeout = 10 * time.Millisecond
	if err := engine.Register(Task{ID: "manual_lock", Enabled: true, Timeout: time.Second, Run: func(context.Context) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunNow(context.Background(), "manual_lock"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("RunNow() = %v, want bounded lock timeout", err)
	}
}

func TestSchedulerCatchUpWindowIsFixedAtOneHour(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	if engine.catchUp != time.Hour {
		t.Fatalf("scheduler catch-up window = %s, want fixed 1h", engine.catchUp)
	}
}

func TestCatchUpRunsInOriginalScheduleOrderWithStableTies(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	started := make(chan string, 3)
	for _, id := range []string{"beta", "zeta", "alpha"} {
		task := Task{ID: id, Enabled: true, Schedule: Schedule{every: time.Minute}, Timeout: time.Minute, Run: func(context.Context) error { started <- id; return nil }}
		if err := engine.Register(task); err != nil {
			t.Fatal(err)
		}
	}
	engine.next["zeta"] = now.Add(-10 * time.Minute)
	engine.next["alpha"] = now.Add(-5 * time.Minute)
	engine.next["beta"] = now.Add(-5 * time.Minute)
	engine.dispatchDue(context.Background(), now)
	for _, want := range []string{"zeta", "alpha", "beta"} {
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("catch-up task started as %q, want %q", got, want)
			}
		case <-time.After(time.Second):
			t.Fatalf("catch-up task %q did not start", want)
		}
	}
	done := make(chan struct{})
	go func() { engine.runs.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("catch-up tasks did not finish")
	}
}

func TestMisfireOutsideFixedCatchUpWindowIsNotRun(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	now := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	runs := 0
	task := Task{ID: "expired_misfire", Enabled: true, Schedule: Schedule{every: time.Minute}, Timeout: time.Minute, Run: func(context.Context) error { runs++; return nil }}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	engine.next[task.ID] = now.Add(-time.Hour - time.Second)
	engine.dispatchDue(context.Background(), now)
	if runs != 0 {
		t.Fatalf("expired misfire ran %d times, want 0", runs)
	}
	if !engine.next[task.ID].After(now) {
		t.Fatalf("next run after expired misfire = %s, want future time", engine.next[task.ID])
	}
}

func TestConfigureTaskAppliesLiveScheduleAndEnabledState(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	initial, err := ParseSchedule("@every 1m")
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "backup_hourly", Expression: "@every 1m", Schedule: initial, Enabled: true, Skippable: true, Timeout: time.Minute, RetryDelay: time.Minute, Run: func(context.Context) error { return nil }}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	updatedSchedule, err := ParseSchedule("@every 2m")
	if err != nil {
		t.Fatal(err)
	}
	task.Expression = "@every 2m"
	task.Schedule = updatedSchedule
	task.Enabled = false
	task.Timeout = 2 * time.Minute
	task.RetryOnFail = true
	task.RetryDelay = 30 * time.Second
	if err := engine.ConfigureTask(context.Background(), task); err != nil {
		t.Fatalf("ConfigureTask() error = %v", err)
	}
	got := engine.Tasks()
	if len(got) != 1 || got[0].Expression != "@every 2m" || got[0].Enabled || got[0].Timeout != 2*time.Minute || !got[0].RetryOnFail || got[0].RetryDelay != 30*time.Second {
		t.Fatalf("configured task = %+v", got)
	}
}

func TestRunningTracksSchedulerLifecycle(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	if engine.Running() {
		t.Fatal("new scheduler reports running")
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !engine.Running() {
		t.Fatal("started scheduler reports stopped")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := engine.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if engine.Running() {
		t.Fatal("stopped scheduler reports running")
	}
}

func TestStopCancelsManualRunsStartedWithBackgroundContext(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	started := make(chan struct{})
	task := Task{
		ID: "startup_refresh", Enabled: true, Timeout: time.Minute,
		Run: func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		},
	}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	if err := engine.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- engine.RunNow(context.Background(), task.ID) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("manual task did not start")
	}
	stopContext, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := engine.Stop(stopContext); err != nil {
		t.Fatalf("Stop() did not cancel the manual task: %v", err)
	}
	select {
	case err := <-runDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunNow() error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("manual task remained running after Stop()")
	}
}

func (recorder *resultRecorder) Record(_ context.Context, result Result) error {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.results = append(recorder.results, result)
	return nil
}

type blockingResultRecorder struct {
	completed chan struct{}
}

type failingResultRecorder struct{ err error }

func (recorder failingResultRecorder) Record(context.Context, Result) error {
	return recorder.err
}

func (recorder blockingResultRecorder) Record(ctx context.Context, _ Result) error {
	<-ctx.Done()
	close(recorder.completed)
	return ctx.Err()
}

func TestSchedulerResultPersistenceHasIndependentTimeout(t *testing.T) {
	recorder := blockingResultRecorder{completed: make(chan struct{})}
	engine := New(time.UTC, recorder, nil)
	engine.recordTimeout = 10 * time.Millisecond
	if err := engine.Register(Task{ID: "bounded_record", Enabled: true, Timeout: time.Second, Run: func(context.Context) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunNow(context.Background(), "bounded_record"); err != nil {
		t.Fatalf("RunNow() = %v, want task result despite recorder timeout", err)
	}
	select {
	case <-recorder.completed:
	case <-time.After(time.Second):
		t.Fatal("scheduler result recorder did not receive its independent timeout")
	}
}

func TestTaskPanicIsRecordedAsFailure(t *testing.T) {
	recorder := &resultRecorder{}
	engine := New(time.UTC, recorder, nil)
	task := Task{ID: "panic", Enabled: true, Timeout: time.Second, Run: func(context.Context) error { panic("broken task") }}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	err := engine.RunNow(context.Background(), task.ID)
	if err == nil || !errors.Is(err, recorder.results[0].Err) {
		t.Fatalf("RunNow() error = %v, recorded error = %v", err, recorder.results[0].Err)
	}
	if got := recorder.results[0].Status; got != "failed" {
		t.Fatalf("recorded status = %q, want failed", got)
	}
}

func TestSchedulerRedactsTaskErrorsBeforePersistAndLog(t *testing.T) {
	recorder := &resultRecorder{}
	var logs bytes.Buffer
	engine := New(time.UTC, recorder, slog.New(slog.NewTextHandler(&logs, nil)))
	engine.SetErrorFormatter(func(err error) string {
		return strings.ReplaceAll(err.Error(), "operator-secret", "[redacted]")
	})
	task := Task{ID: "secret_failure", Enabled: true, Timeout: time.Second, Run: func(context.Context) error {
		return errors.New("remote failure for operator-secret")
	}}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	err := engine.RunNow(context.Background(), task.ID)
	if err == nil || strings.Contains(err.Error(), "operator-secret") {
		t.Fatalf("RunNow() error = %v, want redacted failure", err)
	}
	if len(recorder.results) != 1 || strings.Contains(recorder.results[0].Err.Error(), "operator-secret") {
		t.Fatalf("recorded result = %#v, want one redacted failure", recorder.results)
	}
	if strings.Contains(logs.String(), "operator-secret") {
		t.Fatalf("scheduler log exposed configured secret: %s", logs.String())
	}
}

func TestResultHandlerReceivesFinalFailureAndNextRun(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	task := Task{ID: "notification", Enabled: true, Schedule: Schedule{every: time.Minute}, Timeout: time.Second, Run: func(context.Context) error { return errors.New("failed") }}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	called := false
	engine.SetResultHandler(func(result Result, next time.Time) {
		called = true
		if result.Status != "failed" || result.TaskID != task.ID || next.IsZero() {
			t.Errorf("result callback = %#v, next = %s", result, next)
		}
	})
	if err := engine.RunNow(context.Background(), task.ID); err == nil {
		t.Fatal("RunNow() succeeded after task failure")
	}
	if !called {
		t.Fatal("result callback was not called")
	}
}

func TestResultHandlerWaitsForDurableRunRecord(t *testing.T) {
	engine := New(time.UTC, failingResultRecorder{err: errors.New("database unavailable")}, nil)
	task := Task{ID: "record_failure", Enabled: true, Timeout: time.Second, Run: func(context.Context) error {
		return errors.New("task failed")
	}}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	called := false
	engine.SetResultHandler(func(Result, time.Time) { called = true })
	if err := engine.RunNow(context.Background(), task.ID); err == nil {
		t.Fatal("RunNow() succeeded after task failure")
	}
	if called {
		t.Fatal("result handler ran without a durable scheduler record")
	}
}

func TestTaskDeadlineIsRecordedAsFailure(t *testing.T) {
	recorder := &resultRecorder{}
	engine := New(time.UTC, recorder, nil)
	task := Task{
		ID: "deadline", Enabled: true, Timeout: 10 * time.Millisecond,
		Run: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunNow(context.Background(), task.ID); err == nil {
		t.Fatal("RunNow() succeeded after the task deadline")
	}
	if got := recorder.results[0].Status; got != "failed" {
		t.Fatalf("recorded status = %q, want failed", got)
	}
}

func TestTaskDeadlineCancellationCompletesBeforeNextRun(t *testing.T) {
	engine := New(time.UTC, nil, nil)
	var mu sync.Mutex
	active, maximum, calls := 0, 0, 0
	firstCanceled := make(chan struct{})
	task := Task{
		ID: "deadline_overlap", Enabled: true, Timeout: 20 * time.Millisecond,
		Run: func(ctx context.Context) error {
			mu.Lock()
			calls++
			active++
			if active > maximum {
				maximum = active
			}
			call := calls
			mu.Unlock()
			defer func() {
				mu.Lock()
				active--
				mu.Unlock()
				if call == 1 {
					close(firstCanceled)
				}
			}()
			if call == 1 {
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
	}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	if err := engine.RunNow(context.Background(), task.ID); err == nil {
		t.Fatal("RunNow() succeeded after the deadline")
	}
	select {
	case <-firstCanceled:
	case <-time.After(time.Second):
		t.Fatal("task did not observe deadline cancellation")
	}
	if err := engine.RunNow(context.Background(), task.ID); err != nil {
		t.Fatalf("second RunNow() failed after deadline cancellation: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if maximum != 1 || calls != 2 {
		t.Fatalf("maximum concurrent tasks = %d, calls = %d; want 1 and 2", maximum, calls)
	}
}

func TestBuiltInCatalogRequiresHandlersAndKeepsRequiredTasksEnabled(t *testing.T) {
	definitions := BuiltInDefinitions()
	handlers := make(map[string]func(context.Context) error, len(definitions))
	for _, definition := range definitions {
		handlers[definition.ID] = func(context.Context) error { return nil }
	}
	engine := New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, map[string]bool{"health_probe": false}); err == nil {
		t.Fatal("RegisterBuiltIns() accepted disabling a required task")
	}
	engine = New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, map[string]bool{"backup_hourly": false}); err != nil {
		t.Fatalf("RegisterBuiltIns() rejected disabled skippable task: %v", err)
	}
	if len(engine.tasks) != len(definitions) {
		t.Fatalf("registered task count = %d, want %d", len(engine.tasks), len(definitions))
	}
	geoIPTask := engine.tasks["geoip_update"]
	if !geoIPTask.RetryOnFail || geoIPTask.RetryDelay != time.Hour {
		t.Fatalf("GeoIP retry defaults = enabled %t, delay %s; want true and 1h", geoIPTask.RetryOnFail, geoIPTask.RetryDelay)
	}
	cveTask := engine.tasks["cve_update"]
	if !cveTask.RetryOnFail || cveTask.RetryDelay != 5*time.Minute {
		t.Fatalf("CVE retry defaults = enabled %t, delay %s; want true and 5m", cveTask.RetryOnFail, cveTask.RetryDelay)
	}
}

func TestBuiltInRetryDelaysAreFixedByTask(t *testing.T) {
	for retry, want := range []time.Duration{time.Hour, time.Hour, time.Hour} {
		if got := taskRetryDelay(Task{ID: "geoip_update", RetryDelay: time.Hour}, retry); got != want {
			t.Errorf("GeoIP retry %d delay = %s, want %s", retry+1, got, want)
		}
		if got := taskRetryDelay(Task{ID: "blocklist_update", RetryDelay: time.Hour}, retry); got != want {
			t.Errorf("blocklist retry %d delay = %s, want %s", retry+1, got, want)
		}
	}
	for retry, want := range []time.Duration{5 * time.Minute, 10 * time.Minute, 20 * time.Minute} {
		if got := taskRetryDelay(Task{ID: "cve_update", RetryDelay: 5 * time.Minute}, retry); got != want {
			t.Errorf("CVE retry %d delay = %s, want %s", retry+1, got, want)
		}
	}
}

func TestBuiltInMinimumIntervalsApplyAtRegistrationAndReload(t *testing.T) {
	definitions := BuiltInDefinitions()
	handlers := make(map[string]func(context.Context) error, len(definitions))
	for _, definition := range definitions {
		handlers[definition.ID] = func(context.Context) error { return nil }
	}
	engine := New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, map[string]string{"health_probe": "@every 10s"}, nil); err == nil {
		t.Fatal("RegisterBuiltIns() accepted a health probe interval below its 30-second minimum")
	}

	engine = New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, nil); err != nil {
		t.Fatal(err)
	}
	updated := engine.Tasks()
	for _, task := range updated {
		if task.ID == "health_probe" {
			task.Expression = "@every 10s"
			if err := engine.ConfigureTask(context.Background(), task); err == nil {
				t.Fatal("ConfigureTask() accepted a health probe interval below its 30-second minimum")
			}
			return
		}
	}
	t.Fatal("health_probe task was not registered")
}

func TestBuiltInCatalogRejectsUnknownHandlerWhenModeBoundHandlerIsAbsent(t *testing.T) {
	definitions := BuiltInDefinitions()
	handlers := make(map[string]func(context.Context) error, len(definitions))
	for _, definition := range definitions {
		if definition.ID != "blocklist_update" {
			handlers[definition.ID] = func(context.Context) error { return nil }
		}
	}
	handlers["unknown_task"] = func(context.Context) error { return nil }
	if err := New(time.UTC, nil, nil).RegisterBuiltIns(handlers, nil, nil); err == nil {
		t.Fatal("RegisterBuiltIns() accepted an unknown handler while a mode-bound handler was absent")
	}
}

func TestBuiltInCatalogSkipsModeBoundTaskWhenFeatureIsOff(t *testing.T) {
	definitions := BuiltInDefinitions()
	handlers := make(map[string]func(context.Context) error, len(definitions)-2)
	for _, definition := range definitions {
		if definition.ID == "ssl_renewal" || definition.ID == "blocklist_update" {
			continue
		}
		handlers[definition.ID] = func(context.Context) error { return nil }
	}
	engine := New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, taskID := range []string{"ssl_renewal", "blocklist_update"} {
		if _, exists := engine.tasks[taskID]; exists {
			t.Fatalf("mode-bound task %s was registered without an enabled feature handler", taskID)
		}
	}
	if len(engine.tasks) != len(definitions)-2 {
		t.Fatalf("registered task count = %d, want %d", len(engine.tasks), len(definitions)-2)
	}
}

func TestSchedulerRetriesOnlyTransientFailures(t *testing.T) {
	if !retryableTaskError(&HTTPStatusError{Status: 503}) || !retryableTaskError(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}) {
		t.Fatal("transient HTTP and network errors were not classified as retryable")
	}
	for _, status := range []int{400, 401, 404, 500, 501} {
		if retryableTaskError(&HTTPStatusError{Status: status}) {
			t.Errorf("permanent HTTP status %d was classified as retryable", status)
		}
	}
	for _, canceled := range []error{context.Canceled, context.DeadlineExceeded} {
		if retryableTaskError(canceled) {
			t.Errorf("task context error %v was classified as retryable", canceled)
		}
	}

	recorder := &resultRecorder{}
	engine := New(time.UTC, recorder, nil)
	attempts := 0
	startedAt := make([]time.Time, 0, 2)
	task := Task{
		ID: "deadline_retry", Enabled: true, Timeout: 40 * time.Millisecond,
		RetryOnFail: true, RetryDelay: 40 * time.Millisecond,
		Run: func(ctx context.Context) error {
			attempts++
			startedAt = append(startedAt, time.Now())
			select {
			case <-time.After(25 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
			if attempts == 1 {
				return &HTTPStatusError{Status: 503}
			}
			return nil
		},
	}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	var callbacks []Result
	engine.SetResultHandler(func(result Result, _ time.Time) { callbacks = append(callbacks, result) })
	if err := engine.RunNow(context.Background(), task.ID); err != nil {
		t.Fatalf("RunNow() error = %v, want retry success", err)
	}
	if attempts != 2 || len(recorder.results) != 2 {
		t.Fatalf("attempts=%d persisted runs=%d, want 2 each", attempts, len(recorder.results))
	}
	if recorder.results[0].Status != "failed" || recorder.results[1].Status != "success" {
		t.Fatalf("persisted retry results = %#v, want failed then success", recorder.results)
	}
	if len(callbacks) != 2 || !callbacks[0].RetryScheduled || callbacks[1].RetryScheduled {
		t.Fatalf("retry callbacks = %#v, want retry scheduled then terminal success", callbacks)
	}
	if startedAt[1].Sub(startedAt[0]) < 60*time.Millisecond {
		t.Fatalf("retry began after %s, want first run plus out-of-deadline delay", startedAt[1].Sub(startedAt[0]))
	}
}

func TestSchedulerRetriesExhaustAsFourDurableRuns(t *testing.T) {
	recorder := &resultRecorder{}
	engine := New(time.UTC, recorder, nil)
	attempts := 0
	task := Task{
		ID: "retry_exhausted", Enabled: true, Timeout: time.Second,
		RetryOnFail: true, RetryDelay: time.Millisecond,
		Run: func(context.Context) error {
			attempts++
			return &HTTPStatusError{Status: 503}
		},
	}
	if err := engine.Register(task); err != nil {
		t.Fatal(err)
	}
	var callbacks []Result
	engine.SetResultHandler(func(result Result, _ time.Time) { callbacks = append(callbacks, result) })
	if err := engine.RunNow(context.Background(), task.ID); err == nil {
		t.Fatal("RunNow() succeeded after exhausting retries")
	}
	if attempts != 4 || len(recorder.results) != 4 || len(callbacks) != 4 {
		t.Fatalf("attempts=%d persisted=%d callbacks=%d, want 4 each", attempts, len(recorder.results), len(callbacks))
	}
	for index, result := range callbacks {
		if result.RetryScheduled != (index < 3) || result.RetriesExhausted != (index == 3) {
			t.Errorf("callback %d = %+v, want retryScheduled=%t retriesExhausted=%t", index, result, index < 3, index == 3)
		}
	}
}
