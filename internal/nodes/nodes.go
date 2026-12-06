// Package nodes persists linked AMDL and wrapper peer nodes (nodes.json) and
// probes their live capabilities (/api/v1/health + /status) so every client
// (desktop, web console, CLI, browser extension) can treat decrypt-only cores
// and full AMDL servers through one uniform node model.
package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// CapabilityAMDL marks a node that exposes the full /api/v1 download & library API.
	CapabilityAMDL = "amdl"
	// CapabilityWrapper marks a node that exposes the root / wrapper / native-lite
	// decryption endpoints (/status, /key, /m3u8, ...).
	CapabilityWrapper = "wrapper"

	probeTimeout = 2 * time.Second
)

// ErrNotFound is returned when a named node does not exist.
var ErrNotFound = errors.New("node not found")

var validNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// Node is one saved peer node.
type Node struct {
	Name  string `json:"name"`
	URL   string `json:"url"`
	Label string `json:"label,omitempty"`
}

// Status is a saved Node augmented with live capability probe results.
type Status struct {
	Node
	Online       bool     `json:"online"`
	Capabilities []string `json:"capabilities"`
	Version      string   `json:"version,omitempty"`
	Regions      []string `json:"regions,omitempty"`
	Error        string   `json:"error,omitempty"`
}

// ValidateName checks that name is a safe URL-segment node identifier.
func ValidateName(name string) error {
	if !validNameRe.MatchString(name) {
		return fmt.Errorf("node name %q must start with a letter or digit and use only letters, digits, ., _, - (max 64 chars)", name)
	}
	return nil
}

// NormalizeURL validates and normalizes a peer node origin URL.
func NormalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("node url is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("node url %q: %w", raw, err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("node url %q must be http:// or https:// with a host", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// Store holds linked peer nodes in memory and optionally persists them to path.
type Store struct {
	mu     sync.RWMutex
	path   string
	items  map[string]Node
	client *http.Client
}

// Open loads nodes.json at path (a missing file starts empty) and returns a
// ready Store. An empty path creates an in-memory store.
func Open(path string) (*Store, error) {
	s := &Store{
		path:  strings.TrimSpace(path),
		items: map[string]Node{},
		client: &http.Client{
			Timeout: probeTimeout,
		},
	}
	if s.path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read nodes file %s: %w", s.path, err)
	}
	var doc struct {
		Nodes []Node `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse nodes file %s: %w", s.path, err)
	}
	for _, n := range doc.Nodes {
		if ValidateName(n.Name) != nil {
			continue
		}
		if norm, err := NormalizeURL(n.URL); err == nil {
			n.URL = norm
			s.items[n.Name] = n
		}
	}
	return s, nil
}

// List returns all saved nodes sorted by name.
func (s *Store) List() []Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Node, 0, len(s.items))
	for _, n := range s.items {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get returns the node named name.
func (s *Store) Get(name string) (Node, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, ok := s.items[name]
	return n, ok
}

// Put validates, saves, and persists a peer node.
func (s *Store) Put(n Node) (Node, error) {
	n.Name = strings.TrimSpace(n.Name)
	n.Label = strings.TrimSpace(n.Label)
	if err := ValidateName(n.Name); err != nil {
		return Node{}, err
	}
	norm, err := NormalizeURL(n.URL)
	if err != nil {
		return Node{}, err
	}
	n.URL = norm

	s.mu.Lock()
	defer s.mu.Unlock()
	prev, hadPrev := s.items[n.Name]
	s.items[n.Name] = n
	if err := s.saveLocked(); err != nil {
		if hadPrev {
			s.items[n.Name] = prev
		} else {
			delete(s.items, n.Name)
		}
		return Node{}, err
	}
	return n, nil
}

// Delete removes the peer node named name, returning ErrNotFound when absent.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.items[name]
	if !ok {
		return ErrNotFound
	}
	delete(s.items, name)
	if err := s.saveLocked(); err != nil {
		s.items[name] = prev
		return err
	}
	return nil
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	list := make([]Node, 0, len(s.items))
	for _, n := range s.items {
		list = append(list, n)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	raw, err := json.MarshalIndent(struct {
		Nodes []Node `json:"nodes"`
	}{Nodes: list}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".nodes-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, s.path)
}

// ProbeAll inspects every saved node in parallel when probe is true, or
// returns the saved entries without network calls when probe is false.
func (s *Store) ProbeAll(ctx context.Context, probe bool) []Status {
	list := s.List()
	out := make([]Status, len(list))
	if !probe {
		for i, n := range list {
			out[i] = Status{Node: n, Capabilities: []string{}}
		}
		return out
	}
	var wg sync.WaitGroup
	for i, n := range list {
		wg.Add(1)
		go func(idx int, node Node) {
			defer wg.Done()
			out[idx] = Probe(ctx, s.client, node)
		}(i, n)
	}
	wg.Wait()
	return out
}

// Probe discovers whether node exposes AMDL (/api/v1/health + /api/v1/system)
// and/or the root wrapper protocol (/status).
func Probe(ctx context.Context, hc *http.Client, n Node) Status {
	if hc == nil {
		hc = &http.Client{Timeout: probeTimeout}
	}
	st := Status{Node: n, Capabilities: []string{}}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	var (
		wg       sync.WaitGroup
		amdlOK   bool
		amdlVer  string
		amdlErr  error
		wrapOK   bool
		wrapRegs []string
		wrapErr  error
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		amdlOK, amdlVer, amdlErr = probeAMDL(pctx, hc, n.URL)
	}()
	go func() {
		defer wg.Done()
		wrapOK, wrapRegs, wrapErr = probeWrapper(pctx, hc, n.URL)
	}()
	wg.Wait()

	if amdlOK {
		st.Online = true
		st.Capabilities = append(st.Capabilities, CapabilityAMDL)
		st.Version = amdlVer
	}
	if wrapOK {
		st.Online = true
		st.Capabilities = append(st.Capabilities, CapabilityWrapper)
		st.Regions = wrapRegs
	}
	slices.Sort(st.Capabilities)
	if !st.Online {
		switch {
		case amdlErr != nil:
			st.Error = amdlErr.Error()
		case wrapErr != nil:
			st.Error = wrapErr.Error()
		default:
			st.Error = "node did not answer AMDL or wrapper probes"
		}
	}
	return st
}

func probeAMDL(ctx context.Context, hc *http.Client, base string) (bool, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/health", nil)
	if err != nil {
		return false, "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusServiceUnavailable {
		return false, "", nil
	}
	// Read version best-effort.
	sysReq, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/system", nil)
	if err != nil {
		return true, "", nil
	}
	sysResp, err := hc.Do(sysReq)
	if err != nil {
		return true, "", nil
	}
	defer sysResp.Body.Close()
	if sysResp.StatusCode != http.StatusOK {
		return true, "", nil
	}
	var body struct {
		Version string `json:"version"`
	}
	if raw, err := io.ReadAll(io.LimitReader(sysResp.Body, 64<<10)); err == nil {
		_ = json.Unmarshal(raw, &body)
	}
	return true, body.Version, nil
}

func probeWrapper(ctx context.Context, hc *http.Client, base string) (bool, []string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/status", nil)
	if err != nil {
		return false, nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return false, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return false, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return false, nil, nil
	}
	var env struct {
		Code int `json:"code"`
		Data struct {
			Regions []string `json:"regions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Code != 0 {
		return false, nil, nil
	}
	return true, env.Data.Regions, nil
}
