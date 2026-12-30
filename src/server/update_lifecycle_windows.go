//go:build windows

package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func openUpdateFileNoFollow(path string, flags int) (*os.File, error) {
	access := uint32(syscall.GENERIC_READ)
	if flags&os.O_APPEND != 0 {
		access = syscall.FILE_APPEND_DATA | syscall.GENERIC_READ
	}
	handle, err := syscall.CreateFile(syscall.StringToUTF16Ptr(path), access, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), path)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, errors.New("update input is not a regular file")
	}
	return file, nil
}

func updateFileOwner(path string, info os.FileInfo) (string, bool) {
	if info == nil || !info.Mode().IsRegular() {
		return "", false
	}
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return "", false
	}
	owner, _, err := descriptor.Owner()
	if err != nil || owner == nil {
		return "", false
	}
	return owner.String(), true
}

func currentUpdateUID() (string, bool) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		return "", false
	}
	return user.User.Sid.String(), true
}

func expectedWindowsServiceUID() (string, error) {
	sid, _, _, err := windows.LookupSID("", "NT SERVICE\\casai")
	if err != nil {
		return "", err
	}
	return sid.String(), nil
}

func executeUpdatedBinary(path string, args, env []string) error {
	command := exec.Command(path, args[1:]...)
	command.Env = env
	if err := command.Start(); err != nil {
		return err
	}
	return nil
}

func replaceUpdatedBinary(protected, current, previous string) error {
	if err := os.Remove(previous); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(current, previous); err != nil {
		return err
	}
	if err := os.Rename(protected, current); err != nil {
		_ = os.Rename(previous, current)
		return err
	}
	return nil
}

func validateWindowsUserInstall(path string) error {
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	fileSID, err := ownerSID(path)
	if err != nil {
		return err
	}
	if !fileSID.Equals(current.User.Sid) {
		return errors.New("user update requires ownership of the executable")
	}
	directorySID, err := ownerSID(filepath.Dir(path))
	if err != nil {
		return err
	}
	if !directorySID.Equals(current.User.Sid) {
		return errors.New("user update requires ownership of the executable directory")
	}
	directoryPath, err := windows.UTF16PtrFromString(filepath.Dir(path))
	if err != nil {
		return err
	}
	directoryHandle, err := windows.CreateFile(directoryPath, windows.FILE_WRITE_DATA, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return errors.New("user update requires an owner-writable executable directory")
	}
	_ = windows.CloseHandle(directoryHandle)
	return nil
}

func ownerSID(path string) (*windows.SID, error) {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil, err
	}
	owner, _, err := descriptor.Owner()
	return owner, err
}

func setWindowsUpdateOwner(path string, service bool) error {
	var owner *windows.SID
	if service {
		var err error
		owner, _, _, err = windows.LookupSID("", "NT SERVICE\\casai")
		if err != nil {
			return err
		}
	} else {
		user, err := windows.GetCurrentProcessToken().GetTokenUser()
		if err != nil {
			return err
		}
		owner = user.User.Sid
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, owner, nil, nil, nil)
}

func writeWindowsUserAttempt(directory, version string) error {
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
	return setWindowsUpdateOwner(path, false)
}

