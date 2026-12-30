//go:build !windows

package server

import (
	"errors"

	"github.com/casapps/casai/src/platform"
)

func verifySystemWebChildIdentity() error {
	if platform.IsPrivileged() {
		return errors.New("system web child did not drop to its restricted identity")
	}
	return nil
}
