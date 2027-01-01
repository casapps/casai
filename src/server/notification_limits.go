package server

import (
	"context"
	"sync"
	"time"
)

type scheduledBackupTaskContextKey struct{}

func withScheduledBackupTask(ctx context.Context, task string) context.Context {
	return context.WithValue(ctx, scheduledBackupTaskContextKey{}, task)
}

func scheduledBackupFailureTask(ctx context.Context, event string) (string, bool) {
	if event != "backup.failed" {
		return "", false
	}
	task, ok := ctx.Value(scheduledBackupTaskContextKey{}).(string)
	return task, ok && task != ""
}

type taskNotificationLimiter struct {
	mu       sync.Mutex
	lastSent map[string]time.Time
}

func (limiter *taskNotificationLimiter) CanSend(task string, now time.Time) bool {
	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	lastSent := limiter.lastSent[task]
	return lastSent.IsZero() || now.Sub(lastSent) >= 24*time.Hour
}

func (limiter *taskNotificationLimiter) MarkAttempted(task string, now time.Time) {
	limiter.mu.Lock()
	if limiter.lastSent == nil {
		limiter.lastSent = make(map[string]time.Time)
	}
	limiter.lastSent[task] = now
	limiter.mu.Unlock()
}

func (limiter *taskNotificationLimiter) Reset(task string) {
	limiter.mu.Lock()
	delete(limiter.lastSent, task)
	limiter.mu.Unlock()
}
