//go:build windows

package server

import (
	"errors"

	"golang.org/x/sys/windows"
)

func verifySystemWebChildIdentity() error {
	token := windows.GetCurrentProcessToken()
	identity, err := token.GetTokenUser()
	if err != nil || identity.User.Sid.String() != "S-1-5-18" {
		return errors.New("system web child identity is invalid")
	}
	restricted, err := token.IsRestricted()
	if err != nil || !restricted {
		return errors.New("system web child did not receive a restricted token")
	}
	return nil
}
