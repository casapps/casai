package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/casapps/casai/src/config"
	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/support"
)

func TestUpdateNoticeIsConsumedAfterOneFailedDeliveryAttempt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update_failed.notice")
	if err := os.WriteFile(path, []byte("notice"), 0o600); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	err := attemptAndConsumeUpdateNotice(func() error {
		attempts++
		return errors.New("mail relay unavailable")
	}, path)
	if err == nil || attempts != 1 {
		t.Fatalf("attemptAndConsumeUpdateNotice() = (%d attempts, %v), want one failed attempt", attempts, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed update notice remained for an unintended retry: %v", err)
	}
	if err := attemptAndConsumeUpdateNotice(func() error {
		attempts++
		return nil
	}, path); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("replayed notice attempts = %d, want one total attempt", attempts)
	}
}

func TestUpdateEmailSkipsUnavailableSMTP(t *testing.T) {
	settings := serverSettings{values: map[string]any{
		"contact": map[string]any{"admin": map[string]any{"email": "operator@example.test"}},
	}}
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values })
	if err := sendUpdateEmail(context.Background(), notifier, settings, "update_staged", "subject", "body", map[string]string{}); err != nil {
		t.Fatalf("unavailable SMTP triggered an update-notice send attempt: %v", err)
	}
}

func TestUpdateWebhookEventUsesAuditEventIDs(t *testing.T) {
	for template, want := range map[string]string{
		"update_failed":    "update.rollback_failed",
		"update_installed": "update.installed",
		"update_staged":    "update.staged",
	} {
		got, ok := updateWebhookEvent(template)
		if !ok || got != want {
			t.Errorf("updateWebhookEvent(%q) = (%q, %t), want (%q, true)", template, got, ok, want)
		}
	}
	if _, ok := updateWebhookEvent("unknown"); ok {
		t.Fatal("unknown update template produced a webhook event")
	}
}

func TestClaimedUpdateNoticeDoesNotRetryAfterRestart(t *testing.T) {
	directory := t.TempDir()
	claim := filepath.Join(directory, "update_failed.notice.attempted")
	if err := os.WriteFile(claim, []byte("notice"), 0o600); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	if err := attemptAndConsumeUpdateNotice(func() error { attempts++; return nil }, filepath.Join(directory, "update_failed.notice")); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("claimed notice was attempted again after restart: %d", attempts)
	}
	if err := cleanupClaimedUpdateNotices(directory); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(claim); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale claim marker remains: %v", err)
	}
}

func TestStagedUpdateNoticeIsConsumedAfterOneFailedAttempt(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "update_staged.notice")
	record := updatePendingRecord{PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: "/opt/casai/casai"}
	if err := writePendingRecord(path, record); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	if err := consumeStagedUpdateNotice(path, true, func(got updatePendingRecord) error {
		attempts++
		if got != record {
			t.Fatalf("staged notice record = %#v, want %#v", got, record)
		}
		return errors.New("mail relay unavailable")
	}); err == nil {
		t.Fatal("consumeStagedUpdateNotice() succeeded after failed delivery")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed staged notice remained for retry: %v", err)
	}
	if err := consumeStagedUpdateNotice(path, true, func(updatePendingRecord) error {
		attempts++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("staged notice attempts = %d, want one total attempt", attempts)
	}
}

func TestSupervisedStagedUpdateNotifiesBeforeRestart(t *testing.T) {
	order := []string{}
	notifyErr, restartErr := runStagedUpdateActions(true, func() error {
		order = append(order, "notify")
		return nil
	}, func() error {
		order = append(order, "restart")
		return nil
	})
	if notifyErr != nil || restartErr != nil {
		t.Fatalf("runStagedUpdateActions() errors = (%v, %v)", notifyErr, restartErr)
	}
	if !reflect.DeepEqual(order, []string{"notify", "restart"}) {
		t.Fatalf("supervised action order = %v, want [notify restart]", order)
	}
}

func TestUnsupervisedStagedUpdateNotifiesWithoutRestart(t *testing.T) {
	order := []string{}
	notifyErr, restartErr := runStagedUpdateActions(false, func() error {
		order = append(order, "notify")
		return nil
	}, func() error {
		order = append(order, "restart")
		return nil
	})
	if notifyErr != nil || restartErr != nil {
		t.Fatalf("runStagedUpdateActions() errors = (%v, %v)", notifyErr, restartErr)
	}
	if !reflect.DeepEqual(order, []string{"notify"}) {
		t.Fatalf("unsupervised action order = %v, want [notify]", order)
	}
}

func TestSupervisedStagedUpdateRestartsAfterNotificationFailure(t *testing.T) {
	restarts := 0
	notifyErr, restartErr := runStagedUpdateActions(true, func() error {
		return errors.New("mail relay unavailable")
	}, func() error {
		restarts++
		return nil
	})
	if notifyErr == nil || restartErr != nil || restarts != 1 {
		t.Fatalf("notification/restart = (%v, %v), restarts=%d; want notification error and one restart", notifyErr, restartErr, restarts)
	}
}

