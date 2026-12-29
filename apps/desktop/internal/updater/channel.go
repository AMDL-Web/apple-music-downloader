package updater

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/apps/desktop/internal/mode"
)

// Channel names a desktop update channel.
type Channel string

const (
	ChannelStable Channel = mode.UpdateChannelStable
	ChannelRC     Channel = mode.UpdateChannelRC
	ChannelMain   Channel = mode.UpdateChannelMain

	// DefaultMainFeedBase is the base URL serving signed Main desktop manifests.
	DefaultMainFeedBase = "https://amdl.dev/updates/desktop/main"

	mainCheckInterval   = 15 * time.Minute
	rcCheckInterval     = 30 * time.Minute
	stableCheckInterval = 120 * time.Minute

	maxManifestSize = 1 << 20
)

// SupportsMainTarget reports whether goos/goarch ships signed Main desktop
// update manifests and archives.
func SupportsMainTarget(goos, goarch string) bool {
	return mode.SupportsMainUpdateChannel(goos, goarch)
}

// NormalizeChannelForTarget normalizes ch for goos/goarch, defaulting unknown
// values to ChannelStable and clamping ChannelMain on unsupported targets.
func NormalizeChannelForTarget(ch Channel, goos, goarch string) Channel {
	return Channel(mode.NormalizeUpdateChannelForTarget(string(ch), goos, goarch))
}

// CheckIntervalForChannel returns the default automatic background check
// interval for ch (Main 15m, RC 30m, Stable 120m).
func CheckIntervalForChannel(ch Channel) time.Duration {
	switch ch {
	case ChannelMain:
		return mainCheckInterval
	case ChannelRC:
		return rcCheckInterval
	default:
		return stableCheckInterval
	}
}

func channelRank(ch Channel) int {
	switch ch {
	case ChannelMain:
		return 2
	case ChannelRC:
		return 1
	default:
		return 0
	}
}

// ParseMainVersion parses a signed Main desktop build version such as
// "2.8.2-main.763.g4da745a4" or "2.8.2-rc.1.main.766.g560fe9bf" and returns
// its lowercase git commit hash.
func ParseMainVersion(v string) (string, bool) {
	commit, _, ok := ParseMainVersionRev(v)
	return commit, ok
}

// ParseMainVersionRev parses a signed Main desktop build version and returns
// its lowercase git commit hash and monotonic first-parent main revision.
func ParseMainVersionRev(v string) (commit string, rev int, ok bool) {
	if IsDevVersion(v) {
		return "", 0, false
	}
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "+")
	_, pre, hasPre := strings.Cut(v, "-")
	if !hasPre || pre == "" {
		return "", 0, false
	}
	parts := strings.Split(pre, ".")
	if len(parts) < 3 {
		return "", 0, false
	}
	n := len(parts)
	if parts[n-3] != "main" || !isASCIIUnsigned(parts[n-2]) {
		return "", 0, false
	}
	seq, err := strconv.Atoi(parts[n-2])
	if err != nil || seq <= 0 {
		return "", 0, false
	}
	last := parts[n-1]
	if !strings.HasPrefix(last, "g") {
		return "", 0, false
	}
	hex := last[1:]
	if len(hex) < 7 || len(hex) > 40 || !isASCIIHex(hex) {
		return "", 0, false
	}
	return strings.ToLower(hex), seq, true
}

// IsMainVersion reports whether v is a signed Main channel build version.
func IsMainVersion(v string) bool {
	_, ok := ParseMainVersion(v)
	return ok
}

// ShortMainCommit formats a commit hash for concise display (up to 8 chars).
func ShortMainCommit(commit string) string {
	c := strings.ToLower(strings.TrimSpace(commit))
	if len(c) > 8 {
		return c[:8]
	}
	return c
}

// DisplayLabel formats a version for user-facing labels: Main builds render as
// "Main · <shortSHA>", tagged releases as "vX.Y.Z", and dev builds as-is.
func DisplayLabel(v string) string {
	if commit, ok := ParseMainVersion(v); ok {
		return "Main · " + ShortMainCommit(commit)
	}
	return DisplayVersion(v)
}

