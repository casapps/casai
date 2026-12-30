package instances

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/user"
	"strings"
	"sync"
	"time"
)

const (
	maxPrivateControlFrameBytes = 4 << 10
	maxSystemRelayFrameBytes    = 66 << 10
)

var errSystemRelayUnavailable = errors.New("system user relay unavailable")

type SystemUserRelay interface {
	Request(context.Context, string, json.RawMessage) (json.RawMessage, error)
	Close() error
}

type SystemUserRelayNotifications interface {
	Notifications() <-chan json.RawMessage
}

type SystemUserRelayStarter interface {
	Start(context.Context, string, string) (SystemUserRelay, error)
}

type SystemUIDResolver interface {
	UID(string) (string, error)
}

type OperatingSystemUIDResolver struct{}

func (OperatingSystemUIDResolver) UID(username string) (string, error) {
	if strings.TrimSpace(username) == "" {
		return "", errors.New("system username is required")
	}
	record, err := user.Lookup(username)
	if err != nil || record.Uid == "" {
		return "", errors.New("system user is unavailable")
	}
	return record.Uid, nil
}

type SystemWebChildBroker struct {
	Registry *Registry
	Users    SystemUIDResolver
	Relays   SystemUserRelayStarter
	mu       sync.Mutex
	fallback *systemRelayChannel
}

type systemRelayHandle struct {
	identity SystemTokenIdentity
	uid      string
	hash     string
	relay    SystemUserRelay
}

type systemRelayChannel struct {
	broker  *SystemWebChildBroker
	mu      sync.Mutex
	handles map[string]systemRelayHandle
	notify  chan systemRelayNotification
}

type systemRelayNotification struct {
	relayID string
	payload json.RawMessage
}

func NewSystemWebChildBroker(registry *Registry, users SystemUIDResolver, relays SystemUserRelayStarter) *SystemWebChildBroker {
	return &SystemWebChildBroker{Registry: registry, Users: users, Relays: relays}
}

func (broker *SystemWebChildBroker) defaultChannel() *systemRelayChannel {
	broker.mu.Lock()
	defer broker.mu.Unlock()
	if broker.fallback == nil {
		broker.fallback = broker.newChannel()
	}
	return broker.fallback
}

func (broker *SystemWebChildBroker) newChannel() *systemRelayChannel {
	return &systemRelayChannel{broker: broker, handles: make(map[string]systemRelayHandle), notify: make(chan systemRelayNotification, 16)}
}

func (channel *systemRelayChannel) closeAll() {
	if channel == nil {
		return
	}
	channel.mu.Lock()
	handles := channel.handles
	channel.handles = make(map[string]systemRelayHandle)
	channel.mu.Unlock()
	for _, handle := range handles {
		_ = handle.relay.Close()
	}
}

func (broker *SystemWebChildBroker) handle(channel *systemRelayChannel, call request) response {
	if broker == nil || broker.Registry == nil || channel == nil || channel.broker != broker {
		return persistenceFailure(call.ID)
	}
	switch call.Method {
	case "broker.auth.resolve":
		return broker.resolve(channel, call)
	case "broker.relay.request":
		return broker.request(channel, call)
	case "broker.relay.close":
		return broker.close(channel, call)
	case "broker.token.mirror.next":
		return broker.mirrorNext(call)
	case "broker.token.mirror.ack":
		return broker.mirrorAck(call)
	default:
		return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32601, Message: "method not found"}}
	}
}

func (broker *SystemWebChildBroker) mirrorNext(call request) response {
	var params struct {
		AfterSequence uint64 `json:"after_sequence"`
	}
	if decodeParams(call.Params, &params) != nil {
		return invalid(call.ID)
	}
	event, err := broker.Registry.MirrorNext(params.AfterSequence)
	if errors.Is(err, errRegistryPersistence) {
		return persistenceFailure(call.ID)
	}
	if err != nil {
		return invalid(call.ID)
	}
	return boundedSystemResponse(call.ID, map[string]any{"event": event}, maxPrivateControlFrameBytes)
}

func (broker *SystemWebChildBroker) mirrorAck(call request) response {
	var params struct {
		Sequence uint64 `json:"sequence"`
	}
	if decodeParams(call.Params, &params) != nil {
		return invalid(call.ID)
	}
	if err := broker.Registry.MirrorAck(params.Sequence); errors.Is(err, errRegistryPersistence) {
		return persistenceFailure(call.ID)
	} else if err != nil {
		return invalid(call.ID)
	}
	return boundedSystemResponse(call.ID, map[string]any{"acknowledged": true, "sequence": params.Sequence}, maxPrivateControlFrameBytes)
}

