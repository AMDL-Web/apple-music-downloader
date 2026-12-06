package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"amdl/internal/config"
	"amdl/internal/domain"
)

// Node is one saved peer node on an AMDL server.
type Node struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Label string `json:"label,omitempty"`
}

// NodeStatus is a saved peer node with live capability probe results.
type NodeStatus struct {
	Node
	Online       bool     `json:"online"`
	Capabilities []string `json:"capabilities"`
	Version      string   `json:"version,omitempty"`
	Regions      []string `json:"regions,omitempty"`
	Error        string   `json:"error,omitempty"`
}

// Nodes lists peer nodes registered on the server. When probe is false, the
// server skips live network probing.
func (c *Client) Nodes(ctx context.Context, probe bool) ([]NodeStatus, error) {
	q := url.Values{}
	if !probe {
		q.Set("probe", "false")
	}
	var out struct {
		Nodes []NodeStatus `json:"nodes"`
	}
	err := c.do(ctx, http.MethodGet, "/api/v1/nodes", q, nil, &out, http.StatusOK)
	return out.Nodes, err
}

// PutNode creates or updates a named peer node on the server.
func (c *Client) PutNode(ctx context.Context, name, address, label string) (Node, error) {
	var out Node
	body := map[string]string{"url": address}
	if label != "" {
		body["label"] = label
	}
	err := c.do(ctx, http.MethodPut, "/api/v1/nodes/"+url.PathEscape(name), nil, body, &out, http.StatusOK)
	return out, err
}

// DeleteNode removes a named peer node from the server.
func (c *Client) DeleteNode(ctx context.Context, name string) error {
	return c.do(ctx, http.MethodDelete, "/api/v1/nodes/"+url.PathEscape(name), nil, nil, nil, http.StatusNoContent)
}

// SubmitToNode forwards a download submission through this server to a named
// peer AMDL node (POST /api/v1/nodes/{name}/downloads).
func (c *Client) SubmitToNode(ctx context.Context, name string, urls []string, overrides *config.DownloadOverrides, opts SubmitOptions) (domain.BatchSubmitResponse, error) {
	var res domain.BatchSubmitResponse
	err := c.do(ctx, http.MethodPost, "/api/v1/nodes/"+url.PathEscape(name)+"/downloads", nil,
		domain.DownloadRequest{URLs: urls, Overrides: overrides, Include: opts.Include}, &res, http.StatusAccepted)
	var apiErr *APIError
	if errors.As(err, &apiErr) && len(apiErr.Details) > 0 {
		_ = json.Unmarshal(apiErr.Details, &res)
	}
	return res, err
}
