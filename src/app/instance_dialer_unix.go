//go:build !windows

package app

import (
	"context"
	"io"
	"net"
)

type UnixSocketDialer struct{ Dialer net.Dialer }

func defaultInstanceDialer() SocketDialer { return UnixSocketDialer{} }

func systemBrokerPath() string { return "/var/run/casapps/casai/casai_server.sock" }

func (dialer UnixSocketDialer) DialContext(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	connection, err := dialer.Dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if err := verifySocketPeer(connection, path); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}
