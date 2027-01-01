package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type SchedulerTask struct {
	ID         string
	Name       string
	Enabled    bool
	Schedule   string
	LastRun    *int64
	NextRun    *int64
	LastStatus string
	LastError  string
	RunCount   int64
	FailCount  int64
	LockedBy   string
	LockedAt   *int64
}

type SchedulerRun struct {
	TaskID     string
	StartedAt  int64
	FinishedAt int64
	Status     string
	Error      string
	DurationMS int64
}

type SchedulerLease struct {
	ID       string
	Holder   string
	LockedAt *int64
	LastRun  *int64
}

func (store *Store) SaveSchedulerTask(ctx context.Context, task SchedulerTask) error {
	if task.ID == "" || task.Name == "" || task.Schedule == "" {
		return errors.New("scheduler task id, name, and schedule are required")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (id, name, enabled, schedule, next_run)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET name = excluded.name, enabled = excluded.enabled, schedule = excluded.schedule, next_run = COALESCE(excluded.next_run, %s.next_run)`, store.table("scheduler_tasks"), store.table("scheduler_tasks")), task.ID, task.Name, boolInt(task.Enabled), task.Schedule, task.NextRun)
		return err
	})
}

func (store *Store) ListSchedulerTasks(ctx context.Context) ([]SchedulerTask, error) {
	var tasks []SchedulerTask
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, fmt.Sprintf(`SELECT id, name, enabled, schedule, last_run, next_run, last_status, last_error, run_count, fail_count, locked_by, locked_at FROM %s ORDER BY id`, store.table("scheduler_tasks")))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var task SchedulerTask
			var enabled int
			var lastRun, nextRun, lockedAt sql.NullInt64
			var lastStatus, lastError, lockedBy sql.NullString
			if err := rows.Scan(&task.ID, &task.Name, &enabled, &task.Schedule, &lastRun, &nextRun, &lastStatus, &lastError, &task.RunCount, &task.FailCount, &lockedBy, &lockedAt); err != nil {
				return err
			}
			task.Enabled = enabled != 0
			task.LastRun = nullableInt64(lastRun)
			task.NextRun = nullableInt64(nextRun)
			task.LockedAt = nullableInt64(lockedAt)
			task.LastStatus = lastStatus.String
			task.LastError = lastError.String
			task.LockedBy = lockedBy.String
			tasks = append(tasks, task)
		}
		return rows.Err()
	})
	return tasks, err
}

func (store *Store) AcquireSchedulerLock(ctx context.Context, id, holder string, now time.Time, lease time.Duration) (bool, error) {
	if id == "" || holder == "" || lease <= 0 {
		return false, errors.New("scheduler lock id, holder, and lease are required")
	}
	acquired := false
	err := store.Write(ctx, func(tx *sql.Tx) error {
		taskTable := store.table("scheduler_tasks")
		historyTable := store.table("scheduler_history")
		var previousStatus sql.NullString
		var previousHolder sql.NullString
		var previousLockedAt, previousLastRun sql.NullInt64
		if err := tx.QueryRowContext(ctx, fmt.Sprintf(`SELECT last_status, locked_by, locked_at, last_run FROM %s WHERE id = ? AND enabled = 1`, taskTable), id).Scan(&previousStatus, &previousHolder, &previousLockedAt, &previousLastRun); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		staleBefore := now.Add(-lease).Unix()
		lockStale := !previousHolder.Valid || previousHolder.String == "" || !previousLockedAt.Valid || previousLockedAt.Int64 < staleBefore
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET locked_by = ?, locked_at = ?, last_status = 'running', last_error = NULL WHERE id = ? AND enabled = 1 AND (locked_by IS NULL OR locked_at IS NULL OR locked_at < ?)`, taskTable), holder, now.Unix(), id, staleBefore)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		acquired = changed == 1
		if !acquired || previousStatus.String != "running" || !lockStale {
			return nil
		}
		started := now.Unix()
		if previousLockedAt.Valid {
			started = previousLockedAt.Int64
		} else if previousLastRun.Valid {
			started = previousLastRun.Int64
		}
		_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (task_id, started_at, finished_at, status, error, duration_ms) VALUES (?, ?, ?, 'interrupted', NULL, ?)`, historyTable), id, started, now.Unix(), max(0, now.Unix()-started)*1000)
		return err
	})
	return acquired, err
}

func (store *Store) FinishSchedulerTask(ctx context.Context, holder string, run SchedulerRun, nextRun time.Time) error {
	if run.TaskID == "" || holder == "" || run.Status != "success" && run.Status != "failed" && run.Status != "skipped" && run.Status != "interrupted" {
		return errors.New("scheduler run identity or status is invalid")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET last_run = ?, next_run = ?, last_status = ?, last_error = ?, run_count = run_count + ?, fail_count = fail_count + ?, locked_by = NULL, locked_at = NULL WHERE id = ? AND locked_by = ?`, store.table("scheduler_tasks")), run.FinishedAt, nextRun.Unix(), run.Status, nullableError(run.Error), incrementFor(run.Status == "success"), incrementFor(run.Status == "failed"), run.TaskID, holder)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return errors.New("scheduler lock ownership changed before completion")
		}
		_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (task_id, started_at, finished_at, status, error, duration_ms) VALUES (?, ?, ?, ?, ?, ?)`, store.table("scheduler_history")), run.TaskID, run.StartedAt, run.FinishedAt, run.Status, nullableError(run.Error), run.DurationMS)
		return err
	})
}

func (store *Store) UpdateSchedulerEnabled(ctx context.Context, id string, enabled bool) error {
	return store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET enabled = ? WHERE id = ?`, store.table("scheduler_tasks")), boolInt(enabled), id)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err == nil && changed != 1 {
			return sql.ErrNoRows
		}
		return err
	})
}

