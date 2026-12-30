package instances

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
)

func TestSystemWebChildRPCClientUsesTypedClosedMethods(t *testing.T) {
	clientConn, brokerConn := net.Pipe()
	client, err := NewSystemWebChildRPCClient(clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	go serveSystemWebChildRPCFixture(brokerConn, t, func(call systemWebChildFrame) (any, error) {
		switch call.Method {
		case "broker.auth.resolve":
			var params map[string]json.RawMessage
			if json.Unmarshal(call.Params, &params) != nil || len(params) != 1 || string(params["hash"]) != `"`+mirrorTestHash+`"` {
				return nil, io.ErrUnexpectedEOF
			}
			return map[string]any{"authenticated": true, "username": "alice", "uid": "1002", "token_generation": 7, "relay_id": "123e4567-e89b-42d3-a456-426614174000"}, nil
		case "broker.relay.request":
			if err := writeAll(brokerConn, []byte(`{"jsonrpc":"2.0","method":"broker.relay.notification","params":{"relay_id":"123e4567-e89b-42d3-a456-426614174000","notification":{"jsonrpc":"2.0","method":"instance.output","params":{"name":"Build","stream_id":"s-1","sequence":1,"data":"eA==","eof":false}}}}`+"\n")); err != nil {
				return nil, err
			}
			return map[string]any{"sockets": []any{}}, nil
		case "broker.token.mirror.next":
			return map[string]any{"event": map[string]any{"sequence": 1, "username": "alice", "scope": "web", "generation": 1, "enabled": true, "created_at": 100, "last_seen_at": nil}}, nil
		case "broker.token.mirror.ack":
			return map[string]any{"acknowledged": true, "sequence": 1}, nil
		case "broker.relay.close":
			return map[string]any{"closed": true}, nil
		default:
			return nil, io.ErrUnexpectedEOF
		}
	})

	identity, err := client.ResolveSystemToken(context.Background(), mirrorTestHash)
	if err != nil || !identity.Authenticated || identity.Username != "alice" || identity.UID != "1002" || identity.TokenGeneration != 7 {
		t.Fatalf("ResolveSystemToken() = %#v, %v", identity, err)
	}
	result, err := client.RelayRequest(context.Background(), identity.RelayID, "socket.list", json.RawMessage(`{}`))
	if err != nil || string(result) != `{"sockets":[]}` {
		t.Fatalf("RelayRequest() = %s, %v", result, err)
	}
	closed, err := client.CloseRelay(context.Background(), identity.RelayID)
	if err != nil || !closed {
		t.Fatalf("CloseRelay() = %t, %v", closed, err)
	}
	select {
	case notification := <-client.Notifications():
		if notification.RelayID != identity.RelayID || !json.Valid(notification.Notification) {
			t.Fatalf("notification = %#v", notification)
		}
	default:
		t.Fatal("broker notification was not delivered")
	}
	event, err := client.MirrorNext(context.Background(), 0)
	if err != nil || event == nil || event.Sequence != 1 || event.Username != "alice" {
		t.Fatalf("MirrorNext() = %#v, %v", event, err)
	}
	if err := client.MirrorAck(context.Background(), 1); err != nil {
		t.Fatalf("MirrorAck() = %v", err)
	}
}

func TestSystemWebChildRPCClientRejectsRawTokenAndNonLowercaseHash(t *testing.T) {
	clientConn, brokerConn := net.Pipe()
	client, err := NewSystemWebChildRPCClient(clientConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := client.ResolveSystemToken(context.Background(), strings.ToUpper(mirrorTestHash)); err == nil {
		t.Fatal("uppercase token hash was accepted")
	}
	if _, err := client.RelayRequest(context.Background(), "123e4567-e89b-42d3-a456-426614174000", "token.set", json.RawMessage(`{"hash":"`+mirrorTestHash+`","scope":"web","token":"raw-secret"}`)); err == nil {
		t.Fatal("raw token relay request was accepted")
	}
	_ = brokerConn.Close()
}

func serveSystemWebChildRPCFixture(connection net.Conn, t *testing.T, handle func(systemWebChildFrame) (any, error)) {
	defer func() {
		if err := connection.Close(); err != nil {
			t.Error(err)
		}
	}()
	reader := bufio.NewReader(connection)
	for {
		line, err := readLimitedLine(reader, maxSystemRelayFrameBytes)
		if err != nil {
			return
		}
		var call systemWebChildFrame
		if json.Unmarshal(line, &call) != nil {
			return
		}
		result, err := handle(call)
		if err != nil {
			t.Errorf("fixture request handling failed: %v", err)
			return
		}
		response, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": call.ID, "result": result})
		if err != nil {
			t.Errorf("fixture response encoding failed: %v", err)
			return
		}
		if err := writeAll(connection, append(response, '\n')); err != nil {
			return
		}
	}
}
