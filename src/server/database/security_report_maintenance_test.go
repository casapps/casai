package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecurityReportMaintenanceUpdateAndExport(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, filepath.Join(t.TempDir(), "security-report-maintenance.db"))
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	trackingID := "sec_0123456789abcdef"
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO security_reports (tracking_id, id_window, severity, component, body_enc, body_alg, contact_enc, credit_pref, credit_name, token_hash) VALUES (?, 1, 'low', 'api', ?, 'aes-256-gcm', ?, 'anon', NULL, 'digest')", trackingID, []byte("ciphertext"), []byte("contact"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status := "disclosed"
	comment := "Fix released"
	date := "2026-12-29"
	result, err := store.UpdateSecurityReport(ctx, trackingID, SecurityReportUpdate{Status: &status, ResearcherComment: &comment, DisclosureDate: &date, ActorType: "root", ActorID: "uid:0"})
	if err != nil {
		t.Fatal(err)
	}
	if result.OldStatus != "received" || result.Status != "disclosed" || !result.Changed {
		t.Fatalf("update result = %#v", result)
	}
	metadata, err := store.GetSecurityReportMetadata(ctx, trackingID)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.ResearcherComment != comment || !metadata.DisclosureDate.Valid || metadata.DisclosureDate.String != date {
		t.Fatalf("updated metadata = %#v", metadata)
	}
	var credit string
	if err := store.Read(ctx, func(reader ReadQuerier) error {
		return reader.QueryRowContext(ctx, "SELECT credit FROM security_thanks WHERE tracking_id = ?", trackingID).Scan(&credit)
	}); err != nil {
		t.Fatal(err)
	}
	if credit != "Anonymous Researcher #1" {
		t.Fatalf("hall of fame credit = %q", credit)
	}
	ciphertext, algorithm, err := store.ExportSecurityReportCiphertext(ctx, trackingID)
	if err != nil {
		t.Fatal(err)
	}
	if string(ciphertext) != "ciphertext" || algorithm != "aes-256-gcm" {
		t.Fatalf("export = %q, %q", ciphertext, algorithm)
	}
	if err := store.RecordSecurityReportExported(ctx, trackingID, "root", "uid:0"); err != nil {
		t.Fatal(err)
	}
	var action, target, details string
	if err := store.Read(ctx, func(reader ReadQuerier) error {
		return reader.QueryRowContext(ctx, "SELECT action, target_type, details FROM audit_log WHERE action = 'security.report_updated'").Scan(&action, &target, &details)
	}); err != nil {
		t.Fatal(err)
	}
	if action != "security.report_updated" || target != "security_report" || !strings.Contains(details, "old_status=received new_status=disclosed") || strings.Contains(details, "ciphertext") {
		t.Fatalf("report update audit = %q %q %q", action, target, details)
	}
}

func TestSecurityReportMaintenanceRejectsBackwardTransition(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, filepath.Join(t.TempDir(), "security-report-status.db"))
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	trackingID := "sec_0123456789abcdef"
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO security_reports (tracking_id, id_window, severity, component, status, body_enc, body_alg, contact_enc, token_hash) VALUES (?, 1, 'low', 'api', 'confirmed', ?, 'aes-256-gcm', ?, 'digest')", trackingID, []byte("ciphertext"), []byte("contact"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status := "triaged"
	if _, err := store.UpdateSecurityReport(ctx, trackingID, SecurityReportUpdate{Status: &status, ActorType: "root", ActorID: "uid:0"}); err == nil {
		t.Fatal("backward report status transition succeeded")
	}
}
