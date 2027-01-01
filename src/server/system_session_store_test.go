package server

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/casapps/casai/src/server/database"
	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/web"
)

func TestBrokerSystemSessionResolverLifecycle(t *testing.T) {
	clientConnection, brokerConnection := net.Pipe()
	client, err := instances.NewSystemWebChildRPCClient(clientConnection)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	defer func() { _ = brokerConnection.Close() }()
	brokerDone := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(brokerConnection)
		for _, result := range []string{
			`{"authenticated":true,"username":"alice","uid":"1001","token_generation":4,"relay_id":"00000000-0000-0000-0000-000000000001"}`,
			`{}`,
			`{"closed":true}`,
		} {
			line, readErr := reader.ReadString('\n')
			if readErr != nil {
				brokerDone <- readErr
				return
			}
			var request struct {
				ID     string `json:"id"`
				Method string `json:"method"`
			}
			if decodeErr := json.Unmarshal([]byte(line), &request); decodeErr != nil {
				brokerDone <- decodeErr
				return
			}
			if request.Method == "" {
				brokerDone <- fmt.Errorf("broker method is empty")
				return
			}
			if _, writeErr := fmt.Fprintf(brokerConnection, "{\"jsonrpc\":\"2.0\",\"id\":%q,\"result\":%s}\n", request.ID, result); writeErr != nil {
				brokerDone <- writeErr
				return
			}
		}
		brokerDone <- nil
	}()
	resolver := brokerSystemSessionResolver{client: client}
	ctx := context.Background()
	if _, _, err := resolver.ResolveSystemToken(ctx, bytes.Repeat([]byte{1}, 31)); err == nil {
		t.Fatal("resolver accepted a token hash with the wrong length")
	}
	identity, authenticated, err := resolver.ResolveSystemToken(ctx, bytes.Repeat([]byte{2}, 32))
	if err != nil || !authenticated || identity.Username != "alice" || identity.UID != "1001" || identity.TokenGeneration != 4 || identity.RelayID != "00000000-0000-0000-0000-000000000001" {
		t.Fatalf("resolved identity = %#v, authenticated=%t, error=%v", identity, authenticated, err)
	}
	valid, err := resolver.ValidateSystemSession(ctx, identity)
	if err != nil || !valid {
		t.Fatalf("session validation = %t, error=%v", valid, err)
	}
	if err := resolver.CloseSystemSession(ctx, identity); err != nil {
		t.Fatal(err)
	}
	if err := <-brokerDone; err != nil {
		t.Fatal(err)
	}
	if _, err := (brokerSystemSessionResolver{}).ValidateSystemSession(ctx, identity); err == nil {
		t.Fatal("session validation succeeded without a broker")
	}
	if err := (brokerSystemSessionResolver{}).CloseSystemSession(ctx, identity); err != nil {
		t.Fatalf("closing a session without a broker: %v", err)
	}
	if _, _, err := (brokerSystemSessionResolver{client: client}).ResolveSystemToken(ctx, nil); err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("resolver error for invalid hash = %v", err)
	}
}

