package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/web"
)

const (
	maxSystemInstanceOutputBytes = 48 << 10
	maxSystemInstanceOutputQueue = 16
	maxPendingInstanceStreams    = 64
	maxRetiredInstanceStreams    = 1024
)

var systemInstanceNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var systemInstanceStreamPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

type systemInstanceStreamKey struct {
	relayID  string
	streamID string
}

type systemInstanceOutput struct {
	name     string
	sequence uint64
	data     []byte
	eof      bool
}

// SystemInstanceActionBackend forwards each browser action through the
// broker relay bound to that browser's authenticated system-user session.
type SystemInstanceActionBackend struct {
	client *instances.SystemWebChildRPCClient

	mu          sync.Mutex
	streams     map[systemInstanceStreamKey]*systemInstanceStream
	pending     map[systemInstanceStreamKey][]systemInstanceOutput
	retired     map[systemInstanceStreamKey]struct{}
	retiredFIFO []systemInstanceStreamKey
	closed      bool
	closeErr    error
}

// NewSystemInstanceActionBackend creates the session-scoped relay adapter.
func NewSystemInstanceActionBackend(client *instances.SystemWebChildRPCClient) (*SystemInstanceActionBackend, error) {
	if client == nil {
		return nil, errors.New("system instance broker client is required")
	}
	backend := &SystemInstanceActionBackend{
		client:  client,
		streams: make(map[systemInstanceStreamKey]*systemInstanceStream),
		pending: make(map[systemInstanceStreamKey][]systemInstanceOutput),
		retired: make(map[systemInstanceStreamKey]struct{}),
	}
	go backend.dispatchNotifications()
	return backend, nil
}

func (backend *SystemInstanceActionBackend) ListInstances(ctx context.Context, identity web.SystemSessionIdentity) ([]web.InstanceData, error) {
	if err := backend.validateIdentity(identity); err != nil {
		return nil, err
	}
	result, err := backend.call(ctx, identity, "socket.list", struct{}{})
	if err != nil {
		return nil, err
	}
	var response struct {
		Sockets []instances.Record `json:"sockets"`
	}
	if decodeSystemInstanceResult(result, &response) != nil || len(response.Sockets) > 64 {
		return nil, web.ErrInstanceBrokerUnavailable
	}
	items := make([]web.InstanceData, 0, len(response.Sockets))
	for _, record := range response.Sockets {
		startedAt, parseErr := time.Parse(time.RFC3339, record.StartedAt)
		if record.Username != identity.Username || !systemInstanceNamePattern.MatchString(record.Name) || len(record.Title) > 256 || len(record.Surface) > 32 || parseErr != nil || record.State != "live" && record.State != "unconfirmed" && record.State != "gone" {
			return nil, web.ErrInstanceBrokerUnavailable
		}
		items = append(items, web.InstanceData{
			ID:        record.Name,
			Title:     record.Title,
			Surface:   record.Surface,
			StartedAt: startedAt.UTC(),
			Stale:     record.State != "live",
		})
	}
	return items, nil
}

func (backend *SystemInstanceActionBackend) CreateInstance(ctx context.Context, identity web.SystemSessionIdentity) (web.InstanceData, error) {
	if err := backend.validateIdentity(identity); err != nil {
		return web.InstanceData{}, err
	}
	result, err := backend.call(ctx, identity, "instance.create", struct{}{})
	if err != nil {
		return web.InstanceData{}, err
	}
	var response struct {
		Created bool             `json:"created"`
		Socket  instances.Record `json:"socket"`
	}
	if decodeSystemInstanceResult(result, &response) != nil || !response.Created || response.Socket.Username != identity.Username || !systemInstanceNamePattern.MatchString(response.Socket.Name) {
		return web.InstanceData{}, web.ErrInstanceBrokerUnavailable
	}
	return systemInstanceRecordData(response.Socket)
}

// AttachInstance validates the selected instance. The stream endpoint creates
// the actual attachment so the browser can immediately receive its stream ID.
func (backend *SystemInstanceActionBackend) AttachInstance(ctx context.Context, identity web.SystemSessionIdentity, name string) error {
	items, err := backend.ListInstances(ctx, identity)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.ID == name && !item.Stale {
			return nil
		}
	}
	return web.ErrInstanceNotFound
}

