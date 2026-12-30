package scheduler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime/debug"
	"sort"
	"sync"
	"time"
	_ "time/tzdata"
)

type Task struct {
	ID          string
	Name        string
	Expression  string
	Schedule    Schedule
	Enabled     bool
	Skippable   bool
	Timeout     time.Duration
	RetryOnFail bool
	RetryDelay  time.Duration
	Retryable   func(error) bool
	Run         func(context.Context) error
}

type Result struct {
	TaskID     string
	StartedAt  time.Time
	FinishedAt time.Time
	Status     string
	Err        error
}

type RetryableError struct{ Err error }

func (err RetryableError) Error() string {
	if err.Err == nil {
		return "retryable scheduler task failure"
	}
	return err.Err.Error()
}

func (err RetryableError) Unwrap() error { return err.Err }

type Recorder interface {
	Record(context.Context, Result) error
}

type TaskLocker interface {
	Acquire(context.Context, Task, time.Time) (bool, error)
}

type TaskRegistrar interface {
	RegisterTask(context.Context, Task, time.Time) error
}

type TaskState struct {
	ID      string
	NextRun time.Time
}

type TaskStateLoader interface {
	LoadTaskStates(context.Context) ([]TaskState, error)
}

type TaskRecoverer interface {
	Recover(context.Context, time.Time, func(int) bool) error
}

type SkipRecorder interface {
	RecordSkipped(context.Context, string, time.Time, time.Time) error
}

type EnabledWriter interface {
	SetEnabled(context.Context, string, bool) error
}

type Scheduler struct {
	mu       sync.Mutex
	tasks    map[string]Task
	next     map[string]time.Time
	running  map[string]bool
	location *time.Location
	catchUp  time.Duration
	recorder Recorder
	locker   TaskLocker
	logger   *slog.Logger
	onResult func(Result, time.Time)
	started  bool
	closing  bool
	stopped  bool
	cancel   context.CancelFunc
	runs     sync.WaitGroup
	wake     chan struct{}
	done     chan struct{}
}

func (scheduler *Scheduler) SetResultHandler(handler func(Result, time.Time)) {
	scheduler.mu.Lock()
	scheduler.onResult = handler
	scheduler.mu.Unlock()
}

