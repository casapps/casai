package server

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/logrotation"
	servermetrics "github.com/casapps/casai/src/server/metrics"
)

const auditRemoteStartupQueueLimit = 256

type auditRemoteSink interface {
	Write(servermetrics.LokiEvent) bool
}

type auditRemotePublisher struct {
	mu              sync.Mutex
	enabled         bool
	loki            auditRemoteSink
	syslog          auditRemoteSink
	pending         []servermetrics.LokiEvent
	lastDropWarning atomic.Int64
}

func (publisher *auditRemotePublisher) SetSinks(loki, syslog auditRemoteSink) {
	publisher.mu.Lock()
	publisher.loki = loki
	publisher.syslog = syslog
	pending := publisher.pending
	publisher.pending = nil
	publisher.mu.Unlock()
	for _, event := range pending {
		publisher.send(event)
	}
}

func (publisher *auditRemotePublisher) Publish(event servermetrics.LokiEvent) {
	if publisher == nil || !publisher.enabled {
		return
	}
	publisher.mu.Lock()
	if publisher.loki == nil && publisher.syslog == nil {
		if len(publisher.pending) < auditRemoteStartupQueueLimit {
			publisher.pending = append(publisher.pending, event)
		} else {
			now := time.Now().Unix()
			previous := publisher.lastDropWarning.Load()
			if now-previous >= 60 && publisher.lastDropWarning.CompareAndSwap(previous, now) {
				fmt.Fprintln(os.Stderr, "WARN audit.remote_startup_queue_full dropped_events=true")
			}
		}
		publisher.mu.Unlock()
		return
	}
	publisher.mu.Unlock()
	publisher.send(event)
}

func (publisher *auditRemotePublisher) send(event servermetrics.LokiEvent) {
	publisher.mu.Lock()
	loki, syslog := publisher.loki, publisher.syslog
	publisher.mu.Unlock()
	if loki != nil {
		loki.Write(event)
	}
	if syslog != nil {
		syslog.Write(event)
	}
}

func appendDatabaseAudit(path string, entry database.AuditEntry, secrets []string, remote *auditRemotePublisher) (string, error) {
	event := databaseAuditEvent(entry, secrets)
	line, auditID, err := logrotation.AppendAuditRecord(path, event)
	if err != nil {
		return "", err
	}
	remote.Publish(servermetrics.LokiEvent{
		Timestamp: entry.Timestamp, Line: string(line), Level: entry.Level, Stream: "audit",
	})
	return auditID, nil
}

func databaseAuditEvent(entry database.AuditEntry, secrets []string) map[string]any {
	actor := map[string]any{"type": "system"}
	if entry.ActorIP != "" {
		actor = map[string]any{"type": "anonymous", "ip": redactConfiguredText(entry.ActorIP, secrets)}
	}
	event := map[string]any{
		"event": redactConfiguredText(entry.Action, secrets), "category": redactConfiguredText(entry.Category, secrets), "severity": redactConfiguredText(entry.Level, secrets),
		"actor": actor, "result": "failure",
	}
	if entry.Success {
		event["result"] = "success"
	}
	if entry.TargetType != "" || entry.TargetID != "" {
		target := make(map[string]any, 2)
		if entry.TargetType != "" {
			target["type"] = redactConfiguredText(entry.TargetType, secrets)
		}
		if entry.TargetID != "" {
			target["id"] = redactConfiguredText(entry.TargetID, secrets)
		}
		event["target"] = target
	}
	if entry.Details != "" {
		details := redactConfiguredText(entry.Details, secrets)
		fields := make(map[string]any)
		for _, field := range strings.Fields(details) {
			key, value, ok := strings.Cut(field, "=")
			if ok && key != "" && value != "" {
				fields[key] = value
			}
		}
		if len(fields) == 0 {
			fields["message"] = details
		}
		event["details"] = fields
	}
	event["time"] = entry.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z")
	return event
}
