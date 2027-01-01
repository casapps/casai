package instances

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fixedSystemUID string

func (uid fixedSystemUID) UID(username string) (string, error) {
	if username != "alice" {
		return "", errSystemRelayUnavailable
	}
	return string(uid), nil
}

type testSystemRelayStarter struct {
	relay    *testSystemRelay
	username string
	uid      string
}

func (starter *testSystemRelayStarter) Start(_ context.Context, username, uid string) (SystemUserRelay, error) {
	starter.username = username
	starter.uid = uid
	return starter.relay, nil
}

type testSystemRelay struct {
	methods       []string
	closed        bool
	notifications chan json.RawMessage
}

func (relay *testSystemRelay) Request(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
	relay.methods = append(relay.methods, method)
	return json.RawMessage(`{"sockets":[]}`), nil
}

func (relay *testSystemRelay) Close() error {
	relay.closed = true
	if relay.notifications != nil {
		close(relay.notifications)
		relay.notifications = nil
	}
	return nil
}

func (relay *testSystemRelay) Notifications() <-chan json.RawMessage {
	return relay.notifications
}

func TestSystemWebChildResolvesTokenAndBindsRelayToBrokerIdentity(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", mirrorTestHash); err != nil {
		t.Fatal(err)
	}
	relay := &testSystemRelay{notifications: make(chan json.RawMessage, 1)}
	starter := &testSystemRelayStarter{relay: relay}
	child := &WebChildBroker{Registry: registry, System: NewSystemWebChildBroker(registry, fixedSystemUID("1002"), starter)}
	auth := child.handle([]byte(`{"jsonrpc":"2.0","id":"1","method":"broker.auth.resolve","params":{"hash":"` + mirrorTestHash + `"}}`))
	if auth.Error != nil {
		t.Fatalf("auth resolution failed: %+v", auth.Error)
	}
	var result struct {
		Authenticated   bool   `json:"authenticated"`
		Username        string `json:"username"`
		UID             string `json:"uid"`
		TokenGeneration uint64 `json:"token_generation"`
		RelayID         string `json:"relay_id"`
	}
	encoded, err := json.Marshal(auth.Result)
	if err != nil || json.Unmarshal(encoded, &result) != nil {
		t.Fatalf("decode auth result: %s (%v)", encoded, err)
	}
	if !result.Authenticated || result.Username != "alice" || result.UID != "1002" || result.TokenGeneration != 1 || !validRelayID(result.RelayID) {
		t.Fatalf("auth result was not broker-derived: %+v", result)
	}
	if starter.username != "alice" || starter.uid != "1002" {
		t.Fatalf("relay started for untrusted identity %q/%q", starter.username, starter.uid)
	}
	if strings.Contains(string(encoded), mirrorTestHash) {
		t.Fatal("auth response exposed the token hash")
	}
	mirror := child.handle([]byte(`{"jsonrpc":"2.0","id":"mirror","method":"broker.token.mirror.next","params":{"after_sequence":0}}`))
	if mirror.Error != nil {
		t.Fatalf("token mirror request failed: %+v", mirror.Error)
	}
	mirrorJSON, err := json.Marshal(mirror.Result)
	if err != nil || !strings.Contains(string(mirrorJSON), `"uid":"1002"`) {
		t.Fatalf("token mirror omitted broker-derived UID: %s (%v)", mirrorJSON, err)
	}
	request := child.handle([]byte(`{"jsonrpc":"2.0","id":"2","method":"broker.relay.request","params":{"relay_id":"` + result.RelayID + `","method":"socket.list","params":{}}}`))
	if request.Error != nil || len(relay.methods) != 1 || relay.methods[0] != "socket.list" {
		t.Fatalf("user-bound relay request = %+v, methods=%v", request, relay.methods)
	}
	closeResult := child.handle([]byte(`{"jsonrpc":"2.0","id":"3","method":"broker.relay.close","params":{"relay_id":"` + result.RelayID + `"}}`))
	if closeResult.Error != nil || !relay.closed {
		t.Fatalf("relay close = %+v, closed=%t", closeResult, relay.closed)
	}
}

