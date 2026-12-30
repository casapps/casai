package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

type protocolTestConn struct {
	response *bytes.Reader
	request  bytes.Buffer
}

func (connection *protocolTestConn) Read(data []byte) (int, error) {
	return connection.response.Read(data)
}
func (connection *protocolTestConn) Write(data []byte) (int, error) {
	return connection.request.Write(data)
}
func (*protocolTestConn) Close() error { return nil }

func TestRPCProtocolValidationAndFrames(t *testing.T) {
	for _, name := range []string{"A", "build-1", "build_name", "build.name"} {
		if err := validateInstanceName(name); err != nil {
			t.Errorf("valid instance name %q: %v", name, err)
		}
	}
	for _, name := range []string{"", "bad name", "../escape", "name/child"} {
		if err := validateInstanceName(name); err == nil {
			t.Errorf("invalid instance name %q was accepted", name)
		}
	}
	if err := decodeStrict([]byte(`{"name":"Build","extra":true}`), &struct {
		Name string `json:"name"`
	}{}); err == nil {
		t.Fatal("unknown protocol field was accepted")
	}
	if err := decodeStrict([]byte(`{} {}`), &struct{}{}); err == nil {
		t.Fatal("trailing protocol JSON was accepted")
	}
	if _, err := readFrame(bufio.NewReader(bytes.NewBufferString("long-frame\n")), 4); err == nil {
		t.Fatal("oversized protocol frame was accepted")
	}
	if _, err := readFrame(bufio.NewReader(bytes.NewBuffer(nil)), 4); !errors.Is(err, io.EOF) {
		t.Fatalf("empty protocol stream error = %v, want EOF", err)
	}
}

func TestRPCProtocolResponseChecksAndSuccess(t *testing.T) {
	tests := []struct {
		name     string
		response string
		wantErr  bool
	}{
		{"success", `{"jsonrpc":"2.0","id":"1","result":{"sockets":[]}}`, false},
		{"wrong id", `{"jsonrpc":"2.0","id":"2","result":{"sockets":[]}}`, true},
		{"rpc error", `{"jsonrpc":"2.0","id":"1","error":{"code":-1,"message":"unavailable"}}`, true},
		{"missing result", `{"jsonrpc":"2.0","id":"1"}`, true},
		{"unknown field", `{"jsonrpc":"2.0","id":"1","result":{},"extra":true}`, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			connection := &protocolTestConn{response: bytes.NewReader([]byte(test.response + "\n"))}
			var result struct {
				Sockets []SocketRecord `json:"sockets"`
			}
			err := rpcCall(context.Background(), connection, bufio.NewReader(connection), "1", "socket.list", map[string]any{}, &result, maxInstanceFrameBytes)
			if (err != nil) != test.wantErr {
				t.Fatalf("rpcCall() error = %v, wantErr %t", err, test.wantErr)
			}
			if !test.wantErr && !bytes.Contains(connection.request.Bytes(), []byte(`"method":"socket.list"`)) {
				t.Fatalf("request was not serialized: %s", connection.request.String())
			}
		})
	}
}
