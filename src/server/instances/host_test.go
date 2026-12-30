package instances

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
)

type hostTestProcess struct {
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
	input  []byte
	rows   int
	cols   int
	code   int
	resize error
	write  error
}

func newHostTestProcess() *hostTestProcess {
	return &hostTestProcess{closed: make(chan struct{}), rows: 24, cols: 80, code: 17}
}

func (process *hostTestProcess) ReadOutput([]byte) (int, error) {
	<-process.closed
	return 0, io.EOF
}

func (process *hostTestProcess) WriteInput(data []byte) (int, error) {
	process.mu.Lock()
	defer process.mu.Unlock()
	process.input = append(process.input, data...)
	return len(data), process.write
}

func (process *hostTestProcess) Resize(rows, cols int) (int, int, error) {
	process.mu.Lock()
	defer process.mu.Unlock()
	process.rows, process.cols = rows, cols
	return rows, cols, process.resize
}

func (process *hostTestProcess) Close() error {
	process.once.Do(func() { close(process.closed) })
	return nil
}

func (process *hostTestProcess) ExitCode() int { return process.code }

type hostTestConn struct {
	mu     sync.Mutex
	output bytes.Buffer
	closed bool
}

func (connection *hostTestConn) Read([]byte) (int, error) { return 0, io.EOF }

func (connection *hostTestConn) Write(data []byte) (int, error) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.closed {
		return 0, io.ErrClosedPipe
	}
	return connection.output.Write(data)
}

func (connection *hostTestConn) Close() error {
	connection.mu.Lock()
	connection.closed = true
	connection.mu.Unlock()
	return nil
}

func (connection *hostTestConn) String() string {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	return connection.output.String()
}

