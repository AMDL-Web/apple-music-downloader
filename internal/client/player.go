package client

import (
	"context"
	"net/http"

	"amdl/internal/playerrpc"
)

// Player shares this client's base path, transport and error handling.
func (c *Client) Player() playerrpc.Service {
	return playerrpc.Client(c.callPlayer)
}

func (c *Client) callPlayer(ctx context.Context, request, reply any) error {
	return c.do(ctx, http.MethodPost, playerrpc.Path, nil, request, reply, http.StatusOK)
}
