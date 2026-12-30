package database

import (
	"context"
	"path/filepath"
	"testing"
)

func TestRecordSecurityActionStoresOnlyAuditableMetadata(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "security-audit.db"))
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSecurityAction(context.Background(), "security.private_key_exported", "operator", "operator", "incident review", "success"); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(context.Background(), func(query ReadQuerier) error {
		var category, action, details string
		var success bool
		if err := query.QueryRowContext(context.Background(), "SELECT category, action, details, success FROM audit_log ORDER BY id DESC LIMIT 1").Scan(&category, &action, &details, &success); err != nil {
			return err
		}
		if category != "security" || action != "security.private_key_exported" || details != "actor.type=operator actor.id=operator reason=incident review outcome=success" || !success {
			t.Errorf("audit mirror row = %q %q %q %t", category, action, details, success)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSecurityAction(context.Background(), "security.private_key_exported", "anonymous", "", "", "rejected"); err != nil {
		t.Fatalf("anonymous rejection audit: %v", err)
	}
	if err := store.RecordSecurityAction(context.Background(), "security.private_key_exported", "operator", "operator", "", "unknown"); err == nil {
		t.Fatal("invalid audit outcome was accepted")
	}
}
