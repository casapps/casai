package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
)

func TestDatabaseRecorderPersistsTaskExecutionAndState(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "scheduler.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close scheduler database: %v", err)
		}
	})
	if err := store.InitializeAppSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	recorder, err := NewDatabaseRecorder(store, "node-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewDatabaseRecorder(nil, "node-a", time.UTC); err == nil {
		t.Fatal("nil database was accepted")
	}
	if _, err := NewDatabaseRecorder(store, "", time.UTC); err == nil {
		t.Fatal("empty lock holder was accepted")
	}
	schedule, err := ParseSchedule("@every 1m")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, time.December, 28, 2, 0, 0, 0, time.UTC)
	task := Task{ID: "database_check", Enabled: true, Expression: "@every 1m", Schedule: schedule, Timeout: 20 * time.Minute}
	if err := recorder.RegisterTask(context.Background(), Task{ID: "invalid"}, started); err == nil {
		t.Fatal("task without a persistent schedule expression was accepted")
	}
	if err := recorder.RegisterTask(context.Background(), task, started); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Record(context.Background(), Result{TaskID: "missing", StartedAt: started, FinishedAt: started.Add(time.Second), Status: "success"}); err == nil {
		t.Fatal("unregistered task result was recorded")
	}
	if acquired, err := recorder.Acquire(context.Background(), task, started); err != nil || !acquired {
		t.Fatalf("first lease acquired=%t error=%v", acquired, err)
	}
	if acquired, err := recorder.Acquire(context.Background(), task, started.Add(time.Minute)); err != nil || acquired {
		t.Fatalf("overlapping lease acquired=%t error=%v", acquired, err)
	}
	finished := started.Add(2 * time.Minute)
	if err := recorder.Record(context.Background(), Result{TaskID: task.ID, StartedAt: started, FinishedAt: finished, Status: "failed", Err: context.DeadlineExceeded}); err != nil {
		t.Fatal(err)
	}
	states, err := recorder.LoadTaskStates(context.Background())
	if err != nil || len(states) != 1 || states[0].ID != task.ID || !states[0].NextRun.Equal(finished.Add(time.Minute)) {
		t.Fatalf("persisted states = %+v, %v", states, err)
	}
	if err := recorder.SetEnabled(context.Background(), task.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := recorder.RecordSkipped(context.Background(), task.ID, finished, finished.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Recover(context.Background(), finished.Add(30*time.Minute), func(int) bool { return false }); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseRecorderUsesProcessProbeForCLILockRecovery(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "cli-lock.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close scheduler database: %v", err)
		}
	})
	if err := store.InitializeAppSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	if err := store.SaveSchedulerTask(ctx, database.SchedulerTask{ID: "manual-task", Name: "Manual task", Enabled: true, Schedule: "@daily"}); err != nil {
		t.Fatal(err)
	}
	if acquired, err := store.AcquireSchedulerLock(ctx, "manual-task", "cli:12345", now, time.Hour); err != nil || !acquired {
		t.Fatalf("CLI lock acquired=%t err=%v", acquired, err)
	}
	recorder, err := NewDatabaseRecorder(store, "server-node", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	recorder.SetProcessAlive(func(pid int) bool { return pid == 12345 })
	if err := recorder.Recover(ctx, now.Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	states, err := store.ListSchedulerTasks(ctx)
	if err != nil || len(states) != 1 || states[0].LastStatus != "running" {
		t.Fatalf("live CLI lock recovery state = %+v, err=%v; want running", states, err)
	}
	recorder.SetProcessAlive(func(int) bool { return false })
	if err := recorder.Recover(ctx, now.Add(2*time.Minute), nil); err != nil {
		t.Fatal(err)
	}
	states, err = store.ListSchedulerTasks(ctx)
	if err != nil || len(states) != 1 || states[0].LastStatus != "interrupted" {
		t.Fatalf("stale CLI lock recovery state = %+v, err=%v; want interrupted", states, err)
	}
}

func TestModeBoundTaskTogglePreservesHistoryAndStableID(t *testing.T) {
	store, err := database.Open(context.Background(), database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "mode-bound.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close mode-bound database: %v", err)
		}
	})
	if err := store.InitializeAppSecrets(context.Background()); err != nil {
		t.Fatal(err)
	}
	recorder, err := NewDatabaseRecorder(store, "node-mode-bound", time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	engine := New(time.UTC, recorder, nil)
	schedule, err := ParseSchedule("@every 1h")
	if err != nil {
		t.Fatal(err)
	}
	task := Task{ID: "blocklist_update", Expression: "@every 1h", Schedule: schedule, Enabled: true, Skippable: true, ModeBound: true, Timeout: time.Hour, Run: func(context.Context) error { return nil }}
	if err := engine.SetModeBoundTemplate(task); err != nil {
		t.Fatal(err)
	}
	if err := engine.ConfigureModeBoundTask(context.Background(), task, true); err != nil {
		t.Fatalf("enable mode-bound task: %v", err)
	}
	if err := engine.RunNow(context.Background(), task.ID); err != nil {
		t.Fatalf("run mode-bound task: %v", err)
	}
	if err := engine.ConfigureModeBoundTask(context.Background(), task, false); err != nil {
		t.Fatalf("disable mode-bound task: %v", err)
	}
	if got := engine.Tasks(); len(got) != 0 {
		t.Fatalf("disabled feature tasks remain registered: %+v", got)
	}
	if err := engine.ConfigureModeBoundTask(context.Background(), task, true); err != nil {
		t.Fatalf("re-enable mode-bound task: %v", err)
	}
	if got := engine.Tasks(); len(got) != 1 || got[0].ID != "blocklist_update" {
		t.Fatalf("re-enabled task registry = %+v", got)
	}
	history, err := store.SchedulerHistory(context.Background(), task.ID, 10)
	if err != nil || len(history) != 1 {
		t.Fatalf("history after feature toggle = %+v, %v", history, err)
	}
}
