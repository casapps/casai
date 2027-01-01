package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type AuditEntry struct {
	ID         int64
	Timestamp  time.Time
	Level      string
	Category   string
	Action     string
	ActorIP    string
	TargetType string
	TargetID   string
	Details    string
	Success    bool
	Source     string
	UserAgent  string
}

type auditRequestContextKey struct{}

type auditRequestContext struct {
	source    string
	userAgent string
}

// WithAuditRequest attaches request metadata to audit entries from this context.
func WithAuditRequest(ctx context.Context, source, userAgent string) context.Context {
	return context.WithValue(ctx, auditRequestContextKey{}, auditRequestContext{source: source, userAgent: userAgent})
}

// AuditUserAgentFromContext returns the request metadata attached to this context.
func AuditUserAgentFromContext(ctx context.Context) string {
	request, _ := ctx.Value(auditRequestContextKey{}).(auditRequestContext)
	return request.userAgent
}

// AuditSourceFromContext returns the request source attached to this context.
func AuditSourceFromContext(ctx context.Context) string {
	request, _ := ctx.Value(auditRequestContextKey{}).(auditRequestContext)
	return request.source
}

// SetAuditSink sends newly committed audit rows to the append-only file sink.
func (store *Store) SetAuditSink(sink func(AuditEntry) (string, error)) {
	if store == nil {
		return
	}
	store.auditMu.Lock()
	store.auditSink = sink
	store.auditSeen = make(map[int64]struct{})
	store.auditMu.Unlock()
}

func (store *Store) auditSinkForWrite() func(AuditEntry) (string, error) {
	store.auditMu.Lock()
	defer store.auditMu.Unlock()
	return store.auditSink
}

func (store *Store) emitAudit(entry AuditEntry, sink func(AuditEntry) (string, error)) (string, error) {
	store.auditMu.Lock()
	defer store.auditMu.Unlock()
	if _, exists := store.auditSeen[entry.ID]; exists {
		return "", nil
	}
	auditID, err := sink(entry)
	if err != nil {
		return "", fmt.Errorf("append authoritative audit event: %w", err)
	}
	return auditID, nil
}

func (store *Store) markAuditSeen(entries []AuditEntry) {
	store.auditMu.Lock()
	defer store.auditMu.Unlock()
	for _, entry := range entries {
		store.auditSeen[entry.ID] = struct{}{}
	}
}

func auditStartID(ctx context.Context, tx *sql.Tx, table string) (int64, error) {
	var identifier int64
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM "+table).Scan(&identifier); err != nil {
		return 0, fmt.Errorf("read audit log sequence: %w", err)
	}
	return identifier, nil
}

func collectAuditEntries(ctx context.Context, tx *sql.Tx, table string, afterID int64) ([]AuditEntry, error) {
	rows, err := tx.QueryContext(ctx, "SELECT id, timestamp, level, category, action, actor_ip, target_type, target_id, details, success FROM "+table+" WHERE id > ? ORDER BY id", afterID)
	if err != nil {
		return nil, fmt.Errorf("read committed audit events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	entries := make([]AuditEntry, 0)
	for rows.Next() {
		var entry AuditEntry
		var timestamp int64
		var actorIP, targetType, targetID, details sql.NullString
		var success int
		if err := rows.Scan(&entry.ID, &timestamp, &entry.Level, &entry.Category, &entry.Action, &actorIP, &targetType, &targetID, &details, &success); err != nil {
			return nil, err
		}
		entry.Timestamp = time.Unix(timestamp, 0).UTC()
		entry.ActorIP = actorIP.String
		entry.TargetType = targetType.String
		entry.TargetID = targetID.String
		entry.Details = details.String
		entry.Success = success != 0
		entry.Source = AuditSourceFromContext(ctx)
		entry.UserAgent = AuditUserAgentFromContext(ctx)
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}