func TestStagedUpdateAuditAndNoticeAreDurableBeforeNotification(t *testing.T) {
	root := t.TempDir()
	settings := serverSettings{
		directories: config.Directories{Data: filepath.Join(root, "data"), Log: filepath.Join(root, "log")},
		databaseDir: filepath.Join(root, "database"), values: map[string]any{},
	}
	if err := os.MkdirAll(settings.directories.Log, 0o700); err != nil {
		t.Fatal(err)
	}
	record := updatePendingRecord{PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: "/opt/casai/casai"}
	noticePath := filepath.Join(settings.directories.Data, "update", "update_staged.notice")
	if err := os.MkdirAll(filepath.Dir(noticePath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := persistStagedUpdateNotice(settings, noticePath, record); err != nil {
		t.Fatalf("persistStagedUpdateNotice() = %v", err)
	}
	restarts := 0
	notifyErr, restartErr := runStagedUpdateActions(true, func() error {
		records := readAuditRecordsForTest(t, filepath.Join(settings.directories.Log, "audit.log"))
		if !hasAuditEventForTest(records, "update.staged") {
			t.Fatalf("staged notification preceded durable audit: records=%#v", records)
		}
		persisted, err := readPendingRecord(noticePath)
		if err != nil || persisted != record {
			t.Fatalf("staged notice record = %#v, %v; want %#v", persisted, err, record)
		}
		return consumeStagedUpdateNotice(noticePath, true, func(got updatePendingRecord) error {
			if got != record {
				t.Fatalf("consumed staged notice record = %#v, want %#v", got, record)
			}
			return nil
		})
	}, func() error {
		restarts++
		if _, err := os.Lstat(noticePath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("restart requested before one-shot notice consumption: %v", err)
		}
		return nil
	})
	if notifyErr != nil || restartErr != nil || restarts != 1 {
		t.Fatalf("staged actions = (%v, %v), restarts=%d", notifyErr, restartErr, restarts)
	}
}

func TestUpdateFailureNoticeRequiresAuditAndPersistsAcrossReplay(t *testing.T) {
	root := t.TempDir()
	settings := serverSettings{directories: config.Directories{Data: filepath.Join(root, "data"), Log: filepath.Join(root, "log")}, databaseDir: filepath.Join(root, "database"), values: map[string]any{}}
	if err := os.MkdirAll(settings.directories.Log, 0o700); err != nil {
		t.Fatal(err)
	}
	notices := 0
	notify := func() {
		notices++
		records := readAuditRecordsForTest(t, filepath.Join(settings.directories.Log, "audit.log"))
		if !hasAuditEventForTest(records, "update.failed") {
			t.Fatalf("notification ran before durable audit: records=%#v", records)
		}
		notice, err := readPendingRecord(filepath.Join(settings.directories.Data, "update", "update_failed.notice"))
		if err != nil || notice.AttemptedVersion != "1.2.3" || notice.FailureStage != "checksum" {
			t.Fatalf("persisted update notice = %#v, %v", notice, err)
		}
	}
	if err := recordUpdateFailureBeforeNotice(settings, "1.2.3", "checksum", "release_download_failed", notify); err != nil {
		t.Fatalf("recordUpdateFailureBeforeNotice() = %v", err)
	}
	if err := recordUpdateFailureBeforeNotice(settings, "1.2.3", "checksum", "release_download_failed", notify); err != nil {
		t.Fatalf("idempotent replay = %v", err)
	}
	if notices != 1 {
		t.Fatalf("notice attempts = %d, want one while the durable notice is pending", notices)
	}
}

func TestUpdateFailureNoticeIsSuppressedWhenAuditCannotBeWritten(t *testing.T) {
	root := t.TempDir()
	blockedLogPath := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blockedLogPath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Data: filepath.Join(root, "data"), Log: blockedLogPath}, databaseDir: filepath.Join(root, "database"), values: map[string]any{}}
	notices := 0
	err := recordUpdateFailureBeforeNotice(settings, "1.2.3", "checksum", "release_download_failed", func() { notices++ })
	if err == nil || notices != 0 {
		t.Fatalf("audit failure = %v, notice attempts = %d; want audit failure and no notice", err, notices)
	}
	if _, err := os.Lstat(filepath.Join(settings.directories.Data, "update", "update_failed.notice")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("audit failure created a notice marker: %v", err)
	}
}

func TestUpdateVersionValidation(t *testing.T) {
	for _, test := range []struct {
		version string
		channel string
		want    bool
	}{
		{"v1.2.3", "stable", true},
		{"V1.2.3", "stable", true},
		{"01.2.3", "stable", false},
		{"1.2", "stable", false},
		{"1.2.3-beta", "beta", true},
		{"20261229123456-beta", "beta", true},
		{"20260230123456-beta", "beta", false},
		{"devel", "devel", true},
		{"1.2.3", "devel", true},
		{"devel", "stable", false},
		{"1.2.3", "unknown", false},
	} {
		t.Run(test.version+"/"+test.channel, func(t *testing.T) {
			if got := validUpdateVersion(test.version, test.channel); got != test.want {
				t.Fatalf("validUpdateVersion(%q, %q) = %t, want %t", test.version, test.channel, got, test.want)
			}
		})
	}
}

