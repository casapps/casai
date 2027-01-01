package scheduler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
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
	ModeBound   bool
	MinInterval time.Duration
	Timeout     time.Duration
	RetryOnFail bool
	RetryDelay  time.Duration
	Retryable   func(error) bool
	Run         func(context.Context) error
}

type Result struct {
	TaskID           string
	StartedAt        time.Time
	FinishedAt       time.Time
	Status           string
	Err              error
	RetryScheduled   bool
	RetriesExhausted bool
	retryable        bool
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

type LocationWriter interface {
	SetLocation(*time.Location)
}

type Scheduler struct {
	mu             sync.Mutex
	configureMu    sync.Mutex
	tasks          map[string]Task
	next           map[string]time.Time
	catchUpPending map[string]bool
	running        map[string]bool
	location       *time.Location
	catchUp        time.Duration
	recorder       Recorder
	recordTimeout  time.Duration
	locker         TaskLocker
	logger         *slog.Logger
	errorFormatter func(error) string
	onResult       func(Result, time.Time)
	started        bool
	closing        bool
	stopped        bool
	cancel         context.CancelFunc
	runContext     context.Context
	runs           sync.WaitGroup
	wake           chan struct{}
	done           chan struct{}
	modeBound      map[string]Task
}

// ConfigureTask applies live configuration to a registered task and persists
// its effective schedule and enabled state before waking the scheduler loop.
func (scheduler *Scheduler) ConfigureTask(ctx context.Context, task Task) error {
	if task.ID == "" {
		return errors.New("scheduler task configuration is incomplete")
	}
	if task.Expression != "" {
		parsed, err := ParseSchedule(task.Expression)
		if err != nil {
			return err
		}
		task.Schedule = parsed
	}
	scheduler.configureMu.Lock()
	defer scheduler.configureMu.Unlock()
	scheduler.mu.Lock()
	current, exists := scheduler.tasks[task.ID]
	if !exists {
		scheduler.mu.Unlock()
		return fmt.Errorf("unknown scheduler task %q", task.ID)
	}
	if task.Run == nil {
		task.Run = current.Run
	}
	if task.Name == "" {
		task.Name = current.Name
	}
	if task.Expression == "" {
		task.Schedule = current.Schedule
	}
	if task.Expression == "" {
		task.Expression = current.Expression
	}
	if task.Timeout <= 0 {
		task.Timeout = current.Timeout
	}
	if task.RetryDelay <= 0 {
		task.RetryDelay = current.RetryDelay
	}
	task.MinInterval = current.MinInterval
	if task.Timeout <= 0 {
		scheduler.mu.Unlock()
		return errors.New("scheduler task timeout must be positive")
	}
	if err := validateTaskInterval(task, scheduler.location, time.Now()); err != nil {
		scheduler.mu.Unlock()
		return err
	}
	if !task.Enabled && !current.Skippable {
		scheduler.mu.Unlock()
		return fmt.Errorf("scheduler task %q cannot be disabled", task.ID)
	}
	task.Skippable = current.Skippable
	oldNext := scheduler.next[task.ID]
	next := oldNext
	if task.Expression != current.Expression {
		next = task.Schedule.Next(time.Now(), scheduler.location)
	}
	scheduler.mu.Unlock()

	if registrar, ok := scheduler.recorder.(TaskRegistrar); ok {
		if err := registrar.RegisterTask(ctx, task, next); err != nil {
			return fmt.Errorf("persist scheduler task %s configuration: %w", task.ID, err)
		}
	} else if writer, ok := scheduler.recorder.(EnabledWriter); ok && task.Enabled != current.Enabled {
		if err := writer.SetEnabled(ctx, task.ID, task.Enabled); err != nil {
			return err
		}
	}

	scheduler.mu.Lock()
	scheduler.tasks[task.ID] = task
	if !next.IsZero() {
		scheduler.next[task.ID] = next
	}
	scheduler.mu.Unlock()
	select {
	case scheduler.wake <- struct{}{}:
	default:
	}
	return nil
}

// Tasks returns a stable snapshot of registered tasks for live configuration.
func (scheduler *Scheduler) Tasks() []Task {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	tasks := make([]Task, 0, len(scheduler.tasks))
	for _, task := range scheduler.tasks {
		tasks = append(tasks, task)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	return tasks
}

// SetModeBoundTemplate retains a task implementation for live feature toggles.
func (scheduler *Scheduler) SetModeBoundTemplate(task Task) error {
	if task.ID == "" || !task.ModeBound || task.Run == nil || task.Timeout <= 0 {
		return errors.New("mode-bound scheduler task template is invalid")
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
	if scheduler.modeBound == nil {
		scheduler.modeBound = make(map[string]Task)
	}
	scheduler.modeBound[task.ID] = task
	return nil
}

// ModeBoundTemplate returns the retained implementation for a feature task.
func (scheduler *Scheduler) ModeBoundTemplate(id string) (Task, bool) {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	task, found := scheduler.modeBound[id]
	return task, found
}

// ConfigureModeBoundTask registers or removes a feature task without changing
// its stable persistent ID or historical rows.
func (scheduler *Scheduler) ConfigureModeBoundTask(ctx context.Context, task Task, active bool) error {
	scheduler.configureMu.Lock()
	defer scheduler.configureMu.Unlock()
	scheduler.mu.Lock()
	if !task.ModeBound {
		scheduler.mu.Unlock()
		return errors.New("scheduler task is not mode-bound")
	}
	current, exists := scheduler.tasks[task.ID]
	if !active {
		if !exists {
			scheduler.mu.Unlock()
			return nil
		}
		if writer, ok := scheduler.recorder.(EnabledWriter); ok {
			scheduler.mu.Unlock()
			if err := writer.SetEnabled(ctx, task.ID, false); err != nil {
				return err
			}
			scheduler.mu.Lock()
		}
		delete(scheduler.tasks, task.ID)
		delete(scheduler.next, task.ID)
		scheduler.mu.Unlock()
		return nil
	}
	if !exists {
		if task.ID == "" || task.Run == nil || task.Timeout <= 0 || task.Expression == "" {
			scheduler.mu.Unlock()
			return errors.New("mode-bound scheduler task configuration is incomplete")
		}
		parsed, err := ParseSchedule(task.Expression)
		if err != nil {
			scheduler.mu.Unlock()
			return err
		}
		task.Schedule = parsed
		if err := validateTaskInterval(task, scheduler.location, time.Now()); err != nil {
			scheduler.mu.Unlock()
			return err
		}
		next := parsed.Next(time.Now(), scheduler.location)
		scheduler.mu.Unlock()
		registrar, ok := scheduler.recorder.(TaskRegistrar)
		if !ok {
			return errors.New("mode-bound scheduler task requires persistent registration")
		}
		if err := registrar.RegisterTask(ctx, task, next); err != nil {
			return err
		}
		scheduler.mu.Lock()
		scheduler.tasks[task.ID] = task
		scheduler.next[task.ID] = next
		scheduler.mu.Unlock()
		select {
		case scheduler.wake <- struct{}{}:
		default:
		}
		return nil
	}
	task.Skippable = current.Skippable
	task.ModeBound = true
	if task.Run == nil {
		task.Run = current.Run
	}
	if task.Timeout <= 0 {
		task.Timeout = current.Timeout
	}
	if task.Expression != "" {
		parsed, err := ParseSchedule(task.Expression)
		if err != nil {
			scheduler.mu.Unlock()
			return err
		}
		task.Schedule = parsed
	} else {
		task.Expression = current.Expression
		task.Schedule = current.Schedule
	}
	if task.RetryDelay <= 0 {
		task.RetryDelay = current.RetryDelay
	}
	task.MinInterval = current.MinInterval
	if err := validateTaskInterval(task, scheduler.location, time.Now()); err != nil {
		scheduler.mu.Unlock()
		return err
	}
	next := scheduler.next[task.ID]
	if task.Expression != current.Expression {
		next = task.Schedule.Next(time.Now(), scheduler.location)
	}
	scheduler.mu.Unlock()
	registrar, ok := scheduler.recorder.(TaskRegistrar)
	if !ok {
		return errors.New("mode-bound scheduler task requires persistent registration")
	}
	if err := registrar.RegisterTask(ctx, task, next); err != nil {
		return err
	}
	scheduler.mu.Lock()
	scheduler.tasks[task.ID] = task
	if !next.IsZero() {
		scheduler.next[task.ID] = next
	}
	scheduler.mu.Unlock()
	select {
	case scheduler.wake <- struct{}{}:
	default:
	}
	return nil
}

func (scheduler *Scheduler) SetResultHandler(handler func(Result, time.Time)) {
	scheduler.mu.Lock()
	scheduler.onResult = handler
	scheduler.mu.Unlock()
}

// SetErrorFormatter redacts task failures before they are recorded or logged.
func (scheduler *Scheduler) SetErrorFormatter(formatter func(error) string) {
	scheduler.mu.Lock()
	scheduler.errorFormatter = formatter
	scheduler.mu.Unlock()
}

func (scheduler *Scheduler) formatTaskError(err error) error {
	if err == nil {
		return nil
	}
	scheduler.mu.Lock()
	formatter := scheduler.errorFormatter
	scheduler.mu.Unlock()
	if formatter == nil {
		return err
	}
	message := formatter(err)
	if message == "" {
		message = "task failed"
	}
	return errors.New(message)
}

func New(location *time.Location, recorder Recorder, logger *slog.Logger) *Scheduler {
	if location == nil {
		location = time.UTC
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	engine := &Scheduler{
		tasks: make(map[string]Task), next: make(map[string]time.Time), catchUpPending: make(map[string]bool),
		running: make(map[string]bool), location: location, modeBound: make(map[string]Task),
		recorder: recorder, recordTimeout: 5 * time.Second, logger: logger, wake: make(chan struct{}, 1), done: make(chan struct{}),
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

// SetLocation changes the timezone used by cron tasks and persists their next
// occurrences for the new location.
func (scheduler *Scheduler) SetLocation(ctx context.Context, location *time.Location) error {
	if location == nil {
		return errors.New("scheduler timezone is required")
	}
	scheduler.configureMu.Lock()
	defer scheduler.configureMu.Unlock()
	scheduler.mu.Lock()
	scheduler.location = location
	tasks := make([]Task, 0, len(scheduler.tasks))
	for _, task := range scheduler.tasks {
		tasks = append(tasks, task)
	}
	scheduler.mu.Unlock()
	if writer, ok := scheduler.recorder.(LocationWriter); ok {
		writer.SetLocation(location)
	}
	for _, task := range tasks {
		next := task.Schedule.Next(time.Now(), location)
		if registrar, ok := scheduler.recorder.(TaskRegistrar); ok {
			if err := registrar.RegisterTask(ctx, task, next); err != nil {
				return fmt.Errorf("persist scheduler timezone for %s: %w", task.ID, err)
			}
		}
		scheduler.mu.Lock()
		scheduler.next[task.ID] = next
		scheduler.mu.Unlock()
	}
	select {
	case scheduler.wake <- struct{}{}:
	default:
	}
	return nil
}

// Location reports the timezone currently used for scheduled occurrences.
func (scheduler *Scheduler) Location() *time.Location {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	return scheduler.location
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
	scheduler.configureMu.Lock()
	defer scheduler.configureMu.Unlock()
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
	catchUpRuns := make(map[string]bool)
	if registrar, ok := scheduler.recorder.(TaskRegistrar); ok {
		for _, task := range tasks {
			next := states[task.ID]
			missedWithinWindow := !next.IsZero() && next.Before(now) && now.Sub(next) <= scheduler.catchUp
			if next.IsZero() || next.Before(now) && !missedWithinWindow {
				next = task.Schedule.Next(now, scheduler.location)
			}
			if missedWithinWindow {
				catchUpRuns[task.ID] = true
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
			missedWithinWindow := !next.IsZero() && next.Before(now) && now.Sub(next) <= scheduler.catchUp
			if next.IsZero() || next.Before(now) && !missedWithinWindow {
				next = task.Schedule.Next(now, scheduler.location)
			}
			if missedWithinWindow {
				catchUpRuns[task.ID] = true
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
	scheduler.runContext = runContext
	scheduler.next = nextRuns
	scheduler.catchUpPending = catchUpRuns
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
	runContext := ctx
	var cancel context.CancelFunc
	var stopSchedulerCancel func() bool
	if scheduler.started && scheduler.runContext != nil {
		runContext, cancel = context.WithCancel(ctx)
		stopSchedulerCancel = context.AfterFunc(scheduler.runContext, cancel)
	}
	scheduler.running[id] = true
	scheduler.mu.Unlock()
	if cancel != nil {
		defer cancel()
		defer stopSchedulerCancel()
	}
	if scheduler.locker != nil {
		lockTimeout := scheduler.recordTimeout
		if lockTimeout <= 0 {
			lockTimeout = 5 * time.Second
		}
		lockContext, lockCancel := context.WithTimeout(runContext, lockTimeout)
		acquired, err := scheduler.locker.Acquire(lockContext, task, time.Now())
		lockCancel()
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
	return scheduler.execute(runContext, task)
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
	type scheduledTask struct {
		task        Task
		scheduledAt time.Time
		nextRun     time.Time
	}
	due := make([]scheduledTask, 0)
	catchUp := make([]scheduledTask, 0)
	skipped := make([]scheduledTask, 0)
	scheduler.mu.Lock()
	for id, task := range scheduler.tasks {
		if !task.Enabled || scheduler.next[id].After(now) {
			continue
		}
		scheduledAt := scheduler.next[id]
		nextRun := task.Schedule.Next(now, scheduler.location)
		if now.Sub(scheduledAt) > scheduler.catchUp {
			scheduler.next[id] = nextRun
			delete(scheduler.catchUpPending, id)
			skipped = append(skipped, scheduledTask{task: task, scheduledAt: scheduledAt, nextRun: nextRun})
			continue
		}
		if scheduler.running[id] {
			skipped = append(skipped, scheduledTask{task: task, scheduledAt: scheduledAt, nextRun: nextRun})
			scheduler.next[id] = nextRun
			continue
		}
		scheduler.running[id] = true
		entry := scheduledTask{task: task, scheduledAt: scheduledAt, nextRun: nextRun}
		if scheduler.catchUpPending[id] || now.Sub(scheduledAt) > time.Second {
			catchUp = append(catchUp, entry)
		} else {
			due = append(due, entry)
		}
		delete(scheduler.catchUpPending, id)
		scheduler.next[id] = nextRun
	}
	scheduler.mu.Unlock()
	byScheduledTime := func(entries []scheduledTask) {
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].scheduledAt.Equal(entries[j].scheduledAt) {
				return entries[i].task.ID < entries[j].task.ID
			}
			return entries[i].scheduledAt.Before(entries[j].scheduledAt)
		})
	}
	byScheduledTime(due)
	byScheduledTime(catchUp)
	recordSkipped := func(entry scheduledTask) {
		recorder, ok := scheduler.recorder.(SkipRecorder)
		if !ok {
			return
		}
		recordContext, cancel := context.WithTimeout(parent, scheduler.recordTimeout)
		defer cancel()
		if err := recorder.RecordSkipped(recordContext, entry.task.ID, entry.scheduledAt, entry.nextRun); err != nil {
			scheduler.logger.Error("skipped scheduler occurrence could not be recorded", "task", entry.task.ID, "error", scheduler.formatTaskError(err))
		}
	}
	for _, entry := range skipped {
		recordSkipped(entry)
	}
	start := func(entry scheduledTask) {
		if scheduler.locker != nil {
			lockContext, cancel := context.WithTimeout(parent, scheduler.recordTimeout)
			acquired, err := scheduler.locker.Acquire(lockContext, entry.task, now)
			cancel()
			if err != nil || !acquired {
				scheduler.clearRunning(entry.task.ID)
				if err != nil {
					scheduler.logger.Error("scheduler task lock failed", "task", entry.task.ID, "error", scheduler.formatTaskError(err))
				}
				recordSkipped(entry)
				return
			}
		}
		scheduler.runs.Add(1)
		go func() { _ = scheduler.execute(parent, entry.task) }()
	}
	for _, entry := range due {
		start(entry)
	}
	if len(catchUp) == 0 {
		return
	}
	scheduler.runs.Add(1)
	go func() {
		defer scheduler.runs.Done()
		for _, entry := range catchUp {
			if parent.Err() != nil {
				scheduler.clearRunning(entry.task.ID)
				continue
			}
			if scheduler.locker != nil {
				lockContext, cancel := context.WithTimeout(parent, scheduler.recordTimeout)
				acquired, err := scheduler.locker.Acquire(lockContext, entry.task, now)
				cancel()
				if err != nil || !acquired {
					scheduler.clearRunning(entry.task.ID)
					if err != nil {
						scheduler.logger.Error("scheduler task lock failed", "task", entry.task.ID, "error", scheduler.formatTaskError(err))
					}
					recordSkipped(entry)
					continue
				}
			}
			scheduler.runs.Add(1)
			_ = scheduler.execute(parent, entry.task)
		}
	}()
}

func (scheduler *Scheduler) clearRunning(id string) {
	scheduler.mu.Lock()
	scheduler.running[id] = false
	scheduler.mu.Unlock()
}

func (scheduler *Scheduler) execute(parent context.Context, task Task) error {
	defer scheduler.runs.Done()
	defer scheduler.clearRunning(task.ID)
	for attempt := 0; ; attempt++ {
		result, recorded := scheduler.executeAttempt(parent, task)
		retryable := result.Err != nil && result.Status != "interrupted" && task.RetryOnFail && result.retryable
		retry := retryable && attempt < 3
		result.RetryScheduled = retry
		result.RetriesExhausted = retryable && !retry
		if recorded {
			scheduler.notifyResult(result, task)
		}
		if result.Err == nil {
			scheduler.logger.Debug("scheduled task succeeded", "task", task.ID)
		} else if result.Status == "interrupted" {
			scheduler.logger.Warn("scheduled task interrupted", "task", task.ID)
		} else if result.RetriesExhausted {
			scheduler.logger.Error("scheduled task retries exhausted", "task", task.ID, "error", result.Err)
		} else {
			scheduler.logger.Warn("scheduled task failed", "task", task.ID, "error", result.Err)
		}
		if result.Err == nil || !retry {
			return result.Err
		}
		if err := waitForRetry(parent, taskRetryDelay(task, attempt)); err != nil {
			return err
		}
		if scheduler.locker != nil {
			lockTimeout := scheduler.recordTimeout
			if lockTimeout <= 0 {
				lockTimeout = 5 * time.Second
			}
			lockContext, cancel := context.WithTimeout(parent, lockTimeout)
			acquired, err := scheduler.locker.Acquire(lockContext, task, time.Now())
			cancel()
			if err != nil {
				return fmt.Errorf("acquire scheduler task lock for retry: %w", err)
			}
			if !acquired {
				return errors.New("scheduler task retry lock is held by another run")
			}
		}
	}
}

func (scheduler *Scheduler) notifyResult(result Result, task Task) {
	scheduler.mu.Lock()
	resultHandler := scheduler.onResult
	location := scheduler.location
	scheduler.mu.Unlock()
	if resultHandler != nil && result.Status != "interrupted" {
		resultHandler(result, task.Schedule.Next(result.FinishedAt, location))
	}
}

func (scheduler *Scheduler) executeAttempt(parent context.Context, task Task) (Result, bool) {
	started := time.Now()
	ctx, cancel := context.WithTimeout(parent, task.Timeout)
	defer cancel()
	result := Result{TaskID: task.ID, StartedAt: started}
	completed := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				panicErr := fmt.Errorf("task panic: %v", recovered)
				safeErr := scheduler.formatTaskError(panicErr)
				scheduler.logger.Error("scheduled task panicked", "task", task.ID, "error", safeErr.Error(), "stack", string(debug.Stack()))
				completed <- panicErr
			}
		}()
		completed <- task.Run(ctx)
	}()
	select {
	case result.Err = <-completed:
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			result.Err = fmt.Errorf("task exceeded its %s deadline", task.Timeout)
		} else {
			result.Err = context.Canceled
			result.Status = "interrupted"
		}
	}
	result.FinishedAt = time.Now()
	if result.Status == "" {
		result.Status = "success"
		if result.Err != nil {
			result.Status = "failed"
		}
	}
	if errors.Is(parent.Err(), context.Canceled) {
		result.Status = "interrupted"
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		result.Err = fmt.Errorf("task exceeded its %s deadline", task.Timeout)
		result.Status = "failed"
	}
	result.retryable = result.Err != nil && result.Status == "failed" && task.RetryOnFail && scheduler.taskErrorRetryable(task, result.Err)
	result.Err = scheduler.formatTaskError(result.Err)
	recorded := scheduler.recorder == nil
	if scheduler.recorder != nil {
		recordTimeout := scheduler.recordTimeout
		if recordTimeout <= 0 {
			recordTimeout = 5 * time.Second
		}
		recordContext, recordCancel := context.WithTimeout(context.WithoutCancel(parent), recordTimeout)
		if err := scheduler.recorder.Record(recordContext, result); err != nil {
			scheduler.logger.Error("scheduler run could not be recorded", "task", task.ID, "error", scheduler.formatTaskError(err))
		} else {
			recorded = true
		}
		recordCancel()
	}
	return result, recorded
}

func (scheduler *Scheduler) taskErrorRetryable(task Task, err error) bool {
	if task.Retryable != nil {
		return task.Retryable(err)
	}
	return retryableTaskError(err)
}

func waitForRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func taskRetryDelay(task Task, retry int) time.Duration {
	delay := task.RetryDelay
	if delay <= 0 {
		delay = 5 * time.Minute
	}
	if task.ID != "cve_update" {
		return delay
	}
	for exponent := 0; exponent < retry; exponent++ {
		if delay > time.Duration(1<<62-1) {
			return time.Duration(1<<63 - 1)
		}
		delay *= 2
	}
	return delay
}

func retryableTaskError(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var marked RetryableError
	if errors.As(err, &marked) {
		return true
	}
	var classified interface{ Retryable() bool }
	if errors.As(err, &classified) && classified.Retryable() {
		return true
	}
	var statusError *HTTPStatusError
	if errors.As(err, &statusError) {
		switch statusError.Status {
		case 408, 429, 502, 503, 504:
			return true
		default:
			return false
		}
	}
	var networkError net.Error
	return errors.As(err, &networkError)
}
