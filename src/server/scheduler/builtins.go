package scheduler

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"time"
)

type Definition struct {
	ID              string
	DefaultSchedule string
	Enabled         bool
	Skippable       bool
	MinInterval     time.Duration
	RetryOnFail     bool
	RetryDelay      time.Duration
	ModeBound       bool
}

func BuiltInDefinitions() []Definition {
	return []Definition{
		{ID: "ssl_renewal", DefaultSchedule: "0 3 * * *", Enabled: true, ModeBound: true},
		{ID: "geoip_update", Enabled: true, Skippable: true, RetryOnFail: true, RetryDelay: time.Hour},
		{ID: "blocklist_update", Enabled: true, Skippable: true, RetryOnFail: true, RetryDelay: time.Hour, ModeBound: true},
		{ID: "security_cleanup", DefaultSchedule: "30 3 * * *", Enabled: true},
		{ID: "keyserver_retry", DefaultSchedule: "@every 15m", Enabled: true, MinInterval: 15 * time.Minute},
		{ID: "cve_update", Enabled: true, Skippable: true, RetryOnFail: true, RetryDelay: 5 * time.Minute},
		{ID: "cookie_key_rotation", DefaultSchedule: "20 3 * * *", Enabled: true},
		{ID: "update_check", Enabled: true, Skippable: true},
		{ID: "token_cleanup", DefaultSchedule: "@every 15m", Enabled: true, MinInterval: 15 * time.Minute},
		{ID: "public_ip_refresh", DefaultSchedule: "@every 12h", Enabled: true, Skippable: true, MinInterval: 12 * time.Hour},
		{ID: "ip_block_cleanup", DefaultSchedule: "@every 1m", Enabled: true, MinInterval: time.Minute},
		{ID: "database_check", DefaultSchedule: "@every 1m", Enabled: true, MinInterval: time.Minute},
		{ID: "log_rotation", DefaultSchedule: "0 0 * * *", Enabled: true},
		{ID: "backup_daily", DefaultSchedule: "0 2 * * *", Enabled: true, Skippable: true},
		{ID: "backup_hourly", DefaultSchedule: "@hourly", Enabled: false, Skippable: true},
		{ID: "disk_check", DefaultSchedule: "@every 5m", Enabled: true, Skippable: true, MinInterval: 5 * time.Minute},
		{ID: "healthcheck_self", DefaultSchedule: "@every 5m", Enabled: true, MinInterval: 5 * time.Minute},
		{ID: "health_probe", DefaultSchedule: "@every 30s", Enabled: true, MinInterval: 30 * time.Second},
	}
}

func RandomizedSchedule(id string) (string, error) {
	weekly := id == "geoip_update"
	switch id {
	case "geoip_update", "blocklist_update", "cve_update", "update_check":
	default:
		return "", fmt.Errorf("task %q does not use a randomized schedule", id)
	}
	minuteOfWindow, err := rand.Int(rand.Reader, big.NewInt(180))
	if err != nil {
		return "", fmt.Errorf("choose randomized task schedule: %w", err)
	}
	minute := int(minuteOfWindow.Int64())
	hour := 3 + minute/60
	minute %= 60
	if weekly {
		return fmt.Sprintf("%d %d * * 0", minute, hour), nil
	}
	return fmt.Sprintf("%d %d * * *", minute, hour), nil
}

func DefaultTimeout(interval time.Duration) time.Duration {
	timeout := time.Hour
	if interval > 0 && interval/2 < timeout {
		timeout = interval / 2
	}
	if timeout < 10*time.Second {
		return 10 * time.Second
	}
	return timeout
}

func DefaultTimeoutForSchedule(schedule Schedule, location *time.Location, now time.Time) time.Duration {
	first := schedule.Next(now, location)
	if first.IsZero() {
		return time.Hour
	}
	second := schedule.Next(first, location)
	if second.IsZero() {
		return time.Hour
	}
	return DefaultTimeout(second.Sub(first))
}

func validateTaskInterval(task Task, location *time.Location, now time.Time) error {
	if task.MinInterval <= 0 {
		return nil
	}
	first := task.Schedule.Next(now, location)
	second := task.Schedule.Next(first, location)
	if first.IsZero() || second.IsZero() || second.Sub(first) < task.MinInterval {
		return fmt.Errorf("scheduler task %q schedule must be at least %s apart", task.ID, task.MinInterval)
	}
	return nil
}

func (scheduler *Scheduler) RegisterBuiltIns(handlers map[string]func(context.Context) error, schedules map[string]string, enabled map[string]bool) error {
	definitions := BuiltInDefinitions()
	known := make(map[string]struct{}, len(definitions))
	for _, definition := range definitions {
		known[definition.ID] = struct{}{}
		handler := handlers[definition.ID]
		if handler == nil {
			if definition.ModeBound {
				continue
			}
			return fmt.Errorf("built-in scheduler task %q has no handler", definition.ID)
		}
		expression := definition.DefaultSchedule
		if configured := schedules[definition.ID]; configured != "" {
			expression = configured
		} else if expression == "" {
			var err error
			expression, err = RandomizedSchedule(definition.ID)
			if err != nil {
				return err
			}
		}
		parsed, err := ParseSchedule(expression)
		if err != nil {
			return err
		}
		if err := validateTaskInterval(Task{ID: definition.ID, Schedule: parsed, MinInterval: definition.MinInterval}, scheduler.location, time.Now()); err != nil {
			return err
		}
		isEnabled := definition.Enabled
		if value, ok := enabled[definition.ID]; ok {
			if !definition.Skippable && !value {
				return fmt.Errorf("built-in scheduler task %q cannot be disabled", definition.ID)
			}
			isEnabled = value
		}
		timeout := DefaultTimeoutForSchedule(parsed, scheduler.location, time.Now())
		if err := scheduler.Register(Task{ID: definition.ID, Expression: expression, Schedule: parsed, Enabled: isEnabled, Skippable: definition.Skippable, ModeBound: definition.ModeBound, MinInterval: definition.MinInterval, Timeout: timeout, RetryOnFail: definition.RetryOnFail, RetryDelay: definition.RetryDelay, Run: handler}); err != nil {
			return err
		}
	}
	for id := range handlers {
		if _, found := known[id]; !found {
			return fmt.Errorf("scheduler handler map contains unknown task %q", id)
		}
	}
	return nil
}
