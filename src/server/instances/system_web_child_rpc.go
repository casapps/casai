package instances

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// SystemTokenResolution is broker-owned identity returned after a valid
// system-token hash lookup.
type SystemTokenResolution struct {
	Authenticated   bool
	Username        string
	UID             string
	TokenGeneration uint64
	RelayID         string
}

// BrokerRelayNotification is a validated notification from one user-bound
// relay handle.
type BrokerRelayNotification struct {
	RelayID      string
	Notification json.RawMessage
}

// SystemWebChildRPCClient speaks only the private broker/web-child protocol.
// Requests are serialized because the inherited stream is a single JSON-RPC
// connection.
type SystemWebChildRPCClient struct {
	connection io.ReadWriteCloser
	reader     *bufio.Reader
	writeMu    sync.Mutex
	callMu     sync.Mutex
	stateMu    sync.Mutex
	nextID     uint64
	pendingID  string
	pending    chan systemWebChildReply
	pendingMax int
	notices    chan BrokerRelayNotification
	done       chan struct{}
	closeOnce  sync.Once
	err        error
}

type systemWebChildReply struct {
	result json.RawMessage
	err    error
}

type systemWebChildFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      string          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// NewSystemWebChildRPCClient binds a typed client to an inherited private
// broker channel.
func NewSystemWebChildRPCClient(connection io.ReadWriteCloser) (*SystemWebChildRPCClient, error) {
	if connection == nil {
		return nil, errors.New("private broker channel is required")
	}
	client := &SystemWebChildRPCClient{
		connection: connection,
		reader:     bufio.NewReader(connection),
		notices:    make(chan BrokerRelayNotification, 16),
		done:       make(chan struct{}),
	}
	go client.readFrames()
	return client, nil
}

// ResolveSystemToken resolves only the supplied lowercase SHA-256 hash. The
// raw token and any caller-selected identity never cross this channel.
func (client *SystemWebChildRPCClient) ResolveSystemToken(ctx context.Context, hash string) (SystemTokenResolution, error) {
	if !validTokenHash(hash) || strings.ToLower(hash) != hash {
		return SystemTokenResolution{}, errors.New("system token hash is invalid")
	}
	var result struct {
		Authenticated   bool   `json:"authenticated"`
		Username        string `json:"username"`
		UID             string `json:"uid"`
		TokenGeneration uint64 `json:"token_generation"`
		RelayID         string `json:"relay_id"`
	}
	if err := client.call(ctx, "broker.auth.resolve", struct {
		Hash string `json:"hash"`
	}{Hash: hash}, maxPrivateControlFrameBytes, &result); err != nil {
		return SystemTokenResolution{}, err
	}
	identity := SystemTokenResolution{Authenticated: result.Authenticated}
	if !result.Authenticated {
		if result.Username != "" || result.UID != "" || result.TokenGeneration != 0 || result.RelayID != "" {
			return SystemTokenResolution{}, errors.New("broker returned an invalid unauthenticated result")
		}
		return identity, nil
	}
	if result.Username == "" || result.UID == "" || result.TokenGeneration == 0 || !validRelayID(result.RelayID) {
		return SystemTokenResolution{}, errors.New("broker returned an invalid token identity")
	}
	identity.Username, identity.UID = result.Username, result.UID
	identity.TokenGeneration, identity.RelayID = result.TokenGeneration, result.RelayID
	return identity, nil
}

