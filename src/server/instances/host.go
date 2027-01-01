package instances

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
)

type InstanceProcess interface {
	ReadOutput([]byte) (int, error)
	WriteInput([]byte) (int, error)
	Resize(rows, cols int) (int, int, error)
	Close() error
}

type ProjectRequestHandler interface {
	HandleProjectRequest(method string, params json.RawMessage) (any, error)
	CloseProjectRequests() error
}

type InstanceHost struct {
	Name      string
	Owner     string
	Process   InstanceProcess
	Project   ProjectRequestHandler
	OnClose   func()
	mu        sync.Mutex
	streams   map[string]*instanceStream
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

func (host *InstanceHost) SetProjectRequestHandler(handler ProjectRequestHandler) {
	if host == nil {
		return
	}
	host.mu.Lock()
	if !host.closed {
		host.Project = handler
	}
	host.mu.Unlock()
}

type instanceStream struct {
	id           string
	connection   io.ReadWriteCloser
	writeMu      sync.Mutex
	sequence     uint64
	ready        bool
	pending      [][]byte
	pendingBytes int
}

func NewInstanceHost(name, owner string, process InstanceProcess) (*InstanceHost, error) {
	if validateName(name) != nil || owner == "" || process == nil {
		return nil, errors.New("instance host parameters are invalid")
	}
	host := &InstanceHost{Name: name, Owner: owner, Process: process, streams: make(map[string]*instanceStream)}
	go host.pumpOutput()
	return host, nil
}

func (host *InstanceHost) ServeConn(connection io.ReadWriteCloser, peer string) {
	if connection == nil {
		return
	}
	if peer != host.Owner {
		_ = connection.Close()
		return
	}
	reader := bufio.NewReader(connection)
	defer func() {
		host.detachConnection(connection)
		_ = connection.Close()
	}()
	for {
		line, err := readLimitedLine(reader, maxInstanceFrameBytes)
		if err != nil {
			return
		}
		call, err := parseRequest(line)
		if err != nil {
			_ = writeJSONLine(connection, response{JSONRPC: "2.0", Error: &rpcError{Code: -32600, Message: "invalid request"}})
			return
		}
		result, rpcErr, done := host.handle(connection, call)
		if err := writeJSONLine(connection, response{JSONRPC: "2.0", ID: call.ID, Result: result, Error: rpcErr}); err != nil {
			return
		}
		if call.Method == "instance.attach" && rpcErr == nil {
			host.activateConnection(connection)
		}
		if done {
			return
		}
	}
}

func (host *InstanceHost) handle(connection io.ReadWriteCloser, call request) (any, *rpcError, bool) {
	switch call.Method {
	case "instance.attach":
		var params struct {
			Name string `json:"name"`
			Rows int    `json:"rows"`
			Cols int    `json:"cols"`
		}
		if decodeParams(call.Params, &params) != nil || params.Name != host.Name || params.Rows < 1 || params.Rows > 1000 || params.Cols < 1 || params.Cols > 1000 {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		rows, cols, err := host.Process.Resize(params.Rows, params.Cols)
		if err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		stream := &instanceStream{id: randomID(), connection: connection}
		host.mu.Lock()
		if host.closed {
			host.mu.Unlock()
			return nil, &rpcError{Code: -32001, Message: "instance unavailable"}, false
		}
		host.streams[stream.id] = stream
		host.mu.Unlock()
		return map[string]any{"stream_id": stream.id, "rows": rows, "cols": cols}, nil, false
	case "instance.input":
		var params struct {
			Name     string `json:"name"`
			StreamID string `json:"stream_id"`
			Data     string `json:"data"`
		}
		if decodeParams(call.Params, &params) != nil || params.Name != host.Name {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		if _, ok := host.stream(params.StreamID); !ok {
			return nil, &rpcError{Code: -32002, Message: "unknown stream"}, false
		}
		data, err := base64.StdEncoding.DecodeString(params.Data)
		if err != nil || len(data) > 48*1024 {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		written, err := host.Process.WriteInput(data)
		if err != nil {
			return nil, &rpcError{Code: -32001, Message: "instance unavailable"}, false
		}
		return map[string]any{"accepted_bytes": written}, nil, false
	case "instance.resize":
		var params struct {
			Name     string `json:"name"`
			StreamID string `json:"stream_id"`
			Rows     int    `json:"rows"`
			Cols     int    `json:"cols"`
		}
		if decodeParams(call.Params, &params) != nil || params.Name != host.Name || params.Rows < 1 || params.Rows > 1000 || params.Cols < 1 || params.Cols > 1000 {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		if _, ok := host.stream(params.StreamID); !ok {
			return nil, &rpcError{Code: -32002, Message: "unknown stream"}, false
		}
		rows, cols, err := host.Process.Resize(params.Rows, params.Cols)
		if err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		return map[string]any{"rows": rows, "cols": cols}, nil, false
	case "instance.detach":
		var params struct {
			Name     string `json:"name"`
			StreamID string `json:"stream_id"`
		}
		if decodeParams(call.Params, &params) != nil || params.Name != host.Name {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		stream, ok := host.stream(params.StreamID)
		if !ok {
			return nil, &rpcError{Code: -32002, Message: "unknown stream"}, false
		}
		host.removeStream(stream.id)
		return map[string]any{"detached": true}, nil, true
	case "instance.close":
		var params struct {
			Name string `json:"name"`
		}
		if decodeParams(call.Params, &params) != nil || params.Name != host.Name {
			return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
		}
		if err := host.Close(); err != nil {
			return nil, &rpcError{Code: -32001, Message: "instance unavailable"}, false
		}
		return map[string]any{"closed": true}, nil, true
	default:
		if strings.HasPrefix(call.Method, "agent.workspace.") {
			var params map[string]json.RawMessage
			host.mu.Lock()
			handler := host.Project
			closed := host.closed
			host.mu.Unlock()
			if handler == nil || closed || decodeParams(call.Params, &params) != nil {
				return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
			}
			var name string
			if json.Unmarshal(params["name"], &name) != nil || name != host.Name {
				return nil, &rpcError{Code: -32602, Message: "invalid params"}, false
			}
			result, err := handler.HandleProjectRequest(call.Method, call.Params)
			if err != nil {
				return nil, &rpcError{Code: -32001, Message: "workspace request failed"}, false
			}
			return result, nil, false
		}
		return nil, &rpcError{Code: -32601, Message: "method not found"}, false
	}
}

func (host *InstanceHost) pumpOutput() {
	buffer := make([]byte, 48*1024)
	for {
		count, err := host.Process.ReadOutput(buffer)
		if count > 0 {
			host.broadcast(buffer[:count], false, nil)
		}
		if err != nil {
			code := 0
			if process, ok := host.Process.(interface{ ExitCode() int }); ok {
				code = process.ExitCode()
			}
			host.finish(&code)
			return
		}
	}
}

func (host *InstanceHost) broadcast(data []byte, eof bool, exitCode *int) {
	host.mu.Lock()
	streams := make([]*instanceStream, 0, len(host.streams))
	for _, stream := range host.streams {
		streams = append(streams, stream)
	}
	host.mu.Unlock()
	for _, stream := range streams {
		stream.writeMu.Lock()
		if !stream.ready {
			if stream.pendingBytes+len(data) <= maxInstanceFrameBytes {
				stream.pending = append(stream.pending, append([]byte(nil), data...))
				stream.pendingBytes += len(data)
			}
			stream.writeMu.Unlock()
			continue
		}
		host.writeOutput(stream, data, eof, exitCode)
		stream.writeMu.Unlock()
	}
}

func (host *InstanceHost) writeOutput(stream *instanceStream, data []byte, eof bool, exitCode *int) {
	stream.sequence++
	params := map[string]any{"name": host.Name, "stream_id": stream.id, "sequence": stream.sequence, "data": base64.StdEncoding.EncodeToString(data), "eof": eof}
	if exitCode != nil {
		params["exit_code"] = *exitCode
	}
	_ = writeJSONLine(stream.connection, map[string]any{"jsonrpc": "2.0", "method": "instance.output", "params": params})
}

func (host *InstanceHost) activateConnection(connection io.ReadWriteCloser) {
	host.mu.Lock()
	streams := make([]*instanceStream, 0, 1)
	for _, stream := range host.streams {
		if stream.connection == connection {
			streams = append(streams, stream)
		}
	}
	host.mu.Unlock()
	for _, stream := range streams {
		stream.writeMu.Lock()
		stream.ready = true
		for _, data := range stream.pending {
			host.writeOutput(stream, data, false, nil)
		}
		stream.pending = nil
		stream.pendingBytes = 0
		stream.writeMu.Unlock()
	}
}

func (host *InstanceHost) Close() error {
	host.closeOnce.Do(func() {
		host.closeErr = host.Process.Close()
		code := 0
		if process, ok := host.Process.(interface{ ExitCode() int }); ok {
			code = process.ExitCode()
		}
		host.finish(&code)
	})
	return host.closeErr
}

func (host *InstanceHost) finish(exitCode *int) {
	host.mu.Lock()
	if host.closed {
		host.mu.Unlock()
		return
	}
	host.closed = true
	project := host.Project
	host.Project = nil
	streams := make([]*instanceStream, 0, len(host.streams))
	for _, stream := range host.streams {
		streams = append(streams, stream)
	}
	host.streams = make(map[string]*instanceStream)
	host.mu.Unlock()
	if project != nil {
		_ = project.CloseProjectRequests()
	}
	for _, stream := range streams {
		stream.writeMu.Lock()
		host.writeOutput(stream, nil, true, exitCode)
		stream.writeMu.Unlock()
		_ = stream.connection.Close()
	}
	if host.OnClose != nil {
		host.OnClose()
	}
}

func (host *InstanceHost) stream(id string) (*instanceStream, bool) {
	host.mu.Lock()
	defer host.mu.Unlock()
	stream, ok := host.streams[id]
	return stream, ok
}

func (host *InstanceHost) removeStream(id string) {
	host.mu.Lock()
	delete(host.streams, id)
	host.mu.Unlock()
}

func (host *InstanceHost) detachConnection(connection io.ReadWriteCloser) {
	host.mu.Lock()
	defer host.mu.Unlock()
	for id, stream := range host.streams {
		if stream.connection == connection {
			delete(host.streams, id)
		}
	}
}

func parseRequest(data []byte) (request, error) {
	var call request
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&call); err != nil || call.JSONRPC != "2.0" || call.ID == "" || len(call.Params) == 0 || call.Params[0] != '{' {
		return request{}, errors.New("invalid request")
	}
	return call, nil
}

func writeJSONLine(writer io.Writer, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = writer.Write(data)
	return err
}
