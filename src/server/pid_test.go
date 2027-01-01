package server

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestAcquireServerPIDAndCleanup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	cleanup, err := acquireServerPID(serverSettings{pidFile: path, pidEnabled: true}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup == nil {
		t.Fatal("PID cleanup is nil")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("PID file contains %q", data)
	}
	if _, err := acquireServerPID(serverSettings{pidFile: path, pidEnabled: true}, false, false); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second acquire error = %v, want already running", err)
	}
	if err := cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("PID file remains after cleanup: %v", err)
	}
}

func TestAcquireServerPIDReplacesStaleRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(path, []byte("2147483647"), 0o600); err != nil {
		t.Fatal(err)
	}
	cleanup, err := acquireServerPID(serverSettings{pidFile: path, pidEnabled: true}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cleanup(); err != nil {
			t.Errorf("cleanup PID file: %v", err)
		}
	}()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("stale PID was not replaced: %q", data)
	}
}

func TestAcquireServerPIDHonorsSkipRules(t *testing.T) {
	for _, settings := range []serverSettings{
		{pidFile: filepath.Join(t.TempDir(), "disabled.pid"), pidEnabled: false},
		{pidFile: filepath.Join(t.TempDir(), "container.pid"), pidEnabled: true},
	} {
		container := settings.pidEnabled
		if !settings.pidEnabled {
			container = false
		}
		cleanup, err := acquireServerPID(settings, false, container)
		if err != nil || cleanup != nil {
			t.Fatalf("skip result = (cleanup present: %t, %v), want (false, nil)", cleanup != nil, err)
		}
	}
}

func TestServerPIDRecognizesCurrentProcess(t *testing.T) {
	if !serverPIDProcessRunning(os.Getpid()) {
		t.Fatal("current process is not detected as running")
	}
	if !serverPIDIsOwnProcess(os.Getpid()) {
		t.Fatal("current process is not recognized as this binary")
	}
}

func TestSystemWebChildDoesNotRejectItsParentPID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	overrides := startupOverrides{serverScope: "system", pidFile: path, pidFileSet: true}
	if err := checkRuntimeEarlyServerPID(overrides, false, nil); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("parent PID check error = %v, want already running", err)
	}
	if err := checkRuntimeEarlyServerPID(overrides, false, &systemWebChildRuntime{}); err != nil {
		t.Fatalf("system web child rejected parent PID: %v", err)
	}
}

func TestAcquireServerPIDLeavesWrongTypeInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.pid")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := acquireServerPID(serverSettings{pidFile: path, pidEnabled: true}, false, false); err == nil || !strings.Contains(err.Error(), "wrong type") {
		t.Fatalf("wrong type error = %v", err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("wrong-type PID path changed: info=%v error=%v", info, err)
	}
}
