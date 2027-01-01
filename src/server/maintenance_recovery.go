package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	"github.com/casapps/casai/src/server/api"
	"github.com/casapps/casai/src/server/logrotation"
)

type maintenanceRecord struct {
	EpisodeID            string `json:"episode_id"`
	Reason               string `json:"reason"`
	Since                string `json:"since"`
	Phase                string `json:"phase"`
	Cause                string `json:"cause,omitempty"`
	Attempts             int    `json:"attempts,omitempty"`
	ExhaustionNoticeDone bool   `json:"exhaustion_notice_done,omitempty"`
}

type maintenanceRecovery struct {
	mu             sync.Mutex
	statePath      string
	auditPath      string
	auditFormatFor func() string
	active         bool
	record         maintenanceRecord
}

func maintenanceNoticeEnabled(values map[string]any, event string) bool {
	if event != "maintenance_entered" && event != "maintenance_recovered" {
		return true
	}
	return notificationEventEnabled(values, event)
}

func notificationEventEnabled(values map[string]any, event string) bool {
	events, ok := valueAtPath(values, "notify.email.events").([]any)
	if !ok {
		return false
	}
	for _, configured := range events {
		if configured == event {
			return true
		}
	}
	return false
}

func maintenanceRecoveryDisplayValues(locale i18n.Locale, cause, status string) (string, string) {
	displayCause := cause
	switch cause {
	case "self_healing":
		displayCause = locale.Text("health.self_healing")
	case "operator_restart":
		displayCause = locale.Text("health.maintenance.recovery_cause.operator_restart")
	}
	displayStatus := locale.Text("health.status." + status)
	if displayStatus == "health.status."+status {
		displayStatus = status
	}
	return displayCause, displayStatus
}

func newMaintenanceRecovery(dataDirectory, auditPath string, formats ...func() string) (*maintenanceRecovery, error) {
	if dataDirectory == "" || !filepath.IsAbs(dataDirectory) || auditPath == "" || !filepath.IsAbs(auditPath) {
		return nil, errors.New("maintenance paths must be absolute")
	}
	formatFor := func() string { return "ocsf" }
	if len(formats) > 0 && formats[0] != nil {
		formatFor = formats[0]
	}
	manager := &maintenanceRecovery{statePath: filepath.Join(dataDirectory, "maintenance-state.json"), auditPath: auditPath, auditFormatFor: formatFor}
	record, err := readMaintenanceRecord(manager.statePath)
	if errors.Is(err, os.ErrNotExist) {
		return manager, nil
	}
	if err != nil {
		return nil, err
	}
	manager.record = record
	manager.active = record.Phase == "open" || record.Phase == "recovered" || record.Phase == "notification_attempted" || record.Phase == "notification_suppressed"
	return manager, nil
}

func (manager *maintenanceRecovery) Active() bool {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.active
}

func (manager *maintenanceRecovery) Snapshot() maintenanceRecord {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.record
}

func (manager *maintenanceRecovery) auditFormat() string {
	if manager.auditFormatFor == nil {
		return "ocsf"
	}
	format := manager.auditFormatFor()
	if format == "" {
		return "ocsf"
	}
	return format
}

func (manager *maintenanceRecovery) MarkExhausted(attempts int) (bool, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if !manager.active || attempts < 1 {
		return false, errors.New("maintenance exhaustion state is invalid")
	}
	if _, err := os.Lstat(manager.statePath); errors.Is(err, os.ErrNotExist) {
		if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
			return false, err
		}
	} else if err != nil {
		return false, err
	}
	if err := ensureMaintenanceAudit(manager.auditPath, manager.record, "server.maintenance_entered", manager.auditFormat()); err != nil {
		return false, err
	}
	if !manager.record.ExhaustionNoticeDone {
		manager.record.Attempts = attempts
		if err := ensureMaintenanceAudit(manager.auditPath, manager.record, "server.self_healing_exhausted", manager.auditFormat()); err != nil {
			return false, err
		}
		manager.record.ExhaustionNoticeDone = true
		if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
			manager.record.ExhaustionNoticeDone = false
			return false, err
		}
		return true, nil
	}
	return false, nil
}

