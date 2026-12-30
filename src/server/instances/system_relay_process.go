package instances

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const SystemRelayChildMode = "--internal-system-relay"

type ProcessSystemUserRelayStarter struct {
	BinaryPath string
}

func NewProcessSystemUserRelayStarter(binaryPath string) *ProcessSystemUserRelayStarter {
	return &ProcessSystemUserRelayStarter{BinaryPath: binaryPath}
}

func (starter *ProcessSystemUserRelayStarter) Start(ctx context.Context, username, uid string) (SystemUserRelay, error) {
	if starter == nil || strings.TrimSpace(username) == "" || strings.TrimSpace(uid) == "" {
		return nil, errors.New("system relay identity is required")
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	account, err := user.Lookup(username)
	if err != nil || account.Uid != uid || !filepath.IsAbs(account.HomeDir) {
		return nil, errors.New("system relay account does not match broker identity")
	}
	info, err := os.Stat(account.HomeDir)
	if err != nil || !info.IsDir() {
		return nil, errors.New("system relay home directory is unavailable")
	}
	binary := starter.BinaryPath
	if binary == "" {
		binary, err = os.Executable()
		if err != nil {
			return nil, errors.New("system relay executable is unavailable")
		}
	}
	if !filepath.IsAbs(binary) {
		binary, err = filepath.Abs(binary)
		if err != nil {
			return nil, errors.New("system relay executable path is invalid")
		}
	}
	command := exec.Command(binary, "--server", "user", SystemRelayChildMode)
	command.Dir = account.HomeDir
	command.Stderr = io.Discard
	cleanup, err := configureSystemUserProcess(command, account, uid)
	if err != nil {
		return nil, err
	}
	input, err := command.StdinPipe()
	if err != nil {
		cleanup()
		return nil, errors.New("system relay input pipe is unavailable")
	}
	output, err := command.StdoutPipe()
	if err != nil {
		_ = input.Close()
		cleanup()
		return nil, errors.New("system relay output pipe is unavailable")
	}
	if err := command.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		cleanup()
		return nil, errors.New("could not start system relay")
	}
	cleanup()
	relay := &processSystemUserRelay{command: command, input: input, output: output, pending: make(map[string]chan processRelayReply), notifications: make(chan json.RawMessage, 16), done: make(chan struct{}), readDone: make(chan struct{})}
	go relay.readResponses()
	go relay.wait()
	return relay, nil
}

type processRelayReply struct {
	result json.RawMessage
	err    error
}

type processRelayFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type processSystemUserRelay struct {
	command       *exec.Cmd
	input         io.WriteCloser
	output        io.ReadCloser
	writeMu       sync.Mutex
	mu            sync.Mutex
	pending       map[string]chan processRelayReply
	notifications chan json.RawMessage
	done          chan struct{}
	closeOnce     sync.Once
	stopOnce      sync.Once
	sequence      atomic.Uint64
	readDone      chan struct{}
	waitErr       error
}

func (relay *processSystemUserRelay) Request(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !allowedSystemRelayMethod(method) || validateSystemRelayParams(method, params) != nil {
		return nil, errors.New("system relay request is invalid")
	}
	id := strconv.FormatUint(relay.sequence.Add(1), 10)
	reply := make(chan processRelayReply, 1)
	relay.mu.Lock()
	select {
	case <-relay.done:
		relay.mu.Unlock()
		return nil, errSystemRelayUnavailable
	default:
	}
	relay.pending[id] = reply
	relay.mu.Unlock()
	request := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	encoded, err := json.Marshal(request)
	if err != nil || len(encoded)+1 > maxSystemRelayFrameBytes {
		relay.removePending(id)
		return nil, errors.New("system relay request exceeds the frame limit")
	}
	encoded = append(encoded, '\n')
	relay.writeMu.Lock()
	for len(encoded) > 0 && err == nil {
		var written int
		written, err = relay.input.Write(encoded)
		encoded = encoded[written:]
		if written == 0 && err == nil {
			err = io.ErrShortWrite
		}
	}
	relay.writeMu.Unlock()
	if err != nil {
		relay.removePending(id)
		relay.stop()
		return nil, errSystemRelayUnavailable
	}
	select {
	case result := <-reply:
		return result.result, result.err
	case <-ctx.Done():
		relay.removePending(id)
		return nil, ctx.Err()
	case <-relay.done:
		relay.removePending(id)
		return nil, errSystemRelayUnavailable
	}
}

func (relay *processSystemUserRelay) Notifications() <-chan json.RawMessage {
	return relay.notifications
}

func (relay *processSystemUserRelay) readResponses() {
	defer close(relay.readDone)
	reader := bufio.NewReader(relay.output)
	for {
		line, err := readLimitedLine(reader, maxSystemRelayFrameBytes)
		if err != nil {
			relay.stop()
			return
		}
		var frame processRelayFrame
		decoder := json.NewDecoder(strings.NewReader(string(line)))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&frame) != nil || hasTrailingJSON(decoder) || frame.JSONRPC != "2.0" {
			relay.stop()
			return
		}
		if frame.ID == "" && frame.Method != "" {
			select {
			case relay.notifications <- append(json.RawMessage(nil), line...):
			default:
				relay.stop()
				return
			}
			continue
		}
		relay.mu.Lock()
		pending := relay.pending[frame.ID]
		if pending != nil {
			delete(relay.pending, frame.ID)
		}
		relay.mu.Unlock()
		if pending == nil {
			continue
		}
		if frame.Error != nil {
			pending <- processRelayReply{err: fmt.Errorf("system relay rejected request (%d)", frame.Error.Code)}
		} else if len(frame.Result) == 0 || !json.Valid(frame.Result) {
			pending <- processRelayReply{err: errors.New("system relay returned an invalid response")}
		} else {
			pending <- processRelayReply{result: append(json.RawMessage(nil), frame.Result...)}
		}
	}
}

func (relay *processSystemUserRelay) wait() {
	<-relay.readDone
	relay.waitErr = relay.command.Wait()
	close(relay.done)
	relay.mu.Lock()
	for id, pending := range relay.pending {
		delete(relay.pending, id)
		pending <- processRelayReply{err: errSystemRelayUnavailable}
	}
	relay.mu.Unlock()
	close(relay.notifications)
}

func (relay *processSystemUserRelay) removePending(id string) {
	relay.mu.Lock()
	delete(relay.pending, id)
	relay.mu.Unlock()
}

func (relay *processSystemUserRelay) stop() {
	relay.stopOnce.Do(func() {
		_ = relay.input.Close()
		if relay.command.Process != nil {
			_ = relay.command.Process.Kill()
		}
	})
}

func (relay *processSystemUserRelay) Close() error {
	relay.closeOnce.Do(func() {
		relay.stop()
		<-relay.done
		_ = relay.output.Close()
	})
	return nil
}
