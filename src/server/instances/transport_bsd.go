//go:build darwin || freebsd

package instances

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"
)

type UserBroker struct {
	listener  *net.UnixListener
	broker    *Broker
	ownerUID  uint32
	system    bool
	closeOnce sync.Once
}

type InstanceSocket struct {
	listener *net.UnixListener
	host     *InstanceHost
}

func StartUserBroker(socketPath, registryPath string, status ...func() any) (*UserBroker, error) {
	current, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("resolve current system user: %w", err)
	}
	uid, err := strconv.ParseUint(current.Uid, 10, 32)
	if err != nil {
		return nil, errors.New("current user has an invalid UID")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(socketPath), 0700); err != nil {
		return nil, fmt.Errorf("protect socket directory: %w", err)
	}
	if _, err := net.DialTimeout("unix", socketPath, 250000000); err == nil {
		return nil, errors.New("user instance broker is already running")
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale broker socket: %w", err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen for local instance clients: %w", err)
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("protect broker socket: %w", err)
	}
	registry, err := OpenRegistry(registryPath)
	if err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, err
	}
	server := &UserBroker{listener: listener, broker: NewBroker(registry, status...), ownerUID: uint32(uid)}
	go server.accept()
	return server, nil
}

func StartSystemBroker(socketPath, registryPath string, status ...func() any) (*UserBroker, error) {
	if os.Geteuid() != 0 {
		return nil, errors.New("system instance broker requires root")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0755); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(socketPath), 0755); err != nil {
		return nil, err
	}
	if _, err := net.DialTimeout("unix", socketPath, 250000000); err == nil {
		return nil, errors.New("system instance broker is already running")
	}
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0666); err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, err
	}
	registry, err := OpenRegistry(registryPath)
	if err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, err
	}
	server := &UserBroker{listener: listener, broker: NewBroker(registry, status...), system: true}
	go server.accept()
	return server, nil
}

func (server *UserBroker) Close() error {
	var closeErr error
	server.closeOnce.Do(func() {
		closeErr = server.listener.Close()
		if err := os.Remove(server.listener.Addr().String()); err != nil && !errors.Is(err, os.ErrNotExist) && closeErr == nil {
			closeErr = err
		}
	})
	return closeErr
}

// Registry returns the durable registry owned by this broker.
func (server *UserBroker) Registry() *Registry {
	if server == nil || server.broker == nil {
		return nil
	}
	return server.broker.Registry
}

func (server *UserBroker) accept() {
	for {
		connection, err := server.listener.AcceptUnix()
		if err != nil {
			return
		}
		uid, err := peerUID(connection)
		if err != nil || (!server.system && uid != server.ownerUID) {
			_ = connection.Close()
			continue
		}
		userRecord, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
		if err != nil {
			_ = connection.Close()
			continue
		}
		go server.broker.serveConnWithUID(connection, userRecord.Username, userRecord.Uid)
	}
}

func peerUID(connection *net.UnixConn) (uint32, error) {
	raw, err := connection.SyscallConn()
	if err != nil {
		return 0, err
	}
	var uid uint32
	var controlErr error
	if err := raw.Control(func(fd uintptr) {
		credential, getErr := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
		controlErr = getErr
		if getErr == nil {
			uid = credential.Uid
		}
	}); err != nil {
		return 0, err
	}
	return uid, controlErr
}

func StartInstanceSocket(socketPath string, host *InstanceHost) (*InstanceSocket, error) {
	if host == nil {
		return nil, errors.New("instance host is required")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0700); err != nil {
		return nil, fmt.Errorf("create instance socket directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(socketPath), 0700); err != nil {
		return nil, fmt.Errorf("protect instance socket directory: %w", err)
	}
	if _, err := net.DialTimeout("unix", socketPath, 250000000); err == nil {
		return nil, errors.New("instance socket is already active")
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("instance socket path is occupied by a non-socket file")
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, fmt.Errorf("remove stale instance socket: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socketPath, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socketPath, 0600); err != nil {
		_ = listener.Close()
		_ = os.Remove(socketPath)
		return nil, err
	}
	socket := &InstanceSocket{listener: listener, host: host}
	go socket.accept()
	return socket, nil
}

func (socket *InstanceSocket) accept() {
	for {
		connection, err := socket.listener.AcceptUnix()
		if err != nil {
			return
		}
		uid, err := peerUID(connection)
		if err != nil || uid != uint32(os.Geteuid()) {
			_ = connection.Close()
			continue
		}
		go socket.host.ServeConn(connection, socket.host.Owner)
	}
}

func (socket *InstanceSocket) Close() error {
	closeErr := socket.listener.Close()
	if err := os.Remove(socket.listener.Addr().String()); err != nil && !errors.Is(err, os.ErrNotExist) && closeErr == nil {
		closeErr = err
	}
	return closeErr
}
