//go:build windows

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/support"
	"golang.org/x/sys/windows"
)

const updateWindowsServiceName = "casai"

func writeUserUpdateAttempt(directory, version string) error {
	return writeWindowsUserAttempt(directory, version)
}

func consumeUserUpdateAttempt(directory, version string) (bool, error) {
	return consumeWindowsUpdateAttempt(directory, version)
}

func consumeWindowsUpdateAttempt(directory, version string) (bool, error) {
	if !validUpdateVersion(version, "stable") && !validUpdateVersion(version, "beta") && !validUpdateVersion(version, "devel") {
		return false, errors.New("update attempt version is invalid")
	}
	attempt := filepath.Join(directory, version+".attempt")
	consumed := attempt + ".consumed"
	file, err := openUpdateFileNoFollow(attempt, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return false, err
	}
	if info.Size() != int64(len(version)+1) {
		file.Close()
		return false, errors.New("update attempt marker size is invalid")
	}
	content := make([]byte, info.Size())
	_, readErr := file.Read(content)
	closeErr := file.Close()
	if readErr != nil {
		return false, readErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	if string(content) != version+"\n" {
		return false, errors.New("update attempt marker does not match pending version")
	}
	markerOwner, ownerKnown := updateFileOwner(attempt, info)
	currentOwner, currentKnown := currentUpdateUID()
	if !ownerKnown || !currentKnown || !windowsUpdateAttemptOwnerMatches(markerOwner, currentOwner) {
		return false, errors.New("update attempt marker owner does not match the running service identity")
	}
	if err := verifyWindowsUpdateMarkerACL(attempt, currentOwner); err != nil {
		return false, err
	}
	if _, err := os.Lstat(consumed); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	fromPath, err := windows.UTF16PtrFromString(attempt)
	if err != nil {
		return false, err
	}
	toPath, err := windows.UTF16PtrFromString(consumed)
	if err != nil {
		return false, err
	}
	if err := windows.MoveFile(fromPath, toPath); err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrExist) {
			return false, nil
		}
		return false, err
	}
	if err := syncMaintenanceDirectory(directory); err != nil {
		return false, err
	}
	return true, nil
}

func windowsUpdateAttemptOwnerMatches(markerOwner, serviceOwner string) bool {
	return markerOwner != "" && serviceOwner != "" && markerOwner == serviceOwner
}

