//go:build !windows && !linux && !darwin && !freebsd

package app

import (
	"errors"
	"net"
)

func verifySocketPeer(net.Conn, string) error {
	return errors.New("peer credential checks are unavailable on this platform")
}