func (backend *SystemInstanceActionBackend) CloseInstance(ctx context.Context, identity web.SystemSessionIdentity, name string) error {
	if !systemInstanceNamePattern.MatchString(name) {
		return web.ErrInstanceNotFound
	}
	result, err := backend.call(ctx, identity, "instance.close", struct {
		Name string `json:"name"`
	}{Name: name})
	if err != nil {
		return err
	}
	var response struct {
		Closed bool `json:"closed"`
	}
	if decodeSystemInstanceResult(result, &response) != nil {
		return web.ErrInstanceBrokerUnavailable
	}
	if !response.Closed {
		return web.ErrInstanceNotFound
	}
	backend.retireInstanceStreams(identity.RelayID, name)
	return nil
}

func (backend *SystemInstanceActionBackend) DetachInstance(ctx context.Context, identity web.SystemSessionIdentity, name, streamID string) error {
	if err := backend.validateIdentity(identity); err != nil {
		return err
	}
	if !systemInstanceNamePattern.MatchString(name) || !systemInstanceStreamPattern.MatchString(streamID) {
		return web.ErrInstanceNotFound
	}
	key := systemInstanceStreamKey{relayID: identity.RelayID, streamID: streamID}
	backend.mu.Lock()
	stream := backend.streams[key]
	backend.mu.Unlock()
	if stream == nil || stream.name != name {
		return web.ErrInstanceNotFound
	}
	return stream.detach(ctx)
}

func (backend *SystemInstanceActionBackend) InputInstance(ctx context.Context, identity web.SystemSessionIdentity, name, streamID string, data []byte) error {
	if !systemInstanceNamePattern.MatchString(name) || !systemInstanceStreamPattern.MatchString(streamID) || len(data) > maxSystemInstanceOutputBytes {
		return web.ErrInstanceNotFound
	}
	result, err := backend.call(ctx, identity, "instance.input", struct {
		Name     string `json:"name"`
		StreamID string `json:"stream_id"`
		Data     string `json:"data"`
	}{Name: name, StreamID: streamID, Data: base64.StdEncoding.EncodeToString(data)})
	if err != nil {
		return err
	}
	var response struct {
		AcceptedBytes int `json:"accepted_bytes"`
	}
	if decodeSystemInstanceResult(result, &response) != nil || response.AcceptedBytes != len(data) {
		return web.ErrInstanceBrokerUnavailable
	}
	return nil
}

func (backend *SystemInstanceActionBackend) ResizeInstance(ctx context.Context, identity web.SystemSessionIdentity, name, streamID string, rows, cols int) (int, int, error) {
	if !systemInstanceNamePattern.MatchString(name) || !systemInstanceStreamPattern.MatchString(streamID) || rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return 0, 0, web.ErrInstanceNotFound
	}
	result, err := backend.call(ctx, identity, "instance.resize", struct {
		Name     string `json:"name"`
		StreamID string `json:"stream_id"`
		Rows     int    `json:"rows"`
		Cols     int    `json:"cols"`
	}{Name: name, StreamID: streamID, Rows: rows, Cols: cols})
	if err != nil {
		return 0, 0, err
	}
	var response struct {
		Rows int `json:"rows"`
		Cols int `json:"cols"`
	}
	if decodeSystemInstanceResult(result, &response) != nil || response.Rows < 1 || response.Rows > 1000 || response.Cols < 1 || response.Cols > 1000 {
		return 0, 0, web.ErrInstanceBrokerUnavailable
	}
	return response.Rows, response.Cols, nil
}

