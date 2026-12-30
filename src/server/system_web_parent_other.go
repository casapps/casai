//go:build !linux && !windows && !darwin && !freebsd && !openbsd && !netbsd

package server

import (
	"context"
	"errors"
)

func runPlatformSystemWebParent(context.Context, startupOverrides) error {
	return errors.New("system web child privilege separation is not available on this platform")
}
