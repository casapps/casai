package database

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAuditSinkReceivesDatabaseEventsBeforeMirrorCommit(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "audit-sink.db"))
	var entries []AuditEntry
	auditID := "01KDVDK00000000000000000000"
	store.SetAuditSink(func(entry AuditEntry) (string, error) {
		var count int
		if err := store.Read(context.Background(), func(query ReadQuerier) error {
			return query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE id = ?", entry.ID).Scan(&count)
		}); err != nil {
			return "", err
		}
		if count != 0 {
			t.Errorf("audit mirror was committed before the authoritative sink: count=%d", count)
		}
		entries = append(entries, entry)
		return auditID, nil
	})
	ctx := WithAuditRequest(context.Background(), "web", "test-agent/1.0")
	if err := store.RecordBackupEvent(ctx, "backup.created", "info", "filename=backup.tar.gz"); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("audit sink received %d entries, want 1", len(entries))
	}
	if entries[0].Action != "backup.created" || entries[0].Category != "backup" || !entries[0].Success {
		t.Fatalf("audit entry = %#v", entries[0])
	}
	if entries[0].UserAgent != "test-agent/1.0" {
		t.Fatalf("audit request user agent = %q, want test-agent/1.0", entries[0].UserAgent)
	}
	if entries[0].Source != "web" {
		t.Fatalf("audit request source = %q, want web", entries[0].Source)
	}
	var count int
	var details string
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT COUNT(*), details FROM audit_log WHERE id = ?", entries[0].ID).Scan(&count, &details)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("audit mirror count after write = %d, want 1", count)
	}
	if details != "filename=backup.tar.gz audit_id="+auditID {
		t.Fatalf("audit mirror details = %q, want authoritative ULID", details)
	}
}
