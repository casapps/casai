package scheduler

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

type resultRecorder struct {
	mu      sync.Mutex
	results []Result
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

func (recorder *resultRecorder) Record(_ context.Context, result Result) error {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.results = append(recorder.results, result)
	return nil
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

func TestBuiltInCatalogRequiresHandlersAndKeepsRequiredTasksEnabled(t *testing.T) {
	definitions := BuiltInDefinitions()
	handlers := make(map[string]func(context.Context) error, len(definitions))
	for _, definition := range definitions {
		handlers[definition.ID] = func(context.Context) error { return nil }
	}
	engine := New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, map[string]bool{"health_probe": false}, nil); err == nil {
		t.Fatal("RegisterBuiltIns() accepted disabling a required task")
	}
	engine = New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, map[string]bool{"backup_hourly": false}, nil); err != nil {
		t.Fatalf("RegisterBuiltIns() rejected disabled skippable task: %v", err)
	}
	if len(engine.tasks) != len(definitions) {
		t.Fatalf("registered task count = %d, want %d", len(engine.tasks), len(definitions))
	}
}

func TestBuiltInCatalogSkipsModeBoundTaskWhenFeatureIsOff(t *testing.T) {
	definitions := BuiltInDefinitions()
	handlers := make(map[string]func(context.Context) error, len(definitions)-1)
	for _, definition := range definitions {
		if definition.ModeBound {
			continue
		}
		handlers[definition.ID] = func(context.Context) error { return nil }
	}
	engine := New(time.UTC, nil, nil)
	if err := engine.RegisterBuiltIns(handlers, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, exists := engine.tasks["ssl_renewal"]; exists {
		t.Fatal("mode-bound SSL task was registered without an ACME handler")
	}
	if len(engine.tasks) != len(definitions)-1 {
		t.Fatalf("registered task count = %d, want %d", len(engine.tasks), len(definitions)-1)
	}
}

func TestRetryableTaskRetriesWithinItsDeadline(t *testing.T) {
	attempts := 0
	task := Task{
		ID: "retry", RetryOnFail: true, RetryDelay: time.Millisecond,
		Run: func(context.Context) error {
			attempts++
			if attempts == 1 {
				return RetryableError{Err: errors.New("temporary failure")}
			}
			return nil
		},
	}
	if err := runTask(context.Background(), task); err != nil {
		t.Fatalf("runTask() error = %v", err)
	}
	if attempts != 2 {
		t.Fatalf("task attempts = %d, want 2", attempts)
	}
}
