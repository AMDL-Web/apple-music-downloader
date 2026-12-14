package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	// DefaultRepo is the GitHub repository whose releases desktop updates read.
	DefaultRepo = "AMDL-Web/apple-music-downloader"
	// DefaultGitHubAPI is the GitHub REST API root.
	DefaultGitHubAPI = "https://api.github.com"
	// DefaultGitHubBase is the GitHub web root used for release asset downloads.
	DefaultGitHubBase = "https://github.com"

	maxAPIResponseSize = 4 << 20
	releaseUserAgent   = "amdl-desktop"
	mygoUserAgent      = "mygo-updater"
	defaultStallWindow = 60 * time.Second
)

// ReleaseURL returns the GitHub release page for version, or the repository's
// releases index when version is empty.
func ReleaseURL(repo, version string) string {
	if repo == "" {
		repo = DefaultRepo
	}
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" {
		return "https://github.com/" + repo + "/releases"
	}
	return "https://github.com/" + repo + "/releases/tag/" + url.PathEscape("v"+v)
}

// DisplayVersion formats a version string with a leading "v" for semver
// builds and leaves development labels such as "dev" untouched.
func DisplayVersion(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v == "0.0.0" {
		return "dev"
	}
	if IsDevVersion(v) {
		return v
	}
	if strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}

// IsDevVersion reports whether v is a development build rather than a tagged
// release or prerelease (vX.Y.Z or vX.Y.Z-pre.1).
func IsDevVersion(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || v == "dev" || v == "0.0.0" || v == "v0.0.0" {
		return true
	}
	if strings.HasSuffix(v, "-dirty") {
		return true
	}
	v = strings.TrimPrefix(v, "v")
	v, _, _ = strings.Cut(v, "+")
	core, pre, hasPre := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return true
	}
	for _, p := range parts {
		if p == "" {
			return true
		}
		if _, err := strconv.Atoi(p); err != nil {
			return true
		}
	}
	if !hasPre {
		return false
	}
	// git describe suffixes look like "3-g601edd34".
	if count, rest, ok := strings.Cut(pre, "-g"); ok && rest != "" {
		if _, err := strconv.Atoi(count); err == nil {
			return true
		}
	}
	return false
}

// CompareVersions compares semantic versions a and b (with optional leading
// "v"): returns -1 when a < b, 0 when equal, and 1 when a > b.
func CompareVersions(a, b string) int {
	a = strings.TrimPrefix(strings.TrimSpace(a), "v")
	b = strings.TrimPrefix(strings.TrimSpace(b), "v")
	a, _, _ = strings.Cut(a, "+")
	b, _, _ = strings.Cut(b, "+")
	aCore, aPre, aHasPre := strings.Cut(a, "-")
	bCore, bPre, bHasPre := strings.Cut(b, "-")
	if c := compareDotParts(aCore, bCore); c != 0 {
		return c
	}
	switch {
	case !aHasPre && !bHasPre:
		return 0
	case !aHasPre:
		return 1
	case !bHasPre:
		return -1
	default:
		return compareDotParts(aPre, bPre)
	}
}

func compareDotParts(a, b string) int {
	ap := strings.Split(a, ".")
	bp := strings.Split(b, ".")
	n := max(len(ap), len(bp))
	for i := range n {
		var x, y string
		if i < len(ap) {
			x = ap[i]
		}
		if i < len(bp) {
			y = bp[i]
		}
		if x == y {
			continue
		}
		if x == "" {
			return -1
		}
		if y == "" {
			return 1
		}
		xi, xErr := strconv.Atoi(x)
		yi, yErr := strconv.Atoi(y)
		switch {
		case xErr == nil && yErr == nil:
			if xi < yi {
				return -1
			}
			return 1
		case xErr == nil:
			return -1
		case yErr == nil:
			return 1
		case x < y:
			return -1
		default:
			return 1
		}
	}
	return 0
}

type githubAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	HTMLURL     string        `json:"html_url"`
	Body        string        `json:"body"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt time.Time     `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

func manifestAssetName(goos, goarch string) string {
	return fmt.Sprintf("update-%s-%s.json", goos, goarch)
}

func findAssetURL(assets []githubAsset, name string) (string, bool) {
	for _, a := range assets {
		if a.Name == name {
			return strings.TrimSpace(a.BrowserDownloadURL), true
		}
	}
	return "", false
}

