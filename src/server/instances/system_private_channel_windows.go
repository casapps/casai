//go:build windows

package instances

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowsDuplexPipe struct {
	reader *os.File
	writer *os.File
	once   sync.Once
	err    error
}

func (pipe *windowsDuplexPipe) Read(data []byte) (int, error) {
	return pipe.reader.Read(data)
}

func (pipe *windowsDuplexPipe) Write(data []byte) (int, error) {
	return pipe.writer.Write(data)
}

func (pipe *windowsDuplexPipe) Close() error {
	pipe.once.Do(func() {
		if err := pipe.reader.Close(); err != nil {
			pipe.err = err
		}
		if err := pipe.writer.Close(); err != nil && pipe.err == nil {
			pipe.err = err
		}
	})
	return pipe.err
}

func NewInheritedPrivateWebChannel() (*InheritedPrivateWebChannel, error) {
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var childRead, parentWrite windows.Handle
	if err := windows.CreatePipe(&childRead, &parentWrite, &attributes, 0); err != nil {
		return nil, err
	}
	var parentRead, childWrite windows.Handle
	if err := windows.CreatePipe(&parentRead, &childWrite, &attributes, 0); err != nil {
		_ = windows.CloseHandle(childRead)
		_ = windows.CloseHandle(parentWrite)
		return nil, err
	}
	for _, handle := range []windows.Handle{parentRead, parentWrite} {
		if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
			_ = windows.CloseHandle(childRead)
			_ = windows.CloseHandle(parentWrite)
			_ = windows.CloseHandle(parentRead)
			_ = windows.CloseHandle(childWrite)
			return nil, err
		}
	}
	parentInput := os.NewFile(uintptr(parentRead), "casai-private-broker-in")
	parentOutput := os.NewFile(uintptr(parentWrite), "casai-private-broker-out")
	childInput := os.NewFile(uintptr(childRead), "casai-private-web-child-in")
	childOutput := os.NewFile(uintptr(childWrite), "casai-private-web-child-out")
	if parentInput == nil || parentOutput == nil || childInput == nil || childOutput == nil {
		for _, file := range []*os.File{parentInput, parentOutput, childInput, childOutput} {
			if file != nil {
				_ = file.Close()
			}
		}
		return nil, io.ErrUnexpectedEOF
	}
	return &InheritedPrivateWebChannel{
		Broker:     &windowsDuplexPipe{reader: parentInput, writer: parentOutput},
		ChildFiles: []*os.File{childInput, childOutput},
	}, nil
}

func bindInheritedPrivateWebChannel(command *exec.Cmd, channel *InheritedPrivateWebChannel) error {
	if len(channel.ChildFiles) != 2 || channel.ChildFiles[0] == nil || channel.ChildFiles[1] == nil {
		return errors.New("private web-child pipe layout is invalid")
	}
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	if command.SysProcAttr.NoInheritHandles {
		return errors.New("private web-child handles are disabled")
	}
	command.SysProcAttr.AdditionalInheritedHandles = append(command.SysProcAttr.AdditionalInheritedHandles,
		syscall.Handle(channel.ChildFiles[0].Fd()),
		syscall.Handle(channel.ChildFiles[1].Fd()),
	)
	if command.Env == nil {
		return errors.New("web-child environment must be explicit before channel binding")
	}
	command.Env = setWindowsEnvironment(command.Env, PrivateWebChildInputHandleEnv, strconv.FormatUint(uint64(channel.ChildFiles[0].Fd()), 10))
	command.Env = setWindowsEnvironment(command.Env, PrivateWebChildOutputHandleEnv, strconv.FormatUint(uint64(channel.ChildFiles[1].Fd()), 10))
	return nil
}

func openInheritedPrivateWebChannel() (io.ReadWriteCloser, error) {
	inputValue := os.Getenv(PrivateWebChildInputHandleEnv)
	outputValue := os.Getenv(PrivateWebChildOutputHandleEnv)
	inputHandle, inputErr := strconv.ParseUint(inputValue, 10, 64)
	outputHandle, outputErr := strconv.ParseUint(outputValue, 10, 64)
	if inputErr != nil || outputErr != nil || inputHandle == 0 || outputHandle == 0 {
		return nil, errors.New("inherited private web-child handles are unavailable")
	}
	reader := os.NewFile(uintptr(inputHandle), "casai-private-web-child-in")
	writer := os.NewFile(uintptr(outputHandle), "casai-private-web-child-out")
	if reader == nil || writer == nil {
		if reader != nil {
			_ = reader.Close()
		}
		if writer != nil {
			_ = writer.Close()
		}
		return nil, io.ErrUnexpectedEOF
	}
	_ = os.Unsetenv(PrivateWebChildInputHandleEnv)
	_ = os.Unsetenv(PrivateWebChildOutputHandleEnv)
	return &windowsDuplexPipe{reader: reader, writer: writer}, nil
}

