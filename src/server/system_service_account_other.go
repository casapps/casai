//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !windows

package server

import "context"

func prepareSystemServiceAccount(context.Context, serverSettings) error {
	return nil
}