// hasDesktopAssetForTarget reports whether assets contain a desktop installer,
// portable archive, or signed update manifest for goos/goarch.
func hasDesktopAssetForTarget(assets []githubAsset, goos, goarch string) bool {
	manifest := manifestAssetName(goos, goarch)
	for _, a := range assets {
		name := a.Name
		if name == manifest {
			return true
		}
		switch goos {
		case "darwin":
			if strings.HasPrefix(name, "amdl-desktop-") && strings.HasSuffix(name, "-"+goarch+".dmg") {
				return true
			}
		case "windows":
			if (strings.HasPrefix(name, "amdl-desktop-setup-") && strings.HasSuffix(name, "-"+goarch+".exe")) ||
				(strings.HasPrefix(name, "amdl-desktop-") && strings.HasSuffix(name, "-windows-"+goarch+".tar.gz")) {
				return true
			}
		case "linux":
			if (strings.HasPrefix(name, "amdl-desktop_") && strings.HasSuffix(name, "_"+goarch+".deb")) ||
				(strings.HasPrefix(name, "amdl-desktop-") && strings.HasSuffix(name, "-linux-"+goarch+".tar.gz")) {
				return true
			}
		}
	}
	return false
}

// CheckGitHubRelease checks GitHub Releases for a version newer than current
// that ships desktop assets for the running OS/architecture, without requiring
// an installed signing key or writable install directory. The returned Release
// has a nil Install function, so the UI offers opening the release page instead
// of installing in place.
func CheckGitHubRelease(ctx context.Context, hc *http.Client, apiBase, repo, current string, prereleases bool) (*Release, error) {
	return CheckGitHubReleaseForTarget(ctx, hc, apiBase, repo, current, prereleases, runtime.GOOS, runtime.GOARCH)
}

// CheckGitHubReleaseForTarget checks GitHub Releases for a version newer than
// current that ships desktop assets for goos/goarch. When a release payload
// includes assets (as real GitHub API responses do), releases missing assets
// for goos/goarch (for example narrowed RC builds) are skipped so they neither
// produce broken upgrade prompts nor mask newer compatible stable releases.
func CheckGitHubReleaseForTarget(ctx context.Context, hc *http.Client, apiBase, repo, current string, prereleases bool, goos, goarch string) (*Release, error) {
	if hc == nil {
		hc = &http.Client{Timeout: checkTimeout}
	}
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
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
	apiBase = strings.TrimSuffix(apiBase, "/")

	compatible := func(r *githubRelease) bool {
		if len(r.Assets) == 0 {
			return true
		}
		return hasDesktopAssetForTarget(r.Assets, goos, goarch)
	}

	var best *githubRelease
	if !prereleases {
		u := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
		var r githubRelease
		if err := getGitHubJSON(ctx, hc, u, &r); err != nil {
			return nil, err
		}
		if !r.Draft && !r.Prerelease && r.TagName != "" && compatible(&r) {
			best = &r
		}
	} else {
		u := fmt.Sprintf("%s/repos/%s/releases?per_page=100", apiBase, repo)
		var list []githubRelease
		if err := getGitHubJSON(ctx, hc, u, &list); err != nil {
			return nil, err
		}
		for i := range list {
			r := &list[i]
			if r.Draft || r.TagName == "" || IsDevVersion(r.TagName) || !compatible(r) {
				continue
			}
			if best == nil || CompareVersions(r.TagName, best.TagName) > 0 {
				best = r
			}
		}
		if best == nil {
			latestURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
			var r githubRelease
			if err := getGitHubJSON(ctx, hc, latestURL, &r); err != nil {
				return nil, err
			}
			if !r.Draft && !r.Prerelease && r.TagName != "" && compatible(&r) {
				best = &r
			}
		}
	}
	if best == nil {
		return nil, nil
	}
	ver := strings.TrimPrefix(strings.TrimSpace(best.TagName), "v")
	if !IsDevVersion(current) && CompareVersions(ver, current) <= 0 {
		return nil, nil
	}
	relURL := best.HTMLURL
	if relURL == "" {
		relURL = ReleaseURL(repo, ver)
	}
	return &Release{
		Version:    ver,
		Notes:      best.Body,
		Date:       best.PublishedAt,
		ReleaseURL: relURL,
	}, nil
}

