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
