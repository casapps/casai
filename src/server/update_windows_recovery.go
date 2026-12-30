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
	if info.Size() == 0 || info.Size() > 64 {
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
	if strings.TrimSpace(string(content)) != version {
		return false, errors.New("update attempt marker does not match pending version")
	}
	markerOwner, ownerKnown := updateFileOwner(attempt, info)
	currentOwner, currentKnown := currentUpdateUID()
	if !ownerKnown || !currentKnown || markerOwner != currentOwner {
		return false, errors.New("update attempt marker owner does not match the running service identity")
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
	return true, nil
}

func writeWindowsUpdateAttempt(directory, version string) error {
	if directory == "" || version == "" {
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
	if err := setWindowsUpdateOwner(path, true); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func controlWindowsUpdateService(ctx context.Context, action string) error {
	if action != "stop" && action != "start" {
		return errors.New("unsupported Windows service update action")
	}
	command := exec.CommandContext(ctx, "sc.exe", action, updateWindowsServiceName)
	output, err := command.CombinedOutput()
	if err != nil {
		if action == "stop" {
			query := exec.CommandContext(ctx, "sc.exe", "query", updateWindowsServiceName)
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
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		query := exec.CommandContext(ctx, "sc.exe", "query", updateWindowsServiceName)
		state, queryErr := query.CombinedOutput()
		if queryErr == nil && strings.Contains(string(state), wanted) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return fmt.Errorf("Windows service did not reach %s state", wanted)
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
	pending, err := readWindowsPendingRecord(pendingPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if pending.FailureStage == "rollback" || pending.Reason == "restore_failed" {
		return nil, errors.New("Windows update rollback failure requires manual recovery")
	}
	if pending.Attempt == "" || pending.Attempt != pending.AttemptedVersion {
		return nil, nil
	}
	current := strings.TrimPrefix(strings.TrimPrefix(support.Version, "v"), "V")
	attempted := strings.TrimPrefix(strings.TrimPrefix(pending.AttemptedVersion, "v"), "V")
	if attempted == current {
		if os.Getenv(updateAttemptEnvironment) == pending.Attempt {
			serviceUID, _ := currentUpdateUID()
			return &updateBootState{version: pending.Attempt, directory: updateDir, serviceUID: serviceUID}, nil
		}
		consumed, consumeErr := consumeWindowsUpdateAttempt(updateDir, pending.Attempt)
		if consumeErr != nil {
			return nil, consumeErr
		}
		if consumed {
			serviceUID, _ := currentUpdateUID()
			return &updateBootState{version: pending.Attempt, directory: updateDir, serviceUID: serviceUID}, nil
		}
	}
	if settings.serverScope == "system" {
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
	if markerReady(readyPath, pending.AttemptedVersion, currentUID) {
		if err := checkUpdateAudit(settings); err != nil {
			return nil, err
		}
		if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
			return nil, err
		}
		for _, path := range []string{readyPath, pendingPath, executable + ".previous", filepath.Join(updateDir, pending.AttemptedVersion+".attempt"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		return &updateBootState{installed: &pending, directory: updateDir}, nil
	}
	consumedPath := filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")
	if _, err := os.Lstat(consumedPath); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if err := checkUpdateAudit(settings); err != nil {
		return nil, err
	}
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=readiness reason=candidate_not_ready"); err != nil {
		return nil, err
	}
	if err := requireOwnedRegular(executable+".previous", currentUID); err != nil {
		return nil, err
	}
	if err := rollbackUpdate(executable, executable+".previous"); err != nil {
		pending.FailureStage, pending.Reason = "rollback", "restore_failed"
		if auditErr := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=rollback reason=restore_failed"); auditErr != nil {
			return nil, errors.Join(err, auditErr)
		}
		if recordErr := writePendingRecord(pendingPath, pending); recordErr != nil {
			return nil, errors.Join(err, recordErr)
		}
		if noticeErr := writeWindowsRollbackNoticeFor(updateDir, pending, false); noticeErr != nil {
			return nil, errors.Join(err, noticeErr)
		}
		state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}
		notifyUpdateFailure(state, settings)
		return nil, fmt.Errorf("Windows per-user update rollback failed; recovery inputs were preserved: %w", err)
	}
	pending.FailureStage, pending.Reason = "readiness", "candidate_not_ready"
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=readiness reason=candidate_not_ready"); err != nil {
		return nil, err
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, pending, false); err != nil {
		return nil, err
	}
	if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, path := range []string{readyPath, consumedPath, filepath.Join(updateDir, pending.AttemptedVersion+".attempt")} {
		_ = os.Remove(path)
	}
	return &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}, nil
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
	if err := json.NewDecoder(io.LimitReader(file, 4096)).Decode(&record); err != nil {
		return updatePendingRecord{}, err
	}
	if record.AttemptedVersion == "" || record.InstallPath == "" {
		return updatePendingRecord{}, errors.New("Windows update pending record is incomplete")
	}
	return record, nil
}

func finishWindowsServiceUpdate(ctx context.Context, settings serverSettings, executable, updateDir string, pending updatePendingRecord) error {
	if err := waitWindowsUpdateReady(ctx, updateDir, pending.AttemptedVersion); err == nil {
		if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
			return err
		}
		for _, path := range []string{
			executable + ".update-pending.json",
			executable + ".previous",
			filepath.Join(updateDir, pending.AttemptedVersion+".ready"),
			filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
			filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
		} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	if err := controlWindowsUpdateService(ctx, "stop"); err != nil {
		return err
	}
	pending.FailureStage = "readiness"
	pending.Reason = "candidate_not_ready"
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); err != nil {
		return err
	}
	if err := rollbackUpdate(executable, executable+".previous"); err != nil {
		pending.FailureStage = "rollback"
		pending.Reason = "restore_failed"
		if auditErr := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); auditErr != nil {
			return errors.Join(err, auditErr)
		}
		if recordErr := writePendingRecord(executable+".update-pending.json", pending); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		if noticeErr := writeWindowsRollbackNotice(updateDir, pending); noticeErr != nil {
			return errors.Join(err, noticeErr)
		}
		state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}
		notifyUpdateFailure(state, settings)
		return fmt.Errorf("Windows update rollback failed; recovery inputs were preserved: %w", err)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); err != nil {
		return err
	}
	if err := writeWindowsRollbackNotice(updateDir, pending); err != nil {
		return err
	}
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
	if err := controlWindowsUpdateService(ctx, "start"); err != nil {
		return err
	}
	return nil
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
	if err := setWindowsUpdateOwner(temporary, service); err != nil {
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
	return windows.MoveFile(fromPath, toPath)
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
