//go:build darwin || freebsd || openbsd || netbsd

package server

import "context"

func prepareSystemServiceAccount(ctx context.Context, settings serverSettings) error {
	_, err := ensureUnixSystemWebAccount(ctx, settings.directories.Data)
	return err
}
