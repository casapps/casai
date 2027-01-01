package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/database"
)

type DatabaseRecorder struct {
	store        *database.Store
	holder       string
	location     *time.Location
	processAlive func(int) bool
	mu           sync.RWMutex
	tasks        map[string]Task
}

// SetProcessAlive configures local CLI-lock recovery on startup.
func (recorder *DatabaseRecorder) SetProcessAlive(processAlive func(int) bool) {
	recorder.mu.Lock()
	recorder.processAlive = processAlive
	recorder.mu.Unlock()
}

func NewDatabaseRecorder(store *database.Store, holder string, location *time.Location) (*DatabaseRecorder, error) {
	if store == nil || holder == "" {
		return nil, errors.New("scheduler database and lock holder are required")
	}
	if location == nil {
		location = time.UTC
	}
	return &DatabaseRecorder{store: store, holder: holder, location: location, tasks: make(map[string]Task)}, nil
}

func (recorder *DatabaseRecorder) RegisterTask(ctx context.Context, task Task, firstRun time.Time) error {
	if task.Expression == "" {
		return fmt.Errorf("scheduler task %q has no persistent schedule expression", task.ID)
	}
	name := task.Name
	if name == "" {
		name = task.ID
	}
	recorder.mu.Lock()
	recorder.tasks[task.ID] = task
	recorder.mu.Unlock()
	return recorder.store.SaveSchedulerTask(ctx, database.SchedulerTask{
		ID: task.ID, Name: name, Enabled: task.Enabled, Schedule: task.Expression, NextRun: timePointer(firstRun),
	})
}

func (recorder *DatabaseRecorder) Acquire(ctx context.Context, task Task, now time.Time) (bool, error) {
	lease := 10 * time.Minute
	if doubled := task.Timeout * 2; doubled > lease {
		lease = doubled
	}
	return recorder.store.AcquireSchedulerLock(ctx, task.ID, recorder.holder, now, lease)
}

func (recorder *DatabaseRecorder) Record(ctx context.Context, result Result) error {
	recorder.mu.RLock()
	task, exists := recorder.tasks[result.TaskID]
	location := recorder.location
	recorder.mu.RUnlock()
	if !exists {
		return fmt.Errorf("scheduler task %q is not registered in this process", result.TaskID)
	}
	next := task.Schedule.Next(result.FinishedAt, location)
	message := ""
	if result.Err != nil {
		message = result.Err.Error()
	}
	return recorder.store.FinishSchedulerTask(ctx, recorder.holder, database.SchedulerRun{
		TaskID: result.TaskID, StartedAt: result.StartedAt.Unix(), FinishedAt: result.FinishedAt.Unix(),
		Status: result.Status, Error: message, DurationMS: result.FinishedAt.Sub(result.StartedAt).Milliseconds(),
	}, next)
}

func (recorder *DatabaseRecorder) Recover(ctx context.Context, now time.Time, processAlive func(int) bool) error {
	leases := make(map[string]time.Duration)
	recorder.mu.RLock()
	if processAlive == nil {
		processAlive = recorder.processAlive
	}
	for _, task := range recorder.tasks {
		lease := 10 * time.Minute
		if task.Timeout*2 > lease {
			lease = task.Timeout * 2
		}
		leases[task.ID] = lease
	}
	recorder.mu.RUnlock()
	return recorder.store.RecoverSchedulerTasksWithLeases(ctx, recorder.holder, now, leases, 10*time.Minute, processAlive)
}

func (recorder *DatabaseRecorder) LoadTaskStates(ctx context.Context) ([]TaskState, error) {
	rows, err := recorder.store.ListSchedulerTasks(ctx)
	if err != nil {
		return nil, err
	}
	states := make([]TaskState, 0, len(rows))
	for _, row := range rows {
		if row.NextRun == nil {
			continue
		}
		states = append(states, TaskState{ID: row.ID, NextRun: time.Unix(*row.NextRun, 0)})
	}
	return states, nil
}

func (recorder *DatabaseRecorder) SetEnabled(ctx context.Context, id string, enabled bool) error {
	return recorder.store.UpdateSchedulerEnabled(ctx, id, enabled)
}

// SetLocation updates the timezone used when recording future task runs.
func (recorder *DatabaseRecorder) SetLocation(location *time.Location) {
	if location == nil {
		return
	}
	recorder.mu.Lock()
	recorder.location = location
	recorder.mu.Unlock()
}

func (recorder *DatabaseRecorder) RecordSkipped(ctx context.Context, id string, scheduledAt, nextRun time.Time) error {
	return recorder.store.RecordSchedulerSkipped(ctx, id, scheduledAt, nextRun)
}

func timePointer(value time.Time) *int64 {
	seconds := value.Unix()
	return &seconds
}
