package server

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/casapps/casai/src/config"
)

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

func TestCheckUpdateAuditAndOwnedRegularFile(t *testing.T) {
	directory := t.TempDir()
	settings := serverSettings{directories: config.Directories{Log: directory}, values: map[string]any{"log": map[string]any{"audit": map[string]any{"file": "audit.log"}}}}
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
	settings.values["log"].(map[string]any)["audit"].(map[string]any)["file"] = "../audit.log"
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
	state := &updateBootState{version: "1.2.3", directory: directory}
	if err := updateReadyMarker(state); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "1.2.3.ready")
	if !state.ready.Load() || !markerReady(path, "1.2.3", currentUIDOrZero()) || markerReady(path, "1.2.4", currentUIDOrZero()) {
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

func TestAppendUpdateAuditUsesValidatedFileName(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "audit.log")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := serverSettings{directories: config.Directories{Log: directory}, values: map[string]any{"log": map[string]any{"audit": map[string]any{"file": "audit.log"}}}}
	if err := appendUpdateAudit(settings, "info", "update.installed", "1.2.3", "version=1.2.3"); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(content), `"event":"update.installed"`) || !strings.Contains(string(content), `"version":"1.2.3"`) || !strings.Contains(string(content), `"prev":"`+strings.Repeat("0", 64)+`"`) {
		t.Fatalf("audit content = %q, %v", content, err)
	}
	settings.values["log"].(map[string]any)["audit"].(map[string]any)["file"] = "../outside.log"
	if err := appendUpdateAudit(settings, "info", "update.installed", "1.2.3", ""); err == nil {
		t.Fatal("appendUpdateAudit accepted a path as an audit filename")
	}
}