func writeWindowsUpdateAttempt(directory, version string) error {
	if directory == "" || !validUpdateVersion(version, "stable") && !validUpdateVersion(version, "beta") && !validUpdateVersion(version, "devel") {
		return errors.New("update attempt destination is incomplete")
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	path := filepath.Join(directory, version+".attempt")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(version + "\n")
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr != nil {
		_ = os.Remove(path)
		return writeErr
	}
	if closeErr != nil {
		_ = os.Remove(path)
		return closeErr
	}
	if err := protectWindowsUpdateMarker(path, true); err != nil {
		_ = os.Remove(path)
		return err
	}
	return syncMaintenanceDirectory(directory)
}

func handoffWindowsUpdateAttempt(writeAttempt, startService func() error) error {
	if writeAttempt == nil || startService == nil {
		return errors.New("Windows update handoff callbacks are required")
	}
	if err := writeAttempt(); err != nil {
		return err
	}
	return startService()
}

func handoffWindowsRollbackNotice(writeNotice, restartService func() error) error {
	if writeNotice == nil || restartService == nil {
		return errors.New("Windows rollback handoff callbacks are required")
	}
	if err := writeNotice(); err != nil {
		return err
	}
	return restartService()
}

func controlWindowsUpdateService(ctx context.Context, action string) error {
	if action != "stop" && action != "start" {
		return errors.New("unsupported Windows service update action")
	}
	serviceContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	command := exec.CommandContext(serviceContext, "sc.exe", action, updateWindowsServiceName)
	output, err := command.CombinedOutput()
	if err != nil {
		if action == "stop" {
			query := exec.CommandContext(serviceContext, "sc.exe", "query", updateWindowsServiceName)
			state, queryErr := query.CombinedOutput()
			if queryErr == nil && strings.Contains(string(state), "STOPPED") {
				return nil
			}
		}
		return fmt.Errorf("Windows service %s failed: %s: %w", action, strings.TrimSpace(string(output)), err)
	}
	if action == "start" {
		return nil
	}
	wanted := "STOPPED"
	for serviceContext.Err() == nil {
		query := exec.CommandContext(serviceContext, "sc.exe", "query", updateWindowsServiceName)
		state, queryErr := query.CombinedOutput()
		if queryErr == nil && strings.Contains(string(state), wanted) {
			return nil
		}
		select {
		case <-serviceContext.Done():
			return serviceContext.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("Windows service did not reach %s state: %w", wanted, serviceContext.Err())
}

func waitWindowsUpdateReady(ctx context.Context, directory, version string) error {
	deadline, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	path := filepath.Join(directory, version+".ready")
	for {
		if file, err := openUpdateFileNoFollow(path, os.O_RDONLY); err == nil {
			info, statErr := file.Stat()
			if statErr == nil && info.Size() > 0 && info.Size() <= 64 {
				owner, ownerKnown := updateFileOwner(path, info)
				current, currentKnown := currentUpdateUID()
				content := make([]byte, info.Size())
				_, readErr := file.Read(content)
				_ = file.Close()
				if readErr == nil && ownerKnown && currentKnown && owner == current && strings.TrimSpace(string(content)) == version {
					return nil
				}
			} else {
				_ = file.Close()
			}
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("updated service did not become ready: %w", deadline.Err())
		case <-ticker.C:
		}
	}
}

func recoverWindowsServiceAttempt(settings serverSettings) (*updateBootState, error) {
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return nil, err
	}
	updateDir := filepath.Join(settings.directories.Data, "update")
	updateInfo, updateErr := os.Lstat(updateDir)
	if errors.Is(updateErr, os.ErrNotExist) {
		return nil, nil
	}
	if updateErr != nil {
		return nil, updateErr
	}
	if updateInfo.Mode()&os.ModeSymlink != 0 || !updateInfo.IsDir() {
		return nil, errors.New("Windows update staging path is not a real directory")
	}
	if notice, noticePath, noticeErr := readFirstWindowsRollbackNotice(updateDir); noticeErr == nil {
		state := &updateBootState{rolledBack: &notice, directory: updateDir, failureNoticePath: noticePath}
		if notice.FailureStage == "rollback" || notice.Reason == "restore_failed" {
			notifyUpdateFailure(state, settings)
			return nil, errors.New("Windows update rollback failed; recovery inputs were preserved")
		}
		return state, nil
	} else if !errors.Is(noticeErr, os.ErrNotExist) {
		return nil, noticeErr
	}
	pendingPath := executable + ".update-pending.json"
	previousPath := executable + ".previous"
	if _, markerErr := os.Lstat(previousPath + ".copying"); markerErr == nil {
		if settings.serverScope == "system" {
			return nil, nil
		}
		if _, pendingErr := os.Lstat(pendingPath); pendingErr == nil {
			return nil, errors.New("previous binary copy marker exists while an update is pending")
		} else if !errors.Is(pendingErr, os.ErrNotExist) {
			return nil, pendingErr
		}
		if _, err := recoverInterruptedBinaryCopy(executable, previousPath); err != nil {
			return nil, err
		}
	} else if !errors.Is(markerErr, os.ErrNotExist) {
		return nil, markerErr
	}
	pending, err := readWindowsPendingRecord(pendingPath)
	if errors.Is(err, os.ErrNotExist) {
		if settings.serverScope == "system" {
			notice, noticeErr := readWindowsInstalledNotice(filepath.Join(updateDir, "update_installed.notice"), true)
			if noticeErr == nil {
				currentHash, hashErr := hashUpdateFile(executable)
				if hashErr != nil || notice.InstallPath != executable || !pendingAttemptMatches(notice, support.Version, currentHash) {
					return nil, errors.Join(errors.New("Windows installed update notice does not match the running binary"), hashErr)
				}
				if previousHash, previousErr := hashUpdateFile(previousPath); previousErr == nil {
					if notice.PreviousSHA256 == "" || previousHash != notice.PreviousSHA256 {
						return nil, errors.New("Windows previous binary does not match installed update evidence")
					}
				} else if !errors.Is(previousErr, os.ErrNotExist) {
					return nil, previousErr
				}
				return &updateBootState{installed: &notice, directory: updateDir}, nil
			}
			if !errors.Is(noticeErr, os.ErrNotExist) {
				return nil, noticeErr
			}
		}
		if settings.serverScope != "system" {
			if previousHash, previousErr := hashUpdateFile(previousPath); previousErr == nil {
				currentHash, currentErr := hashUpdateFile(executable)
				notice, noticeErr := readWindowsPendingRecord(filepath.Join(updateDir, "update_installed.notice"))
				if currentErr != nil || noticeErr != nil || notice.InstallPath != executable || !pendingUpdateNoticeMatches(notice, notice, support.Version, currentHash) {
					return nil, errors.Join(errors.New("orphan Windows previous binary lacks matching installed update evidence"), currentErr, noticeErr)
				}
				if previousHash != notice.PreviousSHA256 {
					return nil, errors.New("orphan Windows previous binary does not match installed update record")
				}
				if removeErr := os.Remove(previousPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					return nil, removeErr
				}
				if syncErr := syncMaintenanceDirectory(filepath.Dir(executable)); syncErr != nil {
					return nil, syncErr
				}
			}
		}
		return nil, nil
	}
	if err != nil {
		var decodeErr pendingRecordDecodeError
		if errors.As(err, &decodeErr) {
			if settings.serverScope != "system" {
				return recoverMalformedWindowsUserPending(settings, executable, pendingPath, previousPath, updateDir, decodeErr)
			}
			return preserveUntrustedWindowsSystemPending(settings, executable, updateDir, "pending_record", decodeErr.Error(), "unknown", support.Version, err)
		}
		if settings.serverScope != "system" {
			return preserveUntrustedWindowsUserPending(settings, executable, updateDir, err)
		}
		return preserveUntrustedWindowsSystemPending(settings, executable, updateDir, "pending_record", "pending_record_untrusted", "unknown", support.Version, err)
	}
	if pending.InstallPath != executable {
		if settings.serverScope != "system" {
			return preserveUntrustedWindowsUserPending(settings, executable, updateDir, errors.New("Windows update pending install path does not match the running executable"))
		}
		return preserveUntrustedWindowsSystemPending(settings, executable, updateDir, "pending_record", "pending_record_untrusted", pending.PreviousVersion, pending.AttemptedVersion, errors.New("Windows update pending install path does not match the running executable"))
	}
	if pending.FailureStage == "rollback" || pending.Reason == "restore_failed" {
		state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}
		if _, markerErr := os.Lstat(state.failureNoticePath); errors.Is(markerErr, os.ErrNotExist) {
			if err := writeWindowsRollbackNoticeFor(updateDir, pending, true); err != nil {
				return nil, err
			}
		} else if markerErr != nil {
			return nil, markerErr
		}
		return state, errors.New("Windows update rollback failure requires manual recovery")
	}
	if pending.Attempt == "" || pending.Attempt != pending.AttemptedVersion {
		decodeErr := pendingRecordDecodeError{err: errors.New("Windows update attempt identity does not match the journal")}
		if settings.serverScope != "system" {
			return recoverMalformedWindowsUserPending(settings, executable, pendingPath, previousPath, updateDir, decodeErr)
		}
		return preserveUntrustedWindowsSystemPending(settings, executable, updateDir, "pending_record", decodeErr.Error(), "unknown", support.Version, decodeErr)
	}
	currentHash, err := hashUpdateFile(executable)
	if err != nil {
		return nil, fmt.Errorf("verify current Windows update binary: %w", err)
	}
	identityMismatch := verifyPendingCurrentBinary(pending, currentHash) != nil
	if pendingUpdateIsUnapplied(pending, support.Version, currentHash) {
		if settings.serverScope == "system" {
			if _, previousErr := os.Lstat(previousPath); errors.Is(previousErr, os.ErrNotExist) {
				if pending.FailureStage == "" || pending.Reason == "" {
					return nil, errors.New("restored Windows service update has no durable rollback stage")
				}
				details := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=" + pending.FailureStage + " reason=" + pending.Reason
				if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, details); err != nil {
					return nil, err
				}
				if err := writeWindowsRollbackNoticeFor(updateDir, pending, true); err != nil {
					return nil, err
				}
				return &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}, nil
			} else if previousErr != nil {
				return nil, previousErr
			}
			return nil, nil
		}
		if _, previousErr := os.Lstat(previousPath); errors.Is(previousErr, os.ErrNotExist) {
			if pending.FailureStage == "" || pending.Reason == "" {
				return nil, errors.New("restored Windows update has no durable rollback stage")
			}
			details := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=" + pending.FailureStage + " reason=" + pending.Reason
			if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, details); err != nil {
				return nil, err
			}
			if err := writeWindowsRollbackNoticeFor(updateDir, pending, false); err != nil {
				return nil, err
			}
			if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
				return nil, err
			}
			for _, path := range []string{filepath.Join(updateDir, pending.AttemptedVersion+".ready"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")} {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
			}
			if err := syncMaintenanceDirectory(updateDir); err != nil {
				return nil, err
			}
			return &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}, nil
		} else if previousErr != nil {
			return nil, previousErr
		}
		previousHash, hashErr := hashUpdateFile(previousPath)
		if hashErr != nil || pending.PreviousSHA256 != "" && previousHash != pending.PreviousSHA256 {
			return nil, errors.Join(errors.New("unapplied Windows previous binary does not match the update journal"), hashErr)
		}
		if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
			return nil, err
		}
		if err := os.Remove(executable + ".previous"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
			return nil, err
		}
		return nil, nil
	}
	current := strings.TrimPrefix(strings.TrimPrefix(support.Version, "v"), "V")
	attempted := strings.TrimPrefix(strings.TrimPrefix(pending.AttemptedVersion, "v"), "V")
	if attempted != current {
		identityMismatch = true
	}
	if attempted == current && pendingAttemptMatches(pending, support.Version, currentHash) {
		if os.Getenv(updateAttemptEnvironment) == pending.Attempt {
			serviceUID, _ := currentUpdateUID()
			return &updateBootState{version: pending.Attempt, directory: updateDir, serviceUID: serviceUID, expectedSHA256: pending.AttemptedSHA256}, nil
		}
		consumed, consumeErr := consumeWindowsUpdateAttempt(updateDir, pending.Attempt)
		if consumeErr != nil {
			return nil, consumeErr
		}
		if consumed {
			serviceUID, _ := currentUpdateUID()
			return &updateBootState{version: pending.Attempt, directory: updateDir, serviceUID: serviceUID, expectedSHA256: pending.AttemptedSHA256}, nil
		}
	}
	if settings.serverScope == "system" {
		if identityMismatch {
			return preserveUntrustedWindowsSystemPending(settings, executable, updateDir, "checksum", "candidate_identity_mismatch", pending.PreviousVersion, pending.AttemptedVersion, errors.New("Windows update journal does not match the running binary"))
		}
		if notice, noticeErr := readWindowsInstalledNotice(filepath.Join(updateDir, "update_installed.notice"), true); noticeErr == nil {
			if !pendingUpdateNoticeMatches(pending, notice, support.Version, currentHash) {
				return nil, errors.New("Windows installed update notice does not match the pending journal")
			}
			return &updateBootState{installed: &notice, directory: updateDir}, nil
		} else if !errors.Is(noticeErr, os.ErrNotExist) {
			return nil, noticeErr
		}
		return nil, nil
	}
	currentUID, known := currentUpdateUID()
	if !known {
		return nil, errors.New("cannot determine per-user update owner")
	}
	pendingInfo, err := os.Lstat(pendingPath)
	if err != nil {
		return nil, err
	}
	pendingOwner, pendingOwnerKnown := updateFileOwner(pendingPath, pendingInfo)
	if !pendingOwnerKnown || pendingOwner != currentUID {
		return nil, errors.New("per-user update pending record has an unexpected owner")
	}
	readyPath := filepath.Join(updateDir, pending.AttemptedVersion+".ready")
	if markerReady(readyPath, pending.AttemptedVersion, currentUID) && sameUpdateVersion(support.Version, pending.AttemptedVersion) && (pending.AttemptedSHA256 == "" || currentHash == pending.AttemptedSHA256) {
		if err := checkUpdateAudit(settings); err != nil {
			return nil, err
		}
		if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
			return nil, err
		}
		if err := writeWindowsInstalledNotice(updateDir, pending, false); err != nil {
			return nil, err
		}
		if err := finalizeInstalledUpdateFiles(pendingPath, executable+".previous", readyPath, os.Remove, syncMaintenanceDirectory); err != nil {
			return nil, err
		}
		for _, path := range []string{filepath.Join(updateDir, pending.AttemptedVersion+".attempt"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		if err := syncMaintenanceDirectory(updateDir); err != nil {
			return nil, err
		}
		return &updateBootState{installed: &pending, directory: updateDir}, nil
	}
	consumedPath := filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")
	if _, err := os.Lstat(consumedPath); errors.Is(err, os.ErrNotExist) && !identityMismatch {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if err := checkUpdateAudit(settings); err != nil {
		return nil, err
	}
	failureStage, reason := "readiness", "candidate_not_ready"
	if identityMismatch {
		failureStage, reason = "checksum", "candidate_identity_mismatch"
	}
	failureDetails := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=" + failureStage + " reason=" + reason
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, failureDetails); err != nil {
		return nil, err
	}
	if err := requireOwnedRegular(executable+".previous", currentUID); err != nil {
		return preserveWindowsUserRollbackFailure(settings, pendingPath, updateDir, pending, err)
	}
	pending, restoreErr := restoreUpdateWithDurableIntent(
		pendingPath,
		pending,
		failureStage,
		reason,
		writePendingRecord,
		func(record updatePendingRecord) error { return rollbackPendingUpdateBinary(executable, record) },
	)
	if restoreErr != nil {
		var intentErr updateRollbackIntentWriteError
		if errors.As(restoreErr, &intentErr) {
			return nil, restoreErr
		}
		err := restoreErr
		return preserveWindowsUserRollbackFailure(settings, pendingPath, updateDir, pending, err)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, failureDetails); err != nil {
		return nil, err
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, pending, false); err != nil {
		return nil, err
	}
	if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, path := range []string{readyPath, consumedPath, filepath.Join(updateDir, pending.AttemptedVersion+".attempt")} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
		return nil, err
	}
	if err := syncMaintenanceDirectory(updateDir); err != nil {
		return nil, err
	}
	return &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}, nil
}

