package database

import (
	"context"
	"database/sql"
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

func TestSchedulerLockTakeoverRecordsStaleRunOnce(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "scheduler-takeover.db"))
	ctx := context.Background()
	if err := store.SaveSchedulerTask(ctx, SchedulerTask{ID: "health_probe", Name: "Health probe", Enabled: true, Schedule: "@every 30s"}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC)
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-a", started, time.Minute); err != nil || !acquired {
		t.Fatalf("initial AcquireSchedulerLock() = %v, %v; want true, nil", acquired, err)
	}
	takeover := started.Add(2 * time.Minute)
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-b", takeover, time.Minute); err != nil || !acquired {
		t.Fatalf("stale AcquireSchedulerLock() = %v, %v; want true, nil", acquired, err)
	}
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-c", takeover, time.Minute); err != nil || acquired {
		t.Fatalf("duplicate takeover AcquireSchedulerLock() = %v, %v; want false, nil", acquired, err)
	}
	tasks, err := store.ListSchedulerTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	history, err := store.SchedulerHistory(ctx, "health_probe", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].LockedBy != "node-b" || tasks[0].LastStatus != "running" || tasks[0].FailCount != 0 {
		t.Fatalf("task after takeover = %#v", tasks)
	}
	if len(history) != 1 || history[0].Status != "interrupted" || history[0].StartedAt != started.Unix() || history[0].FinishedAt != takeover.Unix() {
		t.Fatalf("stale-run history = %#v, want one interrupted record", history)
	}
}

func TestSchedulerLockTakeoverRecoversMissingTimestampOnce(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "scheduler-missing-lock-time.db"))
	ctx := context.Background()
	if err := store.SaveSchedulerTask(ctx, SchedulerTask{ID: "health_probe", Name: "Health probe", Enabled: true, Schedule: "@every 30s"}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, time.January, 2, 2, 0, 0, 0, time.UTC)
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-a", started, time.Minute); err != nil || !acquired {
		t.Fatalf("initial AcquireSchedulerLock() = %v, %v; want true, nil", acquired, err)
	}
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE scheduler_tasks SET locked_at = NULL WHERE id = ?", "health_probe")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	takeover := started.Add(2 * time.Minute)
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-b", takeover, time.Minute); err != nil || !acquired {
		t.Fatalf("missing-time takeover = %v, %v; want true, nil", acquired, err)
	}
	if acquired, err := store.AcquireSchedulerLock(ctx, "health_probe", "node-c", takeover, time.Minute); err != nil || acquired {
		t.Fatalf("repeat takeover = %v, %v; want false, nil", acquired, err)
	}
	history, err := store.SchedulerHistory(ctx, "health_probe", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Status != "interrupted" || history[0].StartedAt != takeover.Unix() || history[0].FinishedAt != takeover.Unix() {
		t.Fatalf("missing-time takeover history = %#v, want one interrupted record", history)
	}
	tasks, err := store.ListSchedulerTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 1 || tasks[0].LockedBy != "node-b" || tasks[0].LastStatus != "running" || tasks[0].FailCount != 0 {
		t.Fatalf("task after missing-time takeover = %#v", tasks)
	}
}

func TestSchedulerHistoryRetentionKeepsNewestHundredPerTask(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "scheduler-history-retention.db"))
	ctx := context.Background()
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		for run := int64(0); run < 105; run++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO scheduler_history (task_id, started_at, finished_at, status, duration_ms) VALUES (?, ?, ?, 'success', 1)", "health_probe", run, run); err != nil {
				return err
			}
		}
		for run := int64(0); run < 3; run++ {
			if _, err := tx.ExecContext(ctx, "INSERT INTO scheduler_history (task_id, started_at, finished_at, status, duration_ms) VALUES (?, ?, ?, 'success', 1)", "backup_daily", run, run); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PruneSchedulerHistory(ctx, 100); err != nil {
		t.Fatal(err)
	}
	healthHistory, err := store.SchedulerHistory(ctx, "health_probe", 1000)
	if err != nil {
		t.Fatal(err)
	}
	backupHistory, err := store.SchedulerHistory(ctx, "backup_daily", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(healthHistory) != 100 || healthHistory[0].StartedAt != 104 || healthHistory[len(healthHistory)-1].StartedAt != 5 {
		t.Fatalf("retained health history = %#v, want timestamps 104 through 5", healthHistory)
	}
	if len(backupHistory) != 3 {
		t.Fatalf("retained backup history count = %d, want 3", len(backupHistory))
	}
}
