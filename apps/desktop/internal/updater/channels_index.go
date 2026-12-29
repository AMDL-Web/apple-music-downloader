package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DefaultChannelsIndexURL is the unified edge-cached desktop update channels
// index hosted on amdl.dev, covering Stable, RC, and Main across all desktop
// targets without runtime api.github.com calls.
const DefaultChannelsIndexURL = "https://amdl.dev/updates/desktop/channels.json"

const channelsIndexSoftTTL = 30 * time.Second

type channelsIndex struct {
	Schema      int                             `json:"schema"`
	GeneratedAt string                          `json:"generatedAt"`
	Repo        string                          `json:"repo"`
	Targets     map[string]targetChannelEntries `json:"targets"`
	Revisions   map[string]revisionRecord       `json:"revisions"`
}

type targetChannelEntries struct {
	Stable *channelFeedEntry `json:"stable,omitempty"`
	RC     *channelFeedEntry `json:"rc,omitempty"`
	Main   *channelFeedEntry `json:"main,omitempty"`
}

type channelFeedEntry struct {
	Version     string `json:"version"`
	Tag         string `json:"tag"`
	Commit      string `json:"commit,omitempty"`
	Revision    int    `json:"revision,omitempty"`
	Linear      bool   `json:"linear"`
	Date        string `json:"date,omitempty"`
	ReleaseURL  string `json:"releaseURL,omitempty"`
	CommitURL   string `json:"commitURL,omitempty"`
	ManifestURL string `json:"manifestURL,omitempty"`
	DownloadURL string `json:"downloadURL,omitempty"`
}

type revisionRecord struct {
	Commit   string `json:"commit,omitempty"`
	Revision int    `json:"revision,omitempty"`
	Linear   bool   `json:"linear"`
}

type channelsFetchCall struct {
	done chan struct{}
	idx  *channelsIndex
	err  error
}

// channelsIndexClient fetches and caches desktop/channels.json with ETag
// revalidation and singleflight coalescing so concurrent channel probes share
// one lightweight HTTP request.
type channelsIndexClient struct {
	client *http.Client
	url    string
	now    func() time.Time

	mu        sync.Mutex
	cached    *channelsIndex
	etag      string
	fetchedAt time.Time
	inflight  *channelsFetchCall
}

func newChannelsIndexClient(hc *http.Client, indexURL string, now func() time.Time) *channelsIndexClient {
	if hc == nil {
		hc = &http.Client{Timeout: checkTimeout}
	}
	if now == nil {
		now = time.Now
	}
	return &channelsIndexClient{
		client: hc,
		url:    strings.TrimSpace(indexURL),
		now:    now,
	}
}

func (c *channelsIndexClient) Get(ctx context.Context, forceRevalidate bool) (*channelsIndex, error) {
	if c == nil || c.url == "" {
		return nil, errors.New("channels index disabled")
	}
	u, err := url.Parse(c.url)
	if err != nil {
		return nil, err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return nil, err
	}

	c.mu.Lock()
	if !forceRevalidate && c.cached != nil && c.now().Sub(c.fetchedAt) < channelsIndexSoftTTL {
		idx := c.cached
		c.mu.Unlock()
		return idx, nil
	}
	if call := c.inflight; call != nil {
		c.mu.Unlock()
		select {
		case <-call.done:
			return call.idx, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	etag := c.etag
	haveCached := c.cached != nil
	call := &channelsFetchCall{done: make(chan struct{})}
	c.inflight = call
	c.mu.Unlock()

	// Run the network fetch on a bounded independent context so one cancelled
	// caller does not abort a coalesced request for sibling probes.
	fetchCtx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	go func() {
		defer cancel()
		idx, nextETag, notModified, fetchErr := c.fetchOnce(fetchCtx, etag)
		c.mu.Lock()
		if fetchErr == nil {
			if notModified && c.cached != nil {
				idx = c.cached
				c.fetchedAt = c.now()
			} else if idx != nil {
				c.cached = idx
				c.etag = nextETag
				c.fetchedAt = c.now()
			} else if haveCached {
				fetchErr = errors.New("empty channels index")
			}
		}
		call.idx = idx
		call.err = fetchErr
		c.inflight = nil
		close(call.done)
		c.mu.Unlock()
	}()

	select {
	case <-call.done:
		return call.idx, call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *channelsIndexClient) fetchOnce(ctx context.Context, etag string) (*channelsIndex, string, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, "", false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", mygoUserAgent())
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, "", false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return nil, etag, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", false, fmt.Errorf("GET %s: %s", c.url, resp.Status)
	}
	var idx channelsIndex
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestSize)).Decode(&idx); err != nil {
		return nil, "", false, err
	}
	if idx.Schema != 1 || idx.Targets == nil {
		return nil, "", false, errors.New("invalid channels index schema")
	}
	return &idx, strings.TrimSpace(resp.Header.Get("ETag")), false, nil
}