func preserveWindowsUserRollbackFailure(settings serverSettings, pendingPath, updateDir string, pending updatePendingRecord, cause error) (*updateBootState, error) {
	pending.FailureStage = "rollback"
	pending.Reason = "restore_failed"
	details := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=rollback reason=restore_failed"
	if err := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(pendingPath, pending); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, pending, false); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}
	notifyUpdateFailure(state, settings)
	return nil, fmt.Errorf("Windows per-user update rollback failed; recovery inputs were preserved: %w", cause)
}

func readWindowsPendingRecord(path string) (updatePendingRecord, error) {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return updatePendingRecord{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return updatePendingRecord{}, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 4096 {
		return updatePendingRecord{}, errors.New("Windows update pending record is invalid")
	}
	var record updatePendingRecord
	decoder := json.NewDecoder(io.LimitReader(file, 4096))
	if err := decoder.Decode(&record); err != nil {
		return updatePendingRecord{}, pendingRecordDecodeError{err: err}
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("Windows update pending record contains trailing JSON")
		}
		return updatePendingRecord{}, pendingRecordDecodeError{err: err}
	}
	if record.AttemptedVersion == "" || record.InstallPath == "" {
		return updatePendingRecord{}, pendingRecordDecodeError{err: errors.New("Windows update pending record is incomplete")}
	}
	if !validUpdateVersion(record.AttemptedVersion, "devel") || !validUpdateVersion(record.PreviousVersion, "devel") {
		return updatePendingRecord{}, pendingRecordDecodeError{err: errors.New("Windows update pending record version is invalid")}
	}
	return record, nil
}

