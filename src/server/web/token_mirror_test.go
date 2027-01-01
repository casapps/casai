package web

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/casapps/casai/src/server/instances"
)

type mirrorTestBroker struct {
	events  []instances.TokenMirrorEvent
	acks    []uint64
	reads   []uint64
	failAck bool
}

type mirrorTestUIDResolver string

func (resolver mirrorTestUIDResolver) UID(string) (string, error) {
	return string(resolver), nil
}

func (broker *mirrorTestBroker) MirrorNext(_ context.Context, after uint64) (*instances.TokenMirrorEvent, error) {
	broker.reads = append(broker.reads, after)
	for _, event := range broker.events {
		if event.Sequence > after {
			copy := event
			return &copy, nil
		}
	}
	return nil, nil
}

func (broker *mirrorTestBroker) MirrorAck(_ context.Context, sequence uint64) error {
	broker.acks = append(broker.acks, sequence)
	if broker.failAck {
		broker.failAck = false
		return errors.New("ack unavailable")
	}
	return nil
}

type mirrorTestStore struct {
	cursor    uint64
	events    []instances.TokenMirrorEvent
	failApply bool
}

func (store *mirrorTestStore) AppliedTokenMirrorSequence(context.Context) (uint64, error) {
	return store.cursor, nil
}

func (store *mirrorTestStore) ApplyTokenMirrorEvent(_ context.Context, event instances.TokenMirrorEvent) error {
	if store.failApply {
		store.failApply = false
		return errors.New("database unavailable")
	}
	if event.Sequence != store.cursor+1 {
		return errors.New("non-contiguous event")
	}
	store.events = append(store.events, event)
	store.cursor = event.Sequence
	return nil
}

func TestTokenMirrorSyncAppliesAtomicallyAndAcknowledgesInOrder(t *testing.T) {
	broker := &mirrorTestBroker{events: []instances.TokenMirrorEvent{{Sequence: 1, Username: "alice", UID: "1001", Scope: "web", Generation: 1, Enabled: true, CreatedAt: 100}}}
	store := &mirrorTestStore{}
	mirror := &TokenMirror{Broker: broker, Store: store}
	applied, err := mirror.SyncOnce(context.Background())
	if err != nil || !applied || store.cursor != 1 || len(store.events) != 1 {
		t.Fatalf("first sync applied=%t cursor=%d events=%+v error=%v", applied, store.cursor, store.events, err)
	}
	if !reflect.DeepEqual(broker.acks, []uint64{0, 1}) || !reflect.DeepEqual(broker.reads, []uint64{0}) {
		t.Fatalf("broker calls acks=%v reads=%v", broker.acks, broker.reads)
	}
	applied, err = mirror.SyncOnce(context.Background())
	if err != nil || applied || !reflect.DeepEqual(broker.acks, []uint64{0, 1, 1}) {
		t.Fatalf("empty sync applied=%t acks=%v error=%v", applied, broker.acks, err)
	}
}

func TestTokenMirrorRetainsCursorOnApplyFailureAndReacknowledgesAfterCommit(t *testing.T) {
	event := instances.TokenMirrorEvent{Sequence: 1, Username: "alice", UID: "1001", Scope: "web", Generation: 1, Enabled: true, CreatedAt: 100}
	broker := &mirrorTestBroker{events: []instances.TokenMirrorEvent{event}}
	store := &mirrorTestStore{failApply: true}
	mirror := &TokenMirror{Broker: broker, Store: store}
	if applied, err := mirror.SyncOnce(context.Background()); err == nil || applied || store.cursor != 0 {
		t.Fatalf("failed apply applied=%t cursor=%d error=%v", applied, store.cursor, err)
	}
	if applied, err := mirror.SyncOnce(context.Background()); err != nil || !applied || store.cursor != 1 {
		t.Fatalf("retry applied=%t cursor=%d error=%v", applied, store.cursor, err)
	}
	if got, want := broker.acks, []uint64{0, 0, 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ack sequence = %v, want %v", got, want)
	}
	broker.failAck = true
	if applied, err := mirror.SyncOnce(context.Background()); err == nil || applied {
		t.Fatalf("failed startup acknowledgment applied=%t error=%v", applied, err)
	}
	if applied, err := mirror.SyncOnce(context.Background()); err != nil || applied {
		t.Fatalf("startup acknowledgment retry applied=%t error=%v", applied, err)
	}
	if got, want := broker.acks[len(broker.acks)-2:], []uint64{1, 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reconnect acknowledgment = %v, want %v", got, want)
	}
}

func TestTokenMirrorRPCClientUsesPrivateBrokerMethods(t *testing.T) {
	registry, err := instances.OpenRegistry(filepath.Join(t.TempDir(), "sockets.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.SetToken("alice", "web", "", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"); err != nil {
		t.Fatal(err)
	}
	serverConnection, clientConnection := net.Pipe()
	go (&instances.WebChildBroker{Registry: registry, System: instances.NewSystemWebChildBroker(registry, mirrorTestUIDResolver("1001"), nil)}).ServeConn(serverConnection)
	client, err := NewTokenMirrorRPCClient(clientConnection)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clientConnection.Close() }()
	event, err := client.MirrorNext(context.Background(), 0)
	if err != nil || event == nil || event.Sequence != 1 || event.Username != "alice" {
		t.Fatalf("RPC event = %+v, error=%v", event, err)
	}
	if err := client.MirrorAck(context.Background(), 1); err != nil {
		t.Fatalf("RPC acknowledgment failed: %v", err)
	}
}