func (manager *maintenanceRecovery) Enter(reason string) (bool, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	if manager.active {
		if manager.record.Phase != "open" {
			return false, nil
		}
		if _, err := os.Lstat(manager.statePath); errors.Is(err, os.ErrNotExist) {
			if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
				return false, err
			}
		} else if err != nil {
			return false, err
		}
		return false, ensureMaintenanceAudit(manager.auditPath, manager.record, "server.maintenance_entered", manager.auditFormat())
	}
	if reason != "database_connection" {
		return false, errors.New("unsupported maintenance reason")
	}
	identifier, err := newMaintenanceUUIDv7(time.Now().UTC())
	if err != nil {
		return false, err
	}
	manager.record = maintenanceRecord{EpisodeID: identifier, Reason: reason, Since: time.Now().UTC().Format(time.RFC3339), Phase: "open"}
	manager.active = true
	if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
		return false, err
	}
	if err := ensureMaintenanceAudit(manager.auditPath, manager.record, "server.maintenance_entered", manager.auditFormat()); err != nil {
		return true, err
	}
	return true, nil
}

func (manager *maintenanceRecovery) Recover(ctx context.Context, cause string, notify bool, send func(context.Context) error) error {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	var notificationErr error
	if !manager.active {
		return nil
	}
	if cause != "self_healing" && cause != "operator_restart" {
		return errors.New("unsupported maintenance recovery cause")
	}
	if _, err := os.Lstat(manager.statePath); errors.Is(err, os.ErrNotExist) {
		if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := ensureMaintenanceAudit(manager.auditPath, manager.record, "server.maintenance_entered", manager.auditFormat()); err != nil {
		return err
	}
	if manager.record.Phase == "open" {
		manager.record.Phase = "recovered"
		manager.record.Cause = cause
		if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
			return err
		}
	}
	if err := ensureMaintenanceAudit(manager.auditPath, manager.record, "server.maintenance_exited", manager.auditFormat()); err != nil {
		return err
	}
	if manager.record.Phase == "recovered" {
		if notify && send != nil {
			manager.record.Phase = "notification_attempted"
		} else {
			manager.record.Phase = "notification_suppressed"
		}
		if err := writeMaintenanceRecord(manager.statePath, manager.record); err != nil {
			return err
		}
		if manager.record.Phase == "notification_attempted" {
			manager.mu.Unlock()
			sendErr := send(ctx)
			manager.mu.Lock()
			notificationErr = sendErr
		}
	}
	if err := os.Remove(manager.statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncMaintenanceDirectory(filepath.Dir(manager.statePath)); err != nil {
		return err
	}
	manager.active = false
	manager.record = maintenanceRecord{}
	return notificationErr
}

func readMaintenanceRecord(path string) (maintenanceRecord, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return maintenanceRecord{}, err
	}
	if !info.Mode().IsRegular() || !maintenanceStateFilePrivate(path, info) || info.Size() > 4096 {
		return maintenanceRecord{}, errors.New("maintenance state file is not a private regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return maintenanceRecord{}, err
	}
	var record maintenanceRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return maintenanceRecord{}, err
	}
	if record.EpisodeID == "" || record.Reason != "database_connection" || record.Since == "" || !validMaintenancePhase(record.Phase) {
		return maintenanceRecord{}, errors.New("maintenance state file is invalid")
	}
	return record, nil
}

func validMaintenancePhase(phase string) bool {
	switch phase {
	case "open", "recovered", "notification_attempted", "notification_suppressed":
		return true
	default:
		return false
	}
}

func writeMaintenanceRecord(path string, record maintenanceRecord) error {
	if record.EpisodeID == "" || record.Reason != "database_connection" || !validMaintenancePhase(record.Phase) {
		return errors.New("maintenance state is invalid")
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".casai-maintenance-*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := protectMaintenanceStateFile(temporaryPath); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(path))
}

func newMaintenanceUUIDv7(now time.Time) (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[6:]); err != nil {
		return "", err
	}
	millis := uint64(now.UnixMilli())
	value[0] = byte(millis >> 40)
	value[1] = byte(millis >> 32)
	value[2] = byte(millis >> 24)
	value[3] = byte(millis >> 16)
	value[4] = byte(millis >> 8)
	value[5] = byte(millis)
	value[6] = value[6]&0x0f | 0x70
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func ensureMaintenanceAudit(path string, record maintenanceRecord, action, format string) error {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		file, createErr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_APPEND|os.O_WRONLY, 0o600)
		if createErr != nil && !errors.Is(createErr, os.ErrExist) {
			return createErr
		}
		if file != nil {
			if closeErr := file.Close(); closeErr != nil {
				return closeErr
			}
		}
	} else if err != nil {
		return err
	}
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	seen := false
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		event, decodeErr := logrotation.DecodeAuditRecord(scanner.Bytes())
		if decodeErr != nil {
			_ = file.Close()
			return decodeErr
		}
		details, _ := event["details"].(map[string]any)
		if event["event"] == action && details["episode_id"] == record.EpisodeID {
			seen = true
			break
		}
	}
	scanErr := scanner.Err()
	closeErr := file.Close()
	if scanErr != nil {
		return scanErr
	}
	if closeErr != nil {
		return closeErr
	}
	if seen {
		return nil
	}
	durationSeconds := int64(0)
	if since, parseErr := time.Parse(time.RFC3339, record.Since); parseErr == nil {
		durationSeconds = int64(time.Since(since) / time.Second)
	}
	severity := "info"
	result := "success"
	if action == "server.self_healing_exhausted" {
		severity = "error"
		result = "failure"
	}
	details := map[string]any{
		"episode_id": record.EpisodeID, "reason": record.Reason, "cause": record.Cause,
		"attempts": record.Attempts, "duration_seconds": durationSeconds,
	}
	_, _, err = logrotation.AppendAuditRecordFormat(path, map[string]any{
		"event": action, "category": "server", "severity": severity, "result": result,
		"actor": map[string]any{"type": "system"}, "details": details, "product": auditProductMetadata(),
	}, format)
	return err
}

