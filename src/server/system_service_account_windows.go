//go:build windows

package server

import "context"

func prepareSystemServiceAccount(context.Context, serverSettings) error {
	return nil
}
