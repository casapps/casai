package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var schedulerAuditTaskID = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

type SchedulerActionAudit struct {
	Action     string
	TaskID     string
	ActorType  string
	ActorID    string
	OldEnabled *bool
	NewEnabled *bool
	Succeeded  bool
	Error      string
}

func (store *Store) RecordSchedulerAction(ctx context.Context, event SchedulerActionAudit) error {
	if !schedulerAuditTaskID.MatchString(event.TaskID) || strings.TrimSpace(event.ActorID) == "" || len(event.ActorID) > 128 || strings.ContainsAny(event.ActorID, "\r\n\x00") {
		return errors.New("scheduler audit task and actor are required")
	}
	if event.ActorType != "root" && event.ActorType != "server_token" {
		return errors.New("scheduler audit actor type is invalid")
	}
	if len(event.Error) > 512 || strings.ContainsAny(event.Error, "\r\n\x00") {
		return errors.New("scheduler audit error is too long")
	}
	if event.Succeeded && event.Error != "" || !event.Succeeded && event.Error == "" {
		return errors.New("scheduler audit outcome does not match its error")
	}
	if event.Action != "task_manual_run" && event.Action != "task_enabled" && event.Action != "task_disabled" {
		return errors.New("scheduler audit action is invalid")
	}
	if event.Action == "task_enabled" || event.Action == "task_disabled" {
		if event.OldEnabled == nil || event.NewEnabled == nil || *event.NewEnabled != (event.Action == "task_enabled") {
			return errors.New("scheduler enable audit state is invalid")
		}
	}
	action := "scheduler." + event.Action
	details := fmt.Sprintf("task_name=%s source=cli actor.type=%s actor.id=%s outcome=%s", event.TaskID, event.ActorType, event.ActorID, schedulerActionOutcome(event.Succeeded))
	if event.OldEnabled != nil && event.NewEnabled != nil {
		details += fmt.Sprintf(" old.enabled=%t new.enabled=%t", *event.OldEnabled, *event.NewEnabled)
	}
	if event.Error != "" {
		details += " error=" + strings.NewReplacer("\n", " ", "\r", " ").Replace(event.Error)
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, actor_ip, target_type, target_id, details, success) VALUES (?, ?, 'scheduler', ?, 'local', 'scheduler_task', ?, ?, ?)", time.Now().UTC().Unix(), schedulerAuditLevel(event.Succeeded), action, event.TaskID, details, event.Succeeded)
		return err
	})
}

func (store *Store) RecordSchedulerFailure(ctx context.Context, taskID, taskName, failure string) error {
	if store == nil {
		return errors.New("database unavailable")
	}
	if !schedulerAuditTaskID.MatchString(taskID) || taskName != taskID {
		return errors.New("scheduler failure task identity is invalid")
	}
	if strings.TrimSpace(failure) == "" || len(failure) > 512 || strings.ContainsAny(failure, "\r\n\x00") {
		return errors.New("scheduler failure detail is invalid")
	}
	details := fmt.Sprintf("task_name=%s error=%s", taskName, failure)
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+store.table("audit_log")+" (timestamp, level, category, action, actor_ip, target_type, target_id, details, success) VALUES (?, 'error', 'scheduler', 'scheduler.task_failed', 'local', 'scheduler_task', ?, ?, 0)", time.Now().UTC().Unix(), taskID, details)
		return err
	})
}

func schedulerActionOutcome(succeeded bool) string {
	if succeeded {
		return "success"
	}
	return "failed"
}

func schedulerAuditLevel(succeeded bool) string {
	if succeeded {
		return "info"
	}
	return "error"
}
