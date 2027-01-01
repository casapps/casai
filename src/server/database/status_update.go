package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// PersistedUpdateStatus is the update summary shown by the local status command.
type PersistedUpdateStatus struct {
	Status         string     `json:"status"`
	Available      *bool      `json:"available,omitempty"`
	CurrentVersion string     `json:"current_version,omitempty"`
	LatestVersion  string     `json:"latest_version,omitempty"`
	CheckedAt      *time.Time `json:"checked_at,omitempty"`
	TaskStatus     string     `json:"task_status,omitempty"`
	TaskFailed     bool       `json:"task_failed,omitempty"`
	TaskLastRun    *time.Time `json:"task_last_run,omitempty"`
}

// ReadPersistedUpdateStatus reads update and scheduler results without creating
// or changing database state.
func ReadPersistedUpdateStatus(ctx context.Context, cfg Config, runningVersion string, now time.Time) (PersistedUpdateStatus, error) {
	unknown := PersistedUpdateStatus{Status: "unknown"}
	if ctx == nil {
		ctx = context.Background()
	}
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	driver, err := normalizeDriver(cfg.Driver)
	if err != nil {
		return unknown, err
	}
	var db *sql.DB
	tablePrefix := ""
	if driver == "libsql" {
		connector, connectorErr := newLibSQLConnector(cfg.URL, cfg.Token)
		if connectorErr != nil {
			return unknown, connectorErr
		}
		db = sql.OpenDB(connector)
		tablePrefix = "srv_"
	} else {
		path, pathErr := sqlitePath(cfg)
		if pathErr != nil {
			return unknown, pathErr
		}
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return unknown, nil
		} else if statErr != nil {
			return unknown, fmt.Errorf("inspect status database: %w", statErr)
		}
		dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String() + "?mode=ro&_pragma=busy_timeout(5000)"
		db, err = sql.Open("sqlite", dsn)
		if err != nil {
			return unknown, fmt.Errorf("open status database: %w", err)
		}
	}
	defer func() { _ = db.Close() }()
	if err := db.PingContext(queryCtx); err != nil {
		return unknown, fmt.Errorf("connect to status database: %w", err)
	}
	updateTable := tablePrefix + "update_check_state"
	var currentVersion, latestVersion string
	var availableInt int
	var checkedAt int64
	err = db.QueryRowContext(queryCtx, fmt.Sprintf("SELECT current_version, latest_version, available, checked_at FROM %s WHERE id = 'server'", updateTable)).Scan(&currentVersion, &latestVersion, &availableInt, &checkedAt)
	status := unknown
	if err == nil {
		available := availableInt != 0
		checked := time.Unix(checkedAt, 0).UTC()
		status.Available = &available
		status.CurrentVersion = currentVersion
		status.LatestVersion = latestVersion
		status.CheckedAt = &checked
		age := now.UTC().Sub(checked)
		if checkedAt > 0 && age >= 0 && age <= 48*time.Hour && currentVersion == runningVersion {
			if available {
				status.Status = "available"
			} else {
				status.Status = "current"
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) && !missingStatusTable(err) {
		return unknown, fmt.Errorf("read persisted update result: %w", err)
	}

	var taskStatus string
	var taskRun sql.NullInt64
	taskTable := tablePrefix + "scheduler_history"
	err = db.QueryRowContext(queryCtx, fmt.Sprintf("SELECT status, started_at FROM %s WHERE task_id = 'update_check' ORDER BY started_at DESC LIMIT 1", taskTable)).Scan(&taskStatus, &taskRun)
	if err == nil {
		status.TaskStatus = taskStatus
		status.TaskFailed = taskStatus == "failed" || taskStatus == "interrupted"
		if taskRun.Valid {
			lastRun := time.Unix(taskRun.Int64, 0).UTC()
			status.TaskLastRun = &lastRun
		}
	} else if !errors.Is(err, sql.ErrNoRows) && !missingStatusTable(err) {
		return status, fmt.Errorf("read latest update task result: %w", err)
	}
	return status, nil
}

func missingStatusTable(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table")
}