func recoverMalformedWindowsUserPending(settings serverSettings, executable, pendingPath, previousPath, updateDir string, parseErr pendingRecordDecodeError) (*updateBootState, error) {
	currentUID, known := currentUpdateUID()
	if !known {
		return nil, errors.New("cannot determine per-user update owner")
	}
	pending := updatePendingRecord{
		PreviousVersion:  "unknown",
		AttemptedVersion: support.Version,
		InstallPath:      executable,
		FailureStage:     "pending_record",
		Reason:           parseErr.Error(),
	}
	details := "previous_version=unknown attempted_version=" + support.Version + " failure_stage=pending_record reason=" + pending.Reason
	if err := checkUpdateAudit(settings); err != nil {
		return nil, err
	}
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", support.Version, details); err != nil {
		return nil, err
	}
	if err := requireOwnedRegular(previousPath, currentUID); err != nil {
		return preserveWindowsMalformedPendingFailure(settings, pendingPath, updateDir, pending, err)
	}
	if err := rollbackPendingUpdateBinary(executable, pending); err != nil {
		return preserveWindowsMalformedPendingFailure(settings, pendingPath, updateDir, pending, err)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", support.Version, details); err != nil {
		return nil, err
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, pending, false); err != nil {
		return nil, err
	}
	if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, path := range []string{filepath.Join(updateDir, support.Version+".ready"), filepath.Join(updateDir, support.Version+".attempt"), filepath.Join(updateDir, support.Version+".attempt.consumed")} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
		return nil, err
	}
	if err := syncMaintenanceDirectory(updateDir); err != nil {
		return nil, err
	}
	state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, support.Version+".rolled_back")}
	return state, errors.New("malformed Windows update journal was rolled back")
}

