package instances

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRegistryPersistsAndScopesRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets.json")
	registry, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	second, err := registry.Register("alice", Record{Name: "Build", Surface: "tui", PID: os.Getpid(), Title: "Build", Version: "1.0.0", Protocol: 1})
	if err != nil {
		t.Fatal(err)
	}
	if second.State != "live" || second.StartedAt == "" {
		t.Fatalf("registered record lacks lifecycle metadata: %+v", second)
	}
	if got := registry.List("bob"); len(got) != 0 {
		t.Fatalf("another user's records leaked: %+v", got)
	}
	reopened, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.List("alice")
	if len(got) != 1 || got[0].Name != "Build" || got[0].State != "unconfirmed" {
		t.Fatalf("recovered registry = %+v", got)
	}
	reconnected, err := reopened.Register("alice", Record{Name: "Build", Surface: "tui", PID: os.Getpid(), Title: "Build", Version: "1.0.1", Protocol: 1})
	if err != nil {
		t.Fatalf("re-register recovered instance: %v", err)
	}
	if records := reopened.List("alice"); len(records) != 1 || records[0].State != "live" || records[0].PID != os.Getpid() {
		t.Fatalf("reconnected registry = %+v", records)
	}
	if reconnected.State != "live" {
		t.Fatalf("reconnected record state = %q", reconnected.State)
	}
}

func TestRegistryRejectsCaseInsensitiveDuplicate(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register("alice", Record{Name: "Build", Surface: "tui", PID: os.Getpid(), Title: "Build", Version: "1.0.0", Protocol: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register("alice", Record{Name: "build", Surface: "gui", PID: os.Getpid(), Title: "Editor", Version: "1.0.0", Protocol: 1}); err == nil {
		t.Fatal("case-insensitive duplicate name was accepted")
	}
}

func TestBrokerRejectsUnsupportedProtocolVersion(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(registry)
	result := broker.handle("alice", []byte(`{"jsonrpc":"2.0","id":"1","method":"socket.register","params":{"name":"Build","surface":"tui","pid":12,"title":"Build","version":"1.0.0","protocol":2}}`))
	if result.Error == nil || result.Error.Code != -32003 {
		t.Fatalf("unsupported protocol response = %+v", result)
	}
}

func TestBrokerRejectsTrailingJSON(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(registry)
	result := broker.handle("alice", []byte(`{"jsonrpc":"2.0","id":"1","method":"socket.list","params":{}} {}`))
	if result.Error == nil || result.Error.Code != -32600 {
		t.Fatalf("trailing JSON response = %+v", result)
	}
	if strings.Contains(result.Error.Message, "{}") {
		t.Fatal("error message exposed submitted data")
	}
}

func TestBrokerCoversSocketTokenAndStatusMethods(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(registry, func() any { return map[string]string{"state": "ready"} })
	calls := []string{
		`{"jsonrpc":"2.0","id":"1","method":"socket.register","params":{"name":"Build","surface":"tui","pid":` + jsonNumber(os.Getpid()) + `,"title":"Build","version":"1.0.0","protocol":1}}`,
		`{"jsonrpc":"2.0","id":"2","method":"socket.heartbeat","params":{"name":"Build","title":"Build updated"}}`,
		`{"jsonrpc":"2.0","id":"3","method":"socket.list","params":{}}`,
		`{"jsonrpc":"2.0","id":"4","method":"token.set","params":{"scope":"web","hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}`,
		`{"jsonrpc":"2.0","id":"5","method":"token.set","params":{"scope":"agent","name":"Build","hash":"abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"}}`,
		`{"jsonrpc":"2.0","id":"6","method":"token.list","params":{}}`,
		`{"jsonrpc":"2.0","id":"7","method":"token.revoke","params":{"scope":"agent","name":"Build"}}`,
		`{"jsonrpc":"2.0","id":"8","method":"token.revoke","params":{"scope":"web"}}`,
		`{"jsonrpc":"2.0","id":"9","method":"server.status","params":{}}`,
		`{"jsonrpc":"2.0","id":"10","method":"socket.deregister","params":{"name":"Build"}}`,
	}
	for _, call := range calls {
		var request request
		if err := json.Unmarshal([]byte(call), &request); err != nil {
			t.Fatal(err)
		}
		if result := broker.handle("alice", []byte(call)); result.Error != nil {
			t.Errorf("%s returned error: %+v", request.Method, result.Error)
		}
	}
	if result := NewBroker(registry).handle("alice", []byte(`{"jsonrpc":"2.0","id":"11","method":"server.status","params":{}}`)); result.Error == nil {
		t.Fatal("status without a provider succeeded")
	}
	if result := NewBroker(registry).handle("alice", []byte(`{"jsonrpc":"2.0","id":"12","method":"unknown","params":{}}`)); result.Error == nil || result.Error.Code != -32601 {
		t.Fatalf("unknown method response = %+v", result)
	}
}

func jsonNumber(value int) string {
	return strings.TrimSpace(strconv.Itoa(value))
}

func TestTokenMethodsPersistHashesWithoutReturningThem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets.json")
	registry, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	broker := NewBroker(registry)
	set := broker.handle("alice", []byte(`{"jsonrpc":"2.0","id":"1","method":"token.set","params":{"scope":"agent","name":"build","hash":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}`))
	if set.Error != nil {
		t.Fatalf("token.set failed: %+v", set.Error)
	}
	encoded, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "0123456789abcdef") {
		t.Fatal("token response exposed a token hash")
	}
	reopened, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if tokens := reopened.ListTokens("alice"); len(tokens) != 1 || tokens[0].Name != "build" {
		t.Fatalf("persisted tokens = %+v", tokens)
	}
	if tokens := reopened.ListTokens("bob"); len(tokens) != 0 {
		t.Fatalf("another user's tokens leaked: %+v", tokens)
	}
}

func TestRegistrySystemTokenRetryKeepsCommittedGeneration(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	firstScope, firstGeneration, err := registry.SetToken("alice", "web", "", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	retryScope, retryGeneration, err := registry.SetToken("alice", "web", "", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if firstScope != "web" || retryScope != firstScope || firstGeneration != 1 || retryGeneration != firstGeneration {
		t.Fatalf("scope/generation changed on an idempotent retry: %q/%d then %q/%d", firstScope, firstGeneration, retryScope, retryGeneration)
	}
	_, changedGeneration, err := registry.SetToken("alice", "web", "", "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789")
	if err != nil {
		t.Fatal(err)
	}
	if changedGeneration != firstGeneration+1 {
		t.Fatalf("generation after a changed token = %d, want %d", changedGeneration, firstGeneration+1)
	}
}

func TestRegistrySystemTokenRevokeRetryKeepsCommittedGeneration(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	firstRevoked, firstGeneration, err := registry.RevokeToken("alice", "web", "")
	if err != nil {
		t.Fatal(err)
	}
	retryRevoked, retryGeneration, err := registry.RevokeToken("alice", "web", "")
	if err != nil {
		t.Fatal(err)
	}
	if !firstRevoked || retryRevoked || firstGeneration != 2 || retryGeneration != firstGeneration {
		t.Fatalf("revoke result changed on retry: %t/%d then %t/%d", firstRevoked, firstGeneration, retryRevoked, retryGeneration)
	}
}

func TestRegistryMarksDeadProcessGoneAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets.json")
	registry, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register("alice", Record{Name: "Build", Surface: "tui", PID: 2147483647, Title: "Build", Version: "1.0.0", Protocol: 1}); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	records := reopened.List("alice")
	if len(records) != 1 || records[0].State != "gone" {
		t.Fatalf("dead process recovery state = %+v", records)
	}
}