func TestUpdateAuditFilenameValidation(t *testing.T) {
	for _, test := range []struct {
		name string
		want bool
	}{
		{"audit.log", true},
		{"2026-12_audit.log", true},
		{"", false},
		{"../audit.log", false},
		{"audit/log", false},
		{"_audit.log", false},
		{strings.Repeat("a", 65), false},
	} {
		if got := validUpdateAuditFilename(test.name); got != test.want {
			t.Errorf("validUpdateAuditFilename(%q) = %t, want %t", test.name, got, test.want)
		}
	}
	if validUpdateAuditCharacter('/') || !validUpdateAuditCharacter('-') {
		t.Fatal("audit filename character validation does not match the filename contract")
	}
}

func TestRemoveUpdateCommandArgs(t *testing.T) {
	got := removeUpdateCommandArgs([]string{"--debug", "--update", "yes", "--update=check", "--update", "branch", "beta", "--port", "8080"})
	want := []string{"--debug", "--port", "8080"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("removeUpdateCommandArgs() = %#v, want %#v", got, want)
	}
	if got := removeUpdateCommandArgs([]string{"--update"}); len(got) != 0 {
		t.Fatalf("removeUpdateCommandArgs(trailing flag) = %#v", got)
	}
}

func TestUpdateAttemptEnvironmentAndOwnerHelpers(t *testing.T) {
	got := withUpdateAttempt([]string{"PATH=/bin", updateAttemptEnvironment + "=old", "DEBUG=1"}, "1.2.3")
	want := []string{"PATH=/bin", "DEBUG=1", updateAttemptEnvironment + "=1.2.3"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("withUpdateAttempt() = %#v, want %#v", got, want)
	}
	uid, err := expectedUpdateUID(serverSettings{serverScope: "user"})
	if err != nil || uid != currentUIDOrZero() {
		t.Fatalf("expectedUpdateUID(user) = %q, %v", uid, err)
	}
	if err := setUpdateStageOwner(serverSettings{serverScope: "user"}, "1.2.3"); err != nil {
		t.Fatalf("setUpdateStageOwner(user) = %v", err)
	}
	if stop := startUpdateWatchdog(nil); stop == nil {
		t.Fatal("nil update watchdog did not return a stop function")
	} else {
		stop()
	}
}

func TestSuperviseUserUpdateOrdersRestartReadinessAndFinalize(t *testing.T) {
	var calls []string
	err := superviseUserUpdate(
		context.Background(),
		func(context.Context) error { calls = append(calls, "restart"); return nil },
		func(context.Context) error { calls = append(calls, "ready"); return nil },
		func() error { calls = append(calls, "finalize"); return nil },
		func(error) error { calls = append(calls, "rollback"); return nil },
	)
	if err != nil || strings.Join(calls, ",") != "restart,ready,finalize" {
		t.Fatalf("supervisor sequence = %v, %v", calls, err)
	}
}

func TestSuperviseUserUpdateRollsBackAfterReadinessFailure(t *testing.T) {
	wantErr := errors.New("readiness expired")
	var calls []string
	err := superviseUserUpdate(
		context.Background(),
		func(context.Context) error { calls = append(calls, "restart"); return nil },
		func(context.Context) error { calls = append(calls, "ready"); return wantErr },
		func() error { calls = append(calls, "finalize"); return nil },
		func(cause error) error { calls = append(calls, "rollback"); return cause },
	)
	if !errors.Is(err, wantErr) || strings.Join(calls, ",") != "restart,ready,rollback" {
		t.Fatalf("failed supervisor sequence = %v, %v", calls, err)
	}
}

func TestSuperviseUserUpdateDoesNotFinalizeAfterRestartFailure(t *testing.T) {
	wantErr := errors.New("service restart failed")
	var calls []string
	err := superviseUserUpdate(
		context.Background(),
		func(context.Context) error { calls = append(calls, "restart"); return wantErr },
		func(context.Context) error { calls = append(calls, "ready"); return nil },
		func() error { calls = append(calls, "finalize"); return nil },
		func(cause error) error { calls = append(calls, "rollback"); return cause },
	)
	if !errors.Is(err, wantErr) || strings.Join(calls, ",") != "restart,rollback" {
		t.Fatalf("restart failure sequence = %v, %v", calls, err)
	}
}

