package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/web"
)

const systemInstanceTestRelayID = "123e4567-e89b-42d3-a456-426614174000"

func TestSystemInstanceActionBackendRoutesSessionActionsAndStreams(t *testing.T) {
	clientConnection, brokerConnection := net.Pipe()
	client, err := instances.NewSystemWebChildRPCClient(clientConnection)
	if err != nil {
		t.Fatal(err)
	}
	backend, err := NewSystemInstanceActionBackend(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	identity := web.SystemSessionIdentity{Username: "alice", UID: "1002", TokenGeneration: 7, RelayID: systemInstanceTestRelayID}
	go serveSystemInstanceBackendFixture(brokerConnection, t, func(method string, params json.RawMessage) (json.RawMessage, error) {
		switch method {
		case "socket.list":
			return json.RawMessage(`{"sockets":[{"name":"Build","username":"alice","surface":"cli","pid":100,"title":"Build task","version":"1.2.3","protocol":1,"boot_id":"boot","started_at":"2026-12-29T12:00:00Z","state":"live"}]}`), nil
		case "instance.create":
			return json.RawMessage(`{"created":true,"socket":{"name":"New","username":"alice","surface":"cli","pid":101,"title":"New task","version":"1.2.3","protocol":1,"boot_id":"boot","started_at":"2026-12-29T12:00:00Z","state":"live"}}`), nil
		case "instance.input":
			return json.RawMessage(`{"accepted_bytes":3}`), nil
		case "instance.resize":
			return json.RawMessage(`{"rows":30,"cols":90}`), nil
		case "instance.attach":
			notification := `{"jsonrpc":"2.0","method":"broker.relay.notification","params":{"relay_id":"` + systemInstanceTestRelayID + `","notification":{"jsonrpc":"2.0","method":"instance.output","params":{"name":"Build","stream_id":"stream-1","sequence":1,"data":"eA==","eof":false}}}}` + "\n"
			if _, err := brokerConnection.Write([]byte(notification)); err != nil {
				return nil, err
			}
			return json.RawMessage(`{"stream_id":"stream-1","rows":24,"cols":80}`), nil
		case "instance.detach":
			return json.RawMessage(`{"detached":true}`), nil
		case "instance.close":
			return json.RawMessage(`{"closed":true}`), nil
		default:
			return nil, fmt.Errorf("unexpected relay method %s with params %s", method, params)
		}
	})

	items, err := backend.ListInstances(context.Background(), identity)
	if err != nil || len(items) != 1 || items[0].ID != "Build" || items[0].Stale {
		t.Fatalf("ListInstances() = %#v, %v", items, err)
	}
	created, err := backend.CreateInstance(context.Background(), identity)
	if err != nil || created.ID != "New" {
		t.Fatalf("CreateInstance() = %#v, %v", created, err)
	}
	if err := backend.AttachInstance(context.Background(), identity, "Build"); err != nil {
		t.Fatalf("AttachInstance() = %v", err)
	}
	if err := backend.InputInstance(context.Background(), identity, "Build", "stream-1", []byte("abc")); err != nil {
		t.Fatalf("InputInstance() = %v", err)
	}
	rows, cols, err := backend.ResizeInstance(context.Background(), identity, "Build", "stream-1", 30, 90)
	if err != nil || rows != 30 || cols != 90 {
		t.Fatalf("ResizeInstance() = %d x %d, %v", rows, cols, err)
	}
	stream, err := backend.OpenInstanceStream(context.Background(), identity, "Build", 24, 80)
	if err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 4)
	count, err := stream.Read(buffer)
	if err != nil || string(buffer[:count]) != "x" {
		t.Fatalf("stream.Read() = %q, %v", buffer[:count], err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("stream.Close() = %v", err)
	}
	if err := backend.CloseInstance(context.Background(), identity, "Build"); err != nil {
		t.Fatalf("CloseInstance() = %v", err)
	}
	if _, err := backend.ListInstances(context.Background(), web.SystemSessionIdentity{}); !errors.Is(err, web.ErrInstanceBrokerUnavailable) {
		t.Fatalf("invalid identity error = %v", err)
	}
}

func serveSystemInstanceBackendFixture(connection net.Conn, t *testing.T, handle func(string, json.RawMessage) (json.RawMessage, error)) {
	defer func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	}()
	reader := bufio.NewReader(connection)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var call struct {
			ID     string `json:"id"`
			Method string `json:"method"`
			Params struct {
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			} `json:"params"`
		}
		if err := json.Unmarshal(line, &call); err != nil {
			t.Errorf("decode broker request: %v", err)
			return
		}
		result, err := handle(call.Params.Method, call.Params.Params)
		if err != nil {
			t.Error(err)
			return
		}
		response, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
		if err != nil {
			t.Errorf("encode broker response: %v", err)
			return
		}
		if _, err := connection.Write(append(response, '\n')); err != nil {
			return
		}
	}
}

func TestSystemInstanceStreamDrainsOutputBeforeTerminalError(t *testing.T) {
	stream := &systemInstanceStream{
		name:   "Build",
		output: make(chan systemInstanceOutput, 2),
		done:   make(chan struct{}),
	}
	stream.deliver(systemInstanceOutput{name: "Build", sequence: 1, data: []byte("output")})
	stream.fail(io.EOF)

	buffer := make([]byte, 16)
	count, err := stream.Read(buffer)
	if err != nil || string(buffer[:count]) != "output" {
		t.Fatalf("Read() = %q, %v; want queued output", buffer[:count], err)
	}
	if count, err = stream.Read(buffer); count != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("Read() after output = %d, %v; want EOF", count, err)
	}
}

func TestSystemInstanceStreamRejectsOutOfOrderOutput(t *testing.T) {
	stream := &systemInstanceStream{
		name:   "Build",
		output: make(chan systemInstanceOutput, 1),
		done:   make(chan struct{}),
	}
	stream.deliver(systemInstanceOutput{name: "Build", sequence: 2, data: []byte("bad")})
	if _, err := stream.Read(make([]byte, 16)); !errors.Is(err, web.ErrInstanceBrokerUnavailable) {
		t.Fatalf("Read() error = %v; want broker unavailable", err)
	}
}
