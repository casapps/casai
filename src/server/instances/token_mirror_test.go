package instances

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mirrorTestHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestTokenMirrorEventsPersistReplayAndCumulativeAcknowledgment(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets.json")
	registry, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, generation, err := registry.setTokenForUID("alice", "1001", "web", "", mirrorTestHash); err != nil || generation != 1 {
		t.Fatalf("set web token: generation=%d error=%v", generation, err)
	}
	event, err := registry.MirrorNext(0)
	if err != nil || event == nil || event.UID != "1001" {
		t.Fatalf("mirror event omitted verified UID: event=%+v error=%v", event, err)
	}
	first, err := registry.MirrorNext(0)
	if err != nil || first == nil || first.Sequence != 1 || first.Username != "alice" || first.Scope != "web" || first.Generation != 1 || !first.Enabled {
		t.Fatalf("first mirror event = %+v, error=%v", first, err)
	}
	if _, err := registry.MirrorNext(first.Sequence); err == nil {
		t.Fatal("broker allowed requesting the next event before acknowledging the current event")
	}
	if err := registry.MirrorAck(first.Sequence); err != nil {
		t.Fatalf("ack first event: %v", err)
	}
	if _, _, err := registry.SetToken("alice", "agent", "build", strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := reopened.MirrorNext(first.Sequence)
	if err != nil || replayed == nil || replayed.Sequence != 2 || replayed.Scope != "agent" || replayed.Name != "build" {
		t.Fatalf("replayed event = %+v, error=%v", replayed, err)
	}
	if err := reopened.MirrorAck(2); err != nil {
		t.Fatalf("ack offered events: %v", err)
	}
	if err := reopened.MirrorAck(2); err != nil {
		t.Fatalf("repeat cumulative ack: %v", err)
	}
	if event, err := reopened.MirrorNext(2); err != nil || event != nil {
		t.Fatalf("events remained after acknowledgment: %+v, %v", event, err)
	}
	if _, err := reopened.MirrorNext(0); err == nil {
		t.Fatal("stale cursor was accepted after cumulative acknowledgment")
	}
	if err := reopened.MirrorAck(3); err == nil {
		t.Fatal("acknowledgment beyond the highest offered sequence succeeded")
	}
}

func TestTokenMirrorOfferedSequenceSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sockets.json")
	registry, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", mirrorTestHash); err != nil {
		t.Fatal(err)
	}
	if event, err := registry.MirrorNext(0); err != nil || event == nil || event.Sequence != 1 {
		t.Fatalf("offer event = %+v, error=%v", event, err)
	}
	reopened, err := OpenRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.MirrorAck(1); err != nil {
		t.Fatalf("acknowledge durably offered event after restart: %v", err)
	}
	if event, err := reopened.MirrorNext(1); err != nil || event != nil {
		t.Fatalf("event remained after restart acknowledgment: %+v, %v", event, err)
	}
}

func TestTokenMirrorRetriesDoNotCreateEvents(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, generation, err := registry.SetToken("alice", "web", "", mirrorTestHash)
	if err != nil {
		t.Fatal(err)
	}
	_, retryGeneration, err := registry.SetToken("alice", "web", "", mirrorTestHash)
	if err != nil || retryGeneration != generation {
		t.Fatalf("idempotent retry generation=%d error=%v", retryGeneration, err)
	}
	first, err := registry.MirrorNext(0)
	if err != nil || first == nil || first.Sequence != 1 {
		t.Fatalf("retry created another event: %+v, %v", first, err)
	}
	second, err := registry.MirrorNext(0)
	if err != nil || second == nil || second.Sequence != first.Sequence {
		t.Fatalf("unacknowledged event was not replayed: %+v, %v", second, err)
	}
	if err := registry.MirrorAck(1); err != nil {
		t.Fatal(err)
	}
	if _, revokedGeneration, err := registry.RevokeToken("alice", "web", ""); err != nil || revokedGeneration != 2 {
		t.Fatalf("revoke: generation=%d error=%v", revokedGeneration, err)
	}
	revoke, err := registry.MirrorNext(1)
	if err != nil || revoke == nil || revoke.Sequence != 2 || revoke.Enabled {
		t.Fatalf("revoke event = %+v, error=%v", revoke, err)
	}
	if _, revokedGeneration, err := registry.RevokeToken("alice", "web", ""); err != nil || revokedGeneration != 2 {
		t.Fatalf("idempotent revoke: generation=%d error=%v", revokedGeneration, err)
	}
}