func TestWaitForUpdateReadyRejectsWrongMarkerAndHonorsDeadline(t *testing.T) {
	directory := t.TempDir()
	wrongMarker := filepath.Join(directory, "1.2.3.ready")
	if err := os.WriteFile(wrongMarker, []byte("1.2.4\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err := waitForUpdateReady(ctx, directory, "1.2.3", currentUIDOrZero())
	if !errors.Is(err, errUpdateCandidateIdentityMismatch) {
		t.Fatalf("wrong readiness marker error = %v, want identity mismatch", err)
	}
	if err := os.Remove(wrongMarker); err != nil {
		t.Fatal(err)
	}
	cancel()
	err = waitForUpdateReady(ctx, directory, "1.2.3", currentUIDOrZero())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("missing readiness marker error = %v, want context cancellation", err)
	}
}

func TestUserUpdateFinalizationKeepsPreviousUntilPendingRemovalIsSynced(t *testing.T) {
	wantErr := errors.New("install directory sync failed")
	var removed []string
	err := finalizeUserUpdateFiles(
		"/install/casai.update-pending.json",
		"/install/casai.previous",
		func(path string) error { removed = append(removed, path); return nil },
		func(string) error { return wantErr },
	)
	if !errors.Is(err, wantErr) || len(removed) != 1 || removed[0] != "/install/casai.update-pending.json" {
		t.Fatalf("finalization = removed %v, error %v; previous binary must remain", removed, err)
	}
}

func TestInstalledUpdateFinalizationKeepsReadyUntilRecoveryInputsAreDurable(t *testing.T) {
	var operations []string
	err := finalizeInstalledUpdateFiles(
		"/install/casai.update-pending.json",
		"/install/casai.previous",
		"/data/update/1.2.3.ready",
		func(path string) error { operations = append(operations, "remove:"+path); return nil },
		func(path string) error { operations = append(operations, "sync:"+path); return nil },
	)
	want := []string{
		"remove:/install/casai.update-pending.json",
		"sync:/install",
		"remove:/install/casai.previous",
		"sync:/install",
		"remove:/data/update/1.2.3.ready",
		"sync:/data/update",
	}
	if err != nil || strings.Join(operations, "|") != strings.Join(want, "|") {
		t.Fatalf("finalization operations = %v, %v; want %v", operations, err, want)
	}
}

func TestInstalledUpdateFinalizationStopsAtFailedDurabilityBoundary(t *testing.T) {
	wantErr := errors.New("install directory sync failed")
	var operations []string
	err := finalizeInstalledUpdateFiles(
		"/install/casai.update-pending.json",
		"/install/casai.previous",
		"/data/update/1.2.3.ready",
		func(path string) error { operations = append(operations, "remove:"+path); return nil },
		func(path string) error {
			operations = append(operations, "sync:"+path)
			if path == "/install" {
				return wantErr
			}
			return nil
		},
	)
	if !errors.Is(err, wantErr) || len(operations) != 2 || operations[1] != "sync:/install" {
		t.Fatalf("failed finalization operations = %v, %v; previous and ready markers must remain", operations, err)
	}
}

func TestInstalledUpdateFinalizationEverySyncCutPoint(t *testing.T) {
	for failSyncAt := 1; failSyncAt <= 3; failSyncAt++ {
		var operations []string
		syncCount := 0
		wantErr := errors.New("sync boundary failed")
		err := finalizeInstalledUpdateFiles(
			"/install/casai.update-pending.json",
			"/install/casai.previous",
			"/data/update/1.2.3.ready",
			func(path string) error { operations = append(operations, "remove:"+path); return nil },
			func(path string) error {
				syncCount++
				operations = append(operations, "sync:"+path)
				if syncCount == failSyncAt {
					return wantErr
				}
				return nil
			},
		)
		if !errors.Is(err, wantErr) || syncCount != failSyncAt {
			t.Fatalf("sync cut point %d returned %v after %d syncs", failSyncAt, err, syncCount)
		}
	}
}

func TestPendingUpdateNoticeMatchesOnlyCurrentInstalledIdentity(t *testing.T) {
	pending := updatePendingRecord{
		PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: "/install/casai",
		Attempt: "1.2.3", PreviousSHA256: strings.Repeat("a", 64), AttemptedSHA256: strings.Repeat("b", 64),
	}
	if !pendingUpdateNoticeMatches(pending, pending, "1.2.3", pending.AttemptedSHA256) {
		t.Fatal("matching installed notice did not authorize resumed finalization")
	}
	wrongNotice := pending
	wrongNotice.AttemptedSHA256 = strings.Repeat("c", 64)
	if pendingUpdateNoticeMatches(pending, wrongNotice, "1.2.3", pending.AttemptedSHA256) {
		t.Fatal("notice with a different attempted hash authorized finalization")
	}
	if pendingUpdateNoticeMatches(pending, pending, "1.2.4", pending.AttemptedSHA256) {
		t.Fatal("different running version authorized finalization")
	}
	if pendingUpdateNoticeMatches(pending, pending, "1.2.3", strings.Repeat("c", 64)) {
		t.Fatal("different running hash authorized finalization")
	}
}

func TestUpdateRollbackPersistsIntentBeforeRestore(t *testing.T) {
	var calls []string
	pending := updatePendingRecord{PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: "/install/casai"}
	got, err := restoreUpdateWithDurableIntent(
		"/install/casai.update-pending.json",
		pending,
		"readiness",
		"candidate_not_ready",
		func(path string, record updatePendingRecord) error {
			calls = append(calls, "journal:"+path+":"+record.FailureStage+":"+record.Reason)
			return nil
		},
		func(record updatePendingRecord) error {
			calls = append(calls, "restore:"+record.FailureStage+":"+record.Reason)
			return nil
		},
	)
	if err != nil || got.FailureStage != "readiness" || strings.Join(calls, "|") != "journal:/install/casai.update-pending.json:readiness:candidate_not_ready|restore:readiness:candidate_not_ready" {
		t.Fatalf("rollback sequence = %v, %#v, %v", calls, got, err)
	}
}

func TestUpdateRollbackDoesNotRestoreWhenIntentCannotBePersisted(t *testing.T) {
	wantErr := errors.New("pending journal sync failed")
	restored := false
	_, err := restoreUpdateWithDurableIntent(
		"/install/casai.update-pending.json",
		updatePendingRecord{PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: "/install/casai"},
		"readiness",
		"candidate_not_ready",
		func(string, updatePendingRecord) error { return wantErr },
		func(updatePendingRecord) error { restored = true; return nil },
	)
	var intentErr updateRollbackIntentWriteError
	if !errors.Is(err, wantErr) || !errors.As(err, &intentErr) || restored {
		t.Fatalf("intent failure = %v, restore called = %t", err, restored)
	}
}

func TestUpdatePendingRecordRoundTripAndRejectsInsecureFile(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "pending.json")
	want := updatePendingRecord{PreviousVersion: "1.2.2", AttemptedVersion: "1.2.3", InstallPath: "/usr/local/bin/casai", Attempt: "run-1"}
	if err := writePendingRecord(path, want); err != nil {
		t.Fatal(err)
	}
	got, err := readPendingRecord(path)
	if err != nil || got != want {
		t.Fatalf("readPendingRecord() = %#v, %v; want %#v", got, err, want)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPendingRecord(path); err == nil {
		t.Fatal("readPendingRecord accepted a group-readable record")
	}
}

func TestMalformedPendingRecordIsDistinguishedFromUnsafeRecord(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "pending.json")
	malformed := []string{"", `{"AttemptedVersion":`, `{"AttemptedVersion":"1.0.1"}`, `{"AttemptedVersion":"1.0.1","InstallPath":"/bin/casai"} {}`}
	for _, content := range malformed {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readPendingRecord(path)
		var decodeErr pendingRecordDecodeError
		if !errors.As(err, &decodeErr) {
			t.Errorf("malformed pending record %q error = %v; want decode error classification", content, err)
		}
	}
	if err := os.WriteFile(path, []byte(`{"AttemptedVersion":"1.0.1","InstallPath":"/bin/casai"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := readPendingRecord(path)
	var decodeErr pendingRecordDecodeError
	if errors.As(err, &decodeErr) || err == nil {
		t.Fatalf("unsafe pending record error = %v; want ownership/permissions failure", err)
	}
}

func TestMalformedPendingRollbackFailureKeepsManualRecoveryAndParseNotice(t *testing.T) {
	root := t.TempDir()
	installDirectory := filepath.Join(root, "install")
	updateDirectory := filepath.Join(root, "data", "update")
	logDirectory := filepath.Join(root, "log")
	for _, directory := range []string{installDirectory, updateDirectory, logDirectory} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pendingPath := filepath.Join(installDirectory, "casai.update-pending.json")
	previousPath := filepath.Join(installDirectory, "casai.previous")
	if err := os.WriteFile(pendingPath, []byte("malformed original journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previousPath, []byte("previous binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	noticePath := filepath.Join(updateDirectory, "update_failed.notice")
	parseNotice := updatePendingRecord{PreviousVersion: "unknown", AttemptedVersion: "1.0.1", InstallPath: filepath.Join(installDirectory, "casai"), FailureStage: "pending_record", Reason: "invalid character"}
	state, err := preserveMalformedPendingRollbackFailure(serverSettings{directories: config.Directories{Log: logDirectory}}, pendingPath, noticePath, updateDirectory, parseNotice, errors.New("restore failed"))
	if err == nil || state == nil || state.rolledBack == nil {
		t.Fatalf("preserveMalformedPendingRollbackFailure() = (%#v, %v)", state, err)
	}
	journal, err := readPendingRecord(pendingPath)
	if err != nil || journal.FailureStage != "rollback" || journal.Reason != "restore_failed" {
		t.Fatalf("manual recovery journal = %#v, %v", journal, err)
	}
	notice, err := readPendingRecord(noticePath)
	if err != nil || notice.FailureStage != "pending_record" || notice.Reason != parseNotice.Reason {
		t.Fatalf("parse failure notice = %#v, %v", notice, err)
	}
}

func TestPendingAttemptIdentityFailureDoesNotSkipRecovery(t *testing.T) {
	pending := updatePendingRecord{
		PreviousVersion:  "1.0.0",
		AttemptedVersion: "1.0.1",
		PreviousSHA256:   strings.Repeat("a", 64),
		AttemptedSHA256:  strings.Repeat("b", 64),
	}
	cases := []struct {
		name    string
		version string
		hash    string
		matches bool
	}{
		{name: "candidate identity", version: "1.0.1", hash: pending.AttemptedSHA256, matches: true},
		{name: "candidate version mismatch", version: "1.0.2", hash: pending.AttemptedSHA256},
		{name: "candidate hash mismatch", version: "1.0.1", hash: strings.Repeat("c", 64)},
		{name: "previous binary", version: "1.0.0", hash: pending.PreviousSHA256},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if got := pendingAttemptMatches(pending, test.version, test.hash); got != test.matches {
				t.Fatalf("pendingAttemptMatches() = %t; want %t", got, test.matches)
			}
		})
	}
}

func TestCheckUpdateAuditAndOwnedRegularFile(t *testing.T) {
	directory := t.TempDir()
	settings := serverSettings{directories: config.Directories{Log: directory}, databaseDir: filepath.Join(directory, "database"), values: map[string]any{"logging": map[string]any{"audit_log": map[string]any{"file": "audit.log"}}}}
	if err := checkUpdateAudit(settings); err == nil {
		t.Fatal("checkUpdateAudit accepted a missing audit log")
	}
	path := filepath.Join(directory, "audit.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkUpdateAudit(settings); err != nil {
		t.Fatalf("checkUpdateAudit() = %v", err)
	}
	if err := requireOwnedRegular(path, currentUIDOrZero()); err != nil {
		t.Fatalf("requireOwnedRegular(current owner) = %v", err)
	}
	if err := requireOwnedRegular(path, "different-owner"); err == nil {
		t.Fatal("requireOwnedRegular accepted a different owner")
	}
	settings.values["logging"].(map[string]any)["audit_log"].(map[string]any)["file"] = "../audit.log"
	if err := checkUpdateAudit(settings); err == nil {
		t.Fatal("checkUpdateAudit accepted a path as a filename")
	}
}

func TestUpdateReadyMarkerAndStagedVersion(t *testing.T) {
	if err := updateReadyMarker(nil); err != nil {
		t.Fatalf("nil update state: %v", err)
	}
	if err := updateReadyMarker(&updateBootState{}); err != nil {
		t.Fatalf("empty update state: %v", err)
	}
	directory := t.TempDir()
	state := &updateBootState{version: support.Version, directory: directory}
	if err := updateReadyMarker(state); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, state.version+".ready")
	if !state.ready.Load() || !markerReady(path, state.version, currentUIDOrZero()) || markerReady(path, state.version+"-other", currentUIDOrZero()) {
		t.Fatal("ready marker did not preserve version, owner, and ready state")
	}
	versionPath := filepath.Join(directory, "casai.new.version")
	if err := os.WriteFile(versionPath, []byte("v1.2.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readStagedVersion(versionPath); got != "v1.2.3" {
		t.Fatalf("readStagedVersion() = %q", got)
	}
	if got := readStagedVersion(filepath.Join(directory, "missing")); got != "unknown" {
		t.Fatalf("missing staged version = %q", got)
	}
}

func TestRollbackUpdateRestoresPreviousBinaryAndRecoversFailure(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rollbackUpdate(current, previous); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(current)
	if err != nil || string(content) != "old" {
		t.Fatalf("restored executable = %q, %v; want old", content, err)
	}
	if err := os.WriteFile(current, []byte("candidate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rollbackUpdate(current, previous); err == nil {
		t.Fatal("rollback succeeded without a previous binary")
	}
	content, err = os.ReadFile(current)
	if err != nil || string(content) != "candidate" {
		t.Fatalf("failed rollback did not restore candidate: %q, %v", content, err)
	}
}

func TestUpdateJournalReplacementAndRollbackIdentityAcrossRestartBoundaries(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	candidate := filepath.Join(directory, "casai.new")
	if err := os.WriteFile(current, []byte("old binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(candidate, []byte("new binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousHash, err := hashUpdateFile(current)
	if err != nil {
		t.Fatal(err)
	}
	candidateHash, err := hashUpdateFile(candidate)
	if err != nil {
		t.Fatal(err)
	}
	if err := preservePreviousBinary(current, previous); err != nil {
		t.Fatal(err)
	}
	pending := updatePendingRecord{
		PreviousVersion: "1.0.0", AttemptedVersion: "1.0.1", InstallPath: current,
		PreviousSHA256: previousHash, AttemptedSHA256: candidateHash,
	}
	journal := current + ".update-pending.json"
	if err := writePendingRecord(journal, pending); err != nil {
		t.Fatal(err)
	}
	restarted, err := readPendingRecord(journal)
	if err != nil {
		t.Fatal(err)
	}
	if !pendingUpdateIsUnapplied(restarted, "1.0.0", previousHash) {
		t.Fatal("restart did not identify the durable pre-replacement journal")
	}
	if err := replaceUpdateBinary(filepath.Join(directory, "missing-candidate"), current); err == nil {
		t.Fatal("replacement succeeded without a candidate file")
	}
	currentHash, err := hashUpdateFile(current)
	if err != nil || currentHash != previousHash {
		t.Fatalf("failed replacement changed current binary identity: %q, %v", currentHash, err)
	}
	if err := replaceUpdateBinary(candidate, current); err != nil {
		t.Fatal(err)
	}
	installedHash, err := hashUpdateFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if installedHash != pending.AttemptedSHA256 || pendingUpdateIsUnapplied(pending, "1.0.1", installedHash) {
		t.Fatal("restart identity did not match the replaced candidate")
	}
	if err := verifyPendingUpdateBinary(current, pending); err != nil {
		t.Fatal(err)
	}
	wrongPrevious := pending
	wrongPrevious.PreviousSHA256 = candidateHash
	if err := rollbackPendingUpdateBinary(current, wrongPrevious); err == nil {
		t.Fatal("rollback accepted a previous binary with the wrong journal hash")
	}
	if err := rollbackPendingUpdateBinary(current, pending); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(current)
	if err != nil || string(content) != "old binary" {
		t.Fatalf("rollback after restart = %q, %v; want old binary", content, err)
	}
}

func TestUpdateIdentityMismatchPreservesJournalAndPreviousBinary(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	journal := current + ".update-pending.json"
	if err := os.WriteFile(current, []byte("unexpected binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("previous binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousHash, err := hashUpdateFile(previous)
	if err != nil {
		t.Fatal(err)
	}
	pending := updatePendingRecord{
		PreviousVersion: "1.0.0", AttemptedVersion: "1.0.1", InstallPath: current,
		PreviousSHA256: previousHash, AttemptedSHA256: strings.Repeat("a", 64),
	}
	if err := writePendingRecord(journal, pending); err != nil {
		t.Fatal(err)
	}
	currentHash, err := hashUpdateFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyPendingCurrentBinary(pending, currentHash); err == nil {
		t.Fatal("identity mismatch was accepted")
	}
	if _, err := os.Stat(journal); err != nil {
		t.Fatalf("identity mismatch removed journal: %v", err)
	}
	if _, err := os.Stat(previous); err != nil {
		t.Fatalf("identity mismatch removed previous binary: %v", err)
	}
}

func TestReadyCandidateHashMismatchPreservesRecoveryInputs(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	journal := current + ".update-pending.json"
	if err := os.WriteFile(current, []byte("wrong candidate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("previous binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousHash, err := hashUpdateFile(previous)
	if err != nil {
		t.Fatal(err)
	}
	pending := updatePendingRecord{
		PreviousVersion: "1.0.0", AttemptedVersion: "1.0.1", InstallPath: current,
		PreviousSHA256: previousHash, AttemptedSHA256: strings.Repeat("b", 64),
	}
	if err := writePendingRecord(journal, pending); err != nil {
		t.Fatal(err)
	}
	if err := verifyPendingUpdateBinary(current, pending); err == nil {
		t.Fatal("ready candidate with a mismatched binary hash was accepted")
	}
	for _, path := range []string{journal, previous} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("identity mismatch removed recovery input %s: %v", filepath.Base(path), err)
		}
	}
}

func TestPreviousBinaryIdentityFailureIsAuditedAndPreservesRecoveryInputs(t *testing.T) {
	root := t.TempDir()
	installDirectory := filepath.Join(root, "install")
	updateDirectory := filepath.Join(root, "data", "update")
	logDirectory := filepath.Join(root, "log")
	for _, directory := range []string{installDirectory, updateDirectory, logDirectory} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(installDirectory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("candidate binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("unexpected previous binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	pendingPath := current + ".update-pending.json"
	noticePath := filepath.Join(updateDirectory, "update_failed.notice")
	pending := updatePendingRecord{PreviousVersion: "1.0.0", AttemptedVersion: "1.0.1", InstallPath: current, PreviousSHA256: strings.Repeat("a", 64)}
	if err := writePendingRecord(pendingPath, pending); err != nil {
		t.Fatal(err)
	}
	state, err := preserveUpdateRollbackFailure(serverSettings{directories: config.Directories{Log: logDirectory}}, pendingPath, noticePath, updateDirectory, pending, errors.New("previous binary identity mismatch"))
	if err == nil || state == nil || state.rolledBack == nil {
		t.Fatalf("preserveUpdateRollbackFailure() = (%#v, %v), want durable failure state and error", state, err)
	}
	for _, path := range []string{pendingPath, noticePath, previous} {
		if _, statErr := os.Stat(path); statErr != nil {
			t.Errorf("rollback recovery input %s was not preserved: %v", filepath.Base(path), statErr)
		}
	}
	recorded, err := readPendingRecord(noticePath)
	if err != nil || recorded.FailureStage != "rollback" || recorded.Reason != "restore_failed" {
		t.Fatalf("rollback notice = %#v, %v; want rollback failure fields", recorded, err)
	}
	records := readAuditRecordsForTest(t, filepath.Join(logDirectory, "audit.log"))
	if !hasAuditEventForTest(records, "update.rollback_failed") {
		t.Fatalf("rollback failure audit records = %#v", records)
	}
}

func TestRollbackRestartRecognizesRestoredBinaryAfterJournalCrash(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("candidate binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("previous binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	previousHash, err := hashUpdateFile(previous)
	if err != nil {
		t.Fatal(err)
	}
	pending := updatePendingRecord{PreviousSHA256: previousHash, AttemptedSHA256: strings.Repeat("a", 64)}
	if err := atomicRestoreUpdateBinary(previous, current); err != nil {
		t.Fatal(err)
	}
	if err := rollbackPendingUpdateBinary(current, pending); err != nil {
		t.Fatalf("recovery after the restore rename failed: %v", err)
	}
	content, err := os.ReadFile(current)
	if err != nil || string(content) != "previous binary" {
		t.Fatalf("restored binary = %q, %v; want previous binary", content, err)
	}
}

func TestPreviousBinaryCopyDoesNotOverwriteExistingRecoveryInput(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("current"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("recovery"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := preservePreviousBinary(current, previous); err == nil {
		t.Fatal("preservePreviousBinary() overwrote existing recovery input")
	}
	content, err := os.ReadFile(previous)
	if err != nil || string(content) != "recovery" {
		t.Fatalf("existing recovery input = %q, %v; want recovery", content, err)
	}
}

func TestPreviousBinaryCopyFallsBackWhenHardLinksAreUnavailable(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("current binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkErr := errors.New("hard links are unavailable")
	if err := preservePreviousBinaryWithLink(current, previous, func(string, string) error { return linkErr }); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(previous)
	if err != nil || string(content) != "current binary" {
		t.Fatalf("fallback previous binary = %q, %v", content, err)
	}
	if _, err := os.Stat(previous + ".copying"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("successful fallback left a copy marker: %v", err)
	}
}

func TestInterruptedPreviousCopyRecoveryRemovesOnlyPartialCopy(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("current binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	currentHash, err := hashUpdateFile(current)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous+".copying", []byte(currentHash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := recoverInterruptedBinaryCopy(current, previous)
	if err != nil || !recovered {
		t.Fatalf("interrupted copy recovery = (%t, %v)", recovered, err)
	}
	if _, err := os.Stat(previous); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial previous copy remains: %v", err)
	}
	if _, err := os.Stat(previous + ".copying"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("copy marker remains: %v", err)
	}
}

func TestInterruptedPreviousCopyWithUnexpectedSourcePreservesBothFiles(t *testing.T) {
	directory := t.TempDir()
	current := filepath.Join(directory, "casai")
	previous := current + ".previous"
	if err := os.WriteFile(current, []byte("current binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous, []byte("recovery input"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(previous+".copying", []byte(strings.Repeat("c", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := recoverInterruptedBinaryCopy(current, previous); err == nil {
		t.Fatal("recovery discarded files with an unexpected source identity")
	}
	for _, path := range []string{current, previous, previous + ".copying"} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("recovery removed unexpected input %s: %v", filepath.Base(path), err)
		}
	}
}

func TestParseStagedVersionSelectorRequiresOneTerminatedVersion(t *testing.T) {
	if version, err := parseStagedVersionSelector([]byte("v1.2.3\n")); err != nil || version != "v1.2.3" {
		t.Fatalf("valid selector = (%q, %v)", version, err)
	}
	for _, invalid := range [][]byte{nil, []byte("v1.2.3"), []byte("v1.2.3\n\n"), []byte(" v1.2.3\n"), []byte("v1.2.3\r\n")} {
		if version, err := parseStagedVersionSelector(invalid); err == nil {
			t.Errorf("selector %q accepted as %q", invalid, version)
		}
	}
}

func TestAppendUpdateAuditUsesValidatedFileName(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "audit.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Log: directory}, databaseDir: filepath.Join(directory, "database"), values: map[string]any{"logging": map[string]any{"audit_log": map[string]any{"file": "audit.log"}}}}
	if err := appendUpdateAudit(settings, "info", "update.installed", "1.2.3", "version=1.2.3"); err != nil {
		t.Fatal(err)
	}
	records := readAuditRecordsForTest(t, path)
	if len(records) != 1 || records[0]["event"] != "update.installed" || records[0]["prev"] != strings.Repeat("0", 64) {
		t.Fatalf("audit records = %#v", records)
	}
	details, _ := records[0]["details"].(map[string]any)
	if details["version"] != "1.2.3" {
		t.Fatalf("update audit details = %#v", details)
	}
	settings.values["logging"].(map[string]any)["audit_log"].(map[string]any)["file"] = "../outside.log"
	if err := appendUpdateAudit(settings, "info", "update.installed", "1.2.3", ""); err == nil {
		t.Fatal("appendUpdateAudit accepted a path as an audit filename")
	}
}

func TestAppendUpdateAuditDoesNotDuplicateRecoveredEvent(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "audit.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Log: directory}, databaseDir: filepath.Join(directory, "db"), values: map[string]any{"logging": map[string]any{"audit_log": map[string]any{"file": "audit.log"}}}}
	details := "failure_stage=checksum reason=staged_update_invalid"
	for range 2 {
		if err := appendUpdateAudit(settings, "error", "update.failed", "1.2.3", details); err != nil {
			t.Fatal(err)
		}
	}
	records := readAuditRecordsForTest(t, path)
	if len(records) != 1 || records[0]["event"] != "update.failed" {
		t.Fatalf("recovered update failure audit was not idempotent: %#v", records)
	}
	store, err := database.Open(context.Background(), databaseConfigForSettings(settings, "server"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	var rows int
	if err := store.Read(context.Background(), func(query database.ReadQuerier) error {
		return query.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE action = ? AND target_id = ?", "update.failed", "1.2.3").Scan(&rows)
	}); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("mirrored update audit rows = %d, want 1 after replay", rows)
	}
}
