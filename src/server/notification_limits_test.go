package server

import (
	"context"
	"testing"
	"time"
)

func TestTaskNotificationLimiterUsesPerTaskTwentyFourHourWindow(t *testing.T) {
	var limiter taskNotificationLimiter
	first := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if !limiter.CanSend("backup_daily", first) {
		t.Fatal("first task notice was unexpectedly limited")
	}
	limiter.MarkAttempted("backup_daily", first)
	if limiter.CanSend("backup_daily", first.Add(23*time.Hour+59*time.Minute)) {
		t.Fatal("same task notice passed before 24 hours")
	}
	if !limiter.CanSend("backup_hourly", first.Add(time.Hour)) {
		t.Fatal("different task notice was incorrectly limited")
	}
	if !limiter.CanSend("backup_daily", first.Add(24*time.Hour)) {
		t.Fatal("same task notice remained limited at 24 hours")
	}
	limiter.Reset("backup_daily")
	if !limiter.CanSend("backup_daily", first.Add(time.Hour)) {
		t.Fatal("successful task reset did not clear its notice limit")
	}
}

func TestScheduledBackupFailureLimitExcludesManualNotices(t *testing.T) {
	task, scheduled := scheduledBackupFailureTask(context.Background(), "backup.failed")
	if scheduled || task != "" {
		t.Fatalf("manual backup failure classified as scheduled: task=%q scheduled=%t", task, scheduled)
	}
	ctx := withScheduledBackupTask(context.Background(), "backup_daily")
	task, scheduled = scheduledBackupFailureTask(ctx, "backup.failed")
	if !scheduled || task != "backup_daily" {
		t.Fatalf("scheduled backup failure = task %q, scheduled %t", task, scheduled)
	}
	if _, scheduled := scheduledBackupFailureTask(ctx, "backup_complete"); scheduled {
		t.Fatal("successful backup event classified as a scheduled failure")
	}
}

func TestTaskNotificationLimiterSuppressesRetryAfterFailedSendAttempt(t *testing.T) {
	var limiter taskNotificationLimiter
	attemptedAt := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	limiter.MarkAttempted("backup_hourly", attemptedAt)
	if limiter.CanSend("backup_hourly", attemptedAt.Add(time.Hour)) {
		t.Fatal("failed SMTP attempt did not consume the task's 24-hour window")
	}
}
