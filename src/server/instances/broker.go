package instances

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"time"
)

const maxInstanceFrameBytes = 1 << 20

type Broker struct {
	Registry    *Registry
	Status      func() any
	mu          sync.Mutex
	connections map[string]int
	requests    map[string][]time.Time
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      string    `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func NewBroker(registry *Registry, status ...func() any) *Broker {
	broker := &Broker{Registry: registry, connections: make(map[string]int), requests: make(map[string][]time.Time)}
	if len(status) > 0 {
		broker.Status = status[0]
	}
	return broker
}

func (broker *Broker) ServeConn(connection io.ReadWriteCloser, username string) {
	broker.serveConnWithUID(connection, username, "")
}

func (broker *Broker) serveConnWithUID(connection io.ReadWriteCloser, username, uid string) {
	if connection == nil {
		return
	}
	if broker == nil || broker.Registry == nil || username == "" {
		_ = connection.Close()
		return
	}
	broker.mu.Lock()
	if broker.connections[username] >= 4 {
		broker.mu.Unlock()
		_ = connection.Close()
		return
	}
	broker.connections[username]++
	broker.mu.Unlock()
	defer func() {
		broker.mu.Lock()
		broker.connections[username]--
		broker.mu.Unlock()
		_ = connection.Close()
	}()
	reader := bufio.NewReader(connection)
	for {
		if deadline, ok := connection.(interface{ SetReadDeadline(time.Time) error }); ok {
			_ = deadline.SetReadDeadline(time.Now().Add(30 * time.Second))
		}
		line, err := readLimitedLine(reader, 4096)
		if err != nil {
			return
		}
		result := broker.handleWithUID(username, uid, line)
		if err := broker.writeResponse(connection, result); err != nil {
			return
		}
	}
}

func readLimitedLine(reader *bufio.Reader, limit int) ([]byte, error) {
	line := make([]byte, 0, limit)
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > limit {
			return nil, errors.New("request frame too large")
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

func (broker *Broker) handle(username string, data []byte) response {
	return broker.handleWithUID(username, "", data)
}

func (broker *Broker) handleWithUID(username, uid string, data []byte) response {
	var call request
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&call) != nil || hasTrailingJSON(decoder) || call.JSONRPC != "2.0" || call.ID == "" || len(call.Params) == 0 || call.Params[0] != '{' {
		return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32600, Message: "invalid request"}}
	}
	if !broker.allow(username) {
		return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32002, Message: "request limit reached"}}
	}
	var result any
	switch call.Method {
	case "socket.register":
		var params struct {
			Name     string `json:"name"`
			Surface  string `json:"surface"`
			PID      int    `json:"pid"`
			Title    string `json:"title"`
			Version  string `json:"version"`
			Protocol int    `json:"protocol"`
		}
		if decodeParams(call.Params, &params) != nil || validateName(params.Name) != nil || params.Surface == "" || len(params.Surface) > 32 || params.PID < 1 || len(params.Title) > 256 || params.Version == "" || params.Protocol < 0 {
			return invalid(call.ID)
		}
		if params.Protocol != 1 {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32003, Message: "unsupported protocol version"}}
		}
		record, err := broker.Registry.Register(username, Record{Name: params.Name, Surface: params.Surface, PID: params.PID, Title: cleanTitle(params.Title), Version: params.Version, Protocol: params.Protocol})
		if errors.Is(err, errRegistryPersistence) {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32001, Message: "persistence unavailable"}}
		}
		if errors.Is(err, errRegistryLimit) {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32002, Message: "per-user limit reached"}}
		}
		if err != nil {
			return invalid(call.ID)
		}
		result = map[string]any{"registered": true, "socket": publicRecord(record)}
	case "socket.heartbeat":
		var params struct {
			Name  string `json:"name"`
			Title string `json:"title"`
		}
		if decodeParams(call.Params, &params) != nil || validateName(params.Name) != nil || len(params.Title) > 256 {
			return invalid(call.ID)
		}
		record, err := broker.Registry.Heartbeat(username, params.Name, cleanTitle(params.Title))
		if errors.Is(err, errRegistryPersistence) {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32001, Message: "persistence unavailable"}}
		}
		if errors.Is(err, errRegistryNotFound) {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32004, Message: "record not found"}}
		}
		if err != nil {
			return invalid(call.ID)
		}
		result = map[string]any{"accepted": true, "socket": publicRecord(record)}
	case "socket.deregister":
		var params struct {
			Name string `json:"name"`
		}
		if decodeParams(call.Params, &params) != nil || validateName(params.Name) != nil {
			return invalid(call.ID)
		}
		removed, err := broker.Registry.Deregister(username, params.Name)
		if err != nil {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32001, Message: "persistence unavailable"}}
		}
		result = map[string]any{"removed": removed}
	case "socket.list":
		var params struct{}
		if decodeParams(call.Params, &params) != nil {
			return invalid(call.ID)
		}
		records := broker.Registry.List(username)
		public := make([]map[string]any, 0, len(records))
		for _, record := range records {
			public = append(public, publicRecord(record))
		}
		result = map[string]any{"sockets": public}
	case "token.set":
		var params struct {
			Hash  string `json:"hash"`
			Scope string `json:"scope"`
			Name  string `json:"name"`
		}
		if decodeParams(call.Params, &params) != nil {
			return invalid(call.ID)
		}
		if params.Scope == "" {
			params.Scope = "web"
		}
		if params.Scope != "web" && params.Scope != "agent" || params.Scope == "web" && params.Name != "" || params.Scope == "agent" && validateName(params.Name) != nil || !validTokenHash(params.Hash) {
			return invalid(call.ID)
		}
		scope, generation, err := broker.Registry.setTokenForUID(username, uid, params.Scope, params.Name, params.Hash)
		if errors.Is(err, errRegistryPersistence) {
			return persistenceFailure(call.ID)
		}
		if err != nil {
			return invalid(call.ID)
		}
		result = map[string]any{"stored": true, "scope": scope, "generation": generation}
	case "token.revoke":
		var params struct {
			Scope string `json:"scope"`
			Name  string `json:"name"`
		}
		if decodeParams(call.Params, &params) != nil || params.Scope != "web" && params.Scope != "agent" || params.Scope == "web" && params.Name != "" || params.Scope == "agent" && validateName(params.Name) != nil {
			return invalid(call.ID)
		}
		revoked, generation, err := broker.Registry.revokeTokenForUID(username, uid, params.Scope, params.Name)
		if errors.Is(err, errRegistryPersistence) {
			return persistenceFailure(call.ID)
		}
		if err != nil {
			return invalid(call.ID)
		}
		result = map[string]any{"revoked": revoked, "scope": params.Scope, "generation": generation}
	case "token.list":
		var params struct{}
		if decodeParams(call.Params, &params) != nil {
			return invalid(call.ID)
		}
		result = map[string]any{"tokens": broker.Registry.ListTokens(username)}
	case "server.status":
		var params struct{}
		if decodeParams(call.Params, &params) != nil {
			return invalid(call.ID)
		}
		if broker.Status == nil {
			return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32001, Message: "persistence unavailable"}}
		}
		result = broker.Status()
	default:
		return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32601, Message: "method not found"}}
	}
	return response{JSONRPC: "2.0", ID: call.ID, Result: result}
}

func publicRecord(record Record) map[string]any {
	return map[string]any{
		"name":       record.Name,
		"surface":    record.Surface,
		"pid":        record.PID,
		"title":      record.Title,
		"version":    record.Version,
		"protocol":   record.Protocol,
		"boot_id":    record.BootID,
		"started_at": record.StartedAt,
		"state":      record.State,
	}
}

func (broker *Broker) allow(username string) bool {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	now := time.Now()
	cutoff := now.Add(-time.Second)
	active := broker.requests[username][:0]
	for _, requestTime := range broker.requests[username] {
		if requestTime.After(cutoff) {
			active = append(active, requestTime)
		}
	}
	if len(active) >= 10 {
		broker.requests[username] = active
		return false
	}
	broker.requests[username] = append(active, now)
	return true
}

func (broker *Broker) writeResponse(connection io.Writer, value response) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = connection.Write(data)
	return err
}

func decodeParams(data json.RawMessage, destination any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if hasTrailingJSON(decoder) {
		return errors.New("multiple JSON values")
	}
	return nil
}

func hasTrailingJSON(decoder *json.Decoder) bool {
	var extra any
	return !errors.Is(decoder.Decode(&extra), io.EOF)
}

func invalid(id string) response {
	return response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid params"}}
}

func persistenceFailure(id string) response {
	return response{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32001, Message: "persistence unavailable"}}
}
