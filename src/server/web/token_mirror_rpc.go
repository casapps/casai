package web

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/casapps/casai/src/server/instances"
)

// TokenMirrorRPCClient speaks only the private broker token-mirror methods.
type TokenMirrorRPCClient struct {
	connection io.ReadWriteCloser
	reader     *bufio.Reader
	mu         sync.Mutex
	nextID     uint64
}

// NewTokenMirrorRPCClient binds a client to the inherited private broker channel.
func NewTokenMirrorRPCClient(connection io.ReadWriteCloser) (*TokenMirrorRPCClient, error) {
	if connection == nil {
		return nil, errors.New("private broker channel is required")
	}
	return &TokenMirrorRPCClient{connection: connection, reader: bufio.NewReader(connection)}, nil
}

// MirrorNext requests the next durable broker event after the acknowledged cursor.
func (client *TokenMirrorRPCClient) MirrorNext(ctx context.Context, after uint64) (*instances.TokenMirrorEvent, error) {
	var result struct {
		Event *instances.TokenMirrorEvent `json:"event"`
	}
	if err := client.call(ctx, "broker.token.mirror.next", map[string]uint64{"after_sequence": after}, &result); err != nil {
		return nil, err
	}
	return result.Event, nil
}

// MirrorAck cumulatively acknowledges a transactionally applied sequence.
func (client *TokenMirrorRPCClient) MirrorAck(ctx context.Context, sequence uint64) error {
	var result struct {
		Acknowledged bool   `json:"acknowledged"`
		Sequence     uint64 `json:"sequence"`
	}
	if err := client.call(ctx, "broker.token.mirror.ack", map[string]uint64{"sequence": sequence}, &result); err != nil {
		return err
	}
	if !result.Acknowledged || result.Sequence != sequence {
		return errors.New("broker returned an invalid mirror acknowledgment")
	}
	return nil
}

func (client *TokenMirrorRPCClient) call(ctx context.Context, method string, params any, result any) error {
	if ctx == nil {
		return errors.New("request context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	client.nextID++
	id := strconv.FormatUint(client.nextID, 10)
	request, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      string `json:"id"`
		Method  string `json:"method"`
		Params  any    `json:"params"`
	}{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return err
	}
	request = append(request, '\n')
	if len(request) > 4096 {
		return errors.New("private broker request exceeds 4 KiB")
	}
	deadline := time.Now().Add(30 * time.Second)
	if requested, ok := ctx.Deadline(); ok && requested.Before(deadline) {
		deadline = requested
	}
	if connection, ok := client.connection.(interface {
		SetReadDeadline(time.Time) error
		SetWriteDeadline(time.Time) error
	}); ok {
		if err := connection.SetReadDeadline(deadline); err != nil {
			return errors.New("private broker channel unavailable")
		}
		if err := connection.SetWriteDeadline(deadline); err != nil {
			return errors.New("private broker channel unavailable")
		}
	}
	for len(request) > 0 {
		written, err := client.connection.Write(request)
		if err != nil || written == 0 {
			return errors.New("private broker channel unavailable")
		}
		request = request[written:]
	}
	line, err := readPrivateBrokerLine(client.reader)
	if err != nil {
		return errors.New("private broker channel unavailable")
	}
	var response struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      string          `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&response) != nil || response.JSONRPC != "2.0" || response.ID != id || hasTrailingJSONValue(decoder) {
		return errors.New("invalid private broker response")
	}
	if response.Error != nil {
		return fmt.Errorf("private broker request failed with code %d", response.Error.Code)
	}
	if len(response.Result) == 0 || json.Unmarshal(response.Result, result) != nil {
		return errors.New("invalid private broker result")
	}
	return nil
}

func hasTrailingJSONValue(decoder *json.Decoder) bool {
	var extra any
	return !errors.Is(decoder.Decode(&extra), io.EOF)
}

func readPrivateBrokerLine(reader *bufio.Reader) ([]byte, error) {
	line := make([]byte, 0, 512)
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > 4096 {
			return nil, errors.New("private broker response exceeds 4 KiB")
		}
		line = append(line, fragment...)
		if err == nil {
			return line[:len(line)-1], nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}
