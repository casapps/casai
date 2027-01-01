package instances

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
)

const PrivateWebChildChannelFD = 3
const SystemWebChildMode = "--internal-system-web-child"
const SystemWebChildTokenCreated = "--internal-system-web-token-created"
const SystemWebChildRemoteResetRequired = "--internal-system-web-remote-reset-required"
const PrivateWebChildInputHandleEnv = "CASAI_PRIVATE_WEB_INPUT_HANDLE"
const PrivateWebChildOutputHandleEnv = "CASAI_PRIVATE_WEB_OUTPUT_HANDLE"
const PrivateWebChildListenerCountEnv = "CASAI_PRIVATE_WEB_LISTENER_COUNT"
const PrivateWebChildListenerHandlesEnv = "CASAI_PRIVATE_WEB_LISTENER_HANDLES"

// InheritedPrivateWebChannel is a private broker/web-child IPC channel.
// Unix passes ChildFiles[0] as file descriptor 3; Windows inherits the two
// child pipe handles in input-then-output order.
type InheritedPrivateWebChannel struct {
	Broker     io.ReadWriteCloser
	ChildFiles []*os.File
}

func BindInheritedPrivateWebChannel(command *exec.Cmd, channel *InheritedPrivateWebChannel) error {
	if command == nil || channel == nil || len(channel.ChildFiles) == 0 {
		return errors.New("private web-child channel is required")
	}
	return bindInheritedPrivateWebChannel(command, channel)
}

// StartSystemWebChild starts a preconfigured restricted web child and serves
// its private channel until the child closes the inherited endpoint.
func StartSystemWebChild(command *exec.Cmd, broker *WebChildBroker, listeners ...net.Listener) (*exec.Cmd, error) {
	if command == nil || broker == nil || broker.Registry == nil {
		return nil, errors.New("system web child and broker are required")
	}
	if len(listeners) == 0 || len(listeners) > 16 {
		return nil, errors.New("system web child requires one to sixteen listeners")
	}
	channel, err := NewInheritedPrivateWebChannel()
	if err != nil {
		return nil, err
	}
	if err := BindInheritedPrivateWebChannel(command, channel); err != nil {
		_ = channel.CloseChildFiles()
		_ = channel.CloseBroker()
		return nil, err
	}
	listenerFiles, err := BindInheritedSystemWebListeners(command, listeners)
	if err != nil {
		_ = channel.CloseChildFiles()
		_ = channel.CloseBroker()
		return nil, err
	}
	channel.ChildFiles = append(channel.ChildFiles, listenerFiles...)
	if err := command.Start(); err != nil {
		_ = channel.CloseChildFiles()
		_ = channel.CloseBroker()
		return nil, err
	}
	for _, file := range listenerFiles {
		if err := file.Close(); err != nil {
			_ = channel.CloseChildFiles()
			_ = channel.CloseBroker()
			_ = command.Process.Kill()
			return nil, err
		}
	}
	channel.ChildFiles = channel.ChildFiles[:len(channel.ChildFiles)-len(listenerFiles)]
	if err := channel.CloseChildFiles(); err != nil {
		_ = channel.CloseBroker()
		_ = command.Process.Kill()
		return nil, err
	}
	go broker.ServeConn(channel.Broker)
	return command, nil
}

// OpenInheritedSystemWebListeners reconstructs the pre-bound sockets passed
// to the restricted web child by its broker parent.
func OpenInheritedSystemWebListeners() ([]net.Listener, error) {
	return openInheritedSystemWebListeners()
}

// OpenInheritedPrivateWebChildChannel opens the channel inherited by the
// restricted web child for its broker RPC clients.
func OpenInheritedPrivateWebChildChannel() (io.ReadWriteCloser, error) {
	return openInheritedPrivateWebChannel()
}

func (channel *InheritedPrivateWebChannel) CloseChildFiles() error {
	if channel == nil {
		return nil
	}
	var firstErr error
	for _, file := range channel.ChildFiles {
		if file == nil {
			continue
		}
		if err := file.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	channel.ChildFiles = nil
	return firstErr
}

func (channel *InheritedPrivateWebChannel) CloseBroker() error {
	if channel == nil || channel.Broker == nil {
		return nil
	}
	err := channel.Broker.Close()
	channel.Broker = nil
	return err
}