// VersionChannel returns the channel a running or candidate build belongs to,
// or "" for development/untagged builds.
func VersionChannel(v string) Channel {
	if IsDevVersion(v) {
		return ""
	}
	if IsMainVersion(v) {
		return ChannelMain
	}
	if isPrerelease(v) {
		return ChannelRC
	}
	return ChannelStable
}

// CommitURL returns the GitHub commit page for commit in repo.
func CommitURL(repo, commit string) string {
	if repo == "" {
		repo = DefaultRepo
	}
	c := strings.TrimSpace(commit)
	if c == "" {
		return ""
	}
	return "https://github.com/" + repo + "/commit/" + url.PathEscape(c)
}

// MainManifestURL returns the signed Main manifest URL for goos/goarch.
func MainManifestURL(feedBase, goos, goarch string) string {
	if feedBase == "" {
		feedBase = DefaultMainFeedBase
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	return strings.TrimSuffix(feedBase, "/") + "/" + manifestAssetName(goos, goarch)
}

func isASCIIUnsigned(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIHex(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

type feedVersionKey struct{}

type feedVersionSlot struct {
	mu       sync.Mutex
	version  string
	commit   string
	revision int
}

func (s *feedVersionSlot) set(v string) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return
	}
	s.mu.Lock()
	s.version = v
	s.mu.Unlock()
}

func (s *feedVersionSlot) setMeta(v, commit string, rev int) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	c := strings.ToLower(strings.TrimSpace(commit))
	s.mu.Lock()
	if v != "" {
		s.version = v
	}
	if len(c) >= 7 && len(c) <= 40 && isASCIIHex(c) {
		s.commit = c
	}
	if rev > 0 {
		s.revision = rev
	}
	s.mu.Unlock()
}

func (s *feedVersionSlot) get() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

func (s *feedVersionSlot) meta() (version, commit string, rev int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version, s.commit, s.revision
}

func withFeedVersionSlot(ctx context.Context, slot *feedVersionSlot) context.Context {
	return context.WithValue(ctx, feedVersionKey{}, slot)
}

func recordFeedVersion(ctx context.Context, version string) {
	if slot, ok := ctx.Value(feedVersionKey{}).(*feedVersionSlot); ok && slot != nil {
		slot.set(version)
	}
}

func recordFeedMeta(ctx context.Context, version, commit string, rev int) {
	if slot, ok := ctx.Value(feedVersionKey{}).(*feedVersionSlot); ok && slot != nil {
		slot.setMeta(version, commit, rev)
	}
}

func readFeedMeta(ctx context.Context) (version, commit string, rev int) {
	if slot, ok := ctx.Value(feedVersionKey{}).(*feedVersionSlot); ok && slot != nil {
		return slot.meta()
	}
	return "", "", 0
}

// peekManifestVersion buffers a manifest response (<= 1 MiB) so we can record
// its version, commit, and revision in ctx's feedVersionSlot before handing
// the exact bytes to mygo.
func peekManifestVersion(ctx context.Context, rc io.ReadCloser) (io.ReadCloser, error) {
	if rc == nil {
		return nil, nil
	}
	buf, err := io.ReadAll(io.LimitReader(rc, maxManifestSize+1))
	closeErr := rc.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	var head struct {
		Version  string `json:"version"`
		Commit   string `json:"commit"`
		Revision int    `json:"revision"`
	}
	if json.Unmarshal(buf, &head) == nil && (head.Version != "" || head.Commit != "" || head.Revision > 0) {
		recordFeedMeta(ctx, head.Version, head.Commit, head.Revision)
	}
	return io.NopCloser(bytes.NewReader(buf)), nil
}

// mainUpdateSource implements mygo.UpdateSource for the independent Main feed
// at https://amdl.dev/updates/desktop/main/update-<goos>-<goarch>.json.
type mainUpdateSource struct {
	client       *http.Client
	feedBase     string
	goos         string
	goarch       string
	stallTimeout time.Duration
}