func (backend *SystemInstanceActionBackend) OpenInstanceStream(ctx context.Context, identity web.SystemSessionIdentity, name string, rows, cols int) (web.InstanceStream, error) {
	if err := backend.validateIdentity(identity); err != nil {
		return nil, err
	}
	if !systemInstanceNamePattern.MatchString(name) || rows < 1 || rows > 1000 || cols < 1 || cols > 1000 {
		return nil, web.ErrInstanceNotFound
	}
	result, err := backend.call(ctx, identity, "instance.attach", struct {
		Name string `json:"name"`
		Rows int    `json:"rows"`
		Cols int    `json:"cols"`
	}{Name: name, Rows: rows, Cols: cols})
	if err != nil {
		return nil, err
	}
	var response struct {
		StreamID string `json:"stream_id"`
		Rows     int    `json:"rows"`
		Cols     int    `json:"cols"`
	}
	if decodeSystemInstanceResult(result, &response) != nil || !systemInstanceStreamPattern.MatchString(response.StreamID) || response.Rows < 1 || response.Rows > 1000 || response.Cols < 1 || response.Cols > 1000 {
		return nil, web.ErrInstanceBrokerUnavailable
	}
	stream := &systemInstanceStream{
		backend:  backend,
		identity: identity,
		name:     name,
		id:       response.StreamID,
		output:   make(chan systemInstanceOutput, maxSystemInstanceOutputQueue),
		done:     make(chan struct{}),
	}
	key := systemInstanceStreamKey{relayID: identity.RelayID, streamID: response.StreamID}
	backend.mu.Lock()
	if backend.closed || backend.streams[key] != nil {
		backend.mu.Unlock()
		_ = backend.detachRelay(context.Background(), identity.RelayID, name, response.StreamID)
		return nil, web.ErrInstanceBrokerUnavailable
	}
	backend.streams[key] = stream
	pending := backend.pending[key]
	delete(backend.pending, key)
	backend.mu.Unlock()
	for _, output := range pending {
		stream.deliver(output)
	}
	if err := ctx.Err(); err != nil {
		_ = stream.Close()
		return nil, err
	}
	return stream, nil
}

func (backend *SystemInstanceActionBackend) call(ctx context.Context, identity web.SystemSessionIdentity, method string, params any) (json.RawMessage, error) {
	if err := backend.validateIdentity(identity); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(params)
	if err != nil {
		return nil, web.ErrInstanceBrokerUnavailable
	}
	result, err := backend.client.RelayRequest(ctx, identity.RelayID, method, encoded)
	if err != nil {
		return nil, web.ErrInstanceBrokerUnavailable
	}
	return result, nil
}

func (backend *SystemInstanceActionBackend) validateIdentity(identity web.SystemSessionIdentity) error {
	if backend == nil || backend.client == nil || strings.TrimSpace(identity.Username) == "" || strings.TrimSpace(identity.UID) == "" || identity.TokenGeneration == 0 || strings.TrimSpace(identity.RelayID) == "" {
		return web.ErrInstanceBrokerUnavailable
	}
	backend.mu.Lock()
	closed := backend.closed
	backend.mu.Unlock()
	if closed {
		return web.ErrInstanceBrokerUnavailable
	}
	return nil
}

func (backend *SystemInstanceActionBackend) dispatchNotifications() {
	for {
		select {
		case <-backend.client.Done():
			backend.failStreams(web.ErrInstanceBrokerUnavailable)
			return
		case notification, ok := <-backend.client.Notifications():
			if !ok {
				backend.failStreams(web.ErrInstanceBrokerUnavailable)
				return
			}
			output, streamID, err := decodeSystemInstanceNotification(notification.Notification)
			if err != nil {
				backend.failStreams(web.ErrInstanceBrokerUnavailable)
				return
			}
			key := systemInstanceStreamKey{relayID: notification.RelayID, streamID: streamID}
			backend.mu.Lock()
			if backend.closed {
				backend.mu.Unlock()
				return
			}
			if _, retired := backend.retired[key]; retired {
				backend.mu.Unlock()
				continue
			}
			stream := backend.streams[key]
			if stream == nil {
				if len(backend.pending) >= maxPendingInstanceStreams && backend.pending[key] == nil {
					backend.mu.Unlock()
					backend.failStreams(web.ErrInstanceBrokerUnavailable)
					return
				}
				queue := backend.pending[key]
				if len(queue) >= maxSystemInstanceOutputQueue {
					backend.mu.Unlock()
					backend.failStreams(web.ErrInstanceBrokerUnavailable)
					return
				}
				backend.pending[key] = append(queue, output)
				backend.mu.Unlock()
				continue
			}
			backend.mu.Unlock()
			stream.deliver(output)
		}
	}
}

