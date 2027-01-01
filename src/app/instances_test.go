package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strings"
	"testing"
)

type instanceTestDialer struct {
	response   string
	paths      []string
	connection *protocolTestConn
}

func (dialer *instanceTestDialer) DialContext(_ context.Context, path string) (io.ReadWriteCloser, error) {
	dialer.paths = append(dialer.paths, path)
	dialer.connection = &protocolTestConn{response: bytes.NewReader([]byte(dialer.response + "\n"))}
	return dialer.connection, nil
}

func TestLocalInstancesRegistersOnlySystemTokenDigest(t *testing.T) {
	token := "sys_0123456789ABCDEFGHIJKLMNOPQRSTUV"
	dialer := &instanceTestDialer{response: `{"jsonrpc":"2.0","id":"1","result":{"stored":true,"scope":"web","generation":1}}`}
	instances := &LocalInstances{BrokerPath: "/broker", Dialer: dialer}
	if err := instances.SetSystemToken(context.Background(), token); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(token))
	request := dialer.connection.request.String()
	if !strings.Contains(request, `"method":"token.set"`) || !strings.Contains(request, hex.EncodeToString(digest[:])) {
		t.Fatalf("broker request did not contain the token digest: %s", request)
	}
	if strings.Contains(request, token) {
		t.Fatal("raw system token was sent to the broker")
	}
}

func TestLocalInstancesRejectsInvalidSystemToken(t *testing.T) {
	instances := &LocalInstances{}
	for _, token := range []string{"", "own_0123456789ABCDEFGHIJKLMNOPQRSTUV", "sys_short", "sys_0123456789ABCDEFGHIJKLMNOPQRSTU!"} {
		if err := instances.SetSystemToken(context.Background(), token); err == nil {
			t.Errorf("SetSystemToken(%q) accepted invalid token", token)
		}
	}
}

func TestLocalInstancesBrokerLifecycleRequests(t *testing.T) {
	tests := []struct {
		name, method, result, requestPart string
		call                              func(*LocalInstances) error
	}{
		{"list", "socket.list", `{"sockets":[{"name":"build-1"}]}`, `"method":"socket.list"`, func(instances *LocalInstances) error {
			sockets, err := instances.List(context.Background())
			if err == nil && (len(sockets) != 1 || sockets[0].Name != "build-1") {
				t.Fatalf("List() = %#v", sockets)
			}
			return err
		}},
		{"register", "socket.register", `{"registered":true,"socket":{"name":"build-1"}}`, `"method":"socket.register"`, func(instances *LocalInstances) error {
			socket, err := instances.Register(context.Background(), SocketRecord{Name: "build-1", Surface: "tui", PID: 10, Version: "1.0", Protocol: 1})
			if err == nil && socket.Name != "build-1" {
				t.Fatalf("Register() = %#v", socket)
			}
			return err
		}},
		{"heartbeat", "socket.heartbeat", `{"accepted":true,"socket":{"name":"build-1"}}`, `"method":"socket.heartbeat"`, func(instances *LocalInstances) error {
			socket, err := instances.Heartbeat(context.Background(), "build-1", "build")
			if err == nil && socket.Name != "build-1" {
				t.Fatalf("Heartbeat() = %#v", socket)
			}
			return err
		}},
		{"deregister", "socket.deregister", `{"removed":true}`, `"method":"socket.deregister"`, func(instances *LocalInstances) error {
			removed, err := instances.Deregister(context.Background(), "build-1")
			if err == nil && !removed {
				t.Fatal("Deregister() did not report removal")
			}
			return err
		}},
		{"status", "server.status", `{"status":"healthy","update":{"available":false}}`, `"method":"server.status"`, func(instances *LocalInstances) error {
			status, err := instances.Status(context.Background())
			if err == nil && (status["status"] != "healthy" || status["update"] == nil) {
				t.Fatalf("Status() = %#v", status)
			}
			return err
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dialer := &instanceTestDialer{response: `{"jsonrpc":"2.0","id":"1","result":` + test.result + `}`}
			instances := &LocalInstances{BrokerPath: "/broker", Dialer: dialer}
			if err := test.call(instances); err != nil {
				t.Fatal(err)
			}
			if len(dialer.paths) != 1 || dialer.paths[0] != "/broker" {
				t.Fatalf("dial paths = %v", dialer.paths)
			}
		})
	}
}

func TestLocalInstancesValidationAndFallback(t *testing.T) {
	instances := &LocalInstances{}
	if _, err := instances.Register(context.Background(), SocketRecord{Name: "../escape", Surface: "tui", PID: 1, Version: "1", Protocol: 1}); err == nil {
		t.Fatal("invalid registration name was accepted")
	}
	if _, err := instances.Register(context.Background(), SocketRecord{Name: "valid", Surface: "tui", PID: 0, Version: "1", Protocol: 1}); err == nil {
		t.Fatal("invalid registration fields were accepted")
	}
	if _, err := instances.Heartbeat(context.Background(), "valid", strings.Repeat("x", 257)); err == nil {
		t.Fatal("oversized heartbeat title was accepted")
	}
	if _, err := instances.Deregister(context.Background(), "bad/name"); err == nil {
		t.Fatal("invalid deregistration name was accepted")
	}
	if _, err := instances.Create(context.Background(), nil); err == nil {
		t.Fatal("missing relay was accepted")
	}
	if _, err := instances.Attach(context.Background(), "valid", 0, 80); err == nil {
		t.Fatal("invalid terminal dimensions were accepted")
	}
	if _, err := instances.List(context.Background()); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("unavailable registry error = %v", err)
	}
}