type maintenancePublicState struct {
	Reason, Message, Since string
	Enabled, Exhausted     bool
	Attempts               int
}

func maintenanceGate(next http.Handler, state, selfHealing, readBackend, dashboardRequired func() bool, publicState func() maintenancePublicState, retryAfter int) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		active := state != nil && state()
		readAvailable := readBackend == nil || readBackend()
		if !active {
			next.ServeHTTP(writer, request)
			return
		}
		if isMaintenanceHealthPath(request.URL.Path) {
			next.ServeHTTP(writer, request)
			return
		}
		if request.URL.Path == "/server/maintenance" && dashboardRequired != nil && dashboardRequired() && (request.Method == http.MethodGet || request.Method == http.MethodHead) {
			serveMaintenanceDashboard(writer, request, publicState)
			return
		}
		if request.Method == http.MethodGet || request.Method == http.MethodHead {
			if readAvailable {
				next.ServeHTTP(writer, request)
				return
			}
		}
		writer.Header().Set("Retry-After", fmt.Sprint(retryAfter))
		writer.Header().Set("X-Maintenance-Mode", "true")
		writer.Header().Set("X-Maintenance-Reason", "database_connection")
		healing := selfHealing != nil && selfHealing()
		if strings.HasPrefix(request.URL.Path, "/api/") {
			_ = api.WriteError(writer, http.StatusServiceUnavailable, "MAINTENANCE", "Service unavailable", map[string]any{"reason": "database_connection", "self_healing": healing})
			return
		}
		writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
		writer.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(writer, "The service is temporarily unavailable.\n")
	})
}

func serveMaintenanceDashboard(writer http.ResponseWriter, request *http.Request, current func() maintenancePublicState) {
	state := maintenancePublicState{Reason: "database_connection", Message: "The database is unavailable."}
	if current != nil {
		state = current()
	}
	language := request.URL.Query().Get("lang")
	if language == "" {
		language = "en"
	}
	locale, err := i18n.Load(language)
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(http.StatusServiceUnavailable)
	if request.Method == http.MethodHead {
		return
	}
	data := struct {
		Language, Title, ReasonLabel, Reason, Message, SinceLabel, Since, Recovery, RecoveryState, AttemptsLabel string
		Exhausted                                                                                                bool
		Attempts                                                                                                 int
	}{language, locale.Text("health.maintenance"), locale.Text("health.maintenance.reason"), locale.Text("health.reason." + state.Reason),
		locale.Text("health.maintenance.message." + state.Reason), locale.Text("health.maintenance.since"), state.Since,
		locale.Text("health.self_healing"), locale.Text(map[bool]string{true: "health.self_healing.exhausted", false: "health.enabled"}[state.Exhausted]),
		locale.Text("health.self_healing.attempts"), state.Exhausted, state.Attempts}
	const page = `<!doctype html><html lang="{{.Language}}"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>{{.Title}}</title><main><h1>{{.Title}}</h1><p>{{.Message}}</p><dl><dt>{{.ReasonLabel}}</dt><dd>{{.Reason}}</dd><dt>{{.SinceLabel}}</dt><dd>{{.Since}}</dd><dt>{{.Recovery}}</dt><dd>{{.RecoveryState}}</dd><dt>{{.AttemptsLabel}}</dt><dd>{{.Attempts}}</dd></dl><p>{{.Title}}</p></main></html>`
	_ = template.Must(template.New("maintenance").Parse(page)).Execute(writer, data)
}

func isMaintenanceHealthPath(path string) bool {
	return path == "/server/healthz" || path == "/healthz" || path == "/api/healthz" || strings.HasSuffix(path, "/server/healthz") || strings.HasSuffix(path, "/server/healthz.txt")
}