func runWindowsUserUpdate(ctx context.Context, settings serverSettings, executable, updateDir string, pending updatePendingRecord, args, env []string) error {
	command := exec.Command(executable, args[1:]...)
	command.Env = env
	if err := command.Start(); err != nil {
		return err
	}
	if err := waitWindowsUpdateReady(ctx, updateDir, pending.AttemptedVersion); err == nil {
		if err := appendUpdateAudit(settings, "info", "update.installed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" version="+pending.AttemptedVersion); err != nil {
			return err
		}
		for _, path := range []string{executable + ".update-pending.json", executable + ".previous", filepath.Join(updateDir, pending.AttemptedVersion+".ready"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")} {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	_ = command.Process.Kill()
	pending.FailureStage = "readiness"
	pending.Reason = "candidate_not_ready"
	if err := appendUpdateAudit(settings, "warn", "update.rollback_started", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); err != nil {
		return err
	}
	if err := rollbackUpdate(executable, executable+".previous"); err != nil {
		pending.FailureStage, pending.Reason = "rollback", "restore_failed"
		if auditErr := appendUpdateAudit(settings, "error", "update.rollback_failed", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage=rollback reason=restore_failed"); auditErr != nil {
			return errors.Join(err, auditErr)
		}
		if recordErr := writePendingRecord(executable+".update-pending.json", pending); recordErr != nil {
			return errors.Join(err, recordErr)
		}
		if noticeErr := writeWindowsRollbackNoticeFor(updateDir, pending, false); noticeErr != nil {
			return errors.Join(err, noticeErr)
		}
		state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}
		notifyUpdateFailure(state, settings)
		return fmt.Errorf("Windows per-user update rollback failed; recovery inputs were preserved: %w", err)
	}
	if err := appendUpdateAudit(settings, "warn", "update.rolled_back", pending.AttemptedVersion, "previous_version="+pending.PreviousVersion+" attempted_version="+pending.AttemptedVersion+" failure_stage="+pending.FailureStage+" reason="+pending.Reason); err != nil {
		return err
	}
	if err := writeWindowsRollbackNoticeFor(updateDir, pending, false); err != nil {
		return err
	}
	state := &updateBootState{rolledBack: &pending, directory: updateDir, failureNoticePath: filepath.Join(updateDir, pending.AttemptedVersion+".rolled_back")}
	notifyUpdateFailure(state, settings)
	for _, path := range []string{executable + ".update-pending.json", filepath.Join(updateDir, pending.AttemptedVersion+".ready"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt"), filepath.Join(updateDir, pending.AttemptedVersion+".attempt.consumed")} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func protectWindowsInstallDirectory(path string) error {
	serviceSID, _, _, err := windows.LookupSID("", "NT SERVICE\\casai")
	if err != nil {
		return err
	}
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		return err
	}
	adminsSID, err := windows.StringToSid("S-1-5-32-544")
	if err != nil {
		return err
	}
	inheritance := uint32(windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT)
	entries := []windows.EXPLICIT_ACCESS{
		{AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE, AccessMode: windows.SET_ACCESS, Inheritance: inheritance, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(serviceSID)}},
		{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.SET_ACCESS, Inheritance: inheritance, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(systemSID)}},
		{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.SET_ACCESS, Inheritance: inheritance, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(adminsSID)}},
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	return verifyWindowsInstallDirectoryACL(path, serviceSID, systemSID, adminsSID, inheritance)
}

func verifyWindowsInstallDirectoryACL(path string, serviceSID, systemSID, adminsSID *windows.SID, inheritance uint32) error {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := descriptor.Control()
	if err != nil {
		return err
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("Windows install directory ACL is inheritable")
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if acl == nil || acl.AceCount != 3 {
		return errors.New("Windows install directory ACL has unexpected entries")
	}
	want := map[string]windows.ACCESS_MASK{
		serviceSID.String(): windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE,
		systemSID.String():  windows.GENERIC_ALL,
		adminsSID.String():  windows.GENERIC_ALL,
	}
	for index := uint16(0); index < acl.AceCount; index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(index), &ace); err != nil {
			return err
		}
		if ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || uint32(ace.Header.AceFlags) != inheritance {
			return errors.New("Windows install directory ACL has an unexpected ACE")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		mask, ok := want[sid.String()]
		if !ok || ace.Mask != mask {
			return errors.New("Windows install directory ACL grants unexpected access")
		}
		delete(want, sid.String())
	}
	if len(want) != 0 {
		return errors.New("Windows install directory ACL is missing a required identity")
	}
	return nil
}

func protectWindowsInstallFile(path string) error {
	serviceSID, _, _, err := windows.LookupSID("", "NT SERVICE\\casai")
	if err != nil {
		return err
	}
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		return err
	}
	adminsSID, err := windows.StringToSid("S-1-5-32-544")
	if err != nil {
		return err
	}
	entries := []windows.EXPLICIT_ACCESS{
		{AccessPermissions: windows.FILE_GENERIC_READ | windows.FILE_GENERIC_EXECUTE, AccessMode: windows.SET_ACCESS, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(serviceSID)}},
		{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.SET_ACCESS, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(systemSID)}},
		{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.SET_ACCESS, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_WELL_KNOWN_GROUP, TrusteeValue: windows.TrusteeValueFromSID(adminsSID)}},
	}
	acl, err := windows.ACLFromEntries(entries, nil)
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		return err
	}
	return verifyWindowsInstallDirectoryACL(path, serviceSID, systemSID, adminsSID, 0)
}
