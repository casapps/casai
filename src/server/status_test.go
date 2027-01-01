package server

import (
	"context"
	"database/sql"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
)

func TestRunContextStatusDoesNotProbeHTTP(t *testing.T) {
	requests := make(chan struct{}, 1)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests <- struct{}{}
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte(`{"status":"healthy"}`))
	}))
	server.Listener = listener
	server.Start()
	defer server.Close()

	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	err = RunContext(context.Background(), []string{"--status", "--port", port})
	if got := ExitCode(err); got != 69 {
		t.Fatalf("status exit = %d, want 69 (err %v)", got, err)
	}
	select {
	case <-requests:
		t.Fatal("--status contacted the HTTP listener instead of requiring the local broker")
	default:
	}
}

func TestParseStartupArgsStatusAndDaemon(t *testing.T) {
	status, err := parseStartupArgs([]string{"--status"})
	if err != nil || !status.status {
		t.Fatalf("parse --status = %#v, %v", status, err)
	}
	daemon, err := parseStartupArgs([]string{"--daemon", "--server", "user"})
	if err != nil || !daemon.daemon || daemon.serverScope != "user" {
		t.Fatalf("parse --daemon = %#v, %v", daemon, err)
	}
	if _, err := parseStartupArgs([]string{"--daemon=true"}); err == nil {
		t.Fatal("--daemon accepted a value")
	}
	if _, err := parseStartupArgs([]string{"--status=false"}); err == nil {
		t.Fatal("--status accepted a value")
	}
}

func TestServerPIDStatusTreatsStalePIDAsInformational(t *testing.T) {
	path := t.TempDir() + "/casai.pid"
	if err := os.WriteFile(path, []byte(strconv.Itoa(2147483647)), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := serverPIDStatus(path); got != "not running" {
		t.Fatalf("serverPIDStatus() = %q", got)
	}
}

func TestPersistedUpdateStatusUsesFreshnessAndLatestTaskState(t *testing.T) {
	now := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	runDir := migrationTestRunDir(t)
	path := filepath.Join(runDir, "server.db")
	settings := serverSettings{databaseDriver: "sqlite", databaseDir: runDir, values: map[string]any{}}
	store, err := database.Open(context.Background(), databaseConfigForSettings(settings, "server"))
	if err != nil {
		t.Fatal(err)
	}
	checkedAt := now.Add(-time.Hour)
	taskStarted := now.Add(-30 * time.Minute)
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(context.Background(), "INSERT INTO update_check_state (id, channel, current_version, latest_version, available, checked_at) VALUES ('server', 'stable', 'v1.2.3', 'v1.2.4', 1, ?)", checkedAt.Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(context.Background(), "INSERT INTO scheduler_history (task_id, started_at, finished_at, status, error, duration_ms) VALUES ('update_check', ?, ?, 'failed', 'release service unavailable', 1000)", taskStarted.Unix(), now.Unix())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	status, err := database.ReadPersistedUpdateStatus(context.Background(), databaseConfigForSettings(settings, "server"), "v1.2.3", now)
	if err != nil {
		t.Fatal(err)
	}
	if status.Status != "available" || status.Available == nil || !*status.Available || status.CurrentVersion != "v1.2.3" || status.LatestVersion != "v1.2.4" {
		t.Fatalf("fresh update status = %#v", status)
	}
	if status.CheckedAt == nil || !status.CheckedAt.Equal(checkedAt) || status.TaskStatus != "failed" || !status.TaskFailed || status.TaskLastRun == nil || !status.TaskLastRun.Equal(taskStarted) {
		t.Fatalf("update task status = %#v", status)
	}
	store, err = database.Open(context.Background(), databaseConfigForSettings(settings, "server"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), "UPDATE update_check_state SET latest_version = current_version, available = 0 WHERE id = 'server'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := database.ReadPersistedUpdateStatus(context.Background(), databaseConfigForSettings(settings, "server"), "v1.2.3", now)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != "current" || current.Available == nil || *current.Available {
		t.Fatalf("current update status = %#v", current)
	}

	stale, err := database.ReadPersistedUpdateStatus(context.Background(), databaseConfigForSettings(settings, "server"), "v1.2.3", now.Add(49*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if stale.Status != "unknown" || stale.CheckedAt == nil || !stale.CheckedAt.Equal(checkedAt) {
		t.Fatalf("stale update status = %#v", stale)
	}

	mismatched, err := database.ReadPersistedUpdateStatus(context.Background(), databaseConfigForSettings(settings, "server"), "v1.2.5", now)
	if err != nil {
		t.Fatal(err)
	}
	if mismatched.Status != "unknown" || mismatched.CheckedAt == nil {
		t.Fatalf("version-mismatched update status = %#v", mismatched)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("status read changed database file: %v", err)
	}
}

func TestStatusDocumentAddsUpdateOnlyToLocalBrokerResult(t *testing.T) {
	responseBody := `{"status":"healthy"}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(responseBody))
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	settings := serverSettings{
		address:        "127.0.0.1",
		ports:          []int{port},
		databaseDir:    migrationTestRunDir(t),
		databaseDriver: "sqlite",
		values:         map[string]any{},
	}
	result, ok := statusDocumentForSettings(context.Background(), settings).(map[string]any)
	if !ok {
		t.Fatalf("local status result type = %T", result)
	}
	if result["status"] != "healthy" {
		t.Fatalf("local status result = %#v", result)
	}
	update, ok := result["update"].(database.PersistedUpdateStatus)
	if !ok || update.Status != "unknown" {
		t.Fatalf("local update field = %#v", result["update"])
	}
	if strings.Contains(responseBody, `"update"`) {
		t.Fatal("public health response contains the local update field")
	}
	if _, err := os.Stat(filepath.Join(settings.databaseDir, "server.db")); !os.IsNotExist(err) {
		t.Fatalf("missing database was created during status read: %v", err)
	}
}