func New(location *time.Location, recorder Recorder, logger *slog.Logger) *Scheduler {
	if location == nil {
		location = time.UTC
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	engine := &Scheduler{
		tasks: make(map[string]Task), next: make(map[string]time.Time),
		running: make(map[string]bool), location: location,
		recorder: recorder, logger: logger, wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
	if locker, ok := recorder.(TaskLocker); ok {
		engine.locker = locker
	}
	engine.catchUp = time.Hour
	return engine
}

func (scheduler *Scheduler) Running() bool {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	return scheduler.started && !scheduler.closing && !scheduler.stopped
}

func (scheduler *Scheduler) SetCatchUpWindow(window time.Duration) error {
	if window < 0 {
		return errors.New("scheduler catch-up window cannot be negative")
	}
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if scheduler.started || scheduler.stopped {
		return errors.New("scheduler catch-up window must be set before start")
	}
	scheduler.catchUp = window
	return nil
}

func (scheduler *Scheduler) Register(task Task) error {
	if task.ID == "" || task.Run == nil {
		return errors.New("scheduler task requires an id and run function")
	}
	if task.Timeout <= 0 {
		return errors.New("scheduler task timeout must be positive")
	}
	if task.Expression != "" {
		parsed, err := ParseSchedule(task.Expression)
		if err != nil {
			return err
		}
		task.Schedule = parsed
	}
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	if scheduler.started || scheduler.stopped {
		return errors.New("cannot register a task after scheduler start")
	}
	if _, exists := scheduler.tasks[task.ID]; exists {
		return fmt.Errorf("scheduler task %q is already registered", task.ID)
	}
	scheduler.tasks[task.ID] = task
	return nil
}

func (scheduler *Scheduler) Start(ctx context.Context) error {
	runContext, cancel := context.WithCancel(ctx)
	scheduler.mu.Lock()
	if scheduler.started || scheduler.stopped {
		scheduler.mu.Unlock()
		cancel()
		return errors.New("scheduler already started")
	}
	now := time.Now()
	tasks := make([]Task, 0, len(scheduler.tasks))
	for _, task := range scheduler.tasks {
		tasks = append(tasks, task)
	}
	scheduler.mu.Unlock()
	if recoverer, ok := scheduler.recorder.(TaskRecoverer); ok {
		if err := recoverer.Recover(ctx, now, nil); err != nil {
			cancel()
			return fmt.Errorf("recover scheduler state: %w", err)
		}
	}
	states := make(map[string]time.Time)
	if loader, ok := scheduler.recorder.(TaskStateLoader); ok {
		loaded, err := loader.LoadTaskStates(ctx)
		if err != nil {
			cancel()
			return fmt.Errorf("load scheduler state: %w", err)
		}
		for _, state := range loaded {
			states[state.ID] = state.NextRun
		}
	}
	nextRuns := make(map[string]time.Time, len(tasks))
	if registrar, ok := scheduler.recorder.(TaskRegistrar); ok {
		for _, task := range tasks {
			next := states[task.ID]
			if next.IsZero() || next.Before(now) && now.Sub(next) > scheduler.catchUp {
				next = task.Schedule.Next(now, scheduler.location)
			}
			if err := registrar.RegisterTask(ctx, task, next); err != nil {
				cancel()
				return fmt.Errorf("register scheduler task %s: %w", task.ID, err)
			}
			nextRuns[task.ID] = next
		}
	} else {
		for _, task := range tasks {
			next := states[task.ID]
			if next.IsZero() || next.Before(now) && now.Sub(next) > scheduler.catchUp {
				next = task.Schedule.Next(now, scheduler.location)
			}
			nextRuns[task.ID] = next
		}
	}
	scheduler.mu.Lock()
	if scheduler.stopped {
		scheduler.mu.Unlock()
		cancel()
		return errors.New("scheduler cannot restart after shutdown")
	}
	scheduler.started = true
	scheduler.closing = false
	scheduler.cancel = cancel
	scheduler.next = nextRuns
	scheduler.mu.Unlock()
	taskIDs := make([]string, 0, len(tasks))
	for _, task := range tasks {
		taskIDs = append(taskIDs, task.ID)
	}
	sort.Strings(taskIDs)
	scheduler.logger.Info("scheduler started", "tasks", taskIDs)
	go scheduler.loop(runContext)
	return nil
}

func (scheduler *Scheduler) Stop(ctx context.Context) error {
	scheduler.mu.Lock()
	started := scheduler.started
	cancel := scheduler.cancel
	if started {
		scheduler.closing = true
	}
	scheduler.mu.Unlock()
	if !started {
		return nil
	}
	cancel()
	select {
	case <-scheduler.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	runsDone := make(chan struct{})
	go func() {
		scheduler.runs.Wait()
		close(runsDone)
	}()
	select {
	case <-runsDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (scheduler *Scheduler) RunNow(ctx context.Context, id string) error {
	scheduler.mu.Lock()
	task, exists := scheduler.tasks[id]
	if !exists {
		scheduler.mu.Unlock()
		return fmt.Errorf("unknown scheduler task %q", id)
	}
	if scheduler.closing {
		scheduler.mu.Unlock()
		return errors.New("scheduler is shutting down")
	}
	if !task.Enabled {
		scheduler.mu.Unlock()
		return fmt.Errorf("scheduler task %q is disabled", id)
	}
	if scheduler.running[id] {
		scheduler.mu.Unlock()
		return fmt.Errorf("scheduler task %q is already running", id)
	}
	scheduler.running[id] = true
	scheduler.mu.Unlock()
	if scheduler.locker != nil {
		acquired, err := scheduler.locker.Acquire(ctx, task, time.Now())
		if err != nil {
			scheduler.clearRunning(id)
			return err
		}
		if !acquired {
			scheduler.clearRunning(id)
			return fmt.Errorf("scheduler task %q is locked by another run", id)
		}
	}
	scheduler.runs.Add(1)
	return scheduler.execute(ctx, task)
}

func (scheduler *Scheduler) SetEnabled(ctx context.Context, id string, enabled bool) error {
	scheduler.mu.Lock()
	task, exists := scheduler.tasks[id]
	if !exists {
		scheduler.mu.Unlock()
		return fmt.Errorf("unknown scheduler task %q", id)
	}
	if !task.Skippable && !enabled {
		scheduler.mu.Unlock()
		return fmt.Errorf("scheduler task %q cannot be disabled", id)
	}
	scheduler.mu.Unlock()
	if writer, ok := scheduler.recorder.(EnabledWriter); ok {
		if err := writer.SetEnabled(ctx, id, enabled); err != nil {
			return err
		}
	}
	scheduler.mu.Lock()
	task.Enabled = enabled
	scheduler.tasks[id] = task
	scheduler.mu.Unlock()
	return nil
}

func (scheduler *Scheduler) loop(ctx context.Context) {
	defer close(scheduler.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			scheduler.mu.Lock()
			scheduler.started = false
			scheduler.stopped = true
			scheduler.mu.Unlock()
			return
		case <-scheduler.wake:
		case <-ticker.C:
		}
		scheduler.dispatchDue(ctx, time.Now())
	}
}

func (scheduler *Scheduler) dispatchDue(parent context.Context, now time.Time) {
	scheduler.mu.Lock()
	due := make([]Task, 0)
	skipped := make([]Task, 0)
	for id, task := range scheduler.tasks {
		if !task.Enabled || scheduler.next[id].After(now) {
			continue
		}
		if scheduler.running[id] {
			skipped = append(skipped, task)
			scheduler.next[id] = task.Schedule.Next(now, scheduler.location)
			continue
		}
		scheduler.running[id] = true
		due = append(due, task)
		scheduler.next[id] = task.Schedule.Next(now, scheduler.location)
	}
	scheduler.mu.Unlock()
	if recorder, ok := scheduler.recorder.(SkipRecorder); ok {
		for _, task := range skipped {
			if err := recorder.RecordSkipped(parent, task.ID, now, task.Schedule.Next(now, scheduler.location)); err != nil {
				scheduler.logger.Error("skipped scheduler occurrence could not be recorded", "task", task.ID, "error", err)
			}
		}
	}
	for _, task := range due {
		if scheduler.locker != nil {
			acquired, err := scheduler.locker.Acquire(parent, task, now)
			if err != nil || !acquired {
				scheduler.clearRunning(task.ID)
				if err != nil {
					scheduler.logger.Error("scheduler task lock failed", "task", task.ID, "error", err)
				}
				if recorder, ok := scheduler.recorder.(SkipRecorder); ok {
					if recordErr := recorder.RecordSkipped(parent, task.ID, now, task.Schedule.Next(now, scheduler.location)); recordErr != nil {
						scheduler.logger.Error("skipped scheduler occurrence could not be recorded", "task", task.ID, "error", recordErr)
					}
				}
				continue
			}
		}
		scheduler.runs.Add(1)
		go func() { _ = scheduler.execute(parent, task) }()
	}
}

func (scheduler *Scheduler) clearRunning(id string) {
	scheduler.mu.Lock()
	scheduler.running[id] = false
	scheduler.mu.Unlock()
}

func (scheduler *Scheduler) execute(parent context.Context, task Task) error {
	defer scheduler.runs.Done()
	started := time.Now()
	ctx, cancel := context.WithTimeout(parent, task.Timeout)
	defer cancel()
	result := Result{TaskID: task.ID, StartedAt: started}
	completed := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				scheduler.logger.Error("scheduled task panicked", "task", task.ID, "panic", recovered, "stack", string(debug.Stack()))
				completed <- fmt.Errorf("task panic: %v", recovered)
			}
		}()
		completed <- runTask(ctx, task)
	}()
	select {
	case result.Err = <-completed:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.Err = fmt.Errorf("task exceeded its %s deadline", task.Timeout)
			result.Status = "failed"
		} else {
			result.Err = context.Canceled
			result.Status = "interrupted"
		}
	}
	result.FinishedAt = time.Now()
	result.Status = "success"
	if result.Err != nil {
		result.Status = "failed"
	}
	if errors.Is(parent.Err(), context.Canceled) {
		result.Status = "interrupted"
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		result.Err = fmt.Errorf("task exceeded its %s deadline", task.Timeout)
		result.Status = "failed"
	}
	scheduler.mu.Lock()
	scheduler.running[task.ID] = false
	scheduler.mu.Unlock()
	if scheduler.recorder != nil {
		if err := scheduler.recorder.Record(context.WithoutCancel(parent), result); err != nil {
			scheduler.logger.Error("scheduler run could not be recorded", "task", task.ID, "error", err)
		}
	}
	scheduler.mu.Lock()
	resultHandler := scheduler.onResult
	scheduler.mu.Unlock()
	if resultHandler != nil && result.Status != "interrupted" {
		resultHandler(result, task.Schedule.Next(result.FinishedAt, scheduler.location))
	}
	if result.Err != nil {
		scheduler.logger.Warn("scheduled task failed", "task", task.ID, "error", result.Err)
		return result.Err
	}
	scheduler.logger.Debug("scheduled task succeeded", "task", task.ID)
	return nil
}

func runTask(ctx context.Context, task Task) error {
	delay := task.RetryDelay
	if delay <= 0 {
		delay = 5 * time.Minute
	}
	for attempt := 0; ; attempt++ {
		err := task.Run(ctx)
		if err == nil || !task.RetryOnFail || attempt >= 3 {
			return err
		}
		retryable := false
		if task.Retryable != nil {
			retryable = task.Retryable(err)
		} else {
			var marked RetryableError
			retryable = errors.As(err, &marked)
		}
		if !retryable {
			return err
		}
		wait := delay << attempt
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
