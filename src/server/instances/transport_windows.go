//go:build windows

package instances

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const userPipePrefix = `\\.\pipe\casai-`

type UserBroker struct {
	pipeName  string
	broker    *Broker
	ownerSID  string
	system    bool
	closed    chan struct{}
	closeOnce sync.Once
}

type InstanceSocket struct {
	pipeName  string
	host      *InstanceHost
	ownerSID  string
	closed    chan struct{}
	closeOnce sync.Once
}

func StartUserBroker(_ string, registryPath string, status ...func() any) (*UserBroker, error) {
	currentToken := windows.GetCurrentProcessToken()
	currentUser, err := currentToken.GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("resolve current security identity: %w", err)
	}
	current, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("resolve current system user: %w", err)
	}
	name := userPipePrefix + current.Username + `-server`
	registry, err := OpenRegistry(registryPath)
	if err != nil {
		return nil, err
	}
	server := &UserBroker{pipeName: name, broker: NewBroker(registry, status...), ownerSID: currentUser.User.Sid.String(), closed: make(chan struct{})}
	go server.accept()
	return server, nil
}

func StartSystemBroker(_ string, registryPath string, status ...func() any) (*UserBroker, error) {
	currentUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || currentUser.User.Sid.String() != "S-1-5-18" {
		return nil, errors.New("system instance broker requires LocalSystem")
	}
	registry, err := OpenRegistry(registryPath)
	if err != nil {
		return nil, err
	}
	server := &UserBroker{pipeName: userPipePrefix + "server", broker: NewBroker(registry, status...), system: true, closed: make(chan struct{})}
	go server.accept()
	return server, nil
}

func (server *UserBroker) Close() error {
	server.closeOnce.Do(func() { close(server.closed) })
	return nil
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
		select {
		case <-server.closed:
			return
		default:
		}
		pipe, err := server.createPipe()
		if err != nil {
			return
		}
		err = windows.ConnectNamedPipe(windows.Handle(pipe.Fd()), nil)
		if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			_ = pipe.Close()
			continue
		}
		username, uid, err := verifyNamedPipePeer(windows.Handle(pipe.Fd()), server.ownerSID)
		if err != nil {
			_ = pipe.Close()
			continue
		}
		go server.broker.serveConnWithUID(pipe, username, uid)
	}
}

func (server *UserBroker) createPipe() (*os.File, error) {
	return createPipe(server.pipeName)
}

func createPipe(pipeName string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return nil, err
	}
	sddl := "D:P(A;;GA;;;SY)(A;;GA;;;OW)"
	if strings.HasSuffix(pipeName, "-server") && strings.HasPrefix(pipeName, userPipePrefix+"server") {
		sddl = "D:P(A;;GA;;;AU)(A;;GA;;;SY)"
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, err
	}
	attributes := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	pipe, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT, windows.PIPE_UNLIMITED_INSTANCES, 4096, 4096, 30000, attributes)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(pipe), pipeName), nil
}

func verifyNamedPipePeer(pipe windows.Handle, allowedSID string) (string, string, error) {
	impersonate := windows.NewLazySystemDLL("advapi32.dll").NewProc("ImpersonateNamedPipeClient")
	if err := impersonate.Find(); err != nil {
		return "", "", err
	}
	result, _, callErr := impersonate.Call(uintptr(pipe))
	if result == 0 {
		return "", "", callErr
	}
	defer func() { _ = windows.RevertToSelf() }()
	var token windows.Token
	if err := windows.OpenThreadToken(windows.CurrentThread(), windows.TOKEN_QUERY, true, &token); err != nil {
		return "", "", err
	}
	defer token.Close()
	peer, err := token.GetTokenUser()
	if err != nil {
		return "", "", err
	}
	if allowedSID != "" && !strings.EqualFold(peer.User.Sid.String(), allowedSID) {
		return "", "", errors.New("named pipe peer is not the current user")
	}
	username, err := usernameForSID(peer.User.Sid)
	if err != nil {
		return "", "", err
	}
	return username, peer.User.Sid.String(), nil
}

func usernameForSID(sid *windows.SID) (string, error) {
	nameLen, domainLen := uint32(0), uint32(0)
	var use uint32
	_ = windows.LookupAccountSid(nil, sid, nil, &nameLen, nil, &domainLen, &use)
	if nameLen == 0 {
		return "", errors.New("named pipe peer identity is unavailable")
	}
	name, domain := make([]uint16, nameLen), make([]uint16, domainLen)
	if err := windows.LookupAccountSid(nil, sid, &name[0], &nameLen, &domain[0], &domainLen, &use); err != nil {
		return "", err
	}
	return windows.UTF16ToString(name), nil
}

func currentUsername() string {
	current, err := user.Current()
	if err != nil {
		return ""
	}
	return current.Username
}

func StartInstanceSocket(pipeName string, host *InstanceHost) (*InstanceSocket, error) {
	if host == nil || !strings.HasPrefix(pipeName, userPipePrefix) {
		return nil, errors.New("instance socket parameters are invalid")
	}
	currentToken := windows.GetCurrentProcessToken()
	currentUser, err := currentToken.GetTokenUser()
	if err != nil {
		return nil, err
	}
	socket := &InstanceSocket{pipeName: pipeName, host: host, ownerSID: currentUser.User.Sid.String(), closed: make(chan struct{})}
	go socket.accept()
	return socket, nil
}

func (socket *InstanceSocket) accept() {
	for {
		select {
		case <-socket.closed:
			return
		default:
		}
		pipe, err := createPipe(socket.pipeName)
		if err != nil {
			return
		}
		err = windows.ConnectNamedPipe(windows.Handle(pipe.Fd()), nil)
		if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			_ = pipe.Close()
			continue
		}
		username, _, err := verifyNamedPipePeer(windows.Handle(pipe.Fd()), socket.ownerSID)
		if err != nil {
			_ = pipe.Close()
			continue
		}
		go socket.host.ServeConn(pipe, username)
	}
}

func (socket *InstanceSocket) Close() error {
	socket.closeOnce.Do(func() { close(socket.closed) })
	return nil
}

func NamedPipeDialer(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	if runtime.GOOS != "windows" || !strings.HasPrefix(path, userPipePrefix) {
		return nil, errors.New("invalid local named pipe path")
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	for {
		handle, openErr := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if openErr == nil {
			return os.NewFile(uintptr(handle), filepath.Base(path)), nil
		}
		if !errors.Is(openErr, windows.ERROR_PIPE_BUSY) {
			return nil, openErr
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}
