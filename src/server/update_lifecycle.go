package server

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
	"sync"
	"sync/atomic"
	"time"

	"github.com/casapps/casai/src/common/i18n"
	servercontact "github.com/casapps/casai/src/server/contact"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/logrotation"
	"github.com/casapps/casai/src/server/scheduler"
	serverservice "github.com/casapps/casai/src/server/service"
	"github.com/casapps/casai/src/support"
)

const updateAttemptEnvironment = "CASAI_UPDATE_ATTEMPT"

var updateAuditMu sync.Mutex

type updatePendingRecord struct {
	PreviousVersion  string `json:"previous_version"`
	AttemptedVersion string `json:"attempted_version"`
	InstallPath      string `json:"install_path"`
	PreviousSHA256   string `json:"previous_sha256,omitempty"`
	AttemptedSHA256  string `json:"attempted_sha256,omitempty"`
	Attempt          string `json:"attempt,omitempty"`
	FailureStage     string `json:"failure_stage,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

type pendingRecordDecodeError struct{ err error }

func (err pendingRecordDecodeError) Error() string { return err.err.Error() }
func (err pendingRecordDecodeError) Unwrap() error { return err.err }

type updateBootState struct {
	version           string
	directory         string
	serviceUID        string
	expectedSHA256    string
	ready             atomic.Bool
	rolledBack        *updatePendingRecord
	installed         *updatePendingRecord
	failureNoticePath string
}

func recoverStagedUpdate(settings serverSettings, startedElevated bool) (*updateBootState, error) {
	if runtime.GOOS == "windows" {
		return recoverWindowsServiceAttempt(settings)
	}
	if !startedElevated && settings.serverScope == "system" {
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
	previousCopyMarkerPath := previousPath + ".copying"
	stagePath := filepath.Join(updateDir, "casai.new")
	_, pendingErr := os.Lstat(pendingPath)
	_, stageErr := os.Lstat(stagePath)
	_, previousCopyErr := os.Lstat(previousCopyMarkerPath)
	rollbackNoticePath := filepath.Join(updateDir, "update_failed.notice")
	installedNoticePath := filepath.Join(updateDir, "update_installed.notice")
	stagedNoticePath := filepath.Join(updateDir, "update_staged.notice")
	_, noticeErr := os.Lstat(rollbackNoticePath)
	_, installedNoticeErr := os.Lstat(installedNoticePath)
	_, stagedNoticeErr := os.Lstat(stagedNoticePath)
	if errors.Is(pendingErr, os.ErrNotExist) && errors.Is(stageErr, os.ErrNotExist) && errors.Is(previousCopyErr, os.ErrNotExist) && errors.Is(noticeErr, os.ErrNotExist) && errors.Is(installedNoticeErr, os.ErrNotExist) && errors.Is(stagedNoticeErr, os.ErrNotExist) {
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
	if noticeErr != nil && !errors.Is(noticeErr, os.ErrNotExist) {
		return nil, noticeErr
	}
	if installedNoticeErr != nil && !errors.Is(installedNoticeErr, os.ErrNotExist) {
		return nil, installedNoticeErr
	}
	if stagedNoticeErr != nil && !errors.Is(stagedNoticeErr, os.ErrNotExist) {
		return nil, stagedNoticeErr
	}
	if previousCopyErr != nil && !errors.Is(previousCopyErr, os.ErrNotExist) {
		return nil, previousCopyErr
	}
	if previousCopyErr == nil {
		if pendingErr == nil {
			return nil, errors.New("previous binary copy marker exists while an update is pending")
		}
		if _, err := recoverInterruptedBinaryCopy(executable, previousPath); err != nil {
			return nil, err
		}
	}
	if noticeErr == nil {
		notice, err := readPendingRecord(rollbackNoticePath)
		if err != nil {
			return nil, err
		}
		if notice.FailureStage == "checksum" {
			details := "failure_stage=checksum reason=" + notice.Reason
			if err := appendUpdateAudit(settings, "error", "update.failed", notice.AttemptedVersion, details); err != nil {
				return nil, err
			}
		}
		if notice.FailureStage == "rollback" || notice.Reason == "restore_failed" {
			return &updateBootState{rolledBack: &notice, directory: updateDir}, errors.New("update rollback failed; recovery inputs were preserved")
		}
		for _, stagedPath := range []string{stagePath, stagePath + ".sha256", stagePath + ".version"} {
			if err := os.Remove(stagedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		for _, statePath := range []string{
			pendingPath,
			filepath.Join(updateDir, notice.AttemptedVersion+".ready"),
			filepath.Join(updateDir, notice.AttemptedVersion+".attempt"),
			filepath.Join(updateDir, notice.AttemptedVersion+".attempt.consumed"),
		} {
			if err := os.Remove(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		if err := syncMaintenanceDirectory(updateDir); err != nil {
			return nil, err
		}
		return &updateBootState{rolledBack: &notice, directory: updateDir}, nil
	}
	if pendingErr == nil {
		pending, err := readPendingRecord(pendingPath)
		if err != nil {
			var decodeErr pendingRecordDecodeError
			if errors.As(err, &decodeErr) {
				return recoverMalformedPendingRecord(settings, executable, pendingPath, previousPath, rollbackNoticePath, updateDir, decodeErr)
			}
			return preserveUntrustedPendingRecord(settings, executable, rollbackNoticePath, updateDir, err)
		}
		if pending.FailureStage == "rollback" || pending.Reason == "restore_failed" {
			return nil, errors.New("update rollback failure requires manual recovery")
		}
		if pending.InstallPath != executable {
			return preserveUntrustedPendingRecord(settings, executable, rollbackNoticePath, updateDir, errors.New("update pending record install path does not match the running executable"))
		}
		if pending.Attempt != pending.AttemptedVersion {
			decodeErr := pendingRecordDecodeError{err: errors.New("update attempt identity does not match the pending version")}
			return recoverMalformedPendingRecord(settings, executable, pendingPath, previousPath, rollbackNoticePath, updateDir, decodeErr)
		}
		channel := stringValueAtPath(settings.values, "update.branch", "stable")
		if !validUpdateVersion(pending.AttemptedVersion, channel) || !validUpdateVersion(pending.PreviousVersion, channel) {
			decodeErr := pendingRecordDecodeError{err: errors.New("update pending record version is invalid")}
			return recoverMalformedPendingRecord(settings, executable, pendingPath, previousPath, rollbackNoticePath, updateDir, decodeErr)
		}
		currentSHA256, err := hashUpdateFile(executable)
		if err != nil {
			return nil, fmt.Errorf("verify current update binary: %w", err)
		}
		if pendingUpdateIsUnapplied(pending, support.Version, currentSHA256) {
			if _, previousErr := os.Lstat(previousPath); errors.Is(previousErr, os.ErrNotExist) {
				if pending.FailureStage == "" || pending.Reason == "" {
					return nil, errors.New("restored update has no durable rollback stage")
				}
				if err := rollbackPendingUpdateBinary(executable, pending); err != nil {
					return preserveUpdateRollbackFailure(settings, pendingPath, rollbackNoticePath, updateDir, pending, err)
				}
				details := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=" + pending.FailureStage + " reason=" + pending.Reason
				if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, details); err != nil {
					return nil, err
				}
				if err := writePendingRecord(rollbackNoticePath, pending); err != nil {
					return nil, err
				}
				if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
					return nil, err
				}
				for _, statePath := range []string{
					filepath.Join(updateDir, pending.AttemptedVersion+".ready"),
					filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
					filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
				} {
					if err := os.Remove(statePath); err != nil && !errors.Is(err, os.ErrNotExist) {
						return nil, err
					}
				}
				if err := syncMaintenanceDirectory(updateDir); err != nil {
					return nil, err
				}
				return &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: rollbackNoticePath}, nil
			} else if previousErr != nil {
				return nil, previousErr
			}
			previousHash, hashErr := hashUpdateFile(previousPath)
			if hashErr != nil || pending.PreviousSHA256 != "" && previousHash != pending.PreviousSHA256 {
				return nil, errors.Join(errors.New("unapplied previous binary does not match the update journal"), hashErr)
			}
			if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("clear unapplied update journal: %w", err)
			}
			if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
				return nil, err
			}
			if err := os.Remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("clear unapplied previous binary: %w", err)
			}
			if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
				return nil, err
			}
			pendingErr = os.ErrNotExist
		}
		if pendingErr == nil {
			attempt := os.Getenv(updateAttemptEnvironment)
			if settings.serverScope == "system" && attempt == pending.AttemptedVersion && attempt != "" {
				if pendingAttemptMatches(pending, support.Version, currentSHA256) {
					serviceUID, err := expectedUpdateUID(settings)
					if err != nil {
						return nil, err
					}
					return &updateBootState{version: attempt, directory: updateDir, serviceUID: serviceUID, expectedSHA256: pending.AttemptedSHA256}, nil
				}
			}
			if settings.serverScope != "system" {
				started, markerErr := consumeUserUpdateAttempt(updateDir, pending.AttemptedVersion)
				if markerErr != nil {
					return preserveUntrustedPendingRecord(settings, executable, rollbackNoticePath, updateDir, markerErr)
				}
				if started && pendingAttemptMatches(pending, support.Version, currentSHA256) {
					serviceUID, uidErr := expectedUpdateUID(settings)
					if uidErr != nil {
						return nil, uidErr
					}
					return &updateBootState{version: pending.AttemptedVersion, directory: updateDir, serviceUID: serviceUID, expectedSHA256: pending.AttemptedSHA256}, nil
				}
			}
			readyPath := filepath.Join(updateDir, pending.AttemptedVersion+".ready")
			serviceUID, uidErr := expectedUpdateUID(settings)
			if uidErr != nil {
				return nil, uidErr
			}
			ready := markerReady(readyPath, pending.AttemptedVersion, serviceUID)
			identityMatches := sameUpdateVersion(support.Version, pending.AttemptedVersion) && (pending.AttemptedSHA256 == "" || currentSHA256 == pending.AttemptedSHA256)
			pendingNotice, installedNoticeErr := readPendingRecord(installedNoticePath)
			installedNoticeMatches := installedNoticeErr == nil && pendingUpdateNoticeMatches(pending, pendingNotice, support.Version, currentSHA256)
			if (ready || installedNoticeMatches) && identityMatches {
				if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
					return nil, err
				}
				pendingNotice = pending
				if !installedNoticeMatches {
					if err := writePendingRecord(installedNoticePath, pendingNotice); err != nil {
						return nil, err
					}
				}
				installed = &pendingNotice
				if err := finalizeInstalledUpdateFiles(pendingPath, previousPath, readyPath, os.Remove, syncMaintenanceDirectory); err != nil {
					return nil, err
				}
			} else {
				failureStage, reason := "readiness", "candidate_not_ready"
				if ready && !identityMatches {
					failureStage, reason = "checksum", "candidate_identity_mismatch"
				}
				failureDetails := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=" + failureStage + " reason=" + reason
				if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, failureDetails); err != nil {
					return nil, err
				}
				if err := requireOwnedRegular(previousPath, currentUIDOrZero()); err != nil {
					return preserveUpdateRollbackFailure(settings, pendingPath, rollbackNoticePath, updateDir, pending, err)
				}
				if pending.PreviousSHA256 != "" {
					previousSHA256, hashErr := hashUpdateFile(previousPath)
					if hashErr != nil || previousSHA256 != pending.PreviousSHA256 {
						identityErr := errors.Join(errors.New("previous update binary does not match journal"), hashErr)
						return preserveUpdateRollbackFailure(settings, pendingPath, rollbackNoticePath, updateDir, pending, identityErr)
					}
				}
				pending, err = restoreUpdateWithDurableIntent(
					pendingPath,
					pending,
					failureStage,
					reason,
					writePendingRecord,
					func(record updatePendingRecord) error { return rollbackPendingUpdateBinary(executable, record) },
				)
				if err != nil {
					var intentErr updateRollbackIntentWriteError
					if errors.As(err, &intentErr) {
						return nil, err
					}
					return preserveUpdateRollbackFailure(settings, pendingPath, rollbackNoticePath, updateDir, pending, err)
				}
				if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, failureDetails); err != nil {
					return nil, err
				}
				if err := writePendingRecord(rollbackNoticePath, pending); err != nil {
					return nil, err
				}
				if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				if err := os.Remove(filepath.Join(updateDir, pending.AttemptedVersion+".ready")); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				for _, markerPath := range []string{
					filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
					filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
				} {
					if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
						return nil, err
					}
				}
				if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
					return nil, err
				}
				if err := syncMaintenanceDirectory(updateDir); err != nil {
					return nil, err
				}
				if err := executeUpdatedBinary(executable, os.Args, os.Environ()); err != nil {
					return nil, err
				}
			}
		}
	}
	if errors.Is(pendingErr, os.ErrNotExist) {
		if previousHash, previousErr := hashUpdateFile(previousPath); previousErr == nil {
			currentHash, currentErr := hashUpdateFile(executable)
			if currentErr != nil || previousHash != currentHash {
				notice, noticeReadErr := readPendingRecord(installedNoticePath)
				if currentErr != nil || noticeReadErr != nil || notice.InstallPath != executable || !pendingUpdateNoticeMatches(notice, notice, support.Version, currentHash) {
					return nil, errors.Join(errors.New("orphan previous binary does not match the current binary or a finalized update"), currentErr, noticeReadErr)
				}
				if err := os.Remove(filepath.Join(updateDir, notice.AttemptedVersion+".ready")); err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				if err := syncMaintenanceDirectory(updateDir); err != nil {
					return nil, err
				}
			}
			if err := os.Remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("remove unapplied previous binary: %w", err)
			}
			if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
				return nil, err
			}
		} else if !errors.Is(previousErr, os.ErrNotExist) {
			return nil, fmt.Errorf("inspect orphan previous binary: %w", previousErr)
		}
		if installedNoticeErr == nil {
			notice, noticeErr := readPendingRecord(installedNoticePath)
			currentHash, currentErr := hashUpdateFile(executable)
			if noticeErr != nil || currentErr != nil || notice.InstallPath != executable || !pendingUpdateNoticeMatches(notice, notice, support.Version, currentHash) {
				return nil, errors.Join(errors.New("installed update notice does not match the running binary"), noticeErr, currentErr)
			}
			readyPath := filepath.Join(updateDir, notice.AttemptedVersion+".ready")
			if err := os.Remove(readyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			if err := syncMaintenanceDirectory(updateDir); err != nil {
				return nil, err
			}
		}
	}
	if errors.Is(stageErr, os.ErrNotExist) {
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
	if !startedElevated {
		return nil, nil
	}
	if err := applyStagedUpdate(settings, executable, updateDir, previousPath); err != nil {
		version := readStagedVersion(filepath.Join(updateDir, "casai.new.version"))
		if !validUpdateVersion(version, stringValueAtPath(settings.values, "update.branch", "stable")) {
			version = "unknown"
		}
		if auditErr := appendUpdateAudit(settings, "error", "update.failed", version, "failure_stage=checksum reason=staged_update_invalid"); auditErr != nil {
			return nil, errors.Join(err, auditErr)
		}
		notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: version, InstallPath: executable, FailureStage: "checksum", Reason: "staged_update_invalid"}
		if writeErr := writePendingRecord(rollbackNoticePath, notice); writeErr != nil {
			return nil, errors.Join(err, writeErr)
		}
		for _, stagedPath := range []string{stagePath, stagePath + ".sha256", stagePath + ".version"} {
			if removeErr := os.Remove(stagedPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				return nil, errors.Join(err, removeErr)
			}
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
	if err != nil {
		return errors.New("staged version selector is invalid")
	}
	version, err := parseStagedVersionSelector(versionBytes)
	if err != nil {
		return errors.New("staged version selector is invalid")
	}
	channel := stringValueAtPath(settings.values, "update.branch", "stable")
	if !validUpdateVersion(version, channel) {
		return errors.New("staged version selector does not match the active channel")
	}
	buildEpoch, _ := strconv.ParseInt(support.BuildEpoch, 10, 64)
	verificationContext, cancelVerification := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelVerification()
	isNewer, err := scheduler.ReleaseVersionIsNewer(verificationContext, nil, "https://api.github.com/repos/casapps/casai/releases", channel, support.Version, version, time.Now().UTC(), time.Unix(buildEpoch, 0).UTC())
	if err != nil {
		return err
	}
	if !isNewer {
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
	if err := scheduler.VerifyOfficialReleaseDigest(verificationContext, nil, apiURL, version, binaryName, protectedBytes); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(updateDir, version+".ready")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	currentInfo, err := os.Stat(executable)
	if err != nil {
		return fmt.Errorf("stat current update binary: %w", err)
	}
	if err := preserveUpdateFileMetadata(protectedPath, currentInfo); err != nil {
		return fmt.Errorf("preserve update binary permissions: %w", err)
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
	currentSHA256, err := hashUpdateFile(executable)
	if err != nil {
		return fmt.Errorf("hash current update binary: %w", err)
	}
	if err := preservePreviousBinary(executable, previousPath); err != nil {
		return fmt.Errorf("preserve current update binary: %w", err)
	}
	pending := updatePendingRecord{PreviousVersion: currentVersion, AttemptedVersion: version, InstallPath: executable, PreviousSHA256: currentSHA256, AttemptedSHA256: hex.EncodeToString(hash.Sum(nil)), Attempt: version}
	if err := writePendingRecord(executable+".update-pending.json", pending); err != nil {
		return errors.Join(err, os.Remove(previousPath), syncMaintenanceDirectory(filepath.Dir(executable)))
	}
	if err := replaceUpdateBinary(protectedPath, executable); err != nil {
		return fmt.Errorf("atomically replace update binary: %w", err)
	}
	if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
		return fmt.Errorf("sync installed update: %w", err)
	}
	for _, stagedPath := range []string{stagePath, stagePath + ".sha256", selectorPath} {
		if err := os.Remove(stagedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove staged update file: %w", err)
		}
	}
	if err := syncMaintenanceDirectory(updateDir); err != nil {
		return fmt.Errorf("sync update staging directory: %w", err)
	}
	if runtime.GOOS == "windows" && settings.serverScope == "system" {
		serviceContext, cancelService := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancelService()
		if err := handoffWindowsUpdateAttempt(
			func() error { return writeWindowsUpdateAttempt(updateDir, version) },
			func() error { return controlWindowsUpdateService(serviceContext, "start") },
		); err != nil {
			return err
		}
		return finishWindowsServiceUpdate(context.Background(), settings, executable, updateDir, pending)
	}
	env := os.Environ()
	if settings.serverScope == "system" {
		env = withUpdateAttempt(env, version)
	} else if runtime.GOOS != "windows" {
		if err := writeUserUpdateAttempt(updateDir, version); err != nil {
			return err
		}
	}
	updatedArgs := removeUpdateCommandArgs(os.Args)
	if settings.serverScope == "system" && !hasFlag(updatedArgs, "server") {
		updatedArgs = append(updatedArgs, "--server", "system")
	}
	if runtime.GOOS == "windows" && settings.serverScope != "system" {
		if err := writeWindowsUserAttempt(updateDir, version); err != nil {
			return err
		}
		serviceContext, cancelService := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancelService()
		return runWindowsUserUpdate(serviceContext, settings, executable, updateDir, pending, updatedArgs, env)
	}
	if settings.serverScope != "system" && runtime.GOOS != "windows" {
		manager, active, err := activeUserUpdateManager(settings, executable)
		if err != nil {
			return err
		}
		if !active {
			return nil
		}
		serviceContext, cancelService := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancelService()
		return superviseUserUpdate(
			serviceContext,
			func(callCtx context.Context) error { return manager.Restart(callCtx) },
			func(callCtx context.Context) error {
				uid, err := expectedUpdateUID(settings)
				if err != nil {
					return err
				}
				if err := waitForUpdateReady(callCtx, updateDir, version, uid); err != nil {
					return err
				}
				if err := verifyPendingUpdateBinary(executable, pending); err != nil {
					return fmt.Errorf("%w: %v", errUpdateCandidateIdentityMismatch, err)
				}
				return nil
			},
			func() error { return finalizeSupervisedUserUpdate(settings, executable, updateDir, pending) },
			func(cause error) error {
				return rollbackSupervisedUserUpdate(settings, manager, executable, updateDir, pending, cause)
			},
		)
	}
	if err := executeUpdatedBinary(executable, updatedArgs, env); err != nil {
		rollbackErr := rollbackPendingUpdateBinary(executable, pending)
		if rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		if removeErr := os.Remove(executable + ".update-pending.json"); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(err, removeErr)
		}
		return errors.Join(err, syncMaintenanceDirectory(filepath.Dir(executable)))
	}
	return nil
}

func parseStagedVersionSelector(data []byte) (string, error) {
	if len(data) < 2 || len(data) > 64 || data[len(data)-1] != '\n' {
		return "", errors.New("staged version selector must contain one version and a newline")
	}
	version := string(data[:len(data)-1])
	if strings.TrimSpace(version) != version || strings.ContainsAny(version, "\r\n") {
		return "", errors.New("staged version selector contains invalid whitespace")
	}
	return version, nil
}

func hashUpdateFile(path string) (string, error) {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("update binary is not a regular file")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func sameUpdateVersion(left, right string) bool {
	return strings.TrimPrefix(strings.TrimPrefix(left, "v"), "V") == strings.TrimPrefix(strings.TrimPrefix(right, "v"), "V")
}

func pendingUpdateIsUnapplied(pending updatePendingRecord, currentVersion, currentSHA256 string) bool {
	return sameUpdateVersion(currentVersion, pending.PreviousVersion) && (pending.PreviousSHA256 == "" || currentSHA256 == pending.PreviousSHA256) && (pending.AttemptedSHA256 == "" || currentSHA256 != pending.AttemptedSHA256)
}

func pendingAttemptMatches(pending updatePendingRecord, currentVersion, currentSHA256 string) bool {
	return sameUpdateVersion(currentVersion, pending.AttemptedVersion) && (pending.AttemptedSHA256 == "" || currentSHA256 == pending.AttemptedSHA256)
}

func superviseUserUpdate(ctx context.Context, restart func(context.Context) error, waitReady func(context.Context) error, finalize func() error, rollback func(error) error) error {
	if restart == nil || waitReady == nil || finalize == nil || rollback == nil {
		return errors.New("user update supervision callbacks are required")
	}
	if err := restart(ctx); err != nil {
		return rollback(fmt.Errorf("restart user service for update: %w", err))
	}
	if err := waitReady(ctx); err != nil {
		return rollback(err)
	}
	return finalize()
}

func waitForUpdateReady(ctx context.Context, directory, version, owner string) error {
	if directory == "" || version == "" || owner == "" {
		return errors.New("update readiness identity is incomplete")
	}
	path := filepath.Join(directory, version+".ready")
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if markerReady(path, version, owner) {
			return nil
		}
		if _, err := os.Lstat(path); err == nil {
			return fmt.Errorf("%w: readiness marker owner or content is invalid", errUpdateCandidateIdentityMismatch)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect update readiness marker: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("updated user service did not become ready: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func activeUserUpdateManager(settings serverSettings, executable string) (*serverservice.Manager, bool, error) {
	if settings.serverScope == "system" || runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		return nil, false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	manager, err := serverservice.New(ctx, serverservice.Spec{
		ProjectName: "casai", AppName: "casai", InternalName: "casai", InternalOrg: "casapps",
		BinaryPath: executable, ConfigDir: settings.directories.Config, DataDir: settings.directories.Data,
		CacheDir: settings.directories.Cache, LogDir: settings.directories.Log, BackupDir: settings.directories.Backup,
	}, nil, nil, false)
	if errors.Is(err, serverservice.ErrUnavailable) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if manager.Kind != serverservice.UserSystemd && manager.Kind != serverservice.LaunchAgent {
		return nil, false, nil
	}
	if _, err := manager.Status(ctx); err != nil {
		return manager, false, nil
	}
	return manager, true, nil
}

func finalizeSupervisedUserUpdate(settings serverSettings, executable, updateDir string, pending updatePendingRecord) error {
	if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
		return err
	}
	if err := writePendingRecord(filepath.Join(updateDir, "update_installed.notice"), pending); err != nil {
		return err
	}
	if err := finalizeInstalledUpdateFiles(
		executable+".update-pending.json",
		executable+".previous",
		filepath.Join(updateDir, pending.AttemptedVersion+".ready"),
		os.Remove,
		syncMaintenanceDirectory,
	); err != nil {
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

func finalizeUserUpdateFiles(pendingPath, previousPath string, remove func(string) error, syncDir func(string) error) error {
	if pendingPath == "" || previousPath == "" || remove == nil || syncDir == nil {
		return errors.New("update finalization paths and operations are required")
	}
	if err := remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	directory := filepath.Dir(pendingPath)
	if err := syncDir(directory); err != nil {
		return err
	}
	if err := remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(previousPath))
}

func finalizeInstalledUpdateFiles(pendingPath, previousPath, readyPath string, remove func(string) error, syncDir func(string) error) error {
	if pendingPath == "" || previousPath == "" || readyPath == "" || remove == nil || syncDir == nil {
		return errors.New("installed update finalization paths and operations are required")
	}
	if err := remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncDir(filepath.Dir(pendingPath)); err != nil {
		return err
	}
	if err := remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncDir(filepath.Dir(previousPath)); err != nil {
		return err
	}
	if err := remove(readyPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(readyPath))
}

func pendingUpdateNoticeMatches(pending, notice updatePendingRecord, currentVersion, currentSHA256 string) bool {
	return notice.AttemptedVersion == pending.AttemptedVersion &&
		notice.PreviousVersion == pending.PreviousVersion &&
		notice.InstallPath == pending.InstallPath &&
		notice.Attempt == pending.Attempt &&
		notice.AttemptedSHA256 == pending.AttemptedSHA256 &&
		pendingAttemptMatches(pending, currentVersion, currentSHA256)
}

func rollbackSupervisedUserUpdate(settings serverSettings, manager *serverservice.Manager, executable, updateDir string, pending updatePendingRecord, cause error) error {
	stopContext, cancelStop := context.WithTimeout(context.Background(), 30*time.Second)
	stopErr := manager.Stop(stopContext)
	cancelStop()
	if stopErr != nil {
		return errors.Join(cause, fmt.Errorf("stop failed update candidate: %w", stopErr))
	}
	failureStage, reason := "readiness", "candidate_not_ready"
	if errors.Is(cause, errUpdateCandidateIdentityMismatch) {
		failureStage, reason = "checksum", "candidate_identity_mismatch"
	}
	details := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=" + failureStage + " reason=" + reason
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, details); err != nil {
		return errors.Join(cause, err)
	}
	pending, restoreErr := restoreUpdateWithDurableIntent(
		executable+".update-pending.json",
		pending,
		failureStage,
		reason,
		writePendingRecord,
		func(record updatePendingRecord) error { return rollbackPendingUpdateBinary(executable, record) },
	)
	if restoreErr != nil {
		err := restoreErr
		var intentErr updateRollbackIntentWriteError
		if errors.As(err, &intentErr) {
			return errors.Join(cause, err)
		}
		pending.FailureStage, pending.Reason = "rollback", "restore_failed"
		if auditErr := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=rollback reason=restore_failed"); auditErr != nil {
			return errors.Join(cause, err, auditErr)
		}
		if recordErr := writePendingRecord(executable+".update-pending.json", pending); recordErr != nil {
			return errors.Join(cause, err, recordErr)
		}
		if noticeErr := writePendingRecord(filepath.Join(updateDir, "update_failed.notice"), pending); noticeErr != nil {
			return errors.Join(cause, err, noticeErr)
		}
		startContext, cancelStart := context.WithTimeout(context.Background(), 30*time.Second)
		startErr := manager.Start(startContext)
		cancelStart()
		return errors.Join(cause, fmt.Errorf("restore previous user update: %w", err), startErr)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, details); err != nil {
		return errors.Join(cause, err)
	}
	if err := writePendingRecord(filepath.Join(updateDir, "update_failed.notice"), pending); err != nil {
		return errors.Join(cause, err)
	}
	for _, path := range []string{
		executable + ".update-pending.json",
		filepath.Join(updateDir, pending.AttemptedVersion+".ready"),
		filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
		filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
	} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.Join(cause, err)
		}
	}
	if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
		return errors.Join(cause, err)
	}
	if err := syncMaintenanceDirectory(updateDir); err != nil {
		return errors.Join(cause, err)
	}
	startContext, cancelStart := context.WithTimeout(context.Background(), 30*time.Second)
	startErr := manager.Start(startContext)
	cancelStart()
	return errors.Join(fmt.Errorf("updated user service failed readiness: %w", cause), startErr)
}

var errUpdateCandidateIdentityMismatch = errors.New("updated candidate identity mismatch")

func verifyPendingCurrentBinary(pending updatePendingRecord, currentSHA256 string) error {
	if pending.AttemptedSHA256 != "" && currentSHA256 != pending.AttemptedSHA256 && currentSHA256 != pending.PreviousSHA256 {
		return errors.New("current update binary matches neither journaled version")
	}
	return nil
}

func verifyPendingUpdateBinary(path string, pending updatePendingRecord) error {
	if pending.AttemptedSHA256 == "" {
		return nil
	}
	actual, err := hashUpdateFile(path)
	if err != nil {
		return err
	}
	if actual != pending.AttemptedSHA256 {
		return errors.New("installed update binary does not match the pending journal")
	}
	return nil
}

func rollbackPendingUpdateBinary(current string, pending updatePendingRecord) error {
	previous := current + ".previous"
	if pending.PreviousSHA256 != "" {
		currentHash, err := hashUpdateFile(current)
		if err != nil {
			return err
		}
		if currentHash == pending.PreviousSHA256 {
			if pending.AttemptedSHA256 != "" && currentHash == pending.AttemptedSHA256 {
				return errors.New("pending update hashes do not distinguish the previous and attempted binaries")
			}
			if err := os.Remove(current + ".failed"); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return syncMaintenanceDirectory(filepath.Dir(current))
		}
		if pending.AttemptedSHA256 != "" && currentHash != pending.AttemptedSHA256 {
			return errors.New("installed update binary does not match the pending journal")
		}
		actual, err := hashUpdateFile(previous)
		if err != nil {
			return err
		}
		if actual != pending.PreviousSHA256 {
			return errors.New("previous update binary does not match the pending journal")
		}
	}
	return rollbackUpdate(current, previous)
}

func restoreUpdateWithDurableIntent(path string, pending updatePendingRecord, stage, reason string, writeRecord func(string, updatePendingRecord) error, restore func(updatePendingRecord) error) (updatePendingRecord, error) {
	if path == "" || stage == "" || reason == "" || writeRecord == nil || restore == nil {
		return pending, errors.New("rollback intent and operations are required")
	}
	pending.FailureStage, pending.Reason = stage, reason
	if err := writeRecord(path, pending); err != nil {
		return pending, updateRollbackIntentWriteError{err: err}
	}
	if err := restore(pending); err != nil {
		return pending, err
	}
	return pending, nil
}

type updateRollbackIntentWriteError struct{ err error }

func (err updateRollbackIntentWriteError) Error() string {
	return "persist update rollback intent: " + err.err.Error()
}
func (err updateRollbackIntentWriteError) Unwrap() error { return err.err }

func preservePreviousBinary(current, previous string) error {
	return preservePreviousBinaryWithLink(current, previous, os.Link)
}

func preservePreviousBinaryWithLink(current, previous string, link func(string, string) error) error {
	if _, err := os.Lstat(previous + ".copying"); err == nil {
		if _, err := recoverInterruptedBinaryCopy(current, previous); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(previous); err == nil {
		return errors.New("previous update binary already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	source, err := openUpdateFileNoFollow(current, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	info, err := source.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("current update binary is not a regular file")
	}
	backup, err := os.CreateTemp(filepath.Dir(previous), ".casai-update-previous-*.tmp")
	if err != nil {
		return err
	}
	temporary := backup.Name()
	defer func() { _ = os.Remove(temporary) }()
	if err := backup.Chmod(info.Mode().Perm()); err != nil {
		_ = backup.Close()
		return err
	}
	if _, err := io.Copy(backup, source); err != nil {
		_ = backup.Close()
		return err
	}
	if err := backup.Sync(); err != nil {
		_ = backup.Close()
		return err
	}
	if err := backup.Close(); err != nil {
		return err
	}
	if err := preserveUpdateFileMetadata(temporary, info); err != nil {
		return err
	}
	if err := link(temporary, previous); err != nil {
		if errors.Is(err, os.ErrExist) {
			return err
		}
		if fallbackErr := copyPreviousExclusive(temporary, previous, info.Mode().Perm()); fallbackErr != nil {
			return errors.Join(err, fallbackErr)
		}
		return nil
	}
	if err := os.Remove(temporary); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(previous))
}

func copyPreviousExclusive(source, target string, mode os.FileMode) error {
	sourceHash, err := hashUpdateFile(source)
	if err != nil {
		return err
	}
	marker := target + ".copying"
	file, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(sourceHash + "\n"); err != nil {
		return errors.Join(err, file.Close(), os.Remove(marker), syncMaintenanceDirectory(filepath.Dir(marker)))
	}
	if err := file.Sync(); err != nil {
		return errors.Join(err, file.Close(), os.Remove(marker), syncMaintenanceDirectory(filepath.Dir(marker)))
	}
	if err := file.Close(); err != nil {
		return errors.Join(err, os.Remove(marker), syncMaintenanceDirectory(filepath.Dir(marker)))
	}
	if err := syncMaintenanceDirectory(filepath.Dir(marker)); err != nil {
		return err
	}
	if _, err := os.Lstat(target); err == nil {
		if removeErr := os.Remove(marker); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(os.ErrExist, removeErr)
		}
		return errors.Join(os.ErrExist, syncMaintenanceDirectory(filepath.Dir(marker)))
	} else if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, os.Remove(marker), syncMaintenanceDirectory(filepath.Dir(marker)))
	}
	input, err := openUpdateFileNoFollow(source, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	output, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		if removeErr := os.Remove(marker); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(err, removeErr)
		}
		return errors.Join(err, syncMaintenanceDirectory(filepath.Dir(marker)))
	}
	copyErr := output.Chmod(mode)
	if copyErr == nil {
		_, copyErr = io.Copy(output, input)
	}
	if copyErr == nil {
		copyErr = output.Sync()
	}
	closeErr := output.Close()
	if copyErr != nil || closeErr != nil {
		return errors.Join(copyErr, closeErr)
	}
	if err := os.Remove(marker); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(target))
}

func recoverInterruptedBinaryCopy(source, target string) (bool, error) {
	marker := target + ".copying"
	file, err := openUpdateFileNoFollow(marker, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != 65 {
		return false, errors.Join(errors.New("interrupted update copy marker is invalid"), err)
	}
	data, err := io.ReadAll(io.LimitReader(file, 66))
	if err != nil || len(data) != 65 || data[64] != '\n' {
		return false, errors.Join(errors.New("interrupted update copy marker is invalid"), err)
	}
	currentHash, err := hashUpdateFile(source)
	if err != nil {
		return false, err
	}
	if string(data[:64]) != currentHash {
		return false, errors.New("interrupted update copy source no longer matches")
	}
	if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := os.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err := syncMaintenanceDirectory(filepath.Dir(target)); err != nil {
		return false, err
	}
	return true, nil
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
		if info.Size() == 0 {
			return updatePendingRecord{}, pendingRecordDecodeError{err: errors.New("update pending record is empty")}
		}
		return updatePendingRecord{}, errors.New("update pending record size is invalid")
	}
	owner, known := updateFileOwner(path, info)
	current, currentKnown := currentUpdateUID()
	if !known || !currentKnown || owner != current || info.Mode().Perm() != 0o600 {
		return updatePendingRecord{}, errors.New("update pending record ownership or permissions are invalid")
	}
	var record updatePendingRecord
	decoder := json.NewDecoder(io.LimitReader(file, 4096))
	if err := decoder.Decode(&record); err != nil {
		return updatePendingRecord{}, pendingRecordDecodeError{err: err}
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("update pending record contains trailing JSON")
		}
		return updatePendingRecord{}, pendingRecordDecodeError{err: err}
	}
	if record.AttemptedVersion == "" || record.InstallPath == "" {
		return updatePendingRecord{}, pendingRecordDecodeError{err: errors.New("update pending record is incomplete")}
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
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(path))
}

func rollbackUpdate(current, previous string) error {
	if _, err := os.Lstat(previous); err != nil {
		return err
	}
	failed := current + ".failed"
	if err := prepareFailedUpdateBinary(current, failed); err != nil {
		return fmt.Errorf("preserve failed update binary: %w", err)
	}
	if err := atomicRestoreUpdateBinary(previous, current); err != nil {
		return fmt.Errorf("atomically restore previous update binary: %w", err)
	}
	if err := os.Remove(failed); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove failed update binary copy: %w", err)
	}
	return syncMaintenanceDirectory(filepath.Dir(current))
}

func appendUpdateAudit(settings serverSettings, level, action, version, details string) error {
	updateAuditMu.Lock()
	defer updateAuditMu.Unlock()
	name := stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log")
	if name == "" {
		name = "audit.log"
	}
	if !validUpdateAuditFilename(name) {
		return errors.New("audit log name is invalid")
	}
	path := filepath.Join(settings.directories.Log, name)
	auditID, recorded, err := updateAuditRecordID(path, action, version, details)
	if err != nil {
		return err
	}
	if !recorded {
		_, auditID, err = logrotation.AppendAuditRecordFormat(path, map[string]any{
			"severity": level, "category": "update", "event": action,
			"product": auditProductMetadata(),
			"target":  map[string]any{"type": "release", "id": version},
			"details": map[string]any{"version": version, "message": details},
			"actor":   map[string]any{"type": "system"},
			"result":  map[bool]string{true: "success", false: "failure"}[level != "error"],
		}, stringValueAtPath(settings.values, "logging.audit_log.format", "ocsf"))
		if err != nil {
			return err
		}
	}
	if err := mirrorUpdateAudit(settings, auditID, level, action, version, details); err != nil {
		fmt.Fprintln(os.Stderr, "WARN audit.mirror_failed event=update")
	}
	return nil
}

func mirrorUpdateAudit(settings serverSettings, auditID, level, action, version, details string) error {
	if auditID == "" {
		return errors.New("update audit identifier is empty")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := database.OpenRecovering(ctx, databaseConfigForSettings(settings, "server"))
	if err != nil {
		if store != nil {
			return errors.Join(err, store.Close())
		}
		return err
	}
	writeErr := store.Write(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM audit_log WHERE details LIKE ?)", "%audit_id="+auditID+"%").Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			return nil
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO audit_log (timestamp, level, category, action, target_type, target_id, details, success) VALUES (?, ?, 'update', ?, 'release', ?, ?, ?)", time.Now().UTC().Unix(), level, action, version, "audit_id="+auditID+" "+details, level != "error")
		return err
	})
	return errors.Join(writeErr, store.Close())
}

func recordUpdateFailureBeforeNotice(settings serverSettings, version, stage, reason string, notify func()) error {
	details := "failure_stage=" + stage + " reason=" + reason
	if err := appendUpdateAudit(settings, "error", "update.failed", version, details); err != nil {
		return fmt.Errorf("record update failure before notification: %w", err)
	}
	updateDirectory := filepath.Join(settings.directories.Data, "update")
	if info, err := os.Lstat(updateDirectory); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(updateDirectory, 0o700); err != nil {
			return fmt.Errorf("prepare update failure notice directory: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("inspect update failure notice directory: %w", err)
	} else if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("update failure notice directory is not a real directory")
	}
	if err := os.Chmod(updateDirectory, 0o700); err != nil {
		return fmt.Errorf("protect update failure notice directory: %w", err)
	}
	noticePath := filepath.Join(updateDirectory, "update_failed.notice")
	if _, err := os.Lstat(noticePath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect update failure notice: %w", err)
	}
	installPath := os.Args[0]
	if installPath == "" {
		installPath = "casai"
	}
	notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: version, InstallPath: installPath, FailureStage: stage, Reason: reason}
	if err := writePendingRecord(noticePath, notice); err != nil {
		return fmt.Errorf("persist update failure notice: %w", err)
	}
	if notify != nil {
		notify()
	}
	return nil
}

func updateAuditRecordID(path, action, version, details string) (string, bool, error) {
	file, err := openUpdateFileNoFollow(path, os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		entry, err := logrotation.DecodeAuditRecord(scanner.Bytes())
		if err != nil {
			return "", false, err
		}
		target, _ := entry["target"].(map[string]any)
		detailValues, _ := entry["details"].(map[string]any)
		if entry["event"] == action && target["id"] == version && detailValues["message"] == details {
			id, _ := entry["id"].(string)
			return id, true, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return "", false, err
	}
	return "", false, nil
}

func updateReadyMarker(state *updateBootState) error {
	if state == nil || state.version == "" {
		return nil
	}
	if !sameUpdateVersion(support.Version, state.version) {
		return errors.New("running update version does not match the attempt marker")
	}
	if state.expectedSHA256 != "" {
		executable, err := os.Executable()
		if err != nil {
			return err
		}
		if err := verifyPendingUpdateBinary(executable, updatePendingRecord{AttemptedSHA256: state.expectedSHA256}); err != nil {
			return err
		}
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
		file, err := openUpdateFileNoFollow(readyPath, os.O_RDWR)
		if err != nil {
			return err
		}
		syncErr := file.Sync()
		closeErr := file.Close()
		if syncErr != nil || closeErr != nil {
			return errors.Join(syncErr, closeErr)
		}
		if err := syncMaintenanceDirectory(state.directory); err != nil {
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

func recoverMalformedPendingRecord(settings serverSettings, executable, pendingPath, previousPath, noticePath, updateDir string, parseErr error) (*updateBootState, error) {
	pending := updatePendingRecord{
		PreviousVersion:  "unknown",
		AttemptedVersion: support.Version,
		InstallPath:      executable,
		FailureStage:     "pending_record",
		Reason:           parseErr.Error(),
	}
	if existing, existingErr := readPendingRecord(pendingPath); existingErr == nil && existing.InstallPath == executable && existing.FailureStage == "pending_record" && existing.PreviousSHA256 != "" {
		pending = existing
	}
	details := "previous_version=unknown attempted_version=" + support.Version + " failure_stage=pending_record reason=" + pending.Reason
	if _, previousErr := os.Lstat(previousPath); errors.Is(previousErr, os.ErrNotExist) && pending.PreviousSHA256 != "" {
		currentHash, hashErr := hashUpdateFile(executable)
		if hashErr != nil || currentHash != pending.PreviousSHA256 {
			return nil, errors.Join(errors.New("restored binary does not match malformed update recovery intent"), hashErr)
		}
		if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, details); err != nil {
			return nil, err
		}
		if err := writePendingRecord(noticePath, pending); err != nil {
			return nil, err
		}
		if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
			return nil, err
		}
		for _, markerPath := range []string{
			filepath.Join(updateDir, pending.AttemptedVersion+".ready"),
			filepath.Join(updateDir, pending.AttemptedVersion+".attempt"),
			filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed"),
		} {
			if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		if err := syncMaintenanceDirectory(updateDir); err != nil {
			return nil, err
		}
		return &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: noticePath}, nil
	} else if previousErr != nil && !errors.Is(previousErr, os.ErrNotExist) {
		return nil, previousErr
	}
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", support.Version, details); err != nil {
		return nil, err
	}
	if err := requireOwnedRegular(previousPath, currentUIDOrZero()); err != nil {
		return preserveMalformedPendingRollbackFailure(settings, pendingPath, noticePath, updateDir, pending, err)
	}
	if pending.PreviousSHA256 == "" {
		previousHash, hashErr := hashUpdateFile(previousPath)
		if hashErr != nil {
			return nil, hashErr
		}
		pending.PreviousSHA256 = previousHash
	}
	if err := writePendingRecord(pendingPath, pending); err != nil {
		return nil, err
	}
	if err := rollbackPendingUpdateBinary(executable, pending); err != nil {
		return preserveMalformedPendingRollbackFailure(settings, pendingPath, noticePath, updateDir, pending, err)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", support.Version, details); err != nil {
		return nil, err
	}
	if err := writePendingRecord(noticePath, pending); err != nil {
		return nil, err
	}
	if err := os.Remove(pendingPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, markerPath := range []string{
		filepath.Join(updateDir, support.Version+".ready"),
		filepath.Join(updateDir, support.Version+".attempt"),
		filepath.Join(updateDir, support.Version+".attempt.consumed"),
	} {
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if err := syncMaintenanceDirectory(filepath.Dir(executable)); err != nil {
		return nil, err
	}
	if err := syncMaintenanceDirectory(updateDir); err != nil {
		return nil, err
	}
	if err := executeUpdatedBinary(executable, os.Args, os.Environ()); err != nil {
		return nil, err
	}
	return nil, nil
}

func preserveMalformedPendingRollbackFailure(settings serverSettings, pendingPath, noticePath, updateDir string, pending updatePendingRecord, cause error) (*updateBootState, error) {
	failure := pending
	failure.FailureStage = "rollback"
	failure.Reason = "restore_failed"
	details := "previous_version=" + failure.PreviousVersion + " attempted_version=" + failure.AttemptedVersion + " failure_stage=rollback reason=restore_failed"
	if err := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(pendingPath, failure); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(noticePath, pending); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &pending, directory: updateDir}
	return state, errors.Join(cause, errors.New("update rollback failed; original pending record and recovery inputs were preserved"))
}

func preserveUntrustedPendingRecord(settings serverSettings, executable, noticePath, updateDir string, cause error) (*updateBootState, error) {
	notice := updatePendingRecord{
		PreviousVersion:  "unknown",
		AttemptedVersion: support.Version,
		InstallPath:      executable,
		FailureStage:     "pending_record",
		Reason:           "pending_record_untrusted",
	}
	details := "previous_version=unknown attempted_version=" + support.Version + " failure_stage=pending_record reason=pending_record_untrusted"
	if err := appendUpdateAudit(settings, "error", "update.failed", support.Version, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(noticePath, notice); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &notice, directory: updateDir}
	return state, fmt.Errorf("update pending record is unsafe; recovery inputs were preserved: %w", cause)
}

func preserveUpdateRollbackFailure(settings serverSettings, pendingPath, noticePath, updateDir string, pending updatePendingRecord, cause error) (*updateBootState, error) {
	pending.FailureStage = "rollback"
	pending.Reason = "restore_failed"
	details := "previous_version=" + pending.PreviousVersion + " attempted_version=" + pending.AttemptedVersion + " failure_stage=rollback reason=restore_failed"
	if err := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, details); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(pendingPath, pending); err != nil {
		return nil, errors.Join(cause, err)
	}
	if err := writePendingRecord(noticePath, pending); err != nil {
		return nil, errors.Join(cause, err)
	}
	state := &updateBootState{rolledBack: &pending, directory: updateDir}
	return state, errors.Join(cause, errors.New("update rollback failed; recovery inputs were preserved"))
}

func notifyUpdateFailure(state *updateBootState, settings serverSettings) {
	if state == nil || state.rolledBack == nil {
		return
	}
	noticePaths := []string{filepath.Join(state.directory, "update_failed.notice")}
	if state.failureNoticePath != "" {
		noticePaths = append(noticePaths, state.failureNoticePath)
	}
	if !notificationEventEnabled(settings.values, "update_failed") {
		if err := removeUpdateNotices(noticePaths...); err != nil {
			fmt.Fprintln(os.Stderr, "WARN update_failed notice cleanup failed")
		}
		return
	}
	record := state.rolledBack
	noticeContext, cancelNotice := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelNotice()
	smtpRuntime := servercontact.NewSMTPRuntime()
	probeSMTPRuntime(noticeContext, smtpRuntime, settings.values)
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values }, smtpRuntime)
	subject := "Update Failed - casai"
	body := fmt.Sprintf("casai could not install version %s. Previous version %s remains active. Failure stage: %s. Reason: %s.", record.AttemptedVersion, record.PreviousVersion, record.FailureStage, record.Reason)
	if err := attemptAndConsumeUpdateNotice(func() error {
		return sendUpdateEmail(noticeContext, notifier, settings, "update_failed", subject, body, map[string]string{
			"app_name": "casai", "version": record.AttemptedVersion, "stage": record.FailureStage, "reason": record.Reason,
		})
	}, noticePaths...); err != nil {
		fmt.Fprintln(os.Stderr, "WARN update_failed notification could not be sent")
	}
}

func notifyUpdateInstalled(state *updateBootState, settings serverSettings) {
	if state == nil || state.installed == nil {
		return
	}
	noticePath := filepath.Join(state.directory, "update_installed.notice")
	if !notificationEventEnabled(settings.values, "update_installed") {
		if err := removeUpdateNotices(noticePath); err != nil {
			fmt.Fprintln(os.Stderr, "WARN update_installed notice cleanup failed")
		}
		return
	}
	record := state.installed
	noticeContext, cancelNotice := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelNotice()
	smtpRuntime := servercontact.NewSMTPRuntime()
	probeSMTPRuntime(noticeContext, smtpRuntime, settings.values)
	notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values }, smtpRuntime)
	body := fmt.Sprintf("casai installed version %s. Previous version: %s.", record.AttemptedVersion, record.PreviousVersion)
	if err := attemptAndConsumeUpdateNotice(func() error {
		return sendUpdateEmail(noticeContext, notifier, settings, "update_installed", "Update Installed - casai", body, map[string]string{"previous_version": record.PreviousVersion, "new_version": record.AttemptedVersion})
	}, noticePath); err != nil {
		fmt.Fprintln(os.Stderr, "WARN update_installed notification could not be sent")
	}
}

func consumeStagedUpdateNotice(path string, enabled bool, send func(updatePendingRecord) error) error {
	directory := filepath.Dir(path)
	if err := cleanupClaimedUpdateNotices(directory); err != nil {
		return err
	}
	if !enabled {
		return removeUpdateNotices(path)
	}
	if send == nil {
		return errors.New("staged update notification sender is nil")
	}
	record, err := readPendingRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return attemptAndConsumeUpdateNotice(func() error { return send(record) }, path)
}

func notifyStagedUpdateNotice(settings serverSettings, path string) error {
	enabled := notificationEventEnabled(settings.values, "update_staged")
	return consumeStagedUpdateNotice(path, enabled, func(record updatePendingRecord) error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		smtpRuntime := servercontact.NewSMTPRuntime()
		probeSMTPRuntime(ctx, smtpRuntime, settings.values)
		notifier := servercontact.NewAdminNotifier(func() map[string]any { return settings.values }, smtpRuntime)
		body := fmt.Sprintf("casai version %s is staged. Restart the server to apply the update.", record.AttemptedVersion)
		return sendUpdateEmail(ctx, notifier, settings, "update_staged", "Update Staged - casai", body, map[string]string{"version": record.AttemptedVersion})
	})
}

func persistStagedUpdateNotice(settings serverSettings, path string, record updatePendingRecord) error {
	if err := appendUpdateAudit(settings, "info", "update.staged", record.AttemptedVersion, "version="+record.AttemptedVersion); err != nil {
		return err
	}
	return writePendingRecord(path, record)
}

func runStagedUpdateActions(supervised bool, notify, restart func() error) (error, error) {
	var notifyErr error
	if notify != nil {
		notifyErr = notify()
	}
	if !supervised || restart == nil {
		return notifyErr, nil
	}
	return notifyErr, restart()
}

func attemptAndConsumeUpdateNotice(send func() error, paths ...string) error {
	if send == nil {
		return errors.New("update notification sender is nil")
	}
	var claimed string
	for _, path := range paths {
		if path == "" {
			continue
		}
		claim := path + ".attempted"
		if _, err := os.Lstat(claim); err == nil {
			return removeUpdateNotices(path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := os.Rename(path, claim); err == nil {
			claimed = claim
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if claimed == "" {
		return nil
	}
	if err := syncMaintenanceDirectory(filepath.Dir(claimed)); err != nil {
		return errors.Join(err, removeUpdateNotices(claimed))
	}
	return errors.Join(send(), removeUpdateNotices(claimed))
}

func cleanupClaimedUpdateNotices(directory string) error {
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	changed := false
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".attempted") {
			continue
		}
		if err := os.Remove(filepath.Join(directory, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		} else if err == nil {
			changed = true
		}
	}
	if changed {
		return syncMaintenanceDirectory(directory)
	}
	return nil
}

func removeUpdateNotices(paths ...string) error {
	var cleanupErrors []error
	changedDirectories := make(map[string]bool)
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("remove update notice: %w", err))
		} else if err == nil {
			changedDirectories[filepath.Dir(path)] = true
		}
	}
	for directory := range changedDirectories {
		if err := syncMaintenanceDirectory(directory); err != nil {
			cleanupErrors = append(cleanupErrors, fmt.Errorf("sync update notice removal: %w", err))
		}
	}
	return errors.Join(cleanupErrors...)
}

func sendUpdateEmail(ctx context.Context, notifier *servercontact.AdminNotifier, settings serverSettings, template, subject, body string, variables map[string]string) error {
	values := settings.values
	if notifier == nil || !notifier.Available(values) || strings.TrimSpace(stringValueAtPath(values, "contact.admin.email", "")) == "" {
		return nil
	}
	appName := stringValueAtPath(values, "branding.title", "casai")
	fqdn := strings.TrimSpace(resolvedFQDN())
	if fqdn == "" {
		_, fqdn, _ = GetURLVars(nil)
	}
	appURL, _ := BuildStartupURL("/server")
	locale, err := i18n.Load(stringValueAtPath(values, "i18n.default_language", "en"))
	if err != nil {
		locale, _ = i18n.Load("en")
	}
	now := time.Now().UTC()
	variables["app_name"] = appName
	variables["app"] = appName
	variables["fqdn"] = fqdn
	variables["host"] = fqdn
	variables["app_url"] = appURL
	variables["url"] = appURL
	variables["timestamp"] = formatOperatorEmailTimestamp(values, now)
	variables["time"] = i18n.FormatTimeInZone(now, locale.Meta.Code, resolveServerTimeZone(os.Getenv, nil))
	variables["year"] = strconv.Itoa(now.Year())
	for _, key := range []string{"channel", "stage", "reason"} {
		if value := variables[key]; value != "" {
			prefix := "release." + key
			if key == "reason" {
				prefix = "release.failure_reason"
			}
			variables[key] = translateStableEmailValue(locale, prefix, value)
		}
	}
	if translatedSubject, translatedBody, translationErr := operatorEmailText(locale, template, variables); translationErr == nil {
		subject, body = translatedSubject, translatedBody
	}
	renderedSubject, renderedBody, err := renderBackupEmailTemplate(settings.directories.Config, template, subject, body, variables)
	if err != nil {
		return err
	}
	webhookEvent, ok := updateWebhookEvent(template)
	if !ok {
		return fmt.Errorf("update notification template %q has no webhook event", template)
	}
	return notifier.SendAdminEvent(ctx, webhookEvent, renderedSubject, renderedBody)
}

func updateWebhookEvent(template string) (string, bool) {
	switch template {
	case "update_failed":
		return "update.rollback_failed", true
	case "update_installed":
		return "update.installed", true
	case "update_staged":
		return "update.staged", true
	default:
		return "", false
	}
}

func translateStableEmailValue(locale i18n.Locale, prefix, value string) string {
	key := prefix + "." + value
	translated := locale.Text(key)
	if translated == key {
		return value
	}
	return translated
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
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	return syncMaintenanceDirectory(filepath.Dir(path))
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
	name := stringValueAtPath(settings.values, "logging.audit_log.file", "audit.log")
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
