package app

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const maxInstanceFrameBytes = 1 << 20

var ErrUntrustedInstancePeer = errors.New("local instance socket peer is not trusted")

type SocketRecord struct {
	Name     string `json:"name"`
	Surface  string `json:"surface"`
	PID      int    `json:"pid"`
	Title    string `json:"title"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	BootID   string `json:"boot_id"`
	Started  string `json:"started_at"`
	State    string `json:"state"`
}

type InstanceOutput struct {
	Name     string `json:"name"`
	StreamID string `json:"stream_id"`
	Sequence uint64 `json:"sequence"`
	Data     string `json:"data"`
	EOF      bool   `json:"eof"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

type SocketDialer interface {
	DialContext(context.Context, string) (io.ReadWriteCloser, error)
}

type InstanceRelay interface {
	Create(context.Context, *string) (SocketRecord, error)
}

type LocalInstances struct {
	BrokerPath  string
	BrokerPaths []string
	InstanceDir string
	Dialer      SocketDialer
	Relay       InstanceRelay
	sequence    uint64
	mu          sync.Mutex
}

func NewLocalInstances(socketDir string, relay InstanceRelay) *LocalInstances {
	paths := []string{systemBrokerPath()}
	if runtime.GOOS == "windows" {
		current, err := user.Current()
		if err == nil {
			paths = append(paths, `\\.\pipe\casai-`+current.Username+`-server`)
		}
	} else {
		paths = append(paths, filepath.Join(socketDir, "casai_server.sock"))
	}
	dialer := defaultInstanceDialer()
	return &LocalInstances{BrokerPath: paths[0], BrokerPaths: paths, InstanceDir: socketDir, Dialer: dialer, Relay: relay}
}

func (instances *LocalInstances) List(ctx context.Context) ([]SocketRecord, error) {
	var response struct {
		Sockets []SocketRecord `json:"sockets"`
	}
	if err := instances.callBroker(ctx, "socket.list", map[string]any{}, &response); err != nil {
		return nil, err
	}
	return response.Sockets, nil
}

// Status asks the system broker first, then the user's broker, for the public
// health document of the running server.
func (instances *LocalInstances) Status(ctx context.Context) (map[string]any, error) {
	var result map[string]any
	if err := instances.callBroker(ctx, "server.status", map[string]any{}, &result); err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, errors.New("server status is unavailable")
	}
	return result, nil
}

func (instances *LocalInstances) callBroker(ctx context.Context, method string, params, result any) error {
	paths := instances.BrokerPaths
	if len(paths) == 0 {
		paths = []string{instances.BrokerPath}
	}
	var lastErr error
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := instances.call(ctx, path, method, params, result, 4096); err == nil {
			return nil
		} else {
			lastErr = err
			if errors.Is(err, ErrUntrustedInstancePeer) {
				return err
			}
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("instance broker is unavailable")
}

func (instances *LocalInstances) Register(ctx context.Context, record SocketRecord) (SocketRecord, error) {
	if err := validateInstanceName(record.Name); err != nil {
		return SocketRecord{}, err
	}
	if record.PID < 1 || record.Surface == "" || record.Version == "" || record.Protocol < 1 || len(record.Title) > 256 {
		return SocketRecord{}, errors.New("instance registration is invalid")
	}
	var response struct {
		Registered bool         `json:"registered"`
		Socket     SocketRecord `json:"socket"`
	}
	err := instances.callBroker(ctx, "socket.register", map[string]any{"name": record.Name, "surface": record.Surface, "pid": record.PID, "title": record.Title, "version": record.Version, "protocol": record.Protocol}, &response)
	return response.Socket, err
}

func (instances *LocalInstances) Heartbeat(ctx context.Context, name, title string) (SocketRecord, error) {
	if err := validateInstanceName(name); err != nil {
		return SocketRecord{}, err
	}
	if len(title) > 256 {
		return SocketRecord{}, errors.New("instance title is too long")
	}
	var response struct {
		Accepted bool         `json:"accepted"`
		Socket   SocketRecord `json:"socket"`
	}
	err := instances.callBroker(ctx, "socket.heartbeat", map[string]any{"name": name, "title": title}, &response)
	return response.Socket, err
}

func (instances *LocalInstances) Deregister(ctx context.Context, name string) (bool, error) {
	if err := validateInstanceName(name); err != nil {
		return false, err
	}
	var response struct {
		Removed bool `json:"removed"`
	}
	err := instances.callBroker(ctx, "socket.deregister", map[string]any{"name": name}, &response)
	return response.Removed, err
}

// SetSystemToken registers only the token digest with the peer-credentialed
// broker; the raw token remains in the user's private configuration directory.
func (instances *LocalInstances) SetSystemToken(ctx context.Context, token string) error {
	if instances == nil || instances.Dialer == nil {
		return errors.New("instance broker is unavailable")
	}
	if len(token) != 36 || !strings.HasPrefix(token, "sys_") {
		return errors.New("invalid system token")
	}
	for _, character := range token[4:] {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", character) {
			return errors.New("invalid system token")
		}
	}
	digest := sha256.Sum256([]byte(token))
	var response struct {
		Stored     bool   `json:"stored"`
		Scope      string `json:"scope"`
		Generation uint64 `json:"generation"`
	}
	if err := instances.callBroker(ctx, "token.set", map[string]any{
		"scope": "web",
		"hash":  hex.EncodeToString(digest[:]),
	}, &response); err != nil {
		return err
	}
	if !response.Stored || response.Scope != "web" || response.Generation == 0 {
		return errors.New("instance broker rejected system token registration")
	}
	return nil
}

