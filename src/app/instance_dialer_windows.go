//go:build windows

package app

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	localinstances "github.com/casapps/casai/src/server/instances"
	"golang.org/x/sys/windows"
)

type WindowsNamedPipeDialer struct{}

func defaultInstanceDialer() SocketDialer { return WindowsNamedPipeDialer{} }

func systemBrokerPath() string { return `\\.\pipe\casai-server` }

func (WindowsNamedPipeDialer) DialContext(ctx context.Context, path string) (io.ReadWriteCloser, error) {
	connection, err := localinstances.NamedPipeDialer(ctx, path)
	if err != nil {
		return nil, err
	}
	file, ok := connection.(*os.File)
	if !ok {
		_ = connection.Close()
		return nil, errors.New("named pipe peer identity is unavailable")
	}
	if err := verifyPipeServer(windows.Handle(file.Fd()), path); err != nil {
		_ = connection.Close()
		return nil, err
	}
	return connection, nil
}

func verifyPipeServer(pipe windows.Handle, path string) error {
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(pipe, &pid); err != nil {
		return err
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(process)
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	server, err := token.GetTokenUser()
	if err != nil {
		return err
	}
	if strings.EqualFold(path, systemBrokerPath()) {
		if server.User.Sid.String() != "S-1-5-18" {
			return errors.New("system instance broker peer is not trusted")
		}
		return nil
	}
	current, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if !strings.EqualFold(server.User.Sid.String(), current.User.Sid.String()) {
		return errors.New("instance socket peer is not owned by this user")
	}
	return nil
}