func TestInstanceHostLifecycleAndStreamContract(t *testing.T) {
	process := newHostTestProcess()
	closed := 0
	host, err := NewInstanceHost("Build", "alice", process)
	if err != nil {
		t.Fatal(err)
	}
	host.OnClose = func() { closed++ }
	connection := &hostTestConn{}
	attach, rpcErr, done := host.handle(connection, request{Method: "instance.attach", Params: json.RawMessage(`{"name":"Build","rows":40,"cols":120}`)})
	if rpcErr != nil || done {
		t.Fatalf("attach result = %#v, %v, %t", attach, rpcErr, done)
	}
	result := attach.(map[string]any)
	streamID, ok := result["stream_id"].(string)
	if !ok || streamID == "" || result["rows"] != 40 || result["cols"] != 120 {
		t.Fatalf("attach response = %#v", result)
	}
	stream, ok := host.stream(streamID)
	if !ok {
		t.Fatal("attached stream was not registered")
	}
	host.broadcast([]byte("early output"), false, nil)
	if stream.pendingBytes != len("early output") || stream.ready {
		t.Fatalf("pre-activation stream state = %+v", stream)
	}
	host.activateConnection(connection)
	if stream.pendingBytes != 0 || !stream.ready || !bytes.Contains([]byte(connection.String()), []byte(base64.StdEncoding.EncodeToString([]byte("early output")))) {
		t.Fatalf("activated stream did not flush output: %+v %q", stream, connection.String())
	}

	encoded := base64.StdEncoding.EncodeToString([]byte("hello\n"))
	input, rpcErr, _ := host.handle(connection, request{Method: "instance.input", Params: json.RawMessage(`{"name":"Build","stream_id":"` + streamID + `","data":"` + encoded + `"}`)})
	if rpcErr != nil || input.(map[string]any)["accepted_bytes"] != 6 || string(process.input) != "hello\n" {
		t.Fatalf("input result = %#v, %v, bytes %q", input, rpcErr, process.input)
	}
	resized, rpcErr, _ := host.handle(connection, request{Method: "instance.resize", Params: json.RawMessage(`{"name":"Build","stream_id":"` + streamID + `","rows":50,"cols":140}`)})
	if rpcErr != nil || resized.(map[string]any)["rows"] != 50 || resized.(map[string]any)["cols"] != 140 {
		t.Fatalf("resize result = %#v, %v", resized, rpcErr)
	}
	detached, rpcErr, done := host.handle(connection, request{Method: "instance.detach", Params: json.RawMessage(`{"name":"Build","stream_id":"` + streamID + `"}`)})
	if rpcErr != nil || !done || detached.(map[string]any)["detached"] != true {
		t.Fatalf("detach result = %#v, %v, %t", detached, rpcErr, done)
	}
	if _, ok := host.stream(streamID); ok {
		t.Fatal("detached stream remains registered")
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if closed != 1 {
		t.Fatalf("close callback count = %d, want 1", closed)
	}
}

func TestInstanceHostRejectsInvalidRequestsAndUnavailableProcess(t *testing.T) {
	process := newHostTestProcess()
	host, err := NewInstanceHost("Build", "alice", process)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Errorf("close host: %v", err)
		}
	})
	if _, err := NewInstanceHost("../escape", "alice", process); err == nil {
		t.Fatal("invalid instance name was accepted")
	}
	if _, err := NewInstanceHost("Build", "", process); err == nil {
		t.Fatal("empty owner was accepted")
	}
	if _, err := NewInstanceHost("Build", "alice", nil); err == nil {
		t.Fatal("nil process was accepted")
	}
	connection := &hostTestConn{}
	tests := []request{
		{Method: "unknown", Params: json.RawMessage(`{}`)},
		{Method: "instance.attach", Params: json.RawMessage(`{"name":"Other","rows":24,"cols":80}`)},
		{Method: "instance.attach", Params: json.RawMessage(`{"name":"Build","rows":0,"cols":80}`)},
		{Method: "instance.input", Params: json.RawMessage(`{"name":"Build","stream_id":"missing","data":"aGVsbG8="}`)},
		{Method: "instance.resize", Params: json.RawMessage(`{"name":"Build","stream_id":"missing","rows":24,"cols":80}`)},
		{Method: "instance.detach", Params: json.RawMessage(`{"name":"Build","stream_id":"missing"}`)},
		{Method: "instance.close", Params: json.RawMessage(`{"name":"Other"}`)},
	}
	for _, call := range tests {
		if _, rpcErr, _ := host.handle(connection, call); rpcErr == nil {
			t.Errorf("%s accepted invalid parameters", call.Method)
		}
	}
	_, rpcErr, _ := host.handle(connection, request{Method: "instance.attach", Params: json.RawMessage(`{"name":"Build","rows":24,"cols":80}`)})
	if rpcErr != nil {
		t.Fatal(rpcErr)
	}
	var streamID string
	for id := range host.streams {
		streamID = id
	}
	for _, data := range []string{"!not-base64!", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("x"), 48*1024+1))} {
		params, _ := json.Marshal(map[string]string{"name": "Build", "stream_id": streamID, "data": data})
		if _, rpcErr, _ := host.handle(connection, request{Method: "instance.input", Params: params}); rpcErr == nil {
			t.Error("invalid or oversized input was accepted")
		}
	}
	process.write = errors.New("write failed")
	if _, rpcErr, _ := host.handle(connection, request{Method: "instance.input", Params: json.RawMessage(`{"name":"Build","stream_id":"` + streamID + `","data":""}`)}); rpcErr == nil || rpcErr.Code != -32001 {
		t.Errorf("failed process input response = %+v", rpcErr)
	}
	process.resize = errors.New("resize failed")
	if _, rpcErr, _ := host.handle(connection, request{Method: "instance.resize", Params: json.RawMessage(`{"name":"Build","stream_id":"` + streamID + `","rows":24,"cols":80}`)}); rpcErr == nil || rpcErr.Code != -32602 {
		t.Errorf("failed process resize response = %+v", rpcErr)
	}
}

func TestInstanceHostServeConnRejectsPeerAndMalformedFrames(t *testing.T) {
	process := newHostTestProcess()
	host, err := NewInstanceHost("Build", "alice", process)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Errorf("close host: %v", err)
		}
	})
	unauthorized := &hostTestConn{}
	host.ServeConn(unauthorized, "bob")
	if unauthorized.closed != true {
		t.Fatal("unauthorized connection was not closed")
	}
	malformed := &hostTestReaderConn{Buffer: bytes.NewBufferString("{\"jsonrpc\":\"1.0\"}\n")}
	host.ServeConn(malformed, "alice")
	var response response
	if err := json.Unmarshal(bytes.TrimSpace(malformed.output.Bytes()), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error == nil || response.Error.Code != -32600 {
		t.Fatalf("malformed request response = %+v", response)
	}
	if _, err := parseRequest([]byte(`{"jsonrpc":"2.0","id":"1","method":"x","params":{},"extra":true}`)); err == nil {
		t.Fatal("unknown request field was accepted")
	}
}

type hostTestReaderConn struct {
	*bytes.Buffer
	output bytes.Buffer
}

func (connection *hostTestReaderConn) Write(data []byte) (int, error) {
	return connection.output.Write(data)
}
func (connection *hostTestReaderConn) Close() error { return nil }