func selectChannelEntry(idx *channelsIndex, goos, goarch string, ch Channel, preferRC bool) *channelFeedEntry {
	if idx == nil || idx.Targets == nil {
		return nil
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	target, ok := idx.Targets[goos+"-"+goarch]
	if !ok {
		return nil
	}
	switch ch {
	case ChannelMain:
		return target.Main
	case ChannelRC:
		if preferRC {
			if target.RC != nil {
				return target.RC
			}
			return target.Stable
		}
		if target.RC == nil {
			return target.Stable
		}
		if target.Stable == nil {
			return target.RC
		}
		if entryNewer(target.RC, target.Stable) {
			return target.RC
		}
		return target.Stable
	default:
		return target.Stable
	}
}

func entryNewer(a, b *channelFeedEntry) bool {
	if a == nil {
		return false
	}
	if b == nil {
		return true
	}
	if a.Linear && a.Revision > 0 && b.Linear && b.Revision > 0 && a.Revision != b.Revision {
		return a.Revision > b.Revision
	}
	ta, errA := time.Parse(time.RFC3339, strings.TrimSpace(a.Date))
	tb, errB := time.Parse(time.RFC3339, strings.TrimSpace(b.Date))
	if errA == nil && errB == nil && !ta.Equal(tb) {
		return ta.After(tb)
	}
	return CompareVersions(a.Version, b.Version) > 0
}

// isTrustedChannelURL verifies that a URL advertised by channels.json stays on
// either the configured GitHub release/commit root for repo or the configured
// Main feed origin (or loopback in tests).
func isTrustedChannelURL(rawURL, mainFeedBase, githubBase, repo string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || requireHTTPSOrLoopback(u) != nil {
		return false
	}
	if u.User != nil || strings.Contains(u.Path, "..") {
		return false
	}
	if isLoopbackHost(u.Hostname()) {
		return true
	}
	if mainFeedBase != "" {
		if base, err := url.Parse(mainFeedBase); err == nil && strings.EqualFold(u.Host, base.Host) && u.Scheme == base.Scheme {
			return strings.HasPrefix(u.Path, "/updates/desktop/")
		}
	}
	if githubBase != "" && repo != "" {
		if base, err := url.Parse(githubBase); err == nil && strings.EqualFold(u.Host, base.Host) && u.Scheme == base.Scheme {
			prefix := "/" + strings.Trim(repo, "/") + "/"
			return strings.HasPrefix(u.Path, prefix)
		}
	}
	return false
}

// directManifestSource serves one explicitly validated manifest URL (chosen
// from channels.json) to mygo.Updater while reusing the trusted HTTPS opener
// for both the manifest and its signed archive/delta downloads.
type directManifestSource struct {
	manifestURL string
	open        func(ctx context.Context, rawURL string) (io.ReadCloser, error)
}

func (s *directManifestSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	rc, err := s.open(ctx, s.manifestURL)
	if err != nil {
		return nil, err
	}
	return peekManifestVersion(ctx, rc)
}

func (s *directManifestSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	return s.open(ctx, rawURL)
}

// fetchManifestNotes best-effort reads structured release notes from a trusted
// update-<target>.json manifest for read-only installs (such as .deb) without
// querying api.github.com.
func fetchManifestNotes(ctx context.Context, hc *http.Client, manifestURL string) string {
	if hc == nil || strings.TrimSpace(manifestURL) == "" {
		return ""
	}
	u, err := url.Parse(manifestURL)
	if err != nil || requireHTTPSOrLoopback(u) != nil {
		return ""
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", mygoUserAgent())
	resp, err := hc.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var payload struct {
		Notes string `json:"notes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestSize)).Decode(&payload); err != nil {
		return ""
	}
	return payload.Notes
}