func (instances *LocalInstances) Create(ctx context.Context, name *string) (SocketRecord, error) {
	if instances == nil || instances.Relay == nil {
		return SocketRecord{}, errors.New("instance relay is unavailable")
	}
	return instances.Relay.Create(ctx, name)
}

func (instances *LocalInstances) Close(ctx context.Context, name string) error {
	if err := validateInstanceName(name); err != nil {
		return err
	}
	var response struct {
		Closed bool `json:"closed"`
	}
	return instances.call(ctx, instances.instancePath(name), "instance.close", map[string]any{"name": name}, &response, maxInstanceFrameBytes)
}

func (instances *LocalInstances) Attach(ctx context.Context, name string, rows, cols int) (*InstanceAttachment, error) {
	if err := validateInstanceName(name); err != nil {
		return nil, err
	}
	if rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return nil, errors.New("terminal dimensions must be between 1 and 1000")
	}
	if instances == nil || instances.Dialer == nil {
		return nil, errors.New("instance socket transport is unavailable")
	}
	connection, err := instances.Dialer.DialContext(ctx, instances.instancePath(name))
	if err != nil {
		return nil, fmt.Errorf("connect to instance: %w", err)
	}
	attachment := &InstanceAttachment{connection: connection, reader: bufio.NewReader(connection), dialer: instances.Dialer, path: instances.instancePath(name), name: name}
	var response struct {
		StreamID string `json:"stream_id"`
		Rows     int    `json:"rows"`
		Cols     int    `json:"cols"`
	}
	if err := attachment.request(ctx, "instance.attach", map[string]any{"name": name, "rows": rows, "cols": cols}, &response); err != nil {
		_ = connection.Close()
		return nil, err
	}
	if response.StreamID == "" || response.Rows < 1 || response.Cols < 1 {
		_ = connection.Close()
		return nil, errors.New("instance returned an invalid attachment")
	}
	attachment.streamID = response.StreamID
	return attachment, nil
}

func (instances *LocalInstances) instancePath(name string) string {
	if runtime.GOOS == "windows" {
		current, err := user.Current()
		if err != nil {
			return ""
		}
		return `\\.\pipe\casai-` + current.Username + `-client-` + name
	}
	return filepath.Join(instances.InstanceDir, "client", name+".sock")
}

func (instances *LocalInstances) call(ctx context.Context, path, method string, params any, result any, limit int) error {
	if instances == nil || instances.Dialer == nil {
		return errors.New("instance socket transport is unavailable")
	}
	connection, err := instances.Dialer.DialContext(ctx, path)
	if err != nil {
		return fmt.Errorf("connect to instance registry: %w", err)
	}
	defer func() { _ = connection.Close() }()
	instances.mu.Lock()
	instances.sequence++
	id := fmt.Sprintf("%d", instances.sequence)
	instances.mu.Unlock()
	return rpcCall(ctx, connection, bufio.NewReader(connection), id, method, params, result, limit)
}

type InstanceAttachment struct {
	connection      io.ReadWriteCloser
	reader          *bufio.Reader
	dialer          SocketDialer
	path            string
	name            string
	streamID        string
	requestSequence uint64
	outputSequence  uint64
	mu              sync.Mutex
	outMu           sync.Mutex
}

func (attachment *InstanceAttachment) NextOutput(ctx context.Context) (InstanceOutput, error) {
	attachment.outMu.Lock()
	defer attachment.outMu.Unlock()
	if err := setReadDeadline(attachment.connection, ctx); err != nil {
		return InstanceOutput{}, err
	}
	line, err := readFrame(attachment.reader, maxInstanceFrameBytes)
	if err != nil {
		return InstanceOutput{}, err
	}
	var notification struct {
		Method string         `json:"method"`
		Params InstanceOutput `json:"params"`
	}
	if err := decodeStrict(line, &notification); err != nil || notification.Method != "instance.output" {
		return InstanceOutput{}, errors.New("instance sent an invalid output notification")
	}
	output := notification.Params
	if output.Name != attachment.name || output.StreamID != attachment.streamID || output.Sequence != attachment.outputSequence+1 {
		return InstanceOutput{}, errors.New("instance output sequence is invalid")
	}
	if data, err := base64.StdEncoding.DecodeString(output.Data); err != nil || len(data) > 48*1024 {
		return InstanceOutput{}, errors.New("instance output data is invalid")
	}
	attachment.outputSequence = output.Sequence
	return output, nil
}

