package instances

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// MirrorNext returns the next retained event and durably records that it was offered.
func (registry *Registry) MirrorNext(after uint64) (*TokenMirrorEvent, error) {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if after != registry.mirrorAcknowledged {
		return nil, errors.New("mirror cursor does not match acknowledged sequence")
	}
	for _, event := range registry.mirrorEvents {
		if event.Sequence <= registry.mirrorAcknowledged {
			continue
		}
		if event.Sequence != registry.mirrorAcknowledged+1 {
			return nil, errors.New("mirror event sequence is not contiguous")
		}
		offered := registry.mirrorOffered
		if event.Sequence > offered {
			offered = event.Sequence
		}
		if err := registry.persistAll(registry.records, registry.tokens, registry.mirrorSequence, offered, registry.mirrorAcknowledged, registry.mirrorEvents); err != nil {
			return nil, errors.Join(errRegistryPersistence, err)
		}
		registry.mirrorOffered = offered
		copy := event
		return &copy, nil
	}
	if registry.mirrorAcknowledged < registry.mirrorSequence {
		return nil, errors.New("retained mirror event sequence is incomplete")
	}
	return nil, nil
}

// MirrorAck cumulatively removes events through a durably offered sequence.
func (registry *Registry) MirrorAck(sequence uint64) error {
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if sequence <= registry.mirrorAcknowledged {
		return nil
	}
	if sequence > registry.mirrorOffered {
		return errors.New("acknowledgment exceeds offered sequence")
	}
	events := make([]TokenMirrorEvent, 0, len(registry.mirrorEvents))
	for _, event := range registry.mirrorEvents {
		if event.Sequence > sequence {
			events = append(events, event)
		}
	}
	if err := registry.persistAll(registry.records, registry.tokens, registry.mirrorSequence, registry.mirrorOffered, sequence, events); err != nil {
		return errors.Join(errRegistryPersistence, err)
	}
	registry.mirrorAcknowledged = sequence
	registry.mirrorEvents = events
	return nil
}

// WebChildBroker serves the inherited private web-child control channel.
type WebChildBroker struct {
	Registry *Registry
	System   *SystemWebChildBroker
}

// ServeConn reads and writes the bounded control protocol used by the web child.
func (broker *WebChildBroker) ServeConn(connection io.ReadWriteCloser) {
	if connection == nil {
		return
	}
	defer func() { _ = connection.Close() }()
	if broker == nil || broker.Registry == nil {
		return
	}
	var channel *systemRelayChannel
	if broker.System != nil {
		channel = broker.System.newChannel()
		defer channel.closeAll()
	}
	reader := bufio.NewReader(connection)
	type incomingFrame struct {
		line []byte
		err  error
	}
	frames := make(chan incomingFrame, 1)
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			if deadline, ok := connection.(interface{ SetReadDeadline(time.Time) error }); ok {
				_ = deadline.SetReadDeadline(time.Now().Add(30 * time.Second))
			}
			line, err := readLimitedLine(reader, maxSystemRelayFrameBytes)
			select {
			case frames <- incomingFrame{line: line, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		var notifications <-chan systemRelayNotification
		if channel != nil {
			notifications = channel.notify
		}
		select {
		case frame := <-frames:
			if frame.err != nil {
				return
			}
			result := broker.handleOnChannel(frame.line, channel)
			encoded, encodeErr := json.Marshal(result)
			if encodeErr != nil || len(encoded)+1 > maxSystemRelayFrameBytes {
				result = persistenceFailure(result.ID)
			}
			if err := (&Broker{}).writeResponse(connection, result); err != nil {
				return
			}
		case notification := <-notifications:
			message := struct {
				JSONRPC string `json:"jsonrpc"`
				Method  string `json:"method"`
				Params  any    `json:"params"`
			}{
				JSONRPC: "2.0",
				Method:  "broker.relay.notification",
				Params:  map[string]any{"relay_id": notification.relayID, "notification": notification.payload},
			}
			encoded, err := json.Marshal(message)
			if err != nil || len(encoded)+1 > maxSystemRelayFrameBytes {
				continue
			}
			if _, err := connection.Write(append(encoded, '\n')); err != nil {
				return
			}
		}
	}
}

func (broker *WebChildBroker) handle(data []byte) response {
	return broker.handleOnChannel(data, nil)
}

func (broker *WebChildBroker) handleOnChannel(data []byte, channel *systemRelayChannel) response {
	var call request
	if len(data) > maxSystemRelayFrameBytes {
		return response{JSONRPC: "2.0", Error: &rpcError{Code: -32600, Message: "invalid request"}}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&call) != nil || hasTrailingJSON(decoder) || call.JSONRPC != "2.0" || call.ID == "" || len(call.Params) == 0 || call.Params[0] != '{' {
		return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32600, Message: "invalid request"}}
	}
	if call.Method == "broker.relay.request" {
		if len(data) > maxSystemRelayFrameBytes {
			return invalid(call.ID)
		}
	} else if len(data) > maxPrivateControlFrameBytes {
		return invalid(call.ID)
	}
	switch call.Method {
	case "broker.auth.resolve", "broker.relay.request", "broker.relay.close", "broker.token.mirror.next", "broker.token.mirror.ack":
		if broker.System == nil {
			return persistenceFailure(call.ID)
		}
		if channel == nil {
			channel = broker.System.defaultChannel()
		}
		return broker.System.handle(channel, call)
	default:
		return response{JSONRPC: "2.0", ID: call.ID, Error: &rpcError{Code: -32601, Message: "method not found"}}
	}
}