func preserveWindowsMalformedPendingFailure(settings serverSettings, pendingPath, updateDir string, parseNotice updatePendingRecord, cause error) (*updateBootState, error) {
	recovery := parseNotice
	recovery.FailureStage = "rollback"
	recovery.Reason = "restore_failed"
	details := "previous_version=unknown attempted_version=" + parseNotice.AttemptedVersion + " failure_stage=rollback reason=restore_failed"
	if err := appendUpdateAudit(settings, "error", "update.rollback_failed", parseNotice.AttemptedVersion, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(pendingPath, recovery); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, parseNotice, false); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &parseNotice, directory: updateDir, failureNoticePath: filepath.Join(updateDir, parseNotice.AttemptedVersion+".rolled_back")}
	return state, errors.Join(cause, errors.New("malformed Windows update journal rollback failed; recovery inputs were preserved"))
}

func preserveUntrustedWindowsUserPending(settings serverSettings, executable, updateDir string, cause error) (*updateBootState, error) {
	notice := updatePendingRecord{
		PreviousVersion:  "unknown",
		AttemptedVersion: support.Version,
		InstallPath:      executable,
		FailureStage:     "pending_record",
		Reason:           "pending_record_untrusted",
	}
	details := "previous_version=unknown attempted_version=" + support.Version + " failure_stage=pending_record reason=pending_record_untrusted"
	if err := checkUpdateAudit(settings); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := appendUpdateAudit(settings, "error", "update.failed", support.Version, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, notice, false); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &notice, directory: updateDir, failureNoticePath: filepath.Join(updateDir, support.Version+".rolled_back")}
	return state, fmt.Errorf("Windows update pending record is unsafe; recovery inputs were preserved: %w", cause)
}