func TestDatabaseSystemTokenMirrorStoreAppliesOrderedMetadata(t *testing.T) {
	ctx := context.Background()
	userStore, err := database.OpenUserStore(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "mirror-users.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = userStore.Close() }()
	mirror := databaseSystemTokenMirrorStore{store: userStore, driver: "sqlite"}
	if err := mirror.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if sequence, err := mirror.AppliedTokenMirrorSequence(ctx); err != nil || sequence != 0 {
		t.Fatalf("initial mirror sequence = %d, error = %v", sequence, err)
	}
	for _, invalid := range []instances.TokenMirrorEvent{
		{},
		{Sequence: 1, Username: "alice", Scope: "unknown", Generation: 1, CreatedAt: 1},
		{Sequence: 1, Username: "alice", Scope: "web", Name: "default", Generation: 1, CreatedAt: 1},
		{Sequence: 1, Username: "alice", Scope: "agent", Generation: 1, CreatedAt: 1},
	} {
		if err := mirror.ApplyTokenMirrorEvent(ctx, invalid); err == nil {
			t.Errorf("invalid mirror event was accepted: %#v", invalid)
		}
	}
	lastSeen := int64(2_000_000_000)
	webEvent := instances.TokenMirrorEvent{Sequence: 1, Username: "alice", UID: "1001", Scope: "web", Generation: 1, Enabled: true, CreatedAt: 1_900_000_000, LastSeenAt: &lastSeen}
	if err := mirror.ApplyTokenMirrorEvent(ctx, webEvent); err != nil {
		t.Fatal(err)
	}
	if err := mirror.ApplyTokenMirrorEvent(ctx, webEvent); err == nil {
		t.Fatal("out-of-order mirror event was accepted")
	}
	agentEvent := instances.TokenMirrorEvent{Sequence: 2, Username: "alice", UID: "1001", Scope: "agent", Name: "review", Generation: 3, Enabled: true, CreatedAt: 1_900_000_001}
	if err := mirror.ApplyTokenMirrorEvent(ctx, agentEvent); err != nil {
		t.Fatal(err)
	}
	webEvent.Sequence = 3
	webEvent.Generation = 2
	webEvent.Enabled = false
	if err := mirror.ApplyTokenMirrorEvent(ctx, webEvent); err != nil {
		t.Fatal(err)
	}
	if sequence, err := mirror.AppliedTokenMirrorSequence(ctx); err != nil || sequence != 3 {
		t.Fatalf("applied mirror sequence = %d, error = %v", sequence, err)
	}
	var generation int64
	var enabled bool
	if err := userStore.Read(ctx, func(reader database.ReadQuerier) error {
		if err := reader.QueryRowContext(ctx, "SELECT generation, enabled FROM system_token_mirror WHERE scope = 'web' AND username = 'alice' AND name = ''").Scan(&generation, &enabled); err != nil {
			return err
		}
		var username, uid, status string
		var tokenHash sql.NullString
		var tokenGeneration int64
		if err := reader.QueryRowContext(ctx, "SELECT username, uid, status, token_hash, token_generation FROM system_users WHERE username = ?", "alice").Scan(&username, &uid, &status, &tokenHash, &tokenGeneration); err != nil {
			return err
		}
		if username != "alice" || uid != "1001" || status != "disabled" || tokenHash.Valid || tokenGeneration != 2 {
			return fmt.Errorf("system user mirror = %q/%q status=%q hash=%v generation=%d", username, uid, status, tokenHash.Valid, tokenGeneration)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if generation != 2 || enabled {
		t.Fatalf("mirrored web token metadata = generation %d, enabled %t", generation, enabled)
	}
	if err := mirror.withStore(ctx, nil); err == nil {
		t.Fatal("nil mirror store callback was accepted")
	}
	if got := (databaseSystemTokenMirrorStore{driver: "libsql"}).table("system_token_mirror"); got != "usr_system_token_mirror" {
		t.Fatalf("remote mirror table = %q", got)
	}
}

func TestDatabaseSystemSessionStoreLifecycle(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenUserStore(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "users.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO system_users (username, uid, token_hash, token_generation, status) VALUES (?, ?, ?, ?, ?)", "alice", "1001", bytes.Repeat([]byte{3}, 32), 1, "active")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	manager := databaseSystemSessionStore{store: store}
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	record := web.SystemSessionRecord{
		SessionHash:     bytes.Repeat([]byte{1}, 32),
		TokenHash:       bytes.Repeat([]byte{2}, 32),
		Username:        "alice",
		UID:             "1001",
		TokenGeneration: 2,
		RelayID:         "relay-a",
		CreatedAt:       now,
		LastActivityAt:  now,
		ExpiresAt:       now.Add(24 * time.Hour),
	}
	if err := manager.CreateSystemSession(ctx, record); err != nil {
		t.Fatal(err)
	}
	var storedUID, storedHash, storedStatus string
	var storedGeneration uint64
	if err := store.Read(ctx, func(query database.ReadQuerier) error {
		return query.QueryRowContext(ctx, "SELECT uid, token_hash, token_generation, status FROM system_users WHERE username = ?", record.Username).Scan(&storedUID, &storedHash, &storedGeneration, &storedStatus)
	}); err != nil {
		t.Fatal(err)
	}
	if storedUID != record.UID || storedHash != fmt.Sprintf("%x", record.TokenHash) || storedGeneration != record.TokenGeneration || storedStatus != "active" {
		t.Fatalf("session login user mirror = %q/%q/%d/%q, want %q/%x/%d/active", storedUID, storedHash, storedGeneration, storedStatus, record.UID, record.TokenHash, record.TokenGeneration)
	}
	expectedIdentity := web.SystemSessionIdentity{Username: record.Username, UID: record.UID, TokenGeneration: record.TokenGeneration, RelayID: record.RelayID}
	replacementIdentity := expectedIdentity
	replacementIdentity.RelayID = "relay-b"
	replaced, err := manager.ReplaceSystemSessionIdentity(ctx, record.SessionHash, expectedIdentity, replacementIdentity)
	if err != nil || !replaced {
		t.Fatalf("ReplaceSystemSessionIdentity() = %t, error %v", replaced, err)
	}
	replaced, err = manager.ReplaceSystemSessionIdentity(ctx, record.SessionHash, expectedIdentity, expectedIdentity)
	if err != nil || replaced {
		t.Fatalf("stale ReplaceSystemSessionIdentity() = %t, error %v", replaced, err)
	}
	record.RelayID = replacementIdentity.RelayID
	got, found, err := manager.FindSystemSession(ctx, record.SessionHash)
	if err != nil || !found {
		t.Fatalf("FindSystemSession() = found %t, error %v", found, err)
	}
	if got.Username != record.Username || got.UID != record.UID || got.TokenGeneration != record.TokenGeneration || got.RelayID != record.RelayID || !bytes.Equal(got.TokenHash, record.TokenHash) || !bytes.Equal(got.SessionHash, record.SessionHash) || !got.CreatedAt.Equal(now) || !got.LastActivityAt.Equal(now) || !got.ExpiresAt.Equal(record.ExpiresAt) {
		t.Fatalf("FindSystemSession() = %+v, want %+v", got, record)
	}
	if err := manager.FlushSystemSessionActivities(ctx, []web.SystemSessionActivity{{SessionHash: record.SessionHash, LastActivityAt: now.Add(59 * time.Second)}}); err != nil {
		t.Fatal(err)
	}
	got, found, err = manager.FindSystemSession(ctx, record.SessionHash)
	if err != nil || !found || !got.LastActivityAt.Equal(now) {
		t.Fatalf("sub-minute activity flush = %+v, found %t, error %v", got, found, err)
	}
	lastActivity := now.Add(time.Minute)
	if err := manager.FlushSystemSessionActivities(ctx, []web.SystemSessionActivity{{SessionHash: record.SessionHash, LastActivityAt: lastActivity}}); err != nil {
		t.Fatal(err)
	}
	got, found, err = manager.FindSystemSession(ctx, record.SessionHash)
	if err != nil || !found || !got.LastActivityAt.Equal(lastActivity) {
		t.Fatalf("touched session = %+v, found %t, error %v", got, found, err)
	}
	if err := manager.DeleteSystemSession(ctx, record.SessionHash); err != nil {
		t.Fatal(err)
	}
	if _, found, err := manager.FindSystemSession(ctx, record.SessionHash); err != nil || found {
		t.Fatalf("deleted session lookup = found %t, error %v", found, err)
	}
}

func TestDatabaseSystemSessionStoreRejectsMalformedRecord(t *testing.T) {
	ctx := context.Background()
	store, err := database.OpenUserStore(ctx, database.Config{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "users.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	manager := databaseSystemSessionStore{store: store}
	if err := manager.CreateSystemSession(ctx, web.SystemSessionRecord{}); err == nil {
		t.Fatal("CreateSystemSession accepted an empty record")
	}
	if _, found, err := manager.FindSystemSession(ctx, []byte{1}); err == nil || found {
		t.Fatalf("FindSystemSession accepted a malformed hash: found %t, error %v", found, err)
	}
}
