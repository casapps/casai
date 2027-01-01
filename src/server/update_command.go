package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/casapps/casai/src/config"
	"github.com/casapps/casai/src/platform"
	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/scheduler"
	"github.com/casapps/casai/src/support"
)

const releaseAPIURL = "https://api.github.com/repos/casapps/casai/releases"

func RunUpdateCommand(ctx context.Context, args []string) error {
	action, remaining, err := parseUpdateCommand(args)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	overrides, err := parseStartupArgs(remaining)
	if err != nil {
		return commandError{code: 2, err: err}
	}
	explicitServerScope := hasFlag(remaining, "server")
	if runtime.GOOS == "windows" && platform.IsPrivileged() && windowsServiceInstalled(ctx) {
		overrides.serverScope = "system"
	} else if runtime.GOOS != "windows" && platform.IsPrivileged() && !explicitServerScope {
		overrides.serverScope = "system"
	}
	settings, err := resolveSettings(overrides, os.Getenv("LISTEN"), os.Getenv("PORT"), isAppContainer())
	if err != nil {
		return err
	}
	channel := stringValueAtPath(settings.values, "update.branch", "stable")
	if action == "help" {
		buildEpoch, _ := strconv.ParseInt(support.BuildEpoch, 10, 64)
		latest, available, checkErr := scheduler.CheckReleaseChannel(ctx, &http.Client{Timeout: 15 * time.Second}, releaseAPIURL, channel, support.Version, 0, time.Now().UTC(), time.Unix(buildEpoch, 0).UTC())
		if checkErr != nil {
			latest = "unavailable"
		} else if !available {
			latest = "current"
		}
		_, err := fmt.Fprintf(os.Stdout, "Update management:\n\ncheck                                 - Check for available updates\n                                        Compares current version with latest release\n\nyes                                   - Download and install update\n                                        Active user systemd/LaunchAgent services restart and\n                                        are supervised for readiness; without one, the next\n                                        server start applies the pending update.\n\nbranch <name>                         - Switch server update branch (server mode only)\n  stable                              - Stable releases (default)\n  beta                                - Beta/preview releases\n  devel                               - Devel builds (development)\n\nExamples:\n  casai --update check\n  casai --update yes\n  casai --update branch beta\n\nCurrent:\n  Version:  %s\n  Branch:   %s\n  Latest:   %s\n", support.Version, channel, latest)
		return err
	}
	if strings.HasPrefix(action, "branch=") {
		if overrides.serverScope != "system" && !explicitServerScope {
			return commandError{code: 2, err: errors.New("--update branch requires server mode")}
		}
		branch := strings.TrimPrefix(action, "branch=")
		if branch != "stable" && branch != "beta" && branch != "devel" {
			return commandError{code: 2, err: errors.New("update branch must be stable, beta, or devel")}
		}
		if err := config.WriteEffectiveConfigValue(settings.directories.Config, "update.branch", branch, settings.sources["update.branch"]); err != nil {
			return err
		}
		_, err := fmt.Fprintf(os.Stdout, "Update branch set to %s\n", branch)
		return err
	}
	if action != "check" && action != "yes" {
		return commandError{code: 2, err: fmt.Errorf("unknown update action %q", action)}
	}
	buildEpoch, _ := strconv.ParseInt(support.BuildEpoch, 10, 64)
	check := func() (string, bool, error) {
		return scheduler.CheckReleaseChannel(ctx, &http.Client{Timeout: 15 * time.Second}, releaseAPIURL, channel, support.Version, 0, time.Now().UTC(), time.Unix(buildEpoch, 0).UTC())
	}
	var latest string
	var available bool
	if action == "check" {
		latest, available, err = checkAndPersistManualUpdate(ctx, settings, channel, time.Now().UTC(), check)
	} else {
		latest, available, err = check()
	}
	if err != nil {
		return err
	}
	if action == "check" {
		if available {
			_, err = fmt.Fprintf(os.Stdout, "Update available: %s (current %s, branch %s)\n", latest, support.Version, channel)
		} else {
			_, err = fmt.Fprintf(os.Stdout, "Current: %s (branch %s)\n", support.Version, channel)
		}
		return err
	}
	if !available {
		_, err = fmt.Fprintln(os.Stdout, "Already up to date.")
		return err
	}
	if err := validateManualUpdateInstall(settings); err != nil {
		return err
	}
	if err := checkUpdateAudit(settings); err != nil {
		return fmt.Errorf("update audit prerequisite: %w", err)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := os.Lstat(executable + ".update-pending.json"); err == nil {
		return errors.New("an update is already pending; start or recover the server before staging another")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	updateDir := filepath.Join(settings.directories.Data, "update")
	if err := ensureUpdateDirectory(updateDir); err != nil {
		return err
	}
	if err := scheduler.StageRelease(ctx, nil, releaseAPIURL, latest, updateDir); err != nil {
		return recordManualUpdateFailure(settings, latest, "checksum", "release_download_failed", err)
	}
	if err := setUpdateStageOwner(settings, latest); err != nil {
		return recordManualUpdateFailure(settings, latest, "replace", "ownership_transfer_failed", err)
	}
	if settings.serverScope == "system" && runtime.GOOS == "windows" {
		return applyWindowsManualUpdate(ctx, settings, latest, updateDir)
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	return applyStagedUpdate(settings, executable, updateDir, executable+".previous")
}

func recordManualUpdateFailure(settings serverSettings, version, stage, reason string, cause error) error {
	updateDirectory := filepath.Join(settings.directories.Data, "update")
	cleanupErr := scheduler.DiscardStagedRelease(updateDirectory)
	auditErr := recordUpdateFailureBeforeNotice(settings, version, stage, reason, func() {
		notice := updatePendingRecord{PreviousVersion: support.Version, AttemptedVersion: version, InstallPath: os.Args[0], FailureStage: stage, Reason: reason}
		notifyUpdateFailure(&updateBootState{rolledBack: &notice, directory: updateDirectory}, settings)
	})
	return errors.Join(cause, cleanupErr, auditErr)
}

func checkAndPersistManualUpdate(ctx context.Context, settings serverSettings, channel string, checkedAt time.Time, check func() (string, bool, error)) (string, bool, error) {
	if check == nil {
		return "", false, errors.New("update check function is required")
	}
	latest, available, err := check()
	if err != nil {
		return "", false, err
	}
	if err := persistUpdateCheckResult(ctx, settings, channel, latest, available, checkedAt); err != nil {
		return "", false, fmt.Errorf("persist update check result: %w", err)
	}
	return latest, available, nil
}

func persistUpdateCheckResult(ctx context.Context, settings serverSettings, channel, latest string, available bool, checkedAt time.Time) error {
	if checkedAt.IsZero() {
		return errors.New("update check timestamp is required")
	}
	if latest == "" {
		latest = support.Version
	}
	store, err := database.Open(ctx, databaseConfigForSettings(settings, "server"))
	if err != nil {
		if store != nil {
			return errors.Join(err, store.Close())
		}
		return err
	}
	writeErr := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO update_check_state (id, channel, current_version, latest_version, available, checked_at) VALUES ('server', ?, ?, ?, ?, ?) ON CONFLICT(id) DO UPDATE SET channel = excluded.channel, current_version = excluded.current_version, latest_version = excluded.latest_version, available = excluded.available, checked_at = excluded.checked_at", channel, support.Version, latest, available, checkedAt.UTC().Unix())
		return err
	})
	return errors.Join(writeErr, store.Close())
}

func parseUpdateCommand(args []string) (string, []string, error) {
	index := -1
	for i, arg := range args {
		if arg == "--update" || strings.HasPrefix(arg, "--update=") {
			index = i
			break
		}
	}
	if index < 0 {
		return "", nil, errors.New("--update is required")
	}
	value := ""
	consumed := 1
	if strings.HasPrefix(args[index], "--update=") {
		value = strings.TrimPrefix(args[index], "--update=")
	} else if index+1 < len(args) {
		value = args[index+1]
		consumed++
	}
	if value == "" {
		return "help", append(args[:index], args[index+consumed:]...), nil
	}
	branch := ""
	if value == "branch" {
		if index+consumed >= len(args) {
			return "", nil, errors.New("--update branch requires a channel")
		}
		branch = args[index+consumed]
		consumed++
	}
	remaining := append([]string(nil), args[:index]...)
	remaining = append(remaining, args[index+consumed:]...)
	if value == "--help" || value == "help" {
		return "help", remaining, nil
	}
	if branch != "" {
		return "branch=" + branch, remaining, nil
	}
	return value, remaining, nil
}

func validateManualUpdateInstall(settings serverSettings) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	path, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("update install path must be a regular non-symlink file")
	}
	if settings.serverScope == "system" {
		if !platform.IsPrivileged() {
			return errors.New("system update requires an elevated prompt")
		}
		return nil
	}
	if runtime.GOOS == "windows" {
		return validateWindowsUserInstall(path)
	}
	owner, known := updateFileOwner(path, info)
	uid, uidKnown := currentUpdateUID()
	parent, parentErr := os.Stat(filepath.Dir(path))
	parentOwner, parentKnown := updateFileOwner(filepath.Dir(path), parent)
	if !known || !uidKnown || owner != uid || parentErr != nil || !parentKnown || parentOwner != uid || parent.Mode().Perm()&0o200 == 0 {
		return errors.New("user update requires ownership of the executable in an owner-writable directory")
	}
	return nil
}

func ensureUpdateDirectory(directory string) error {
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(directory)
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("update staging path must be a real directory")
	}
	return nil
}