func BindInheritedSystemWebListeners(command *exec.Cmd, listeners []net.Listener) ([]*os.File, error) {
	if command == nil {
		return nil, errors.New("web-child command is required")
	}
	if len(listeners) < 1 || len(listeners) > 16 {
		return nil, errors.New("system web child requires one to sixteen listeners")
	}
	if command.SysProcAttr == nil {
		command.SysProcAttr = &syscall.SysProcAttr{}
	}
	if command.SysProcAttr.NoInheritHandles {
		return nil, errors.New("web-child handles are disabled")
	}
	files := make([]*os.File, 0, len(listeners))
	handles := make([]string, 0, len(listeners))
	for _, listener := range listeners {
		fileListener, ok := listener.(interface{ File() (*os.File, error) })
		if !ok || listener == nil {
			closeWindowsListenerFiles(files)
			return nil, errors.New("system web listener cannot be inherited")
		}
		file, err := fileListener.File()
		if err != nil || file == nil {
			if file != nil {
				_ = file.Close()
			}
			closeWindowsListenerFiles(files)
			return nil, errors.New("system web listener cannot be inherited")
		}
		files = append(files, file)
		command.SysProcAttr.AdditionalInheritedHandles = append(command.SysProcAttr.AdditionalInheritedHandles, syscall.Handle(file.Fd()))
		handles = append(handles, strconv.FormatUint(uint64(file.Fd()), 10))
	}
	if command.Env == nil {
		command.Env = os.Environ()
	}
	command.Env = setWindowsEnvironment(command.Env, PrivateWebChildListenerCountEnv, strconv.Itoa(len(files)))
	command.Env = setWindowsEnvironment(command.Env, PrivateWebChildListenerHandlesEnv, strings.Join(handles, ","))
	return files, nil
}

func openInheritedSystemWebListeners() ([]net.Listener, error) {
	count, err := strconv.Atoi(os.Getenv(PrivateWebChildListenerCountEnv))
	if err != nil || count < 1 || count > 16 {
		return nil, errors.New("inherited web listener count is invalid")
	}
	parts := strings.Split(os.Getenv(PrivateWebChildListenerHandlesEnv), ",")
	if len(parts) != count {
		return nil, errors.New("inherited web listener handles are invalid")
	}
	listeners := make([]net.Listener, 0, count)
	for _, part := range parts {
		handle, parseErr := strconv.ParseUint(part, 10, 64)
		if parseErr != nil || handle == 0 {
			closeWindowsListeners(listeners)
			return nil, errors.New("inherited web listener handle is invalid")
		}
		file := os.NewFile(uintptr(handle), "casai-private-web-listener")
		if file == nil {
			closeWindowsListeners(listeners)
			return nil, errors.New("inherited web listener is unavailable")
		}
		listener, listenerErr := net.FileListener(file)
		_ = file.Close()
		if listenerErr != nil {
			closeWindowsListeners(listeners)
			return nil, errors.New("inherited web listener is invalid")
		}
		listeners = append(listeners, listener)
	}
	_ = os.Unsetenv(PrivateWebChildListenerCountEnv)
	_ = os.Unsetenv(PrivateWebChildListenerHandlesEnv)
	return listeners, nil
}

func closeWindowsListenerFiles(files []*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

func closeWindowsListeners(listeners []net.Listener) {
	for _, listener := range listeners {
		if listener != nil {
			_ = listener.Close()
		}
	}
}

func setWindowsEnvironment(environment []string, key, value string) []string {
	prefix := strings.ToUpper(key) + "="
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if strings.HasPrefix(strings.ToUpper(entry), prefix) {
			continue
		}
		result = append(result, entry)
	}
	return append(result, key+"="+value)
}