func (backend *SystemInstanceActionBackend) failStreams(err error) {
	backend.mu.Lock()
	if backend.closed {
		backend.mu.Unlock()
		return
	}
	backend.closed = true
	backend.closeErr = err
	streams := make([]*systemInstanceStream, 0, len(backend.streams))
	for _, stream := range backend.streams {
		streams = append(streams, stream)
	}
	backend.streams = make(map[systemInstanceStreamKey]*systemInstanceStream)
	backend.pending = make(map[systemInstanceStreamKey][]systemInstanceOutput)
	backend.mu.Unlock()
	for _, stream := range streams {
		stream.fail(err)
	}
}

func (backend *SystemInstanceActionBackend) retireInstanceStreams(relayID, name string) {
	backend.mu.Lock()
	streams := make([]*systemInstanceStream, 0)
	for key, stream := range backend.streams {
		if key.relayID == relayID && stream.name == name {
			streams = append(streams, stream)
			backend.retireLocked(key)
			delete(backend.streams, key)
		}
	}
	for key, outputs := range backend.pending {
		if key.relayID != relayID {
			continue
		}
		kept := outputs[:0]
		for _, output := range outputs {
			if output.name != name {
				kept = append(kept, output)
			}
		}
		if len(kept) == 0 {
			delete(backend.pending, key)
		} else {
			backend.pending[key] = kept
		}
	}
	backend.mu.Unlock()
	for _, stream := range streams {
		stream.fail(io.EOF)
	}
}

func (backend *SystemInstanceActionBackend) forgetStream(key systemInstanceStreamKey, stream *systemInstanceStream) {
	backend.mu.Lock()
	if backend.streams[key] == stream {
		delete(backend.streams, key)
	}
	delete(backend.pending, key)
	backend.retireLocked(key)
	backend.mu.Unlock()
}

func (backend *SystemInstanceActionBackend) retireLocked(key systemInstanceStreamKey) {
	if _, exists := backend.retired[key]; exists {
		return
	}
	backend.retired[key] = struct{}{}
	backend.retiredFIFO = append(backend.retiredFIFO, key)
	if len(backend.retiredFIFO) > maxRetiredInstanceStreams {
		oldest := backend.retiredFIFO[0]
		backend.retiredFIFO = backend.retiredFIFO[1:]
		delete(backend.retired, oldest)
	}
}

func (backend *SystemInstanceActionBackend) detachRelay(ctx context.Context, relayID, name, streamID string) error {
	encoded, err := json.Marshal(struct {
		Name     string `json:"name"`
		StreamID string `json:"stream_id"`
	}{Name: name, StreamID: streamID})
	if err != nil {
		return web.ErrInstanceBrokerUnavailable
	}
	if _, err := backend.client.RelayRequest(ctx, relayID, "instance.detach", encoded); err != nil {
		return web.ErrInstanceBrokerUnavailable
	}
	return nil
}

func (stream *systemInstanceStream) ID() string { return stream.id }

func (stream *systemInstanceStream) Read(buffer []byte) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	for {
		select {
		case output := <-stream.output:
			if err := stream.consume(output); err != nil {
				return 0, err
			}
			continue
		default:
		}
		stream.mu.Lock()
		if len(stream.buffer) > 0 {
			count := copy(buffer, stream.buffer)
			stream.buffer = stream.buffer[count:]
			stream.mu.Unlock()
			return count, nil
		}
		if stream.err != nil {
			err := stream.err
			stream.mu.Unlock()
			return 0, err
		}
		stream.mu.Unlock()
		select {
		case output := <-stream.output:
			if err := stream.consume(output); err != nil {
				return 0, err
			}
		case <-stream.done:
			stream.mu.Lock()
			err := stream.err
			stream.mu.Unlock()
			if err == nil {
				return 0, io.EOF
			}
			return 0, err
		}
	}
}