// RelayRequest forwards a validated user-bound method through an opaque relay
// handle and returns its JSON result.
func (client *SystemWebChildRPCClient) RelayRequest(ctx context.Context, relayID, method string, params json.RawMessage) (json.RawMessage, error) {
	if !validRelayID(relayID) || !allowedSystemRelayMethod(method) || validateSystemRelayParams(method, params) != nil {
		return nil, errors.New("system relay request is invalid")
	}
	var result json.RawMessage
	err := client.call(ctx, "broker.relay.request", struct {
		RelayID string          `json:"relay_id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}{RelayID: relayID, Method: method, Params: params}, maxSystemRelayFrameBytes, &result)
	if err != nil {
		return nil, err
	}
	if len(result) == 0 || !json.Valid(result) {
		return nil, errors.New("broker returned an invalid relay result")
	}
	return append(json.RawMessage(nil), result...), nil
}

// CloseRelay closes one user-bound relay handle.
func (client *SystemWebChildRPCClient) CloseRelay(ctx context.Context, relayID string) (bool, error) {
	if !validRelayID(relayID) {
		return false, errors.New("system relay handle is invalid")
	}
	var result struct {
		Closed bool `json:"closed"`
	}
	if err := client.call(ctx, "broker.relay.close", struct {
		RelayID string `json:"relay_id"`
	}{RelayID: relayID}, maxPrivateControlFrameBytes, &result); err != nil {
		return false, err
	}
	return result.Closed, nil
}

// MirrorNext requests the next retained token metadata event after the
// broker-acknowledged global sequence.
func (client *SystemWebChildRPCClient) MirrorNext(ctx context.Context, after uint64) (*TokenMirrorEvent, error) {
	var result struct {
		Event *TokenMirrorEvent `json:"event"`
	}
	if err := client.call(ctx, "broker.token.mirror.next", struct {
		AfterSequence uint64 `json:"after_sequence"`
	}{AfterSequence: after}, maxPrivateControlFrameBytes, &result); err != nil {
		return nil, err
	}
	if result.Event != nil && (result.Event.Sequence == 0 || result.Event.Sequence != after+1 || result.Event.Username == "" || result.Event.Scope != "web" && result.Event.Scope != "agent" || result.Event.Scope == "web" && result.Event.Name != "" || result.Event.Scope == "agent" && validateName(result.Event.Name) != nil || result.Event.Generation == 0) {
		return nil, errors.New("broker returned an invalid token mirror event")
	}
	return result.Event, nil
}

// MirrorAck cumulatively acknowledges a sequence applied by the web child.
func (client *SystemWebChildRPCClient) MirrorAck(ctx context.Context, sequence uint64) error {
	var result struct {
		Acknowledged bool   `json:"acknowledged"`
		Sequence     uint64 `json:"sequence"`
	}
	if err := client.call(ctx, "broker.token.mirror.ack", struct {
		Sequence uint64 `json:"sequence"`
	}{Sequence: sequence}, maxPrivateControlFrameBytes, &result); err != nil {
		return err
	}
	if !result.Acknowledged || result.Sequence != sequence {
		return errors.New("broker returned an invalid mirror acknowledgment")
	}
	return nil
}

// Notifications returns bounded relay notifications received while the
// client is active.
func (client *SystemWebChildRPCClient) Notifications() <-chan BrokerRelayNotification {
	return client.notices
}

// Done closes when the private channel can no longer be used.
func (client *SystemWebChildRPCClient) Done() <-chan struct{} {
	return client.done
}

// Close closes the inherited channel and fails any pending call.
func (client *SystemWebChildRPCClient) Close() error {
	if client == nil {
		return nil
	}
	client.fail(io.ErrClosedPipe)
	return nil
}

func (client *SystemWebChildRPCClient) call(ctx context.Context, method string, params any, limit int, destination any) error {
	if client == nil {
		return errors.New("private broker client is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		ctx = bounded
	}
	client.callMu.Lock()
	defer client.callMu.Unlock()
	select {
	case <-client.done:
		return client.clientError()
	default:
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	client.stateMu.Lock()
	client.nextID++
	id := fmt.Sprint(client.nextID)
	reply := make(chan systemWebChildReply, 1)
	client.pendingID, client.pending, client.pendingMax = id, reply, limit
	client.stateMu.Unlock()
	defer func() {
		client.stateMu.Lock()
		if client.pendingID == id {
			client.pendingID, client.pending, client.pendingMax = "", nil, 0
		}
		client.stateMu.Unlock()
	}()
	encoded, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil || len(encoded)+1 > limit {
		return errors.New("private broker request exceeds the frame limit")
	}
	encoded = append(encoded, '\n')
	client.writeMu.Lock()
	err = writeAll(client.connection, encoded)
	client.writeMu.Unlock()
	if err != nil {
		client.fail(err)
		return errors.New("private broker channel is unavailable")
	}
	select {
	case response := <-reply:
		if response.err != nil {
			return response.err
		}
		decoder := json.NewDecoder(bytes.NewReader(response.result))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(destination); err != nil || decoder.Decode(new(any)) != io.EOF {
			return errors.New("broker returned an invalid response")
		}
		return nil
	case <-ctx.Done():
		client.fail(ctx.Err())
		return ctx.Err()
	case <-client.done:
		return client.clientError()
	}
}

func (client *SystemWebChildRPCClient) readFrames() {
	for {
		line, err := readLimitedLine(client.reader, maxSystemRelayFrameBytes)
		if err != nil {
			client.fail(err)
			return
		}
		var frame systemWebChildFrame
		decoder := json.NewDecoder(bytes.NewReader(line))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&frame) != nil || decoder.Decode(new(any)) != io.EOF || frame.JSONRPC != "2.0" {
			client.fail(errors.New("private broker sent an invalid response"))
			return
		}
		if frame.ID == "" && frame.Method == "broker.relay.notification" {
			var params struct {
				RelayID      string          `json:"relay_id"`
				Notification json.RawMessage `json:"notification"`
			}
			if decodeParams(frame.Params, &params) != nil || !validRelayID(params.RelayID) || len(params.Notification) == 0 || !json.Valid(params.Notification) || len(line)+1 > maxSystemRelayFrameBytes {
				client.fail(errors.New("private broker sent an invalid notification"))
				return
			}
			select {
			case client.notices <- BrokerRelayNotification{RelayID: params.RelayID, Notification: append(json.RawMessage(nil), params.Notification...)}:
			default:
				client.fail(errors.New("private broker notification queue is full"))
				return
			}
			continue
		}
		client.stateMu.Lock()
		id, pending, pendingMax := client.pendingID, client.pending, client.pendingMax
		client.stateMu.Unlock()
		if frame.ID == "" || pending == nil || frame.ID != id || frame.Method != "" || len(frame.Params) != 0 || len(line)+1 > pendingMax || (frame.Error == nil) == (len(frame.Result) == 0) {
			client.fail(errors.New("private broker response did not match a request"))
			return
		}
		if frame.Error != nil {
			pending <- systemWebChildReply{err: fmt.Errorf("private broker request failed (%d)", frame.Error.Code)}
		} else if !json.Valid(frame.Result) {
			pending <- systemWebChildReply{err: errors.New("private broker returned invalid JSON")}
		} else {
			pending <- systemWebChildReply{result: append(json.RawMessage(nil), frame.Result...)}
		}
	}
}

func (client *SystemWebChildRPCClient) fail(err error) {
	if err == nil {
		err = io.ErrClosedPipe
	}
	client.closeOnce.Do(func() {
		client.stateMu.Lock()
		client.err = err
		pending := client.pending
		client.pendingID, client.pending, client.pendingMax = "", nil, 0
		client.stateMu.Unlock()
		close(client.done)
		_ = client.connection.Close()
		if pending != nil {
			pending <- systemWebChildReply{err: err}
		}
	})
}

func (client *SystemWebChildRPCClient) clientError() error {
	client.stateMu.Lock()
	defer client.stateMu.Unlock()
	if client.err == nil {
		return io.ErrClosedPipe
	}
	return client.err
}

func writeAll(writer io.Writer, data []byte) error {
	for len(data) > 0 {
		written, err := writer.Write(data)
		if err != nil {
			return err
		}
		if written <= 0 {
			return io.ErrShortWrite
		}
		data = data[written:]
	}
	return nil
}
