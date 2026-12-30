package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/logrotation"
	"github.com/casapps/casai/src/server/scheduler"
	"github.com/casapps/casai/src/support"
)

const updateAttemptEnvironment = "CASAI_UPDATE_ATTEMPT"

type updatePendingRecord struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
	Attempt          string `json:"attempt,omitempty"`
	FailureStage     string `json:"failure_stage,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type updateBootState struct {
	version           string
	directory         string
	serviceUID        string
	ready             atomic.Bool
	rolledBack        *updatePendingRecord
	installed         *updatePendingRecord
	failureNoticePath string
}

func recoverStagedUpdate(settings serverSettings, startedElevated bool) (*updateBootState, error) {
	if runtime.GOOS == "windows" {
		return recoverWindowsServiceAttempt(settings)
	}
	if !startedElevated {
		return nil, nil
	}
	executable, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve installed executable: %w", err)
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return nil, err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return nil, err
	}
	updateDir := filepath.Join(settings.directories.Data, "update")
	if info, err := os.Lstat(updateDir); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return nil, errors.New("update staging directory is not a real directory")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	pendingPath := executable + ".update-pending.json"
	previousPath := executable + ".previous"
	stagePath := filepath.Join(updateDir, "casai.new")
	_, pendingErr := os.Lstat(pendingPath)
	_, stageErr := os.Lstat(stagePath)
	rollbackNoticePath := filepath.Join(updateDir, "update_failed.notice")
	installedNoticePath := filepath.Join(updateDir, "update_installed.notice")
	_, noticeErr := os.Lstat(rollbackNoticePath)
	_, installedNoticeErr := os.Lstat(installedNoticePath)
	if errors.Is(pendingErr, os.ErrNotExist) && errors.Is(stageErr, os.ErrNotExist) && errors.Is(noticeErr, os.ErrNotExist) && errors.Is(installedNoticeErr, os.ErrNotExist) {
		return nil, nil
	}
	var installed *updatePendingRecord
	if err := checkUpdateAudit(settings); err != nil {
		return nil, fmt.Errorf("update audit prerequisite: %w", err)
	}
	if pendingErr != nil && !errors.Is(pendingErr, os.ErrNotExist) {
		return nil, pendingErr
	}
	if stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
		return nil, stageErr
	}
	if pendingErr == nil {
		pending, err := readPendingRecord(pendingPath)
		if err != nil {
			return nil, fmt.Errorf("read update pending record: %w", err)
		}
		attempt := os.Getenv(updateAttemptEnvironment)
		if attempt == pending.AttemptedVersion && attempt != "" {
			serviceUID, err := expectedUpdateUID(settings)
			if err != nil {
				return nil, err
			}
			return &updateBootState{version: attempt, directory: updateDir, serviceUID: serviceUID}, nil
		}
		readyPath := filepath.Join(updateDir, pending.AttemptedVersion+".ready")
		serviceUID, uidErr := expectedUpdateUID(settings)
		if uidErr != nil {
			return nil, uidErr
		}
		if markerReady(readyPath, pending.AttemptedVersion, serviceUID) {
			if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
				return nil, err
			}
			pendingNotice := pending
			if err := writePendingRecord(filepath.Join(updateDir, "update_installed.notice"), pendingNotice); err != nil {
				return nil, err
			}
			installed = &pendingNotice
			if err := os.Remove(readyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err := os.Remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		} else {
			if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=replace reason=candidate_not_ready"); err != nil {
				return nil, err
			}
			if err := requireOwnedRegular(previousPath, currentUIDOrZero()); err != nil {
				return nil, err
			}
			if err := rollbackUpdate(executable, previousPath); err != nil {
				_ = appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=replace reason=restore_failed")
				return nil, err
			}
			if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=replace reason=candidate_not_ready"); err != nil {
				return nil, err
			}
			pending.FailureStage, pending.Reason = "replace", "candidate_not_ready"
			_ = writePendingRecord(rollbackNoticePath, pending)
			if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			_ = os.Remove(filepath.Join(updateDir, pending.AttemptedVersion+".ready"))
			if err := executeUpdatedBinary(executable, os.Args, os.Environ()); err != nil {
				return nil, err
			}
		}
	}
	if errors.Is(stageErr, os.ErrNotExist) {
		if noticeErr == nil {
			notice, err := readPendingRecord(rollbackNoticePath)
			if err != nil {
				return nil, err
			}
			return &updateBootState{rolledBack: &notice, directory: updateDir}, nil
		}
		if installed != nil {
			return &updateBootState{installed: installed, directory: updateDir}, nil
		}
		if installedNoticeErr == nil {
			notice, err := readPendingRecord(installedNoticePath)
			if err == nil {
				return &updateBootState{installed: &notice, directory: updateDir}, nil
			}
			return nil, err
		}
		return nil, nil
	}
	if stageErr != nil {
		return nil, stageErr
	}
	if err := applyStagedUpdate(settings, executable, updateDir, previousPath); err != nil {
		version := readStagedVersion(filepath.Join(updateDir, "casai.new.version"))
		if !validUpdateVersion(version, stringValueAtPath(settings.values, "update.branch", "stable")) {
			version = "unknown"
		}
		_ = os.Remove(stagePath)
		_ = os.Remove(stagePath + ".sha256")
		_ = os.Remove(stagePath + ".version")
		_ = appendUpdateAudit(settings, "error", "update.failed", version, "failure_stage=checksum reason=staged_update_invalid")
		notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: version, InstallPath: executable, FailureStage: "checksum", Reason: "staged_update_invalid"}
		if writeErr := writePendingRecord(rollbackNoticePath, notice); writeErr != nil {
			return nil, errors.Join(err, writeErr)
		}
		return &updateBootState{rolledBack: &notice, directory: updateDir}, nil
	}
	return nil, nil
}

func applyStagedUpdate(settings serverSettings, executable, updateDir, previousPath string) error {
	dirInfo, err := os.Lstat(updateDir)
	if err != nil {
		return err
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return errors.New("update staging directory is not a real directory")
	}
	stagePath := filepath.Join(updateDir, "casai.new")
	selectorPath := stagePath + ".version"
	stage, err := openUpdateFileNoFollow(stagePath, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = stage.Close() }()
	stageInfo, err := stage.Stat()
	if err != nil {
		return err
	}
	owner, ownerKnown := updateFileOwner(stagePath, stageInfo)
	expectedUID, uidErr := expectedUpdateUID(settings)
	if uidErr != nil {
		return uidErr
	}
	if !ownerKnown || owner != expectedUID {
		return errors.New("staged update owner does not match service identity")
	}
	info, err := stage.Stat()
	if err != nil {
		return err
	}
	if info.Size() <= 0 || info.Size() > 1<<30 {
		return errors.New("staged update has an invalid size")
	}
	selector, err := openUpdateFileNoFollow(selectorPath, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = selector.Close() }()
	selectorInfo, err := selector.Stat()
	if err != nil {
		return err
	}
	selectorOwner, selectorOwnerKnown := updateFileOwner(selectorPath, selectorInfo)
	if !selectorOwnerKnown || selectorOwner != expectedUID || selectorInfo.Size() > 64 {
		return errors.New("staged version selector is not trusted")
	}
	versionBytes, err := io.ReadAll(io.LimitReader(selector, 65))
	if err != nil || len(versionBytes) > 64 {
		return errors.New("staged version selector is invalid")
	}
	version := strings.TrimSpace(string(versionBytes))
	channel := stringValueAtPath(settings.values, "update.branch", "stable")
	if !validUpdateVersion(version, channel) {
		return errors.New("staged version selector does not match the active channel")
	}
	buildEpoch, _ := strconv.ParseInt(support.BuildEpoch, 10, 64)
	latest, available, err := scheduler.CheckReleaseChannel(context.Background(), nil, "https://api.github.com/repos/casapps/casai/releases", channel, support.Version, 0, time.Now().UTC(), time.Unix(buildEpoch, 0).UTC())
	if err != nil {
		return err
	}
	if !available || latest != version {
		return errors.New("staged release is not newer than the running version")
	}
	binaryName := "casai-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		binaryName += ".exe"
	}
	protected, err := os.CreateTemp(filepath.Dir(executable), ".casai-update-protected-*.tmp")
	if err != nil {
		return err
	}
	protectedPath := protected.Name()
	defer func() { _ = os.Remove(protectedPath) }()
	if err := protected.Chmod(0o700); err != nil {
		_ = protected.Close()
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(protected, hash), stage); err != nil {
		_ = protected.Close()
		return err
	}
	if err := protected.Sync(); err != nil {
		_ = protected.Close()
		return err
	}
	if err := protected.Close(); err != nil {
		return err
	}
	protectedBytes, err := os.ReadFile(protectedPath)
	if err != nil {
		return err
	}
	apiURL := "https://api.github.com/repos/casapps/casai/releases"
	if err := scheduler.VerifyOfficialReleaseDigest(context.Background(), nil, apiURL, version, binaryName, protectedBytes); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(updateDir, version+".ready")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	currentVersion := support.Version
	if err := appendUpdateAudit(settings, "info", "update.staged", version, "version="+version); err != nil {
		return err
	}
	if runtime.GOOS == "windows" && settings.serverScope == "system" {
		if err := controlWindowsUpdateService(context.Background(), "stop"); err != nil {
			return err
		}
	}
	if err := os.Remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(executable, previousPath); err != nil {
		return err
	}
	pending := updatePendingRecord{PreviousVersion: currentVersion, AttemptedVersion: version, InstallPath: executable, Attempt: version}
	if err := writePendingRecord(executable+".update-pending.json", pending); err != nil {
		_ = os.Rename(previousPath, executable)
		return err
	}
	if err := os.Rename(protectedPath, executable); err != nil {
		_ = os.Rename(previousPath, executable)
		_ = os.Remove(executable + ".update-pending.json")
		return err
	}
	_ = os.Remove(stagePath)
	_ = os.Remove(stagePath + ".sha256")
	_ = os.Remove(selectorPath)
	if runtime.GOOS == "windows" && settings.serverScope == "system" {
		if err := writeWindowsUpdateAttempt(updateDir, version); err != nil {
			return err
		}
		if err := controlWindowsUpdateService(context.Background(), "start"); err != nil {
			return err
		}
		return finishWindowsServiceUpdate(context.Background(), settings, executable, updateDir, pending)
	}
	env := withUpdateAttempt(os.Environ(), version)
	updatedArgs := removeUpdateCommandArgs(os.Args)
	if settings.serverScope == "system" && !hasFlag(updatedArgs, "server") {
		updatedArgs = append(updatedArgs, "--server", "system")
	}
	if runtime.GOOS == "windows" && settings.serverScope != "system" {
		if err := writeWindowsUserAttempt(updateDir, version); err != nil {
			return err
		}
		return runWindowsUserUpdate(context.Background(), settings, executable, updateDir, pending, updatedArgs, env)
	}
	if err := executeUpdatedBinary(executable, updatedArgs, env); err != nil {
		_ = rollbackUpdate(executable, previousPath)
		_ = os.Remove(executable + ".update-pending.json")
		return err
	}
	return nil
}

func withUpdateAttempt(environment []string, version string) []string {
	prefix := updateAttemptEnvironment + "="
	updated := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			updated = append(updated, entry)
		}
	}
	return append(updated, prefix+version)
}

func expectedUpdateUID(settings serverSettings) (string, error) {
	if runtime.GOOS == "windows" && settings.serverScope == "system" {
		return expectedWindowsServiceUID()
	}
	if settings.serverScope != "system" {
		uid, ok := currentUpdateUID()
		if !ok {
			return "", errors.New("cannot determine update owner")
		}
		return uid, nil
	}
	account, err := user.Lookup("casai")
	if err != nil {
		return "", err
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return "", err
	}
	return strconv.FormatUint(uid, 10), nil
}

func setUpdateStageOwner(settings serverSettings, version string) error {
	if settings.serverScope != "system" {
		return nil
	}
	directory := filepath.Join(settings.directories.Data, "update")
	if runtime.GOOS == "windows" {
		if err := setWindowsUpdateOwner(directory, true); err != nil {
			return err
		}
		for _, path := range []string{filepath.Join(directory, "casai.new"), filepath.Join(directory, "casai.new.sha256"), filepath.Join(directory, "casai.new.version")} {
			if err := setWindowsUpdateOwner(path, true); err != nil {
				return err
			}
		}
		return nil
	}
	account, err := user.Lookup("casai")
	if err != nil {
		return err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(account.Gid)
	if err != nil {
		return err
	}
	if err := os.Chown(directory, uid, gid); err != nil {
		return err
	}
	for _, path := range []string{filepath.Join(directory, "casai.new"), filepath.Join(directory, "casai.new.sha256"), filepath.Join(directory, "casai.new.version")} {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
		if err := os.Chmod(path, 0o600); err != nil {
			return err
		}
	}
	return os.Chmod(directory, 0o700)
}

func readPendingRecord(path string) (updatePendingRecord, error) {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return updatePendingRecord{}, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return updatePendingRecord{}, err
	}
	if info.Size() <= 0 || info.Size() > 4096 {
		return updatePendingRecord{}, errors.New("update pending record size is invalid")
	}
	owner, known := updateFileOwner(path, info)
	current, currentKnown := currentUpdateUID()
	if !known || !currentKnown || owner != current || info.Mode().Perm() != 0o600 {
		return updatePendingRecord{}, errors.New("update pending record ownership or permissions are invalid")
	}
	var record updatePendingRecord
	if err := json.NewDecoder(io.LimitReader(file, 4096)).Decode(&record); err != nil {
		return updatePendingRecord{}, err
	}
	if record.AttemptedVersion == "" || record.InstallPath == "" {
		return updatePendingRecord{}, errors.New("update pending record is incomplete")
	}
	return record, nil
}

func writePendingRecord(path string, record updatePendingRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".update-pending-*.tmp")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer func() { _ = os.Remove(temp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func rollbackUpdate(current, previous string) error {
	failed := current + ".failed"
	if err := os.Rename(current, failed); err != nil {
		return err
	}
	if err := os.Rename(previous, current); err != nil {
		_ = os.Rename(failed, current)
		return err
	}
	return os.Remove(failed)
}

func appendUpdateAudit(settings serverSettings, level, action, version, details string) error {
	name := stringValueAtPath(settings.values, "log.audit.file", "audit.log")
	if name == "" {
		name = "audit.log"
	}
	if !validUpdateAuditFilename(name) {
		return errors.New("audit log name is invalid")
	}
	path := filepath.Join(settings.directories.Log, name)
	return logrotation.AppendAudit(path, map[string]any{
		"severity": level, "category": "update", "event": action,
		"target":  map[string]any{"type": "release", "id": version},
		"details": map[string]any{"version": version, "message": details},
		"actor":   map[string]any{"type": "system"},
		"result":  map[bool]string{true: "success", false: "failure"}[level != "error"],
	})
}

func updateReadyMarker(state *updateBootState) error {
	if state == nil || state.version == "" {
		return nil
	}
	if err := os.MkdirAll(state.directory, 0o700); err != nil {
		return err
	}
	if err := writePendingReady(filepath.Join(state.directory, state.version+".ready"), state.version); err != nil {
		return err
	}
	if state.serviceUID != "" {
		readyPath := filepath.Join(state.directory, state.version+".ready")
		if runtime.GOOS == "windows" {
			if err := setWindowsUpdateOwner(readyPath, true); err != nil {
				return err
			}
		} else if err := os.Chown(readyPath, mustUpdateUIDInt(state.serviceUID), -1); err != nil {
			return err
		}
	}
	state.ready.Store(true)
	return nil
}

func markerReady(path, version, owner string) bool {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || info.Size() > 64 {
		return false
	}
	uid, known := updateFileOwner(path, info)
	data, err := io.ReadAll(io.LimitReader(file, 65))
	return err == nil && len(data) <= 64 && known && uid == owner && strings.TrimSpace(string(data)) == version
}

func currentUIDOrZero() string { uid, _ := currentUpdateUID(); return uid }

func requireOwnedRegular(path, owner string) error {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	uid, known := updateFileOwner(path, info)
	if !known || uid != owner {
		return errors.New("update rollback binary owner is invalid")
	}
	return nil
}

func readStagedVersion(path string) string {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return "unknown"
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, 65))
	if err != nil || len(data) > 64 {
		return "unknown"
	}
	version := strings.TrimSpace(string(data))
	if version == "" {
		return "unknown"
	}
	return version
}

func notifyUpdateFailure(state *updateBootState, settings serverSettings) {
	if state == nil || state.rolledBack == nil {
		return
	}
	if !boolValueAtPath(settings.values, "notify.email.events_update_failed", true) {
		_ = os.Remove(filepath.Join(state.directory, "update_failed.notice"))
		if state.failureNoticePath != "" {
			_ = os.Remove(state.failureNoticePath)
		}
		return
	}
	record := state.rolledBack
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values })
	subject := "Update Failed - casai"
	body := fmt.Sprintf("casai could not install version %s. Previous version %s remains active. Failure stage: %s. Reason: %s.", record.AttemptedVersion, record.PreviousVersion, record.FailureStage, record.Reason)
	if err := sendUpdateEmail(context.Background(), notifier, settings, "update_failed", subject, body, map[string]string{
		"app_name": "casai", "version": record.AttemptedVersion, "stage": record.FailureStage, "reason": record.Reason,
	}); err != nil {
		fmt.Fprintln(os.Stderr, "WARN update_failed notification could not be sent")
		return
	}
	_ = os.Remove(filepath.Join(state.directory, "update_failed.notice"))
	if state.failureNoticePath != "" {
		_ = os.Remove(state.failureNoticePath)
	}
}

func notifyUpdateInstalled(state *updateBootState, settings serverSettings) {
	if state == nil || state.installed == nil {
		return
	}
	if !boolValueAtPath(settings.values, "notify.email.events_update_installed", true) {
		_ = os.Remove(filepath.Join(state.directory, "update_installed.notice"))
		return
	}
	record := state.installed
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values })
	body := fmt.Sprintf("casai installed version %s. Previous version: %s.", record.AttemptedVersion, record.PreviousVersion)
	if err := sendUpdateEmail(context.Background(), notifier, settings, "update_installed", "Update Installed - casai", body, map[string]string{"previous_version": record.PreviousVersion, "new_version": record.AttemptedVersion}); err != nil {
		fmt.Fprintln(os.Stderr, "WARN update_installed notification could not be sent")
		return
	}
	_ = os.Remove(filepath.Join(state.directory, "update_installed.notice"))
}

func sendUpdateEmail(ctx context.Context, notifier *servercontact.AdminNotifier, settings serverSettings, template, subject, body string, variables map[string]string) error {
	variables["app_name"] = "casai"
	renderedSubject, renderedBody, err := renderBackupEmailTemplate(settings.directories.Config, template, subject, body, variables)
	if err != nil {
		return err
	}
	return notifier.SendAdminNotice(ctx, renderedSubject, renderedBody)
}

func writePendingReady(path, version string) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".update-ready-*.tmp")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer func() { _ = os.Remove(temp) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.WriteString(version + "\n"); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

func startUpdateWatchdog(state *updateBootState) func() {
	if state == nil {
		return func() {}
	}
	timer := time.AfterFunc(60*time.Second, func() {
		if !state.ready.Load() {
			os.Exit(1)
		}
	})
	return func() { timer.Stop() }
}

func validUpdateVersion(version, channel string) bool {
	version = strings.TrimPrefix(strings.TrimPrefix(version, "v"), "V")
	switch channel {
	case "stable":
		return validStableVersion(version)
	case "beta":
		return validStableVersion(strings.TrimSuffix(version, "-beta")) || isTimestampBeta(version)
	case "devel":
		return version == "devel" || validStableVersion(strings.TrimSuffix(version, "-beta")) || isTimestampBeta(version)
	}
	return false
}

func validStableVersion(value string) bool {
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 1 && part[0] == '0' {
			return false
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func isTimestampBeta(value string) bool {
	value = strings.TrimSuffix(value, "-beta")
	if len(value) != 14 {
		return false
	}
	_, err := time.Parse("20060102150405", value)
	return err == nil
}

func checkUpdateAudit(settings serverSettings) error {
	name := stringValueAtPath(settings.values, "log.audit.file", "audit.log")
	if name == "" {
		name = "audit.log"
	}
	if !validUpdateAuditFilename(name) {
		return errors.New("audit log name is invalid")
	}
	f, err := openUpdateFileNoFollow(filepath.Join(settings.directories.Log, name), os.O_APPEND|os.O_WRONLY)
	if err != nil {
		return err
	}
	return f.Close()
}

func validUpdateAuditFilename(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for _, r := range name {
		if !validUpdateAuditCharacter(r) {
			return false
		}
	}
	return name[0] >= 'a' && name[0] <= 'z' || name[0] >= 'A' && name[0] <= 'Z' || name[0] >= '0' && name[0] <= '9'
}

func validUpdateAuditCharacter(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)
}

func removeUpdateCommandArgs(args []string) []string {
	result := make([]string, 0, len(args))
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if strings.HasPrefix(arg, "--update=") {
			continue
		}
		if arg == "--update" {
			if index+1 < len(args) {
				index++
				if args[index] == "branch" && index+1 < len(args) {
					index++
				}
			}
			continue
		}
		result = append(result, arg)
	}
	return result
}

func mustUpdateUIDInt(uid string) int {
	value, _ := strconv.Atoi(uid)
	return value
}