func TestSystemWebChildReturnsGenericInvalidTokenAndRejectsChildIdentity(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	child := &WebChildBroker{Registry: registry, System: NewSystemWebChildBroker(registry, fixedSystemUID("1002"), &testSystemRelayStarter{relay: &testSystemRelay{}})}
	invalid := child.handle([]byte(`{"jsonrpc":"2.0","id":"1","method":"broker.auth.resolve","params":{"hash":"` + strings.Repeat("0", 64) + `"}}`))
	encoded, err := json.Marshal(invalid.Result)
	if err != nil || string(encoded) != `{"authenticated":false}` {
		t.Fatalf("invalid token response = %s, error=%v", encoded, err)
	}
	injected := child.handle([]byte(`{"jsonrpc":"2.0","id":"2","method":"broker.auth.resolve","params":{"hash":"` + mirrorTestHash + `","username":"bob"}}`))
	if injected.Error == nil || injected.Error.Code != -32602 {
		t.Fatalf("child-selected identity was accepted: %+v", injected)
	}
}

func TestSystemWebChildRejectsUnknownMethodsCrossChannelAndStaleHandles(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", mirrorTestHash); err != nil {
		t.Fatal(err)
	}
	relay := &testSystemRelay{notifications: make(chan json.RawMessage, 1)}
	system := NewSystemWebChildBroker(registry, fixedSystemUID("1002"), &testSystemRelayStarter{relay: relay})
	child := &WebChildBroker{Registry: registry, System: system}
	channelA := system.newChannel()
	channelB := system.newChannel()
	auth := child.handleOnChannel([]byte(`{"jsonrpc":"2.0","id":"1","method":"broker.auth.resolve","params":{"hash":"`+mirrorTestHash+`"}}`), channelA)
	encoded, _ := json.Marshal(auth.Result)
	var result struct {
		RelayID string `json:"relay_id"`
	}
	if err := json.Unmarshal(encoded, &result); err != nil || !validRelayID(result.RelayID) {
		t.Fatalf("decode relay id from %+v: %v", auth, err)
	}
	wrongChannel := child.handleOnChannel([]byte(`{"jsonrpc":"2.0","id":"2","method":"broker.relay.request","params":{"relay_id":"`+result.RelayID+`","method":"socket.list","params":{}}}`), channelB)
	if wrongChannel.Error == nil || wrongChannel.Error.Code != -32602 {
		t.Fatalf("relay id crossed private channels: %+v", wrongChannel)
	}
	unknownMethod := child.handleOnChannel([]byte(`{"jsonrpc":"2.0","id":"3","method":"broker.relay.request","params":{"relay_id":"`+result.RelayID+`","method":"server.status","params":{}}}`), channelA)
	if unknownMethod.Error == nil || unknownMethod.Error.Code != -32602 {
		t.Fatalf("unlisted relay method was accepted: %+v", unknownMethod)
	}
	if _, _, err := registry.SetToken("alice", "web", "", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	stale := child.handleOnChannel([]byte(`{"jsonrpc":"2.0","id":"4","method":"broker.relay.request","params":{"relay_id":"`+result.RelayID+`","method":"socket.list","params":{}}}`), channelA)
	if stale.Error == nil || stale.Error.Code != -32602 || !relay.closed {
		t.Fatalf("stale relay handle was accepted or not closed: response=%+v closed=%t", stale, relay.closed)
	}
	channelA.closeAll()
	channelB.closeAll()
}