func (attachment *InstanceAttachment) Input(ctx context.Context, data []byte) error {
	if len(data) > 48*1024 {
		return errors.New("instance input exceeds 48 KiB")
	}
	var response struct {
		AcceptedBytes int `json:"accepted_bytes"`
	}
	return attachment.request(ctx, "instance.input", map[string]any{"name": attachment.name, "stream_id": attachment.streamID, "data": base64.StdEncoding.EncodeToString(data)}, &response)
}

func (attachment *InstanceAttachment) Resize(ctx context.Context, rows, cols int) error {
	if rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return errors.New("terminal dimensions must be between 1 and 1000")
	}
	var response struct {
		Rows int `json:"rows"`
		Cols int `json:"cols"`
	}
	return attachment.request(ctx, "instance.resize", map[string]any{"name": attachment.name, "stream_id": attachment.streamID, "rows": rows, "cols": cols}, &response)
}

func (attachment *InstanceAttachment) Detach(ctx context.Context) error {
	var response struct {
		Detached bool `json:"detached"`
	}
	err := attachment.request(ctx, "instance.detach", map[string]any{"name": attachment.name, "stream_id": attachment.streamID}, &response)
	closeErr := attachment.connection.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (attachment *InstanceAttachment) request(ctx context.Context, method string, params, result any) error {
	attachment.mu.Lock()
	defer attachment.mu.Unlock()
	attachment.requestSequence++
	connection, err := attachment.dialer.DialContext(ctx, attachment.path)
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close() }()
	return rpcCall(ctx, connection, bufio.NewReader(connection), fmt.Sprintf("%d", attachment.requestSequence), method, params, result, maxInstanceFrameBytes)
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func rpcCall(ctx context.Context, connection io.ReadWriteCloser, reader *bufio.Reader, id, method string, params, result any, maxBytes int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		ctx = bounded
	}
	if err := setWriteDeadline(connection, ctx); err != nil {
		return err
	}
	request, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return err
	}
	if len(request)+1 > maxBytes {
		return errors.New("instance request exceeds the frame limit")
	}
	request = append(request, '\n')
	if _, err := connection.Write(request); err != nil {
		return fmt.Errorf("write instance request: %w", err)
	}
	if err := setReadDeadline(connection, ctx); err != nil {
		return err
	}
	line, err := readFrame(reader, maxBytes)
	if err != nil {
		return fmt.Errorf("read instance response: %w", err)
	}
	var response rpcResponse
	if err := decodeStrict(line, &response); err != nil {
		return errors.New("instance returned an invalid JSON-RPC response")
	}
	if response.JSONRPC != "2.0" || response.ID != id {
		return errors.New("instance response does not match the request")
	}
	if response.Error != nil {
		return fmt.Errorf("instance request failed (%d): %s", response.Error.Code, response.Error.Message)
	}
	if len(response.Result) == 0 {
		return errors.New("instance response is missing its result")
	}
	if err := json.Unmarshal(response.Result, result); err != nil {
		return errors.New("instance response has an invalid result")
	}
	return nil
}

func decodeStrict(data []byte, destination any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("multiple JSON values")
	}
	return nil
}

func readFrame(reader *bufio.Reader, limit int) ([]byte, error) {
	line := make([]byte, 0, min(limit, 4096))
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, errors.New("instance frame exceeds the limit")
		}
		line = append(line, fragment...)
		if err == nil {
			return line[:len(line)-1], nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

func setReadDeadline(connection io.ReadWriteCloser, ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		return nil
	}
	if target, ok := connection.(interface{ SetReadDeadline(time.Time) error }); ok {
		return target.SetReadDeadline(deadline)
	}
	return nil
}

func setWriteDeadline(connection io.ReadWriteCloser, ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	deadline, hasDeadline := ctx.Deadline()
	if !hasDeadline {
		return nil
	}
	if target, ok := connection.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return target.SetWriteDeadline(deadline)
	}
	return nil
}

func validateInstanceName(name string) error {
	if len(name) < 1 || len(name) > 64 {
		return errors.New("instance name must be 1 to 64 characters")
	}
	for _, value := range name {
		valid := value >= 'A' && value <= 'Z' || value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '.' || value == '_' || value == '-'
		if !valid {
			return errors.New("instance name contains an unsupported character")
		}
	}
	return nil
}
