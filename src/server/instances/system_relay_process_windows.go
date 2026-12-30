//go:build windows

package instances

import (
	"errors"
	"os/exec"
	"os/user"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureSystemUserProcess(command *exec.Cmd, account *user.User, uid string) (func(), error) {
	serviceUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || serviceUser.User.Sid.String() != "S-1-5-18" {
		return nil, errors.New("system relay launcher requires LocalSystem")
	}
	if account.Uid != uid || !strings.HasPrefix(uid, "S-") {
		return nil, errors.New("system relay SID is invalid")
	}
	var sessions *windows.WTS_SESSION_INFO
	var count uint32
	if err := windows.WTSEnumerateSessions(0, 0, 1, &sessions, &count); err != nil {
		return nil, errors.New("logged-on system user sessions are unavailable")
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(sessions)))
	var selected windows.Token
	for _, session := range unsafe.Slice(sessions, int(count)) {
		if session.State != windows.WTSActive && session.State != windows.WTSDisconnected {
			continue
		}
		var token windows.Token
		if err := windows.WTSQueryUserToken(session.SessionID, &token); err != nil {
			continue
		}
		identity, err := token.GetTokenUser()
		if err == nil && identity.User.Sid.String() == uid {
			selected = token
			break
		}
		_ = token.Close()
	}
	if selected == 0 {
		return nil, errors.New("system user has no active logon session")
	}
	var environment *uint16
	if err := windows.CreateEnvironmentBlock(&environment, selected, false); err != nil {
		_ = selected.Close()
		return nil, errors.New("system user environment is unavailable")
	}
	command.Env = decodeSystemEnvironment(environment)
	_ = windows.DestroyEnvironmentBlock(environment)
	if len(command.Env) == 0 {
		_ = selected.Close()
		return nil, errors.New("system user environment is invalid")
	}
	command.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(selected)}
	return func() { _ = selected.Close() }, nil
}

func decodeSystemEnvironment(block *uint16) []string {
	if block == nil {
		return nil
	}
	result := make([]string, 0, 64)
	value := make([]uint16, 0, 128)
	for index := 0; index < 32768; index++ {
		character := *(*uint16)(unsafe.Add(unsafe.Pointer(block), uintptr(index)*2))
		if character != 0 {
			value = append(value, character)
			continue
		}
		if len(value) == 0 {
			break
		}
		result = append(result, windows.UTF16ToString(value))
		value = value[:0]
	}
	return result
}
