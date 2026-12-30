package database

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	servermetrics "github.com/casapps/casai/src/server/metrics"
)

func TestDatabaseMetricsRecordQueriesTransactionsAndPoolStats(t *testing.T) {
	store, err := Open(context.Background(), Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "metrics.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	metrics := servermetrics.New(servermetrics.Options{})
	store.SetMetrics(metrics)
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		var total int
		return query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM security_reports").Scan(&total)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(transaction *sql.Tx) error {
		_, execErr := transaction.ExecContext(context.Background(), "UPDATE app_secrets SET value = value WHERE name = ?", "missing")
		return execErr
	}); err != nil {
		t.Fatal(err)
	}
	open, inUse := store.ConnectionStats()
	metrics.SetDatabaseConnections(open, inUse)
	response := httptest.NewRecorder()
	metrics.PrometheusHandler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, expected := range []string{
		`casai_db_queries_total{operation="select",table="security_reports"} 1`,
		`casai_db_queries_total{operation="update",table="transaction"} 1`,
		"casai_db_write_wait_seconds_count 1",
		"casai_db_connections_open",
	} {
		if !strings.Contains(response.Body.String(), expected) {
			t.Errorf("database metrics omitted %q", expected)
		}
	}
}
