package server

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/casapps/casai/src/server/instances"
	"github.com/casapps/casai/src/server/web"
)

type brokerSystemSessionResolver struct {
	client *instances.SystemWebChildRPCClient
}

func (resolver brokerSystemSessionResolver) ResolveSystemToken(ctx context.Context, tokenHash []byte) (web.SystemSessionIdentity, bool, error) {
	if resolver.client == nil || len(tokenHash) != 32 {
		return web.SystemSessionIdentity{}, false, errors.New("system token broker is unavailable")
	}
	result, err := resolver.client.ResolveSystemToken(ctx, hex.EncodeToString(tokenHash))
	if err != nil {
		return web.SystemSessionIdentity{}, false, err
	}
	if !result.Authenticated {
		return web.SystemSessionIdentity{}, false, nil
	}
	return web.SystemSessionIdentity{
		Username:        result.Username,
		UID:             result.UID,
		TokenGeneration: result.TokenGeneration,
		RelayID:         result.RelayID,
	}, true, nil
}

func (resolver brokerSystemSessionResolver) ValidateSystemSession(ctx context.Context, identity web.SystemSessionIdentity) (bool, error) {
	if resolver.client == nil || identity.RelayID == "" {
		return false, errors.New("system session broker is unavailable")
	}
	_, err := resolver.client.RelayRequest(ctx, identity.RelayID, "socket.list", json.RawMessage(`{}`))
	if err != nil {
		return false, nil
	}
	return true, nil
}

func (resolver brokerSystemSessionResolver) CloseSystemSession(ctx context.Context, identity web.SystemSessionIdentity) error {
	if resolver.client == nil || identity.RelayID == "" {
		return nil
	}
	_, err := resolver.client.CloseRelay(ctx, identity.RelayID)
	return err
}