func preserveUntrustedWindowsSystemPending(settings serverSettings, executable, updateDir, stage, reason, previousVersion, attemptedVersion string, cause error) (*updateBootState, error) {
	if previousVersion == "" {
		previousVersion = "unknown"
	}
	if attemptedVersion == "" {
		attemptedVersion = support.Version
	}
	notice := updatePendingRecord{
		PreviousVersion:  previousVersion,
		AttemptedVersion: attemptedVersion,
		InstallPath:      executable,
		FailureStage:     stage,
		Reason:           reason,
	}
	details := "previous_version=" + previousVersion + " attempted_version=" + attemptedVersion + " failure_stage=" + stage + " reason=" + reason
	if err := appendUpdateAudit(settings, "error", "update.failed", attemptedVersion, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, notice, true); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &notice, directory: updateDir, failureNoticePath: filepath.Join(updateDir, attemptedVersion+".rolled_back")}
	return state, fmt.Errorf("Windows service update journal is unsafe or mismatched; recovery inputs were preserved: %w", cause)
}

func finishWindowsServiceUpdate(ctx context.Context, settings serverSettings, executable, updateDir string, pending updatePendingRecord) error {
	readyErr := waitWindowsUpdateReady(ctx, updateDir, pending.AttemptedVersion)
	if readyErr == nil {
		readyErr = verifyPendingUpdateBinary(executable, pending)
	}
	if readyErr == nil {
		if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
			return err
		}
		previousPath := executable + ".previous"
		previousHash, previousErr := hashUpdateFile(previousPath)
		if previousErr != nil || pending.PreviousSHA256 != "" && previousHash != pending.PreviousSHA256 {
			return errors.Join(errors.New("Windows previous binary does not match the pending journal"), previousErr)
		}
		if err := writeWindowsInstalledNotice(updateDir, pending, true); err != nil {
			return err
		}
		if err := finalizeInstalledUpdateFiles(executable+".update-pending.json", previousPath, filepath.Join(updateDir, pending.AttemptedVersion+".ready"), os.Remove, syncMaintenanceDirectory); err != nil {
			return err
		}
		for _, path := range []string{
			filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
			filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
		} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := syncMaintenanceDirectory(updateDir); err != nil {
			return err
		}
		notifyUpdateInstalled(&updateBootState{installed: &pending, directory: updateDir}, settings)
		return nil
	}
	if err := controlWindowsUpdateService(ctx, "stop"); err != nil {
		return err
	}
	pending.FailureStage = "readiness"
	pending.Reason = "candidate_not_ready"
	if readyErr != nil {
		pending.Reason = "candidate_identity_mismatch"
	}
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); err != nil {
		return err
	}
	pending, restoreErr := restoreUpdateWithDurableIntent(
		executable+".update-pending.json",
		pending,
		pending.FailureStage,
		pending.Reason,
		writePendingRecord,
		func(record updatePendingRecord) error { return rollbackPendingUpdateBinary(executable, record) },
	)
	if restoreErr != nil {
		err := restoreErr
		var intentErr updateRollbackIntentWriteError
		if errors.As(err, &intentErr) {
			return err
		}
		pending.FailureStage = "rollback"
		pending.Reason = "restore_failed"
		if auditErr := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); auditErr != nil {
			return errors.Join(err, auditErr)
		}
		if recordErr := writePendingRecord(executable+".update-pending.json", pending); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		if handoffErr := handoffWindowsRollbackNotice(
			func() error { return writeWindowsRollbackNotice(updateDir, pending) },
			func() error { return controlWindowsUpdateService(ctx, "start") },
		); handoffErr != nil {
			return errors.Join(err, handoffErr)
		}
		return fmt.Errorf("Windows update rollback failed; recovery inputs were preserved: %w", err)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); err != nil {
		return err
	}
	return handoffWindowsRollbackNotice(
		func() error { return writeWindowsRollbackNotice(updateDir, pending) },
		func() error {
			for _, path := range []string{
				executable + ".update-pending.json",
				filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
				filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
				filepath.Join(updateDir, pending.AttemptedVersion+".ready"),
			} {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
				return err
			}
			if err := syncMaintenanceDirectory(updateDir); err != nil {
				return err
			}
			if err := controlWindowsUpdateService(ctx, "start"); err != nil {
				return err
			}
			return syncMaintenanceDirectory(updateDir)
		},
	)
}

