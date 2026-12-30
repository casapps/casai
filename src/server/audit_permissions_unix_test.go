//go:build !windows

package server

import (
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"testing"
)

func TestPrepareSystemAuditPermissionsAppliesConfiguredGroup(t *testing.T) {
	directory := t.TempDir()
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.Atoi(current.Uid)
	if err != nil {
		t.Fatal(err)
	}
	gid, err := strconv.Atoi(current.Gid)
	if err != nil {
		t.Fatal(err)
	}
	group, err := user.LookupGroupId(strconv.Itoa(gid))
	if err != nil {
		t.Skipf("current group cannot be looked up: %v", err)
	}
	if err := prepareSystemAuditPermissions(directory, "audit.log", group.Name, uid, gid); err != nil {
		t.Fatal(err)
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o750 || directoryInfo.Mode()&os.ModeSetgid == 0 {
		t.Fatalf("group log directory mode = %v, want 2750", directoryInfo.Mode())
	}
	if fileInfo.Mode().Perm() != 0o640 {
		t.Fatalf("group audit file mode = %04o, want 0640", fileInfo.Mode().Perm())
	}
}

func TestPrepareSystemAuditPermissionsFallsBackAndRejectsSymlink(t *testing.T) {
	directory := t.TempDir()
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	uid, err := strconv.Atoi(current.Uid)
	if err != nil {
		t.Fatal(err)
	}
	gid, err := strconv.Atoi(current.Gid)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareSystemAuditPermissions(directory, "audit.log", "", uid, gid); err != nil {
		t.Fatal(err)
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(filepath.Join(directory, "audit.log"))
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o755 || directoryInfo.Mode()&os.ModeSetgid != 0 || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("private fallback permissions = directory %v file %04o", directoryInfo.Mode(), fileInfo.Mode().Perm())
	}
	target := filepath.Join(directory, "target")
	if err := os.WriteFile(target, []byte("do not replace"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(directory, "audit.log")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(directory, "audit.log")); err != nil {
		t.Fatal(err)
	}
	if err := prepareSystemAuditPermissions(directory, "audit.log", "", uid, gid); err == nil {
		t.Fatal("symlinked audit file was accepted")
	}
	contents, err := os.ReadFile(target)
	if err != nil || string(contents) != "do not replace" {
		t.Fatalf("symlink target = %q, err=%v", contents, err)
	}
}

func TestPrepareUserAuditPermissionsRestoresPrivateModes(t *testing.T) {
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "audit.log")
	if err := os.WriteFile(path, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := prepareUserAuditPermissions(directory, "audit.log"); err != nil {
		t.Fatal(err)
	}
	directoryInfo, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if directoryInfo.Mode().Perm() != 0o700 || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("user audit permissions = directory %04o file %04o", directoryInfo.Mode().Perm(), fileInfo.Mode().Perm())
	}
}