func (stream *systemInstanceStream) consume(output systemInstanceOutput) error {
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if output.name != stream.name || output.sequence != stream.sequence+1 || output.eof && len(output.data) != 0 {
		stream.err = web.ErrInstanceBrokerUnavailable
		return web.ErrInstanceBrokerUnavailable
	}
	stream.sequence = output.sequence
	if output.eof {
		stream.err = io.EOF
		return io.EOF
	}
	stream.buffer = append(stream.buffer[:0], output.data...)
	return nil
}

func (stream *systemInstanceStream) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return stream.detach(ctx)
}

func (stream *systemInstanceStream) detach(ctx context.Context) error {
	stream.detachOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
		}
		stream.detachErr = stream.backend.detachRelay(ctx, stream.identity.RelayID, stream.name, stream.id)
		stream.backend.forgetStream(systemInstanceStreamKey{relayID: stream.identity.RelayID, streamID: stream.id}, stream)
		stream.fail(io.EOF)
	})
	return stream.detachErr
}

func (stream *systemInstanceStream) deliver(output systemInstanceOutput) {
	stream.mu.Lock()
	if stream.err != nil {
		stream.mu.Unlock()
		return
	}
	stream.mu.Unlock()
	select {
	case stream.output <- output:
	default:
		stream.fail(web.ErrInstanceBrokerUnavailable)
	}
}

func (stream *systemInstanceStream) fail(err error) {
	if err == nil {
		err = io.EOF
	}
	stream.mu.Lock()
	if stream.err == nil {
		stream.err = err
		close(stream.done)
	}
	stream.mu.Unlock()
}

type systemInstanceStream struct {
	backend    *SystemInstanceActionBackend
	identity   web.SystemSessionIdentity
	name       string
	id         string
	output     chan systemInstanceOutput
	done       chan struct{}
	detachOnce sync.Once
	detachErr  error
	mu         sync.Mutex
	sequence   uint64
	buffer     []byte
	err        error
}

func decodeSystemInstanceNotification(raw json.RawMessage) (systemInstanceOutput, string, error) {
	var notification struct {
		JSONRPC string `json:"jsonrpc"`
		Method  string `json:"method"`
		Params  struct {
			Name     string `json:"name"`
			StreamID string `json:"stream_id"`
			Sequence uint64 `json:"sequence"`
			Data     string `json:"data"`
			EOF      bool   `json:"eof"`
		} `json:"params"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&notification) != nil || decoder.Decode(new(any)) != io.EOF || notification.JSONRPC != "2.0" || notification.Method != "instance.output" || !systemInstanceNamePattern.MatchString(notification.Params.Name) || !systemInstanceStreamPattern.MatchString(notification.Params.StreamID) || notification.Params.Sequence == 0 {
		return systemInstanceOutput{}, "", errors.New("invalid instance output notification")
	}
	data, err := base64.StdEncoding.DecodeString(notification.Params.Data)
	if err != nil || len(data) > maxSystemInstanceOutputBytes || notification.Params.EOF && len(data) != 0 {
		return systemInstanceOutput{}, "", errors.New("invalid instance output data")
	}
	return systemInstanceOutput{name: notification.Params.Name, sequence: notification.Params.Sequence, data: data, eof: notification.Params.EOF}, notification.Params.StreamID, nil
}

func systemInstanceRecordData(record instances.Record) (web.InstanceData, error) {
	startedAt, err := time.Parse(time.RFC3339, record.StartedAt)
	if err != nil || !systemInstanceNamePattern.MatchString(record.Name) || len(record.Title) > 256 || len(record.Surface) > 32 || record.State != "live" && record.State != "unconfirmed" && record.State != "gone" {
		return web.InstanceData{}, web.ErrInstanceBrokerUnavailable
	}
	return web.InstanceData{ID: record.Name, Title: record.Title, Surface: record.Surface, StartedAt: startedAt.UTC(), Stale: record.State != "live"}, nil
}

func decodeSystemInstanceResult(result json.RawMessage, destination any) error {
	decoder := json.NewDecoder(bytes.NewReader(result))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid system instance relay result")
	}
	return nil
}
