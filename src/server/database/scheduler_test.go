package database

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestSchedulerTaskPersistenceLocksAndHistory(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "scheduler.db"))
	ctx := context.Background()
	if err := store.SaveSchedulerTask(ctx, SchedulerTask{ID: "backup_daily", Name: "Daily backup", Enabled: true, Schedule: "0 2 * * *"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC)
	acquired, err := store.AcquireSchedulerLock(ctx, "backup_daily", "node-a", now, time.Hour)
	if err != nil || !acquired {
		t.Fatalf("AcquireSchedulerLock() = %v, %v; want true, nil", acquired, err)
	}
	acquired, err = store.AcquireSchedulerLock(ctx, "backup_daily", "node-b", now.Add(time.Minute), time.Hour)
	if err != nil || acquired {
		t.Fatalf("overlapping AcquireSchedulerLock() = %v, %v; want false, nil", acquired, err)
	}
	started := now.Unix()
	finished := now.Add(3 * time.Second).Unix()
	if err := store.FinishSchedulerTask(ctx, "node-a", SchedulerRun{TaskID: "backup_daily", StartedAt: started, FinishedAt: finished, Status: "success", DurationMS: 3000}, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	tasks, err := store.ListSchedulerTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].LastStatus != "success" || tasks[0].RunCount != 1 || tasks[0].FailCount != 0 || tasks[0].LockedBy != "" {
		t.Fatalf("scheduler task after success = %#v", tasks)
	}
	history, err := store.SchedulerHistory(ctx, "backup_daily", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Status != "success" || history[0].DurationMS != 3000 {
		t.Fatalf("scheduler history = %#v", history)
	}
}

func TestSchedulerRecoveryLeavesAnotherLiveNodeAlone(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "scheduler-recovery.db"))
	ctx := context.Background()
	if err := store.SaveSchedulerTask(ctx, SchedulerTask{ID: "health_probe", Name: "Health probe", Enabled: true, Schedule: "@every 30s"}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC)
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-b", now, 10*time.Minute); err != nil || !acquired {
		t.Fatalf("AcquireSchedulerLock() = %v, %v", acquired, err)
	}
	if err := store.RecoverSchedulerTasks(ctx, "node-a", now.Add(time.Minute), time.Hour, func(int) bool { return true }); err != nil {
		t.Fatal(err)
	}
	tasks, err := store.ListSchedulerTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].LastStatus != "running" || tasks[0].LockedBy != "node-b" {
		t.Fatalf("another live node's scheduler task changed: %#v", tasks)
	}
	if err := store.RecoverSchedulerTasks(ctx, "node-a", now.Add(2*time.Hour), time.Hour, func(int) bool { return true }); err != nil {
		t.Fatal(err)
	}
	tasks, err = store.ListSchedulerTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].LastStatus != "interrupted" || tasks[0].LockedBy != "" || tasks[0].FailCount != 0 {
		t.Fatalf("stale scheduler run was not recovered as interrupted: %#v", tasks)
	}
}
