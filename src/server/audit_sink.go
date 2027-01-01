package server

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/logrotation"
	servermetrics "github.com/casapps/casai/src/server/metrics"
	"github.com/casapps/casai/src/support"
)

const auditRemoteStartupQueueLimit = 256

type auditRemoteSink interface {
	Write(servermetrics.LokiEvent) bool
}

type auditOutputOptions struct {
	format           string
	includeUserAgent bool
	pciDSS           bool
}

func auditOutputOptionsFor(values map[string]any) auditOutputOptions {
	options := auditOutputOptions{
		format:           stringValueAtPath(values, "logging.audit_log.format", "ocsf"),
		includeUserAgent: boolValueAtPath(values, "logging.audit_log.include_user_agent", true),
	}
	for _, standard := range enabledComplianceStandards(values) {
		if standard == "pci_dss" {
			options.pciDSS = true
			break
		}
	}
	return options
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

func appendDatabaseAudit(path string, entry database.AuditEntry, secrets []string, remote *auditRemotePublisher, configured ...auditOutputOptions) (string, error) {
	options := auditOutputOptions{format: "ocsf", includeUserAgent: true}
	if len(configured) != 0 {
		options = configured[0]
		if options.format == "" {
			options.format = "ocsf"
		}
	}
	event := databaseAuditEvent(entry, secrets, options.pciDSS)
	event["product"] = auditProductMetadata()
	if options.includeUserAgent && entry.UserAgent != "" {
		actor, _ := event["actor"].(map[string]any)
		if actorType, _ := actor["type"].(string); actorType != "system" {
			event["http_request"] = map[string]any{"user_agent": sanitizeAuditUserAgent(entry.UserAgent)}
		}
	}
	line, auditID, err := logrotation.AppendAuditRecordFormat(path, event, options.format)
	if err != nil {
		return "", err
	}
	remote.Publish(servermetrics.LokiEvent{
		Timestamp: entry.Timestamp, Line: string(line), Level: entry.Level, Stream: "audit",
	})
	return auditID, nil
}

func sanitizeAuditUserAgent(value string) string {
	cleaned := strings.Map(func(character rune) rune {
		if unicode.IsControl(character) {
			return -1
		}
		return character
	}, value)
	if len(cleaned) <= 256 {
		return cleaned
	}
	cleaned = cleaned[:256]
	for !utf8.ValidString(cleaned) {
		cleaned = cleaned[:len(cleaned)-1]
	}
	return cleaned
}

func auditProductMetadata() map[string]any {
	return map[string]any{"name": "casai", "vendor_name": "casapps", "version": support.Version}
}

func databaseAuditEvent(entry database.AuditEntry, secrets []string, includeOrigin ...bool) map[string]any {
	actor := map[string]any{"type": "system"}
	if entry.ActorIP != "" {
		actor = map[string]any{"type": "anonymous"}
	}
	event := map[string]any{
		"event": redactConfiguredText(entry.Action, secrets), "category": redactConfiguredText(entry.Category, secrets), "severity": redactConfiguredText(entry.Level, secrets),
		"actor": actor, "result": "failure",
	}
	if entry.Success {
		event["result"] = "success"
	}
	source := entry.Source
	if source == "" && strings.HasPrefix(entry.Action, "scheduler.") {
		source = "scheduler"
	}
	if source != "" {
		event["source"] = source
	}
	if entry.ActorIP != "" && len(includeOrigin) != 0 && includeOrigin[0] && source != "" {
		event["src_endpoint"] = map[string]any{"ip": redactConfiguredText(entry.ActorIP, secrets)}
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