func newMainUpdateSource(feedBase, goos, goarch string, transport http.RoundTripper) *mainUpdateSource {
	if feedBase == "" {
		feedBase = DefaultMainFeedBase
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	if transport == nil {
		transport = newUpdateTransport()
	}
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return requireHTTPSOrLoopback(req.URL)
	}
	return &mainUpdateSource{
		client:       &http.Client{Transport: transport, CheckRedirect: checkRedirect},
		feedBase:     strings.TrimSuffix(feedBase, "/"),
		goos:         goos,
		goarch:       goarch,
		stallTimeout: defaultStallWindow,
	}
}

func (s *mainUpdateSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	rc, err := s.open(ctx, MainManifestURL(s.feedBase, s.goos, s.goarch))
	if err != nil {
		return nil, err
	}
	return peekManifestVersion(ctx, rc)
}

func (s *mainUpdateSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	return s.open(ctx, rawURL)
}

func (s *mainUpdateSource) open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", mygoUserAgent())
	resp, err := s.client.Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	return newStalledBody(resp.Body, cancel, s.stallTimeout), nil
}

type mainManifestPayload struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Revision int    `json:"revision"`
	Notes    string `json:"notes"`
	Date     string `json:"date"`
	URL      string `json:"url"`
	Size     int64  `json:"size"`
}

// CheckMainManifestForTarget reads the signed Main manifest for a read-only
// installation (such as a Linux .deb package on linux/amd64) so users see the
// actual downloadable package URL and commit link without querying GitHub for
// synthetic Main versions.
func CheckMainManifestForTarget(ctx context.Context, hc *http.Client, feedBase, apiBase, repo, current, goos, goarch string) (*Release, error) {
	if hc == nil {
		hc = &http.Client{Timeout: checkTimeout}
	}
	if feedBase == "" {
		feedBase = DefaultMainFeedBase
	}
	if repo == "" {
		repo = DefaultRepo
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	manifestURL := MainManifestURL(feedBase, goos, goarch)
	u, err := url.Parse(manifestURL)
	if err != nil {
		return nil, err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", mygoUserAgent())
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", manifestURL, resp.Status)
	}

	var m mainManifestPayload
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestSize)).Decode(&m); err != nil {
		return nil, err
	}
	ver := strings.TrimPrefix(strings.TrimSpace(m.Version), "v")
	dlURL := strings.TrimSpace(m.URL)
	if ver == "" || dlURL == "" {
		return nil, errors.New("incomplete manifest")
	}
	parsedDL, err := url.Parse(dlURL)
	if err != nil {
		return nil, err
	}
	if err := requireHTTPSOrLoopback(parsedDL); err != nil {
		return nil, err
	}

	recordFeedMeta(ctx, ver, m.Commit, m.Revision)
	if !IsDevVersion(current) && CompareVersions(ver, current) <= 0 {
		return nil, nil
	}

	dt, _ := time.Parse(time.RFC3339, strings.TrimSpace(m.Date))
	notes := m.Notes
	if commit, ok := ParseMainVersion(ver); ok {
		return &Release{
			Version:     ver,
			Notes:       notes,
			Date:        dt,
			CommitURL:   CommitURL(repo, commit),
			DownloadURL: dlURL,
		}, nil
	}

	// Main feed reused an official Stable or RC release package: enrich notes
	// and real GitHub Release URL just like regular GitHub checks.
	relURL := ReleaseURL(repo, ver)
	if strings.TrimSpace(notes) == "" && apiBase != "" {
		notesCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		body, htmlURL, ferr := FetchGitHubReleaseNotes(notesCtx, hc, apiBase, repo, ver)
		cancel()
		if ferr == nil {
			if strings.TrimSpace(body) != "" {
				notes = body
			}
			if htmlURL != "" {
				relURL = htmlURL
			}
		}
	}
	return &Release{
		Version:     ver,
		Notes:       notes,
		Date:        dt,
		ReleaseURL:  relURL,
		DownloadURL: dlURL,
	}, nil
}
