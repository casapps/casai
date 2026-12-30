//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/auth"
	"github.com/casapps/casai/src/server/web"
)

const fixtureSystemToken = "sys_0123456789abcdef0123456789abcdef"

type e2eSessionStore struct {
	mu      sync.Mutex
	records map[string]web.SystemSessionRecord
}

func (store *e2eSessionStore) CreateSystemSession(_ context.Context, record web.SystemSessionRecord) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.records == nil {
		store.records = make(map[string]web.SystemSessionRecord)
	}
	key := string(record.SessionHash)
	if _, exists := store.records[key]; exists {
		return errors.New("duplicate fixture session")
	}
	store.records[key] = record
	return nil
}

func (store *e2eSessionStore) FindSystemSession(_ context.Context, hash []byte) (web.SystemSessionRecord, bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	record, found := store.records[string(hash)]
	return record, found, nil
}

func (store *e2eSessionStore) ReplaceSystemSessionIdentity(_ context.Context, hash []byte, before, after web.SystemSessionIdentity) (bool, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	record, found := store.records[string(hash)]
	if !found || record.Username != before.Username || record.RelayID != before.RelayID {
		return false, nil
	}
	record.Username, record.UID = after.Username, after.UID
	record.TokenGeneration, record.RelayID = after.TokenGeneration, after.RelayID
	store.records[string(hash)] = record
	return true, nil
}

func (store *e2eSessionStore) FlushSystemSessionActivities(context.Context, []web.SystemSessionActivity) error {
	return nil
}

func (store *e2eSessionStore) DeleteSystemSession(_ context.Context, hash []byte) error {
	store.mu.Lock()
	defer store.mu.Unlock()
	delete(store.records, string(hash))
	return nil
}

type e2eSessionResolver struct{}

func (e2eSessionResolver) ResolveSystemToken(_ context.Context, hash []byte) (web.SystemSessionIdentity, bool, error) {
	if subtle.ConstantTimeCompare(hash, e2eSystemTokenHash()) != 1 {
		return web.SystemSessionIdentity{}, false, nil
	}
	return web.SystemSessionIdentity{Username: "e2e-user", UID: "10001", TokenGeneration: 1, RelayID: "e2e-relay"}, true, nil
}

func (e2eSessionResolver) ValidateSystemSession(_ context.Context, identity web.SystemSessionIdentity) (bool, error) {
	return identity.Username == "e2e-user" && identity.RelayID == "e2e-relay", nil
}

func (e2eSessionResolver) CloseSystemSession(context.Context, web.SystemSessionIdentity) error {
	return nil
}

type e2eInstanceBackend struct {
	mu        sync.Mutex
	instances []web.InstanceData
	attached  string
}

func newE2EInstanceBackend() *e2eInstanceBackend {
	return &e2eInstanceBackend{instances: []web.InstanceData{{
		ID: "fixture-build", Title: "Fixture Build Session", Surface: "tui", Machine: "local",
		StartedAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
	}}}
}

func (backend *e2eInstanceBackend) ListInstances(_ context.Context, identity web.SystemSessionIdentity) ([]web.InstanceData, error) {
	if identity.Username != "e2e-user" {
		return nil, errors.New("unknown fixture user")
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	return append([]web.InstanceData(nil), backend.instances...), nil
}

func (backend *e2eInstanceBackend) CreateInstance(_ context.Context, _ web.SystemSessionIdentity) (web.InstanceData, error) {
	return web.InstanceData{ID: "fixture-new", Title: "Fixture New Session", Surface: "tui"}, nil
}

func (backend *e2eInstanceBackend) AttachInstance(_ context.Context, _ web.SystemSessionIdentity, id string) error {
	backend.mu.Lock()
	defer backend.mu.Unlock()
	for _, instance := range backend.instances {
		if instance.ID == id {
			backend.attached = id
			return nil
		}
	}
	return web.ErrInstanceNotFound
}

func (backend *e2eInstanceBackend) CloseInstance(context.Context, web.SystemSessionIdentity, string) error {
	return nil
}

func (backend *e2eInstanceBackend) DetachInstance(context.Context, web.SystemSessionIdentity, string, string) error {
	return nil
}

func (backend *e2eInstanceBackend) InputInstance(context.Context, web.SystemSessionIdentity, string, string, []byte) error {
	return nil
}

func (backend *e2eInstanceBackend) ResizeInstance(_ context.Context, _ web.SystemSessionIdentity, _ string, _ string, rows, columns int) (int, int, error) {
	return rows, columns, nil
}

func (backend *e2eInstanceBackend) OpenInstanceStream(context.Context, web.SystemSessionIdentity, string, int, int) (web.InstanceStream, error) {
	return nil, errors.New("fixture stream is unavailable")
}

func e2eSystemTokenHash() []byte {
	return bytes.Clone(auth.Hash(fixtureSystemToken))
}