func writeWindowsRollbackNotice(directory string, pending updatePendingRecord) error {
	return writeWindowsRollbackNoticeFor(directory, pending, true)
}

func writeWindowsRollbackNoticeFor(directory string, pending updatePendingRecord, service bool) error {
	path := filepath.Join(directory, pending.AttemptedVersion+".rolled_back")
	file, err := os.CreateTemp(directory, ".casai-rollback-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	data, err := json.Marshal(pending)
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := protectWindowsUpdateMarker(temporary, service); err != nil {
		return err
	}
	fromPath, err := windows.UTF16PtrFromString(temporary)
	if err != nil {
		return err
	}
	toPath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.MoveFile(fromPath, toPath); err != nil {
		return err
	}
	return syncMaintenanceDirectory(directory)
}

func readWindowsRollbackNotice(path string) (updatePendingRecord, error) {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return updatePendingRecord{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return updatePendingRecord{}, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 4096 {
		return updatePendingRecord{}, errors.New("Windows rollback notice is invalid")
	}
	owner, ownerKnown := updateFileOwner(path, info)
	current, currentKnown := currentUpdateUID()
	if !ownerKnown || !currentKnown || owner != current {
		return updatePendingRecord{}, errors.New("Windows rollback notice owner is invalid")
	}
	if err := verifyWindowsUpdateMarkerACL(path, current); err != nil {
		return updatePendingRecord{}, err
	}
	var record updatePendingRecord
	if err := json.NewDecoder(io.LimitReader(file, 4096)).Decode(&record); err != nil {
		return updatePendingRecord{}, err
	}
	if record.AttemptedVersion == "" || record.PreviousVersion == "" || record.FailureStage == "" || record.Reason == "" {
		return updatePendingRecord{}, errors.New("Windows rollback notice is incomplete")
	}
	return record, nil
}

func applyWindowsManualUpdate(ctx context.Context, settings serverSettings, version, updateDir string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	if settings.serverScope == "system" {
		if !platform.IsPrivileged() {
			return errors.New("Windows service update requires an elevated prompt")
		}
	}
	if err := applyStagedUpdate(settings, executable, updateDir, executable+".previous"); err != nil {
		return err
	}
	return nil
}

func readFirstWindowsRollbackNotice(directory string) (updatePendingRecord, string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return updatePendingRecord{}, "", err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".rolled_back") {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		record, readErr := readWindowsRollbackNotice(path)
		if readErr != nil {
			return updatePendingRecord{}, "", readErr
		}
		return record, path, nil
	}
	return updatePendingRecord{}, "", os.ErrNotExist
}

func windowsServiceInstalled(ctx context.Context) bool {
	command := exec.CommandContext(ctx, "sc.exe", "qc", updateWindowsServiceName)
	return command.Run() == nil
}

func windowsCurrentUIDString() string {
	uid, _ := currentUpdateUID()
	return uid
}
