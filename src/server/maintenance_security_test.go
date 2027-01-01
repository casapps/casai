package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/casapps/casai/src/server/database"
)

func TestParseMaintenanceSecurityCommand(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		action  string
		wantErr bool
	}{
		{name: "list", args: []string{"--maintenance", "security", "list", "--status", "triaged"}, action: "list"},
		{name: "show", args: []string{"--maintenance", "security", "show", "sec_0123456789abcdef"}, action: "show"},
		{name: "export stdout", args: []string{"--maintenance", "security", "export", "sec_0123456789abcdef", "--output", "-"}, action: "export"},
		{name: "update", args: []string{"--maintenance", "security", "update", "sec_0123456789abcdef", "--status", "confirmed", "--comment", "Reviewed"}, action: "update"},
		{name: "invalid CVE", args: []string{"--maintenance", "security", "update", "sec_0123456789abcdef", "--cve", "bad"}, wantErr: true},
		{name: "unknown status", args: []string{"--maintenance", "security", "list", "--status", "unknown"}, wantErr: true},
		{name: "missing tracking id", args: []string{"--maintenance", "security", "show"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command, err := parseMaintenanceSecurityCommand(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parse error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && command.Action != test.action {
				t.Fatalf("action = %q, want %q", command.Action, test.action)
			}
		})
	}
}

func TestIsSecurityMaintenanceCommand(t *testing.T) {
	if !isSecurityMaintenanceCommand([]string{"--config", "/tmp/casai", "--maintenance", "--server", "user", "security", "list"}) {
		t.Fatal("security maintenance command was not detected")
	}
	if isSecurityMaintenanceCommand([]string{"--maintenance", "pgp", "export", "public"}) {
		t.Fatal("PGP maintenance command was detected as security maintenance")
	}
}

func TestSecurityMaintenanceRuntimeUsesMetadataAndEncryptedExport(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "security-maintenance.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	trackingID := "sec_0123456789abcdef"
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO security_reports (tracking_id, id_window, severity, component, status, body_enc, body_alg, contact_enc, researcher_comment, credit_pref, token_hash) VALUES (?, 1, 'high', 'api', 'received', ?, 'aes-256-gcm', ?, 'Reviewed privately', 'no', ?)", trackingID, []byte("encrypted-report-body"), []byte("encrypted-contact"), strings.Repeat("a", 64))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	runtime := &securityMaintenanceRuntime{Store: store}
	var output bytes.Buffer
	if err := runtime.list(ctx, &output, "", false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), trackingID) || strings.Contains(output.String(), "encrypted-report-body") {
		t.Fatalf("list output contains unexpected data: %q", output.String())
	}
	output.Reset()
	if err := runtime.show(ctx, &output, trackingID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "researcher_comment: Reviewed privately") || strings.Contains(output.String(), "encrypted-report-body") {
		t.Fatalf("show output contains unexpected data: %q", output.String())
	}
	path := filepath.Join(t.TempDir(), "report.asc")
	if err := runtime.export(ctx, &output, trackingID, path, PGPActionActor{Type: "root", ID: "uid:0"}); err != nil {
		t.Fatal(err)
	}
	ciphertext, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(ciphertext) != "encrypted-report-body" {
		t.Fatalf("exported report body = %q", ciphertext)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("export mode = %v, error = %v", info, err)
	}
	var auditAction, auditTarget, auditDetails string
	if err := store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT action, target_id, details FROM audit_log WHERE action = 'security.report_exported' ORDER BY id DESC LIMIT 1").Scan(&auditAction, &auditTarget, &auditDetails)
	}); err != nil {
		t.Fatalf("read security report export audit: %v", err)
	}
	if auditAction != "security.report_exported" || auditTarget != trackingID || strings.Contains(auditDetails, "encrypted-report-body") {
		t.Fatalf("security report export audit leaked content or missed target: action=%q target=%q details=%q", auditAction, auditTarget, auditDetails)
	}
	var notified bool
	runtime.SendStatusNotice = func(_ context.Context, gotID, status, cve string) (bool, error) {
		notified = gotID == trackingID && status == "triaged" && cve == "CVE-2026-1234"
		return notified, nil
	}
	output.Reset()
	if err := runtime.update(ctx, &output, maintenanceSecurityCommand{TrackingID: trackingID, HasStatus: true, Status: "triaged", HasCVE: true, CVE: "CVE-2026-1234"}, PGPActionActor{Type: "root", ID: "uid:0"}); err != nil {
		t.Fatal(err)
	}
	if !notified || !strings.Contains(output.String(), "updated "+trackingID) {
		t.Fatalf("update output = %q, status notice called = %t", output.String(), notified)
	}
	noticeErr := errors.New("notice transport unavailable")
	runtime.SendStatusNotice = func(context.Context, string, string, string) (bool, error) {
		return false, noticeErr
	}
	if err := runtime.update(ctx, &output, maintenanceSecurityCommand{TrackingID: trackingID, HasCVE: true, CVE: "CVE-2026-9876"}, PGPActionActor{Type: "root", ID: "uid:0"}); !errors.Is(err, noticeErr) {
		t.Fatalf("status notice error = %v", err)
	}
}