func (store *Store) RecordSchedulerSkipped(ctx context.Context, id string, scheduledAt, nextRun time.Time) error {
	if id == "" {
		return errors.New("scheduler task id is required")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET next_run = ? WHERE id = ?`, store.table("scheduler_tasks")), nextRun.Unix(), id)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 1 {
			return sql.ErrNoRows
		}
		_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (task_id, started_at, finished_at, status, error, duration_ms) VALUES (?, ?, ?, 'skipped', NULL, 0)`, store.table("scheduler_history")), id, scheduledAt.Unix(), scheduledAt.Unix())
		return err
	})
}

func (store *Store) PruneSchedulerHistory(ctx context.Context, keepPerTask int) error {
	if keepPerTask < 1 {
		return errors.New("scheduler history retention must be positive")
	}
	return store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf(`DELETE FROM %s WHERE id IN (
	SELECT id FROM (
		SELECT id, ROW_NUMBER() OVER (PARTITION BY task_id ORDER BY started_at DESC, id DESC) AS row_number
		FROM %s
	) WHERE row_number > ?
)`, store.table("scheduler_history"), store.table("scheduler_history")), keepPerTask)
		return err
	})
}

func (store *Store) RecoverSchedulerTasks(ctx context.Context, nodeID string, now time.Time, lease time.Duration, processAlive func(int) bool) error {
	if nodeID == "" || lease <= 0 {
		return errors.New("scheduler recovery node id and lease are required")
	}
	return store.RecoverSchedulerTasksWithLeases(ctx, nodeID, now, nil, lease, processAlive)
}

func (store *Store) RecoverSchedulerTasksWithLeases(ctx context.Context, nodeID string, now time.Time, leases map[string]time.Duration, defaultLease time.Duration, processAlive func(int) bool) error {
	if nodeID == "" || defaultLease <= 0 {
		return errors.New("scheduler recovery node id and default lease are required")
	}
	var candidates []SchedulerLease
	if err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, fmt.Sprintf(`SELECT id, locked_by, locked_at, last_run FROM %s WHERE last_status = 'running'`, store.table("scheduler_tasks")))
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var candidate SchedulerLease
			var holder sql.NullString
			var lockedAt, lastRun sql.NullInt64
			if err := rows.Scan(&candidate.ID, &holder, &lockedAt, &lastRun); err != nil {
				return err
			}
			candidate.Holder = holder.String
			candidate.LockedAt = nullableInt64(lockedAt)
			candidate.LastRun = nullableInt64(lastRun)
			candidates = append(candidates, candidate)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	for _, candidate := range candidates {
		lease := leases[candidate.ID]
		if lease <= 0 {
			lease = defaultLease
		}
		interrupted := candidate.Holder == "" || candidate.Holder == nodeID
		if candidate.LockedAt != nil && now.Sub(time.Unix(*candidate.LockedAt, 0)) > lease {
			interrupted = true
		}
		if strings.HasPrefix(candidate.Holder, "cli:") {
			pid, err := strconv.Atoi(strings.TrimPrefix(candidate.Holder, "cli:"))
			interrupted = interrupted || err != nil || processAlive != nil && !processAlive(pid)
		}
		if !interrupted {
			continue
		}
		started := now.Unix()
		if candidate.LockedAt != nil {
			started = *candidate.LockedAt
		} else if candidate.LastRun != nil {
			started = *candidate.LastRun
		}
		if err := store.Write(ctx, func(tx *sql.Tx) error {
			result, err := tx.ExecContext(ctx, fmt.Sprintf(`UPDATE %s SET last_status = 'interrupted', locked_by = NULL, locked_at = NULL WHERE id = ? AND last_status = 'running' AND ((locked_by IS NULL AND ? = '') OR locked_by = ?)`, store.table("scheduler_tasks")), candidate.ID, candidate.Holder, candidate.Holder)
			if err != nil {
				return err
			}
			changed, err := result.RowsAffected()
			if err != nil || changed == 0 {
				return err
			}
			_, err = tx.ExecContext(ctx, fmt.Sprintf(`INSERT INTO %s (task_id, started_at, finished_at, status, error, duration_ms) VALUES (?, ?, ?, 'interrupted', NULL, ?)`, store.table("scheduler_history")), candidate.ID, started, now.Unix(), max(0, now.Unix()-started)*1000)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (store *Store) SchedulerHistory(ctx context.Context, taskID string, limit int) ([]SchedulerRun, error) {
	if limit < 1 || limit > 1000 {
		return nil, errors.New("scheduler history limit must be between 1 and 1000")
	}
	var runs []SchedulerRun
	err := store.Read(ctx, func(query ReadQuerier) error {
		rows, err := query.QueryContext(ctx, fmt.Sprintf(`SELECT task_id, started_at, finished_at, status, error, duration_ms FROM %s WHERE task_id = ? ORDER BY started_at DESC LIMIT ?`, store.table("scheduler_history")), taskID, limit)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var run SchedulerRun
			var finished, duration sql.NullInt64
			var message sql.NullString
			if err := rows.Scan(&run.TaskID, &run.StartedAt, &finished, &run.Status, &message, &duration); err != nil {
				return err
			}
			run.FinishedAt = finished.Int64
			run.DurationMS = duration.Int64
			run.Error = message.String
			runs = append(runs, run)
		}
		return rows.Err()
	})
	return runs, err
}

func nullableInt64(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	result := value.Int64
	return &result
}

func nullableError(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func incrementFor(value bool) int {
	if value {
		return 1
	}
	return 0
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
