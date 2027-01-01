package server

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestStartupInstanceLockAllowsSharedStartsButBlocksResetUpgrade(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shared-to-exclusive locking semantics are platform-specific")
	}
	configDir := filepath.Join(t.TempDir(), "config")
	first, err := acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := first.close(); err != nil {
			t.Errorf("release first instance lock: %v", err)
		}
	})
	second, err := acquireStartupInstanceLock(configDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := second.close(); err != nil {
			t.Errorf("release second instance lock: %v", err)
		}
	})
	if err := first.acquireExclusiveForReset(); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("exclusive reset upgrade error = %v, want already running", err)
	}
}

func TestEarlyPIDCheckDoesNotMutateStalePIDFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	overrides := startupOverrides{serverScope: "user", pidFile: path, pidFileSet: true}
	if err := checkEarlyServerPID(overrides, false); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "not-a-pid\n" {
		t.Fatalf("early PID check changed stale file to %q", contents)
	}
}
