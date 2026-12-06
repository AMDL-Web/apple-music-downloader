package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"amdl/internal/nodes"
)

// NodesService manages linked peer nodes and forwards download requests to them.
type NodesService interface {
	List(ctx context.Context, probe bool) []nodes.Status
	Get(name string) (nodes.Node, bool)
	Put(n nodes.Node) (nodes.Node, error)
	Delete(name string) error
}

// nodeStoreAdapter adapts *nodes.Store to NodesService.
type nodeStoreAdapter struct{ *nodes.Store }

func (a nodeStoreAdapter) List(ctx context.Context, probe bool) []nodes.Status {
	return a.Store.ProbeAll(ctx, probe)
}

// NewNodesService wraps a *nodes.Store as a NodesService for api.Deps.
func NewNodesService(st *nodes.Store) NodesService {
	if st == nil {
		return nil
	}
	return nodeStoreAdapter{st}
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	if s.nodes == nil {
		writeJSON(w, http.StatusOK, map[string]any{"nodes": []nodes.Status{}})
		return
	}
	probe := r.URL.Query().Get("probe") != "false"
	writeJSON(w, http.StatusOK, map[string]any{"nodes": s.nodes.List(r.Context(), probe)})
}

func (s *Server) putNode(w http.ResponseWriter, r *http.Request) {
	if s.nodes == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "node registry is not configured")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	var req struct {
		URL   string `json:"url"`
		Label string `json:"label,omitempty"`
	}
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	saved, err := s.nodes.Put(nodes.Node{Name: name, URL: req.URL, Label: req.Label})
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	if s.nodes == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "node registry is not configured")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	err := s.nodes.Delete(name)
	if errors.Is(err, nodes.ErrNotFound) {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, "no node named "+name)
		return
	}
	if err != nil {
		writeStoreError(w, "delete node "+name, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// forwardNodeDownload answers POST /api/v1/nodes/{name}/downloads by forwarding
// the download submission body to the peer AMDL node's POST /api/v1/downloads,
// guarding against forwarding loops via X-AMDL-Hop.
func (s *Server) forwardNodeDownload(w http.ResponseWriter, r *http.Request) {
	if s.nodes == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "node registry is not configured")
		return
	}
	name := strings.TrimSpace(r.PathValue("name"))
	peer, ok := s.nodes.Get(name)
	if !ok {
		writeError(w, http.StatusNotFound, CodeResourceNotFound, "no node named "+name)
		return
	}

	hops := parseHopHeader(r.Header.Get(WrapperHopHeader))
	selfID := s.nodeInstanceID()
	for _, h := range hops {
		if h == selfID {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "node download forwarding loop detected")
			return
		}
	}
	if len(hops) >= maxWrapperHops {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "node download forwarding hop limit exceeded")
		return
	}

	raw, err := io.ReadAll(io.LimitReader(r.Body, maxJSONBodyBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "read request body: "+err.Error())
		return
	}
	if int64(len(raw)) > maxJSONBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, CodeRequestTooLarge, "request body exceeds limit")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, peer.URL+"/api/v1/downloads", bytes.NewReader(raw))
	if err != nil {
		writeError(w, http.StatusBadGateway, CodeUpstreamError, err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set(WrapperHopHeader, strings.Join(append(hops, selfID), ","))

	hc := &http.Client{Timeout: 30 * time.Second}
	resp, err := hc.Do(req)
	if err != nil {
		writeError(w, http.StatusBadGateway, CodeUpstreamError, "peer node "+name+": "+err.Error())
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		writeError(w, http.StatusBadGateway, CodeUpstreamError, "read peer node reply: "+err.Error())
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)
}

func (s *Server) nodeInstanceID() string {
	if s.wrapperGateway != nil && s.wrapperGateway.InstanceID != "" {
		return s.wrapperGateway.InstanceID
	}
	return "amdl_self"
}
