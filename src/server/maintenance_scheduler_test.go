package server

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/casapps/casai/src/server/database"
	serverscheduler "github.com/casapps/casai/src/server/scheduler"
)

func TestParseMaintenanceSchedulerCommand(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    maintenanceSchedulerCommand
		wantErr bool
	}{
		{
			name: "list with startup options",
			args: []string{"--config", "/tmp/config", "--maintenance", "scheduler", "list"},
			want: maintenanceSchedulerCommand{action: "list", startup: []string{"--config", "/tmp/config"}},
		},
		{
			name: "manual run",
			args: []string{"--maintenance", "scheduler", "run", "backup_daily"},
			want: maintenanceSchedulerCommand{action: "run", taskID: "backup_daily"},
		},
		{
			name: "startup options after command",
			args: []string{"--maintenance", "scheduler", "show", "backup_daily", "--server", "system"},
			want: maintenanceSchedulerCommand{action: "show", taskID: "backup_daily", startup: []string{"--server", "system"}},
		},
		{name: "list rejects task id", args: []string{"--maintenance", "scheduler", "list", "backup_daily"}, wantErr: true},
		{name: "unknown task id", args: []string{"--maintenance", "scheduler", "show", "not_a_task"}, wantErr: true},
		{name: "unknown action", args: []string{"--maintenance", "scheduler", "start"}, wantErr: true},
		{name: "duplicate maintenance", args: []string{"--maintenance", "scheduler", "list", "--maintenance", "backup"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseMaintenanceSchedulerCommand(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parse error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Errorf("parsed command = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestMaintenanceSchedulerDisplayUsesClientTimezone(t *testing.T) {
	t.Setenv("TZ", "America/Los_Angeles")
	location := maintenanceSchedulerLocation(map[string]any{"scheduler": map[string]any{"timezone": "Asia/Tokyo"}})
	if location.String() != "America/Los_Angeles" {
		t.Fatalf("maintenance display timezone = %q, want client TZ", location)
	}
}

func TestRecordSchedulerFailureHonorsSubsystemAudit(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := recordSchedulerFailure(ctx, store, serverscheduler.Result{TaskID: "token_cleanup", Status: "failed", Err: errors.New("expired token cleanup failed")}, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := recordSchedulerFailure(ctx, store, serverscheduler.Result{TaskID: "backup_daily", Status: "failed", Err: errors.New("backup failed")}, true, nil); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_log WHERE action = 'scheduler.task_failed'").Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("scheduler failure event count = %d, want one event without subsystem coverage", count)
	}
}

func TestSchedulerAuditErrorRedactsConfiguredSecrets(t *testing.T) {
	settings := map[string]any{"server": map[string]any{"token": "operator-secret"}}
	got := schedulerAuditError(errors.New("request failed for operator-secret"), settings)
	if got != "request failed for [redacted]" {
		t.Fatalf("sanitized error = %q", got)
	}
}
