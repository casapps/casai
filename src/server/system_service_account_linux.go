//go:build linux

package server

import "context"

func prepareSystemServiceAccount(ctx context.Context, settings serverSettings) error {
	_, err := ensureLinuxSystemWebAccount(ctx, settings.directories.Data)
	return err
}
