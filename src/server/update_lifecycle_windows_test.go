//go:build windows

package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsPerUserRollbackFailurePersistsAuditAndRecoveryRecord(t *testing.T) {
	root := t.TempDir()
	installDirectory := filepath.Join(root, "install")
	updateDirectory := filepath.Join(root, "data", "update")
	logDirectory := filepath.Join(root, "log")
	for _, directory := range []string{installDirectory, updateDirectory, logDirectory} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pendingPath := filepath.Join(installDirectory, "casai.exe.update-pending.json")
	previousPath := filepath.Join(installDirectory, "casai.exe.previous")
	if err := os.WriteFile(previousPath, []byte("previous binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	pending := updatePendingRecord{PreviousVersion: "1.0.0", AttemptedVersion: "1.0.1", InstallPath: filepath.Join(installDirectory, "casai.exe")}
	if err := writePendingRecord(pendingPath, pending); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{
		directories: serverDirectories{Log: logDirectory},
		values:      map[string]any{"notify": map[string]any{"email": map[string]any{"events": []any{}}}},
	}
	_, err := preserveWindowsUserRollbackFailure(settings, pendingPath, updateDirectory, pending, errors.New("previous binary owner mismatch"))
	if err == nil {
		t.Fatal("Windows rollback failure helper succeeded after owner mismatch")
	}
	restored, err := readPendingRecord(pendingPath)
	if err != nil || restored.FailureStage != "rollback" || restored.Reason != "restore_failed" {
		t.Fatalf("pending rollback record = %#v, %v", restored, err)
	}
	if _, err := os.Stat(previousPath); err != nil {
		t.Fatalf("previous binary was not preserved: %v", err)
	}
	records := readAuditRecordsForTest(t, filepath.Join(logDirectory, auditName))
	if !hasAuditEventForTest(records, "update.rollback_failed") {
		t.Fatalf("rollback failure audit records = %#v", records)
	}
	if _, err := os.Lstat(filepath.Join(updateDirectory, pending.AttemptedVersion+".rolled_back")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled notification marker was not consumed: %v", err)
	}
}

func TestWindowsUntrustedPendingRecordPreservesJournalAndWritesSafeNotice(t *testing.T) {
	root := t.TempDir()
	updateDirectory := filepath.Join(root, "data", "update")
	logDirectory := filepath.Join(root, "log")
	for _, directory := range []string{updateDirectory, logDirectory} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	auditPath := filepath.Join(logDirectory, auditName)
	if err := os.WriteFile(auditPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	journalPath := filepath.Join(root, "casai.exe.update-pending.json")
	journal := []byte("preserve these untrusted bytes")
	if err := os.WriteFile(journalPath, journal, 0o644); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{
		directories: serverDirectories{Log: logDirectory},
		values:      map[string]any{"log": map[string]any{"audit": map[string]any{"file": auditName}}},
	}
	state, err := preserveUntrustedWindowsUserPending(settings, "C:\\casai.exe", updateDirectory, errors.New("ownership or permissions are invalid"))
	if err == nil || state == nil || state.rolledBack == nil {
		t.Fatalf("preserveUntrustedWindowsUserPending() = (%#v, %v)", state, err)
	}
	got, err := os.ReadFile(journalPath)
	if err != nil || string(got) != string(journal) {
		t.Fatalf("untrusted journal changed: %q, %v", got, err)
	}
	noticePath := filepath.Join(updateDirectory, state.rolledBack.AttemptedVersion+".rolled_back")
	notice, err := readWindowsRollbackNotice(noticePath)
	if err != nil || notice.PreviousVersion != "unknown" || notice.FailureStage != "pending_record" || notice.Reason != "pending_record_untrusted" {
		t.Fatalf("sanitized failure notice = %#v, %v", notice, err)
	}
}

func TestWindowsPendingJournalRejectsUnsafeVersionAndTrailingData(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "pending.json")
	for _, content := range []string{
		`{"AttemptedVersion":"../outside","InstallPath":"C:\\casai.exe"}`,
		`{"AttemptedVersion":"1.0.1","InstallPath":"C:\\casai.exe"} {}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readWindowsPendingRecord(path)
		var decodeErr pendingRecordDecodeError
		if !errors.As(err, &decodeErr) {
			t.Errorf("readWindowsPendingRecord(%q) error = %v; want malformed journal classification", content, err)
		}
	}
}

func TestWindowsUserAttemptMarkerIsExactAndConsumedOnce(t *testing.T) {
	directory := t.TempDir()
	if err := writeWindowsUserAttempt(directory, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	started, err := consumeWindowsUpdateAttempt(directory, "1.2.3")
	if err != nil || !started {
		t.Fatalf("first consume = (%t, %v), want (true, nil)", started, err)
	}
	started, err = consumeWindowsUpdateAttempt(directory, "1.2.3")
	if err != nil || started {
		t.Fatalf("second consume = (%t, %v), want (false, nil)", started, err)
	}
}

func TestWindowsAttemptMarkerRejectsWhitespaceAndPreservesIt(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, "1.2.3.attempt")
	if err := os.WriteFile(marker, []byte("1.2.3\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := protectWindowsUpdateMarker(marker, false); err != nil {
		t.Fatal(err)
	}
	if _, err := consumeWindowsUpdateAttempt(directory, "1.2.3"); err == nil {
		t.Fatal("attempt marker with extra whitespace was accepted")
	}
	got, err := os.ReadFile(marker)
	if err != nil || string(got) != "1.2.3\n\n" {
		t.Fatalf("rejected marker changed: %q, %v", got, err)
	}
}

func TestWindowsUpdateAttemptHandoffPersistsBeforeServiceStart(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, "1.2.3.attempt")
	err := handoffWindowsUpdateAttempt(
		func() error { return writeWindowsUserAttempt(directory, "1.2.3") },
		func() error {
			info, err := os.Stat(marker)
			if err != nil {
				return err
			}
			owner, ok := updateFileOwner(marker, info)
			current, currentOK := currentUpdateUID()
			if !ok || !currentOK || owner != current {
				return errors.New("attempt marker owner was not durable before service start")
			}
			content, err := os.ReadFile(marker)
			if err != nil || string(content) != "1.2.3\n" {
				return errors.New("attempt marker content was not durable before service start")
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("handoff failed before service start: %v", err)
	}
}

func TestWindowsUpdateAttemptWriteFailurePreventsServiceStart(t *testing.T) {
	startCalled := false
	wantErr := errors.New("marker persistence failed")
	err := handoffWindowsUpdateAttempt(
		func() error { return wantErr },
		func() error { startCalled = true; return nil },
	)
	if !errors.Is(err, wantErr) || startCalled {
		t.Fatalf("handoff error = %v, service started = %t", err, startCalled)
	}
}

func TestWindowsInstalledNoticeCommitBoundaryOrdering(t *testing.T) {
	protectErr := errors.New("service ACL failed")
	var calls []string
	err := commitWindowsUpdateMarker(
		"/data/update/.installed.tmp",
		"/data/update/update_installed.notice",
		func(string) error { calls = append(calls, "protect"); return protectErr },
		func(string, string) error { calls = append(calls, "rename"); return nil },
		func(string) error { calls = append(calls, "sync"); return nil },
	)
	if !errors.Is(err, protectErr) || strings.Join(calls, ",") != "protect" {
		t.Fatalf("ACL failure boundary calls = %v, %v", calls, err)
	}

	renameErr := errors.New("atomic rename failed")
	calls = nil
	err = commitWindowsUpdateMarker(
		"/data/update/.installed.tmp",
		"/data/update/update_installed.notice",
		func(string) error { calls = append(calls, "protect"); return nil },
		func(string, string) error { calls = append(calls, "rename"); return renameErr },
		func(string) error { calls = append(calls, "sync"); return nil },
	)
	if !errors.Is(err, renameErr) || strings.Join(calls, ",") != "protect,rename" {
		t.Fatalf("rename failure boundary calls = %v, %v", calls, err)
	}

	syncErr := errors.New("update directory sync failed")
	calls = nil
	err = commitWindowsUpdateMarker(
		"/data/update/.installed.tmp",
		"/data/update/update_installed.notice",
		func(string) error { calls = append(calls, "protect"); return nil },
		func(string, string) error { calls = append(calls, "rename"); return nil },
		func(string) error { calls = append(calls, "sync"); return syncErr },
	)
	if !errors.Is(err, syncErr) || strings.Join(calls, ",") != "protect,rename,sync" {
		t.Fatalf("sync failure boundary calls = %v, %v; renamed notice must remain", calls, err)
	}
}

func TestWindowsInstalledNoticeIsOwnedAndReadableBeforeFinalization(t *testing.T) {
	directory := t.TempDir()
	record := updatePendingRecord{
		PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: filepath.Join(directory, "casai"),
		Attempt: "1.2.3", PreviousSHA256: strings.Repeat("a", 64), AttemptedSHA256: strings.Repeat("b", 64),
	}
	if err := writeWindowsInstalledNotice(directory, record, false); err != nil {
		t.Fatal(err)
	}
	got, err := readWindowsInstalledNotice(filepath.Join(directory, "update_installed.notice"), false)
	if err != nil || got != record {
		t.Fatalf("installed notice = %#v, %v; want %#v", got, err, record)
	}
}

func TestWindowsRollbackMarkerPrecedesServiceRestart(t *testing.T) {
	directory := t.TempDir()
	record := updatePendingRecord{PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", FailureStage: "readiness", Reason: "candidate_not_ready"}
	err := handoffWindowsRollbackNotice(
		func() error { return writeWindowsRollbackNoticeFor(directory, record, false) },
		func() error {
			got, err := readWindowsRollbackNotice(filepath.Join(directory, "1.2.3.rolled_back"))
			if err != nil || got != record {
				return errors.New("rollback notice was not durable before service restart")
			}
			return nil
		},
	)
	if err != nil {
		t.Fatalf("rollback handoff failed before service restart: %v", err)
	}
}

func TestWindowsRollbackNoticeFailurePreventsServiceRestart(t *testing.T) {
	startCalled := false
	wantErr := errors.New("rollback notice persistence failed")
	err := handoffWindowsRollbackNotice(
		func() error { return wantErr },
		func() error { startCalled = true; return nil },
	)
	if !errors.Is(err, wantErr) || startCalled {
		t.Fatalf("rollback handoff error = %v, service started = %t", err, startCalled)
	}
}

func TestWindowsAttemptOwnerMismatchFailsClosed(t *testing.T) {
	if windowsUpdateAttemptOwnerMatches("S-1-5-80-service", "S-1-5-21-user") {
		t.Fatal("service attempt marker accepted a different owner")
	}
	if windowsUpdateAttemptOwnerMatches("", "S-1-5-21-user") || windowsUpdateAttemptOwnerMatches("S-1-5-21-user", "") {
		t.Fatal("unknown attempt marker owner was accepted")
	}
}

func TestWindowsAttemptWithExistingConsumedMarkerCannotReplay(t *testing.T) {
	directory := t.TempDir()
	if err := writeWindowsUserAttempt(directory, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	consumed := filepath.Join(directory, "1.2.3.attempt.consumed")
	if err := os.WriteFile(consumed, []byte("already consumed"), 0o600); err != nil {
		t.Fatal(err)
	}
	started, err := consumeWindowsUpdateAttempt(directory, "1.2.3")
	if err != nil || started {
		t.Fatalf("consume with prior claim = (%t, %v), want (false, nil)", started, err)
	}
	if _, err := os.Stat(filepath.Join(directory, "1.2.3.attempt")); err != nil {
		t.Fatalf("unconsumed marker was overwritten or removed: %v", err)
	}
}
