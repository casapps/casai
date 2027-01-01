package server

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/support"
)

func TestParseUpdateCommand(t *testing.T) {
	cases := []struct {
		name       string
		args       []string
		wantAction string
		wantArgs   []string
	}{
		{name: "check", args: []string{"--update", "check"}, wantAction: "check"},
		{name: "inline check", args: []string{"--update=check", "--server", "system"}, wantAction: "check", wantArgs: []string{"--server", "system"}},
		{name: "install", args: []string{"--update", "yes", "--server", "user"}, wantAction: "yes", wantArgs: []string{"--server", "user"}},
		{name: "branch", args: []string{"--update", "branch", "beta", "--server", "system"}, wantAction: "branch=beta", wantArgs: []string{"--server", "system"}},
		{name: "inline branch", args: []string{"--update=branch", "devel", "--server", "system"}, wantAction: "branch=devel", wantArgs: []string{"--server", "system"}},
		{name: "help", args: []string{"--update", "--help"}, wantAction: "help"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			action, remaining, err := parseUpdateCommand(test.args)
			if err != nil {
				t.Fatal(err)
			}
			if action != test.wantAction {
				t.Fatalf("action = %q, want %q", action, test.wantAction)
			}
			if !reflect.DeepEqual(remaining, test.wantArgs) {
				t.Fatalf("remaining = %#v, want %#v", remaining, test.wantArgs)
			}
		})
	}
}

func TestPersistUpdateCheckResultUpsertsLatestSuccessfulResult(t *testing.T) {
	directory := t.TempDir()
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{databaseDriver: "sqlite", databaseDir: directory, values: map[string]any{}}
	checkedAt := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if err := persistUpdateCheckResult(context.Background(), settings, "stable", "v9.9.9", true, checkedAt); err != nil {
		t.Fatal(err)
	}
	if err := persistUpdateCheckResult(context.Background(), settings, "stable", support.Version, false, checkedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	store, err := database.Open(context.Background(), databaseConfigForSettings(settings, "server"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var channel, current, latest string
	var available bool
	var timestamp int64
	if err := store.Read(context.Background(), func(query database.ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT channel, current_version, latest_version, available, checked_at FROM update_check_state WHERE id = ?", "server").Scan(&channel, &current, &latest, &available, &timestamp)
	}); err != nil {
		t.Fatal(err)
	}
	if channel != "stable" || current != support.Version || latest != support.Version || available || timestamp != checkedAt.Add(time.Minute).Unix() {
		t.Fatalf("persisted update state = (%q, %q, %q, %v, %d)", channel, current, latest, available, timestamp)
	}
}

func TestFailedManualUpdateCheckPreservesLastSuccessfulResult(t *testing.T) {
	directory := t.TempDir()
	settings := serverSettings{databaseDriver: "sqlite", databaseDir: directory, values: map[string]any{}}
	checkedAt := time.Date(2026, time.December, 30, 12, 0, 0, 0, time.UTC)
	if err := persistUpdateCheckResult(context.Background(), settings, "stable", "v9.9.9", true, checkedAt); err != nil {
		t.Fatal(err)
	}
	_, _, err := checkAndPersistManualUpdate(context.Background(), settings, "stable", checkedAt.Add(time.Minute), func() (string, bool, error) {
		return "", false, errors.New("release service unavailable")
	})
	if err == nil {
		t.Fatal("failed release check was accepted")
	}
	store, err := database.Open(context.Background(), databaseConfigForSettings(settings, "server"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var latest string
	var available bool
	var timestamp int64
	if err := store.Read(context.Background(), func(query database.ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT latest_version, available, checked_at FROM update_check_state WHERE id = ?", "server").Scan(&latest, &available, &timestamp)
	}); err != nil {
		t.Fatal(err)
	}
	if latest != "v9.9.9" || !available || timestamp != checkedAt.Unix() {
		t.Fatalf("failed check changed the last successful result: (%q, %v, %d)", latest, available, timestamp)
	}
}
