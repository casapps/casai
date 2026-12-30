//go:build linux || darwin || freebsd || openbsd || netbsd

package instances

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func openInheritedPrivateWebChannel() (io.ReadWriteCloser, error) {
	file := os.NewFile(uintptr(PrivateWebChildChannelFD), "casai-private-web-child")
	if file == nil {
		return nil, errors.New("inherited private web-child descriptor is unavailable")
	}
	return file, nil
}

func NewInheritedPrivateWebChannel() (*InheritedPrivateWebChannel, error) {
	descriptors, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, err
	}
	for _, descriptor := range descriptors {
		syscall.CloseOnExec(descriptor)
	}
	broker := os.NewFile(uintptr(descriptors[0]), "casai-private-broker")
	child := os.NewFile(uintptr(descriptors[1]), "casai-private-web-child")
	if broker == nil || child == nil {
		if broker != nil {
			_ = broker.Close()
		} else {
			_ = syscall.Close(descriptors[0])
		}
		if child != nil {
			_ = child.Close()
		} else {
			_ = syscall.Close(descriptors[1])
		}
		return nil, errors.New("create inherited private channel files")
	}
	return &InheritedPrivateWebChannel{Broker: broker, ChildFiles: []*os.File{child}}, nil
}

func bindInheritedPrivateWebChannel(command *exec.Cmd, channel *InheritedPrivateWebChannel) error {
	if len(channel.ChildFiles) != 1 || channel.ChildFiles[0] == nil || len(command.ExtraFiles) != 0 {
		return errors.New("private web-child descriptor layout is invalid")
	}
	command.ExtraFiles = []*os.File{channel.ChildFiles[0]}
	return nil
}

func BindInheritedSystemWebListeners(command *exec.Cmd, listeners []net.Listener) ([]*os.File, error) {
	if command == nil || len(command.ExtraFiles) != 1 {
		return nil, errors.New("private web-child descriptor layout is invalid")
	}
	if len(listeners) < 1 || len(listeners) > 16 {
		return nil, errors.New("system web child requires one to sixteen listeners")
	}
	if command.Env == nil {
		command.Env = os.Environ()
	}
	files := make([]*os.File, 0, len(listeners))
	for _, listener := range listeners {
		if listener == nil {
			closeFiles(files)
			return nil, errors.New("system web listener is unavailable")
		}
		file, err := listenerFile(listener)
		if err != nil {
			closeFiles(files)
			return nil, err
		}
		files = append(files, file)
	}
	command.ExtraFiles = append(command.ExtraFiles, files...)
	command.Env = setPrivateListenerCount(command.Env, len(files))
	return files, nil
}

func openInheritedSystemWebListeners() ([]net.Listener, error) {
	count, err := strconv.Atoi(os.Getenv(PrivateWebChildListenerCountEnv))
	if err != nil || count < 1 || count > 16 {
		return nil, errors.New("inherited web listener count is invalid")
	}
	listeners := make([]net.Listener, 0, count)
	for index := 0; index < count; index++ {
		file := os.NewFile(uintptr(PrivateWebChildChannelFD+1+index), "casai-private-web-listener")
		if file == nil {
			closeListeners(listeners)
			return nil, errors.New("inherited web listener is unavailable")
		}
		listener, listenerErr := net.FileListener(file)
		_ = file.Close()
		if listenerErr != nil {
			closeListeners(listeners)
			return nil, errors.New("inherited web listener is invalid")
		}
		listeners = append(listeners, listener)
	}
	_ = os.Unsetenv(PrivateWebChildListenerCountEnv)
	return listeners, nil
}

func listenerFile(listener net.Listener) (*os.File, error) {
	fileListener, ok := listener.(interface{ File() (*os.File, error) })
	if !ok {
		return nil, errors.New("system web listener cannot be inherited")
	}
	file, err := fileListener.File()
	if err != nil || file == nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, errors.New("system web listener cannot be inherited")
	}
	return file, nil
}

func setPrivateListenerCount(environment []string, count int) []string {
	prefix := PrivateWebChildListenerCountEnv + "="
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, prefix) {
			result = append(result, entry)
		}
	}
	return append(result, prefix+strconv.Itoa(count))
}

func closeFiles(files []*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

func closeListeners(listeners []net.Listener) {
	for _, listener := range listeners {
		if listener != nil {
			_ = listener.Close()
		}
	}
}
