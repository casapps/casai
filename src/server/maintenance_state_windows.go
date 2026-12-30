//go:build windows

package server

import (
	"errors"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func protectMaintenanceStateFile(path string) error {
	identity, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	serviceSID := identity.User.Sid
	systemSID, err := windows.StringToSid("S-1-5-18")
	if err != nil {
		return err
	}
	adminsSID, err := windows.StringToSid("S-1-5-32-544")
	if err != nil {
		return err
	}
	entries := []windows.EXPLICIT_ACCESS{
		{AccessPermissions: windows.GENERIC_ALL, AccessMode: windows.SET_ACCESS, Trustee: windows.TRUSTEE{TrusteeForm: windows.TRUSTEE_IS_SID, TrusteeType: windows.TRUSTEE_IS_USER, TrusteeValue: windows.TrusteeValueFromSID(serviceSID)}},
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
	return verifyMaintenanceStateACL(path, serviceSID, systemSID, adminsSID)
}

func maintenanceStateFilePrivate(path string, info os.FileInfo) bool {
	return info.Mode().IsRegular() && verifyMaintenanceStateACLPath(path) == nil
}

func verifyMaintenanceStateACLPath(path string) error {
	identity, err := windows.GetCurrentProcessToken().GetTokenUser()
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
	return verifyMaintenanceStateACL(path, identity.User.Sid, systemSID, adminsSID)
}

func verifyMaintenanceStateACL(path string, serviceSID, systemSID, adminsSID *windows.SID) error {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	control, _, err := descriptor.Control()
	if err != nil {
		return err
	}
	if control&windows.SE_DACL_PROTECTED == 0 {
		return errors.New("maintenance state ACL is inheritable")
	}
	acl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	if acl == nil || acl.AceCount != 3 {
		return errors.New("maintenance state ACL has unexpected entries")
	}
	want := map[string]bool{serviceSID.String(): true, systemSID.String(): true, adminsSID.String(): true}
	for index := uint16(0); index < acl.AceCount; index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, uint32(index), &ace); err != nil {
			return err
		}
		if ace == nil || ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags != 0 || ace.Mask != windows.GENERIC_ALL {
			return errors.New("maintenance state ACL grants unexpected access")
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !want[sid.String()] {
			return errors.New("maintenance state ACL grants access to an unexpected identity")
		}
		delete(want, sid.String())
	}
	if len(want) != 0 {
		return errors.New("maintenance state ACL is missing a required identity")
	}
	return nil
}
