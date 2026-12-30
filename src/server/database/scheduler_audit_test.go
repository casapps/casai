package database

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecordSchedulerActionStoresAuditableMetadata(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	oldEnabled, newEnabled := true, false
	if err := store.RecordSchedulerAction(context.Background(), SchedulerActionAudit{
		Action: "task_disabled", TaskID: "backup_daily", ActorType: "root", ActorID: "uid:0",
		OldEnabled: &oldEnabled, NewEnabled: &newEnabled, Succeeded: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		var category, action, actorIP, targetType, targetID, details string
		var success int
		if err := query.QueryRowContext(context.Background(), "SELECT category, action, actor_ip, target_type, target_id, details, success FROM audit_log ORDER BY id DESC LIMIT 1").Scan(&category, &action, &actorIP, &targetType, &targetID, &details, &success); err != nil {
			return err
		}
		if category != "scheduler" || action != "scheduler.task_disabled" || actorIP != "local" || targetType != "scheduler_task" || targetID != "backup_daily" || success != 1 {
			t.Errorf("audit row = %q %q %q %q %q %d", category, action, actorIP, targetType, targetID, success)
		}
		for _, want := range []string{"task_name=backup_daily", "source=cli", "actor.type=root", "old.enabled=true", "new.enabled=false"} {
			if !strings.Contains(details, want) {
				t.Errorf("audit details %q do not contain %q", details, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRecordSchedulerActionRejectsInvalidEvents(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	for _, event := range []SchedulerActionAudit{
		{Action: "task_manual_run", TaskID: "bad task", ActorType: "root", ActorID: "uid:0", Succeeded: true},
		{Action: "task_manual_run", TaskID: "backup_daily", ActorType: "unknown", ActorID: "x", Succeeded: true},
		{Action: "task_manual_run", TaskID: "backup_daily", ActorType: "root", ActorID: "uid:0\nsource=cli", Succeeded: true},
		{Action: "task_enabled", TaskID: "backup_daily", ActorType: "root", ActorID: "uid:0", Succeeded: true},
		{Action: "task_manual_run", TaskID: "backup_daily", ActorType: "root", ActorID: "uid:0", Succeeded: false},
	} {
		if err := store.RecordSchedulerAction(context.Background(), event); err == nil {
			t.Errorf("RecordSchedulerAction accepted invalid event %#v", event)
		}
	}
}

func TestRecordSchedulerFailureUsesMappedAuditTable(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if err := store.RecordSchedulerFailure(context.Background(), "token_cleanup", "token_cleanup", "database unavailable"); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		var category, action, target, details string
		var success int
		if err := query.QueryRowContext(context.Background(), "SELECT category, action, target_id, details, success FROM audit_log ORDER BY id DESC LIMIT 1").Scan(&category, &action, &target, &details, &success); err != nil {
			return err
		}
		if category != "scheduler" || action != "scheduler.task_failed" || target != "token_cleanup" || success != 0 || !strings.Contains(details, "task_name=token_cleanup") || !strings.Contains(details, "error=database unavailable") {
			t.Errorf("scheduler failure row = %q %q %q %q %d", category, action, target, details, success)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSchedulerFailure(context.Background(), "bad id", "task", "failure"); err == nil {
		t.Fatal("RecordSchedulerFailure accepted an invalid task id")
	}
}