func TestSystemRelayValidatesWorkspaceRequestSchemas(t *testing.T) {
	valid := []struct {
		method string
		params string
	}{
		{"agent.workspace.select", `{"name":"work","session_id":"session_0123456789abcdef","directory":"/home/alice/project"}`},
		{"agent.workspace.list", `{"name":"work","session_id":"session_0123456789abcdef"}`},
		{"agent.workspace.read", `{"name":"work","session_id":"session_0123456789abcdef","path":"src/main.go"}`},
		{"agent.workspace.propose", `{"name":"work","session_id":"session_0123456789abcdef","path":"src/main.go","content":"package main"}`},
		{"agent.workspace.apply", `{"name":"work","session_id":"session_0123456789abcdef","proposal_id":"0123456789abcdef0123456789abcdef0123456789abcdef","expected_hash":"` + strings.Repeat("a", 64) + `"}`},
		{"agent.workspace.reject", `{"name":"work","session_id":"session_0123456789abcdef","proposal_id":"0123456789abcdef0123456789abcdef0123456789abcdef"}`},
		{"agent.workspace.discard", `{"name":"work","session_id":"session_0123456789abcdef"}`},
		{"preferences.get", `{}`},
		{"preferences.set", `{"values":{"theme":"auto","lang":"fr"}}`},
	}
	for _, request := range valid {
		if !allowedSystemRelayMethod(request.method) || validateSystemRelayParams(request.method, json.RawMessage(request.params)) != nil {
			t.Errorf("valid workspace request %s was rejected", request.method)
		}
	}
	invalid := []struct {
		method string
		params string
	}{
		{"agent.workspace.read", `{"name":"work","session_id":"short","path":"src/main.go"}`},
		{"agent.workspace.read", `{"name":"work","session_id":"session_0123456789abcdef","path":"../outside"}`},
		{"agent.workspace.apply", `{"name":"work","session_id":"session_0123456789abcdef","proposal_id":"0123456789abcdef0123456789abcdef0123456789abcdef","expected_hash":"bad"}`},
		{"agent.workspace.list", `{"name":"work","session_id":"session_0123456789abcdef","username":"bob"}`},
		{"preferences.set", `{"values":{"theme":"light","path":"/tmp/other.yml"}}`},
		{"preferences.set", `{"values":{"theme":"dark","lang":"not-a-supported-language"}}`},
		{"preferences.set", `{"values":{"display.mode":"tui"}}`},
		{"preferences.set", `{"values":{"theme":"dark","extra":"x"}}`},
	}
	for _, request := range invalid {
		if validateSystemRelayParams(request.method, json.RawMessage(request.params)) == nil {
			t.Errorf("invalid workspace request %s was accepted", request.method)
		}
	}
}

func TestSystemWebChildRejectsRawTokenAndInvalidTerminalRelayFields(t *testing.T) {
	if err := validateSystemRelayParams("token.set", json.RawMessage(`{"hash":"`+mirrorTestHash+`","scope":"web","token":"raw-secret"}`)); err == nil {
		t.Fatal("raw token field crossed the private broker channel")
	}
	if err := validateSystemRelayParams("instance.input", json.RawMessage(`{"name":"Build","stream_id":"s-1","data":"not base64"}`)); err == nil {
		t.Fatal("invalid terminal input was accepted")
	}
	if err := validateSystemRelayParams("instance.attach", json.RawMessage(`{"name":"Build","rows":0,"cols":80}`)); err == nil {
		t.Fatal("invalid terminal dimensions were accepted")
	}
}

func TestSystemWebChildForwardsBoundedRelayNotifications(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", mirrorTestHash); err != nil {
		t.Fatal(err)
	}
	relay := &testSystemRelay{notifications: make(chan json.RawMessage, 1)}
	system := NewSystemWebChildBroker(registry, fixedSystemUID("1002"), &testSystemRelayStarter{relay: relay})
	child := &WebChildBroker{Registry: registry, System: system}
	channel := system.newChannel()
	_ = child.handleOnChannel([]byte(`{"jsonrpc":"2.0","id":"1","method":"broker.auth.resolve","params":{"hash":"`+mirrorTestHash+`"}}`), channel)
	relay.notifications <- json.RawMessage(`{"jsonrpc":"2.0","method":"instance.output","params":{"data":"aGVsbG8="}}`)
	select {
	case notification := <-channel.notify:
		if string(notification.payload) != `{"jsonrpc":"2.0","method":"instance.output","params":{"data":"aGVsbG8="}}` {
			t.Fatalf("forwarded payload changed: %s", notification.payload)
		}
	case <-time.After(time.Second):
		t.Fatal("relay notification was not forwarded to the private child channel")
	}
	channel.closeAll()
}
