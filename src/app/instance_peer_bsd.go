//go:build darwin || freebsd

package app

import (
	"errors"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

func verifySocketPeer(connection net.Conn, path string) error {
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return errors.New("local socket peer identity is unavailable")
	}
	raw, err := unixConnection.SyscallConn()
	if err != nil {
		return err
	}
	var peerUID uint32
	var peerErr error
	if err := raw.Control(func(fd uintptr) {
		credential, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		peerErr = err
		if err == nil {
			peerUID = credential.Uid
		}
	}); err != nil {
		return err
	}
	if peerErr != nil {
		return peerErr
	}
	if path == systemBrokerPath() {
		if peerUID != 0 {
			return errors.New("system instance broker peer is not trusted")
		}
		return nil
	}
	if peerUID != uint32(os.Geteuid()) {
		return errors.New("instance socket peer is not owned by this user")
	}
	return nil
}