func TestBrokerResolvesOnlyCurrentSystemTokenHash(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if identity, ok := registry.ResolveSystemTokenHash(mirrorTestHash); ok || identity.Username != "" {
		t.Fatalf("unknown hash resolved to %+v", identity)
	}
	if _, _, err := registry.SetToken("alice", "web", "", mirrorTestHash); err != nil {
		t.Fatal(err)
	}
	identity, ok := registry.ResolveSystemTokenHash(mirrorTestHash)
	if !ok || identity.Username != "alice" || identity.Generation != 1 {
		t.Fatalf("current system token identity = %+v, valid=%t", identity, ok)
	}
	if _, _, err := registry.SetToken("bob", "web", "", mirrorTestHash); err == nil {
		t.Fatal("the same system token hash was assigned to multiple users")
	}
	if _, _, err := registry.RevokeToken("alice", "web", ""); err != nil {
		t.Fatal(err)
	}
	if identity, ok := registry.ResolveSystemTokenHash(mirrorTestHash); ok || identity.Username != "" {
		t.Fatalf("revoked hash resolved to %+v", identity)
	}
}

func TestTokenMirrorPrivateRPCIsClosedAndNeverExposesHash(t *testing.T) {
	registry, err := OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", mirrorTestHash); err != nil {
		t.Fatal(err)
	}
	broker := &WebChildBroker{Registry: registry, System: NewSystemWebChildBroker(registry, fixedSystemUID("1001"), nil)}
	response := broker.handle([]byte(`{"jsonrpc":"2.0","id":"1","method":"broker.token.mirror.next","params":{"after_sequence":0}}`))
	if response.Error != nil {
		t.Fatalf("mirror next failed: %+v", response.Error)
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), mirrorTestHash) || strings.Contains(string(encoded), "token_hash") {
		t.Fatal("mirror response exposed token material")
	}
	if len(encoded) > 4096 {
		t.Fatalf("mirror response exceeded 4 KiB: %d", len(encoded))
	}
	bad := broker.handle([]byte(`{"jsonrpc":"2.0","id":"2","method":"broker.token.mirror.next","params":{"after_sequence":0,"username":"bob"}}`))
	if bad.Error == nil || bad.Error.Code != -32602 {
		t.Fatalf("mirror next accepted caller-supplied identity: %+v", bad)
	}
	unknown := broker.handle([]byte(`{"jsonrpc":"2.0","id":"2","method":"token.list","params":{}}`))
	if unknown.Error == nil || unknown.Error.Code != -32601 {
		t.Fatalf("private channel accepted a non-mirror method: %+v", unknown)
	}
	unknown = broker.handle([]byte(`{"jsonrpc":"2.0","id":"3","method":"broker.token.mirror.ack","params":{"sequence":9}}`))
	if unknown.Error == nil || unknown.Error.Code != -32602 {
		t.Fatalf("future acknowledgment response = %+v", unknown)
	}
	ack := broker.handle([]byte(`{"jsonrpc":"2.0","id":"4","method":"broker.token.mirror.ack","params":{"sequence":1}}`))
	if ack.Error != nil {
		t.Fatalf("mirror acknowledgment failed: %+v", ack.Error)
	}
	var ackResult struct {
		Acknowledged bool   `json:"acknowledged"`
		Sequence     uint64 `json:"sequence"`
	}
	ackBytes, err := json.Marshal(ack.Result)
	if err != nil || json.Unmarshal(ackBytes, &ackResult) != nil || !ackResult.Acknowledged || ackResult.Sequence != 1 {
		t.Fatalf("acknowledgment result = %s, %v", ackBytes, err)
	}
	info, err := os.Stat(filepath.Join(filepath.Dir(registry.path), "sockets.json"))
	if err != nil {
		t.Fatalf("stat broker token store: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("broker token store permissions = %v", info.Mode().Perm())
	}
}
