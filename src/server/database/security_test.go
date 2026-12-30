package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestListSecurityThanksReturnsVisibleEntriesNewestFirst(t *testing.T) {
	store := openTestStore(t, filepath.Join(t.TempDir(), "server.db"))
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		for _, entry := range []struct {
			id, credit, severity, date string
			visible                    bool
		}{
			{"sec_old", "Researcher One", "low", "2025-01-01", true},
			{"sec_new", "Researcher Two", "high", "2026-01-01", true},
			{"sec_hidden", "Hidden Researcher", "critical", "2026-02-01", false},
		} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO security_thanks(tracking_id, credit, severity, disclosed_on, visible) VALUES (?, ?, ?, ?, ?)", entry.id, entry.credit, entry.severity, entry.date, entry.visible); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	entries, err := store.ListSecurityThanks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0] != (SecurityThanksEntry{Credit: "Researcher Two", Date: "2026-01-01", Severity: "high"}) || entries[1] != (SecurityThanksEntry{Credit: "Researcher One", Date: "2025-01-01", Severity: "low"}) {
		t.Fatalf("security thanks = %#v, want two visible entries newest first", entries)
	}
}