func TestSecurityMaintenanceRuntimeCommandBoundaries(t *testing.T) {
	var output bytes.Buffer
	runtime := &securityMaintenanceRuntime{Output: &output}
	if err := runtime.Run(context.Background(), []string{"--maintenance", "security"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "security update TRACKING_ID") {
		t.Fatalf("security maintenance help = %q", output.String())
	}
	if err := runtime.Run(context.Background(), []string{"--maintenance", "security", "list"}); err == nil || !strings.Contains(err.Error(), "runtime is incomplete") {
		t.Fatalf("incomplete runtime error = %v", err)
	}
	if !validSecuritySeverity("critical") || validSecuritySeverity("urgent") {
		t.Fatal("security severity validation returned an incorrect result")
	}
	if got := maintenanceSecurityOutput("safe\ttext\ncontrol\x7f"); got != "safe text control " {
		t.Fatalf("sanitized report metadata = %q", got)
	}
}

func TestSecurityMaintenanceRuntimeHandlesMissingReports(t *testing.T) {
	ctx := context.Background()
	store, err := database.Open(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "missing-security-report.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	runtime := &securityMaintenanceRuntime{Store: store}
	missingID := "sec_aaaaaaaaaaaaaaaa"
	if _, err := runtime.readReport(ctx, missingID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing report read error = %v", err)
	}
	var output bytes.Buffer
	if err := runtime.show(ctx, &output, missingID); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing report show error = %v", err)
	}
	if err := runtime.export(ctx, &output, missingID, "-", PGPActionActor{Type: "root", ID: "uid:0"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing report export error = %v", err)
	}
}

func TestRunMaintenanceRoutesHelpAndRejectsInvalidUsage(t *testing.T) {
	for _, args := range [][]string{
		{"--maintenance", "--help"},
		{"--maintenance", "pgp"},
		{"--maintenance", "security"},
	} {
		if err := RunMaintenance(args); err != nil {
			t.Errorf("RunMaintenance(%q) help returned %v", args, err)
		}
	}
	if err := RunMaintenance([]string{"backup"}); err == nil {
		t.Fatal("RunMaintenance accepted a command without --maintenance")
	}
	if err := RunMaintenance([]string{"--maintenance", "test"}); err == nil {
		t.Fatal("RunMaintenance accepted backup test without backup")
	}
	if err := RunMaintenance([]string{"--maintenance", "unknown-command"}); err == nil || ExitCode(err) != 2 {
		t.Fatalf("RunMaintenance unknown command error = %v, exit = %d; want usage exit 2", err, ExitCode(err))
	}
}