func (broker *SystemWebChildBroker) resolve(channel *systemRelayChannel, call request) response {
	var params struct {
		Hash string `json:"hash"`
	}
	if decodeParams(call.Params, &params) != nil {
		return invalid(call.ID)
	}
	if !validTokenHash(params.Hash) {
		return systemAuthFailure(call.ID)
	}
	identity, ok := broker.Registry.ResolveSystemTokenHash(params.Hash)
	if !ok {
		return systemAuthFailure(call.ID)
	}
	users := broker.Users
	if users == nil {
		users = OperatingSystemUIDResolver{}
	}
	uid, err := users.UID(identity.Username)
	if err != nil || uid == "" || broker.Relays == nil {
		return persistenceFailure(call.ID)
	}
	if len(identity.Username) > 256 || len(uid) > 128 {
		return persistenceFailure(call.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	relay, err := broker.Relays.Start(ctx, identity.Username, uid)
	if err != nil || relay == nil {
		return persistenceFailure(call.ID)
	}
	relayID, err := randomRelayID()
	if err != nil {
		_ = relay.Close()
		return persistenceFailure(call.ID)
	}
	channel.mu.Lock()
	channel.handles[relayID] = systemRelayHandle{identity: identity, uid: uid, hash: params.Hash, relay: relay}
	channel.mu.Unlock()
	broker.watchRelay(channel, relayID, relay)
	result := map[string]any{
		"authenticated":    true,
		"username":         identity.Username,
		"uid":              uid,
		"token_generation": identity.Generation,
		"relay_id":         relayID,
	}
	return boundedSystemResponse(call.ID, result, maxPrivateControlFrameBytes)
}

func (broker *SystemWebChildBroker) request(channel *systemRelayChannel, call request) response {
	var params struct {
		RelayID string          `json:"relay_id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if decodeParams(call.Params, &params) != nil || !validRelayID(params.RelayID) || !allowedSystemRelayMethod(params.Method) || len(params.Params) == 0 || params.Params[0] != '{' {
		return invalid(call.ID)
	}
	if err := validateSystemRelayParams(params.Method, params.Params); err != nil {
		return invalid(call.ID)
	}
	channel.mu.Lock()
	handle, ok := channel.handles[params.RelayID]
	channel.mu.Unlock()
	if !ok {
		return invalid(call.ID)
	}
	current, active := broker.Registry.ResolveSystemTokenHash(handle.hash)
	if !active || current.Username != handle.identity.Username || current.Generation != handle.identity.Generation {
		broker.removeHandle(channel, params.RelayID, handle)
		return invalid(call.ID)
	}
	if params.Method == "instance.attach" && !broker.supportsInstanceV1(handle.identity.Username, params.Params) {
		return invalid(call.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	result, err := handle.relay.Request(ctx, params.Method, params.Params)
	if err != nil || len(result) == 0 || !json.Valid(result) {
		return persistenceFailure(call.ID)
	}
	if isSystemTokenMutation(params.Method) {
		current, active = broker.Registry.ResolveSystemTokenHash(handle.hash)
		if !active || current.Generation != handle.identity.Generation {
			broker.removeHandle(channel, params.RelayID, handle)
		}
	}
	return boundedSystemResponse(call.ID, json.RawMessage(result), maxSystemRelayFrameBytes)
}

func (broker *SystemWebChildBroker) supportsInstanceV1(username string, raw json.RawMessage) bool {
	var params struct {
		Name string `json:"name"`
	}
	if decodeParams(raw, &params) != nil {
		return false
	}
	for _, record := range broker.Registry.List(username) {
		if record.Name == params.Name && record.Protocol == 1 && record.State == "live" {
			return true
		}
	}
	return false
}

func (broker *SystemWebChildBroker) close(channel *systemRelayChannel, call request) response {
	var params struct {
		RelayID string `json:"relay_id"`
	}
	if decodeParams(call.Params, &params) != nil || !validRelayID(params.RelayID) {
		return invalid(call.ID)
	}
	channel.mu.Lock()
	handle, ok := channel.handles[params.RelayID]
	if ok {
		delete(channel.handles, params.RelayID)
	}
	channel.mu.Unlock()
	if ok {
		_ = handle.relay.Close()
	}
	return boundedSystemResponse(call.ID, map[string]bool{"closed": ok}, maxPrivateControlFrameBytes)
}

func (broker *SystemWebChildBroker) removeHandle(channel *systemRelayChannel, relayID string, expected systemRelayHandle) {
	channel.mu.Lock()
	current, ok := channel.handles[relayID]
	if ok && current.identity == expected.identity && current.hash == expected.hash {
		delete(channel.handles, relayID)
		ok = true
	} else {
		ok = false
	}
	channel.mu.Unlock()
	if ok {
		_ = expected.relay.Close()
	}
}

func (broker *SystemWebChildBroker) watchRelay(channel *systemRelayChannel, relayID string, relay SystemUserRelay) {
	notifications, ok := relay.(SystemUserRelayNotifications)
	if !ok {
		return
	}
	stream := notifications.Notifications()
	if stream == nil {
		return
	}
	go func() {
		for payload := range stream {
			if len(payload) == 0 || len(payload) > maxSystemRelayFrameBytes-512 || !json.Valid(payload) {
				channel.mu.Lock()
				handle, exists := channel.handles[relayID]
				channel.mu.Unlock()
				if exists {
					broker.removeHandle(channel, relayID, handle)
				}
				return
			}
			select {
			case channel.notify <- systemRelayNotification{relayID: relayID, payload: append(json.RawMessage(nil), payload...)}:
			default:
				channel.mu.Lock()
				handle, exists := channel.handles[relayID]
				channel.mu.Unlock()
				if exists {
					broker.removeHandle(channel, relayID, handle)
				}
				return
			}
		}
	}()
}

func allowedSystemRelayMethod(method string) bool {
	switch method {
	case "socket.list", "instance.create", "instance.attach", "instance.input", "instance.resize", "instance.detach", "instance.close", "token.set", "token.revoke", "token.list":
		return true
	default:
		return false
	}
}

func validateSystemRelayParams(method string, raw json.RawMessage) error {
	var value map[string]json.RawMessage
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil || hasTrailingJSON(decoder) {
		return errors.New("invalid relay parameters")
	}
	required := map[string]map[string]bool{
		"socket.list":     {},
		"instance.create": {},
		"instance.attach": {"name": true, "rows": true, "cols": true},
		"instance.input":  {"name": true, "stream_id": true, "data": true},
		"instance.resize": {"name": true, "stream_id": true, "rows": true, "cols": true},
		"instance.detach": {"name": true, "stream_id": true},
		"instance.close":  {"name": true},
		"token.set":       {"hash": true, "scope": true},
		"token.revoke":    {"scope": true},
		"token.list":      {},
	}
	allowed := map[string]map[string]bool{
		"socket.list":     {},
		"instance.create": {},
		"instance.attach": {"name": true, "rows": true, "cols": true},
		"instance.input":  {"name": true, "stream_id": true, "data": true},
		"instance.resize": {"name": true, "stream_id": true, "rows": true, "cols": true},
		"instance.detach": {"name": true, "stream_id": true},
		"instance.close":  {"name": true},
		"token.set":       {"hash": true, "scope": true, "name": true},
		"token.revoke":    {"scope": true, "name": true},
		"token.list":      {},
	}
	fields := allowed[method]
	for key := range value {
		if !fields[key] {
			return errors.New("invalid relay parameters")
		}
	}
	for key := range required[method] {
		if _, exists := value[key]; !exists {
			return errors.New("invalid relay parameters")
		}
	}
	var instanceParams struct {
		Name     string `json:"name"`
		StreamID string `json:"stream_id"`
		Data     string `json:"data"`
		Rows     int    `json:"rows"`
		Cols     int    `json:"cols"`
	}
	if strings.HasPrefix(method, "instance.") && method != "instance.create" {
		if decodeParams(raw, &instanceParams) != nil || validateName(instanceParams.Name) != nil {
			return errors.New("invalid instance parameters")
		}
		if method == "instance.attach" || method == "instance.resize" {
			if instanceParams.Rows < 1 || instanceParams.Rows > 1000 || instanceParams.Cols < 1 || instanceParams.Cols > 1000 {
				return errors.New("invalid instance dimensions")
			}
		}
		if method == "instance.input" || method == "instance.resize" || method == "instance.detach" {
			if !validInstanceStreamID(instanceParams.StreamID) {
				return errors.New("invalid instance stream")
			}
		}
		if method == "instance.input" {
			data, err := base64.StdEncoding.DecodeString(instanceParams.Data)
			if err != nil || len(data) > 48*1024 {
				return errors.New("invalid instance input")
			}
		}
	}
	if method == "token.set" {
		var params struct {
			Hash  string `json:"hash"`
			Scope string `json:"scope"`
			Name  string `json:"name"`
		}
		if decodeParams(raw, &params) != nil || !validTokenHash(params.Hash) || params.Scope != "web" && params.Scope != "agent" {
			return errors.New("invalid relay token parameters")
		}
		if params.Scope == "web" && params.Name != "" || params.Scope == "agent" && validateName(params.Name) != nil {
			return errors.New("invalid relay token parameters")
		}
	}
	if method == "token.revoke" {
		var params struct {
			Scope string `json:"scope"`
			Name  string `json:"name"`
		}
		if decodeParams(raw, &params) != nil || params.Scope != "web" && params.Scope != "agent" || params.Scope == "web" && params.Name != "" || params.Scope == "agent" && validateName(params.Name) != nil {
			return errors.New("invalid relay token parameters")
		}
	}
	return nil
}

func validInstanceStreamID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '.' || character == '_' || character == '-' {
			continue
		}
		return false
	}
	return true
}

func isSystemTokenMutation(method string) bool {
	return method == "token.set" || method == "token.revoke"
}

func systemAuthFailure(id string) response {
	return boundedSystemResponse(id, map[string]bool{"authenticated": false}, maxPrivateControlFrameBytes)
}

func boundedSystemResponse(id string, result any, limit int) response {
	value := response{JSONRPC: "2.0", ID: id, Result: result}
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded)+1 > limit {
		return persistenceFailure(id)
	}
	return value
}

func randomRelayID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value[:])
	return fmt.Sprintf("%s-%s-%s-%s-%s", encoded[:8], encoded[8:12], encoded[12:16], encoded[16:20], encoded[20:]), nil
}

func validRelayID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	for index, character := range id {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if character < '0' || character > '9' && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