// githubUpdateSource implements mygo.UpdateSource so signed prerelease checks
// select the highest-version GitHub Release that actually ships
// update-<goos>-<goarch>.json instead of failing with HTTP 404 when a newer RC
// omits the running architecture.
type githubUpdateSource struct {
	client       *http.Client
	apiClient    *http.Client
	apiBase      string
	downloadBase string
	repo         string
	goos         string
	goarch       string
	stallTimeout time.Duration
}

func newGitHubUpdateSource(apiBase, downloadBase, repo, goos, goarch string, transport http.RoundTripper) *githubUpdateSource {
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
	}
	if downloadBase == "" {
		downloadBase = DefaultGitHubBase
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
	if transport == nil {
		transport = newUpdateTransport()
	}
	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return requireHTTPSOrLoopback(req.URL)
	}
	return &githubUpdateSource{
		client:       &http.Client{Transport: transport, CheckRedirect: checkRedirect},
		apiClient:    &http.Client{Transport: transport, Timeout: checkTimeout, CheckRedirect: checkRedirect},
		apiBase:      strings.TrimSuffix(apiBase, "/"),
		downloadBase: strings.TrimSuffix(downloadBase, "/"),
		repo:         repo,
		goos:         goos,
		goarch:       goarch,
		stallTimeout: defaultStallWindow,
	}
}

func (s *githubUpdateSource) latestManifestURL(manifestName string) string {
	return fmt.Sprintf("%s/%s/releases/latest/download/%s", s.downloadBase, s.repo, url.PathEscape(manifestName))
}

func (s *githubUpdateSource) Manifest(ctx context.Context, prereleases bool) (io.ReadCloser, error) {
	manifestName := manifestAssetName(s.goos, s.goarch)
	if !prereleases {
		return s.Open(ctx, s.latestManifestURL(manifestName))
	}

	u := fmt.Sprintf("%s/repos/%s/releases?per_page=100", s.apiBase, s.repo)
	var list []githubRelease
	if err := getGitHubJSON(ctx, s.apiClient, u, &list); err != nil {
		return nil, err
	}

	var (
		best    *githubRelease
		bestURL string
	)
	for i := range list {
		r := &list[i]
		if r.Draft || r.TagName == "" || IsDevVersion(r.TagName) {
			continue
		}
		assetURL, ok := findAssetURL(r.Assets, manifestName)
		if !ok {
			continue
		}
		if best == nil || CompareVersions(r.TagName, best.TagName) > 0 {
			best = r
			if assetURL != "" {
				bestURL = assetURL
			} else {
				bestURL = fmt.Sprintf("%s/%s/releases/download/%s/%s",
					s.downloadBase, s.repo, url.PathEscape(r.TagName), url.PathEscape(manifestName))
			}
		}
	}
	if best == nil {
		return s.Open(ctx, s.latestManifestURL(manifestName))
	}
	return s.Open(ctx, bestURL)
}

func (s *githubUpdateSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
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
	req.Header.Set("User-Agent", mygoUserAgent)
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

func requireHTTPSOrLoopback(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && isLoopbackHost(u.Hostname()) {
		return nil
	}
	return fmt.Errorf("refusing to download %s: updates need HTTPS", u.String())
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type stalledBody struct {
	rc       io.ReadCloser
	cancel   context.CancelFunc
	timeout  time.Duration
	timedOut atomic.Bool
	timer    *time.Timer
}

func newStalledBody(rc io.ReadCloser, cancel context.CancelFunc, timeout time.Duration) *stalledBody {
	sb := &stalledBody{rc: rc, cancel: cancel, timeout: timeout}
	if timeout > 0 {
		sb.timer = time.AfterFunc(timeout, func() {
			sb.timedOut.Store(true)
			cancel()
		})
	}
	return sb
}

func (b *stalledBody) Read(p []byte) (int, error) {
	if b.timer != nil {
		b.timer.Reset(b.timeout)
	}
	n, err := b.rc.Read(p)
	if err != nil && b.timedOut.Load() {
		return n, fmt.Errorf("download stalled after %v", b.timeout)
	}
	return n, err
}

func (b *stalledBody) Close() error {
	if b.timer != nil {
		b.timer.Stop()
	}
	err := b.rc.Close()
	b.cancel()
	return err
}

func getGitHubJSON(ctx context.Context, hc *http.Client, u string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", releaseUserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub returned %s", resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxAPIResponseSize)).Decode(dst)
}
