package updater

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"amdl/internal/buildinfo"
)

const (
	// DefaultRepo is the GitHub repository whose releases desktop updates read.
	DefaultRepo = "AMDL-Web/apple-music-downloader"
	// DefaultGitHubAPI is the GitHub REST API root.
	DefaultGitHubAPI = "https://api.github.com"
	// DefaultGitHubBase is the GitHub web root used for release asset downloads.
	DefaultGitHubBase = "https://github.com"

	maxAPIResponseSize = 4 << 20
	maxErrorBodySize   = 4 << 10
	mygoProduct        = "mygo-updater"
	defaultStallWindow = 60 * time.Second
)

func releaseUserAgent() string {
	return buildinfo.UserAgent()
}

func mygoUserAgent() string {
	return buildinfo.UserAgent(mygoProduct)
}

var errGitHubRateLimit = errors.New("GitHub API rate limit exceeded")

// ReleaseURL returns the GitHub release page for version, the commit page for
// Main builds (never fabricating a fake /releases/tag/ link), or the
// repository's releases index when version is empty.
func ReleaseURL(repo, version string) string {
	if repo == "" {
		repo = DefaultRepo
	}
	if commit, ok := ParseMainVersion(version); ok {
		return CommitURL(repo, commit)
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

// RC builds can be published out of SemVer order. A publication timestamp
// selects a candidate, while commit ancestry determines eligibility.
func newerRelease(date time.Time, tag string, other time.Time, otherTag string) bool {
	if !date.Equal(other) {
		return date.After(other)
	}
	return CompareVersions(tag, otherTag) > 0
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

// A hundred releases with all desktop assets exceed the response limit.
// Keep the same search depth, but stop at the first compatible page.
func latestCompatibleRelease(ctx context.Context, hc *http.Client, api, repo string, compatible func(*githubRelease) bool) (*githubRelease, error) {
	const pageSize = 20
	for page := 1; page <= 100/pageSize; page++ {
		u := fmt.Sprintf("%s/repos/%s/releases?per_page=%d&page=%d", api, repo, pageSize, page)
		var list []githubRelease
		if err := getGitHubJSON(ctx, hc, u, &list); err != nil {
			return nil, err
		}
		var best *githubRelease
		for i := range list {
			r := &list[i]
			if r.Draft || r.TagName == "" || IsDevVersion(r.TagName) || !compatible(r) {
				continue
			}
			if best == nil || newerRelease(r.PublishedAt, r.TagName, best.PublishedAt, best.TagName) {
				best = r
			}
		}
		if best != nil || len(list) < pageSize {
			return best, nil
		}
	}
	return nil, nil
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

// selectDownloadAssetURL picks the best direct package download URL for
// goos/goarch from a GitHub Release's assets (preferring .deb on Linux, .dmg
// on macOS, and installer .exe on Windows, falling back to portable archives).
func selectDownloadAssetURL(assets []githubAsset, goos, goarch string) string {
	var primary, fallback string
	for _, a := range assets {
		raw := strings.TrimSpace(a.BrowserDownloadURL)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || requireHTTPSOrLoopback(u) != nil {
			continue
		}
		name := a.Name
		switch goos {
		case "linux":
			if strings.HasPrefix(name, "amdl-desktop_") && strings.HasSuffix(name, "_"+goarch+".deb") {
				primary = raw
			} else if strings.HasPrefix(name, "amdl-desktop-") && strings.HasSuffix(name, "-linux-"+goarch+".tar.gz") && fallback == "" {
				fallback = raw
			}
		case "darwin":
			if strings.HasPrefix(name, "amdl-desktop-") && strings.HasSuffix(name, "-"+goarch+".dmg") {
				primary = raw
			}
		case "windows":
			if strings.HasPrefix(name, "amdl-desktop-setup-") && strings.HasSuffix(name, "-"+goarch+".exe") {
				primary = raw
			} else if strings.HasPrefix(name, "amdl-desktop-") && strings.HasSuffix(name, "-windows-"+goarch+".tar.gz") && fallback == "" {
				fallback = raw
			}
		}
	}
	if primary != "" {
		return primary
	}
	return fallback
}

// FetchGitHubReleaseNotes fetches the markdown body and HTML URL for a tagged
// GitHub release (e.g. "2.7.0" -> tag "v2.7.0"). Used as a best-effort fallback
// when a signed update manifest has no embedded release notes.
func FetchGitHubReleaseNotes(ctx context.Context, hc *http.Client, apiBase, repo, version string) (body, htmlURL string, err error) {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if v == "" {
		return "", "", nil
	}
	if hc == nil {
		hc = &http.Client{Timeout: checkTimeout}
	}
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
	}
	if repo == "" {
		repo = DefaultRepo
	}
	apiBase = strings.TrimSuffix(apiBase, "/")
	rawURL := fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, repo, url.PathEscape("v"+v))
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return "", "", err
	}
	var r githubRelease
	if err := getGitHubJSON(ctx, hc, rawURL, &r); err != nil {
		return "", "", err
	}
	return r.Body, r.HTMLURL, nil
}

// CheckGitHubRelease checks GitHub Releases for a version newer than current
// that ships desktop assets for the running OS/architecture, without requiring
// an installed signing key or writable install directory. The returned Release
// has a nil Prepare function, so the UI offers opening the release page instead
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
	downloadBase := ""
	if apiBase == "" || strings.TrimSuffix(apiBase, "/") == DefaultGitHubAPI {
		downloadBase = DefaultGitHubBase
	}
	return checkGitHubReleaseForTarget(ctx, hc, apiBase, downloadBase, repo, current, releaseSelection{includeRC: prereleases}, goos, goarch)
}

// Existing RC subscriptions also receive stable releases. When choosing
// RC explicitly, probe its own latest build first, so a newer stable
// release cannot hide a downgrade. Keep the platform fallback to stable.
type releaseSelection struct {
	includeRC bool
	preferRC  bool
}

func checkGitHubReleaseForTarget(ctx context.Context, hc *http.Client, apiBase, downloadBase, repo, current string, selection releaseSelection, goos, goarch string) (*Release, error) {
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
	downloadBase = strings.TrimSuffix(downloadBase, "/")

	compatible := func(r *githubRelease) bool {
		if len(r.Assets) == 0 {
			return true
		}
		return hasDesktopAssetForTarget(r.Assets, goos, goarch)
	}

	var best *githubRelease
	if !selection.includeRC {
		u := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
		var r githubRelease
		if err := getGitHubJSON(ctx, hc, u, &r); err != nil {
			if errors.Is(err, errGitHubRateLimit) && downloadBase != "" {
				return checkGitHubReleaseFromWeb(ctx, hc, downloadBase, repo, current, releaseSelection{}, goos, goarch)
			}
			return nil, err
		}
		if !r.Draft && !r.Prerelease && r.TagName != "" && compatible(&r) {
			best = &r
		}
	} else {
		var err error
		best, err = latestCompatibleRelease(ctx, hc, apiBase, repo, func(r *githubRelease) bool {
			return (!selection.preferRC || isPrerelease(r.TagName)) && compatible(r)
		})
		if err != nil {
			if errors.Is(err, errGitHubRateLimit) && downloadBase != "" {
				return checkGitHubReleaseFromWeb(ctx, hc, downloadBase, repo, current, selection, goos, goarch)
			}
			return nil, err
		}
		if best == nil {
			latestURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
			var r githubRelease
			if err := getGitHubJSON(ctx, hc, latestURL, &r); err != nil {
				if errors.Is(err, errGitHubRateLimit) && downloadBase != "" {
					return checkGitHubReleaseFromWeb(ctx, hc, downloadBase, repo, current, releaseSelection{}, goos, goarch)
				}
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
	recordFeedVersion(ctx, ver)
	if !IsDevVersion(current) && CompareVersions(ver, current) <= 0 {
		return nil, nil
	}
	relURL := best.HTMLURL
	if relURL == "" {
		relURL = ReleaseURL(repo, ver)
	}
	return &Release{
		Version:     ver,
		Notes:       best.Body,
		Date:        best.PublishedAt,
		ReleaseURL:  relURL,
		DownloadURL: selectDownloadAssetURL(best.Assets, goos, goarch),
	}, nil
}

// checkGitHubReleaseFromWeb resolves releases through github.com web endpoints
// (releases.atom and /releases/latest redirects), which are not subject to the
// 60 req/hr unauthenticated api.github.com IP quota.
func checkGitHubReleaseFromWeb(ctx context.Context, hc *http.Client, downloadBase, repo, current string, selection releaseSelection, goos, goarch string) (*Release, error) {
	manifestName := manifestAssetName(goos, goarch)
	webClient := *hc
	webClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return requireHTTPSOrLoopback(req.URL)
	}
	noRedirectClient := *hc
	noRedirectClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}

	if selection.includeRC {
		atomURL := fmt.Sprintf("%s/%s/releases.atom", downloadBase, repo)
		entries, err := fetchReleasesAtom(ctx, &webClient, atomURL)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if selection.preferRC && !isPrerelease(entry.Tag) {
				continue
			}
			ver := strings.TrimPrefix(strings.TrimSpace(entry.Tag), "v")
			manifestURL := tagAssetURL(downloadBase, repo, entry.Tag, manifestName)
			exists, err := assetExists(ctx, &noRedirectClient, manifestURL)
			if err != nil {
				return nil, err
			}
			if !exists {
				continue
			}
			recordFeedVersion(ctx, ver)
			if !IsDevVersion(current) && CompareVersions(ver, current) <= 0 {
				return nil, nil
			}
			relURL := entry.Link
			if relURL == "" {
				relURL = ReleaseURL(repo, ver)
			}
			notes := enrichFromWebManifest(ctx, &webClient, manifestURL, ver)
			return &Release{
				Version:    ver,
				Notes:      notes,
				Date:       entry.Updated,
				ReleaseURL: relURL,
			}, nil
		}
	}

	latestTag, err := resolveLatestTagFromWeb(ctx, &noRedirectClient, downloadBase, repo)
	if err != nil || latestTag == "" || IsDevVersion(latestTag) {
		return nil, err
	}
	ver := strings.TrimPrefix(strings.TrimSpace(latestTag), "v")
	recordFeedVersion(ctx, ver)
	if !IsDevVersion(current) && CompareVersions(ver, current) <= 0 {
		return nil, nil
	}
	manifestURL := tagAssetURL(downloadBase, repo, latestTag, manifestName)
	exists, err := assetExists(ctx, &noRedirectClient, manifestURL)
	if err != nil || !exists {
		return nil, err
	}
	notes := enrichFromWebManifest(ctx, &webClient, manifestURL, ver)
	return &Release{
		Version:    ver,
		Notes:      notes,
		ReleaseURL: ReleaseURL(repo, ver),
	}, nil
}

// enrichFromWebManifest best-effort reads revision, commit, and structured
// notes from a GitHub Release's static update-<target>.json asset (served from
// github.com CDN without touching api.github.com).
func enrichFromWebManifest(ctx context.Context, hc *http.Client, manifestURL, expectedVersion string) string {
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
		Version  string `json:"version"`
		Commit   string `json:"commit"`
		Revision int    `json:"revision"`
		Notes    string `json:"notes"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxManifestSize)).Decode(&payload); err != nil {
		return ""
	}
	ver := strings.TrimPrefix(strings.TrimSpace(payload.Version), "v")
	if ver == "" {
		ver = expectedVersion
	}
	recordFeedMeta(ctx, ver, payload.Commit, payload.Revision)
	return payload.Notes
}

// githubUpdateSource implements mygo.UpdateSource so signed prerelease checks
// select the latest published GitHub Release that actually ships
// update-<goos>-<goarch>.json instead of failing with HTTP 404 when a newer RC
// omits the running architecture. Prerelease checks read github.com's public
// releases.atom feed first to avoid unauthenticated api.github.com IP rate
// limits (60 req/hr), falling back to the REST API only if the Atom feed is
// unavailable.
type githubUpdateSource struct {
	preferRC     bool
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

func (s *githubUpdateSource) releasesAtomURL() string {
	return fmt.Sprintf("%s/%s/releases.atom", s.downloadBase, s.repo)
}

func (s *githubUpdateSource) Manifest(ctx context.Context, prereleases bool) (io.ReadCloser, error) {
	rc, err := s.manifest(ctx, prereleases)
	if err != nil {
		return nil, err
	}
	return peekManifestVersion(ctx, rc)
}

func (s *githubUpdateSource) manifest(ctx context.Context, prereleases bool) (io.ReadCloser, error) {
	manifestName := manifestAssetName(s.goos, s.goarch)
	if !prereleases {
		return s.Open(ctx, s.latestManifestURL(manifestName))
	}

	entries, err := fetchReleasesAtom(ctx, s.apiClient, s.releasesAtomURL())
	if err == nil && len(entries) > 0 {
		for _, entry := range entries {
			if s.preferRC && !isPrerelease(entry.Tag) {
				continue
			}
			manifestURL := tagAssetURL(s.downloadBase, s.repo, entry.Tag, manifestName)
			rc, ok, openErr := s.open(ctx, manifestURL, true)
			if openErr != nil {
				return nil, openErr
			}
			if ok {
				return rc, nil
			}
		}
		return s.Open(ctx, s.latestManifestURL(manifestName))
	}
	if err != nil && !shouldFallbackFromAtom(err) {
		return nil, err
	}

	return s.manifestFromAPI(ctx, manifestName)
}

func (s *githubUpdateSource) manifestFromAPI(ctx context.Context, manifestName string) (io.ReadCloser, error) {
	best, err := latestCompatibleRelease(ctx, s.apiClient, s.apiBase, s.repo, func(r *githubRelease) bool {
		_, ok := findAssetURL(r.Assets, manifestName)
		return ok && (!s.preferRC || isPrerelease(r.TagName))
	})
	if err != nil {
		return nil, err
	}
	if best == nil {
		return s.Open(ctx, s.latestManifestURL(manifestName))
	}
	bestURL, _ := findAssetURL(best.Assets, manifestName)
	if bestURL == "" {
		bestURL = tagAssetURL(s.downloadBase, s.repo, best.TagName, manifestName)
	}
	return s.Open(ctx, bestURL)
}

func (s *githubUpdateSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	rc, _, err := s.open(ctx, rawURL, false)
	return rc, err
}

func (s *githubUpdateSource) open(ctx context.Context, rawURL string, allowNotFound bool) (io.ReadCloser, bool, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, false, err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return nil, false, err
	}
	reqCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, false, err
	}
	req.Header.Set("User-Agent", mygoUserAgent())
	resp, err := s.client.Do(req)
	if err != nil {
		cancel()
		return nil, false, err
	}
	if allowNotFound && resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		cancel()
		return nil, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, false, fmt.Errorf("GET %s: %s", rawURL, resp.Status)
	}
	return newStalledBody(resp.Body, cancel, s.stallTimeout), true, nil
}

func tagAssetURL(downloadBase, repo, tag, assetName string) string {
	return fmt.Sprintf("%s/%s/releases/download/%s/%s", downloadBase, repo, escapeTagPath(tag), url.PathEscape(assetName))
}

func escapeTagPath(tag string) string {
	parts := strings.Split(tag, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

type atomRelease struct {
	Tag     string
	Link    string
	Updated time.Time
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	ID      string     `xml:"id"`
	Updated string     `xml:"updated"`
	Links   []atomLink `xml:"link"`
}

type atomLink struct {
	Rel  string `xml:"rel,attr"`
	Href string `xml:"href,attr"`
}

type httpStatusError struct {
	statusCode int
	status     string
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("GitHub returned %s", e.status)
}

type atomDecodeError struct {
	err error
}

func (e *atomDecodeError) Error() string { return e.err.Error() }
func (e *atomDecodeError) Unwrap() error { return e.err }

func shouldFallbackFromAtom(err error) bool {
	var statusErr *httpStatusError
	var decodeErr *atomDecodeError
	return errors.As(err, &statusErr) || errors.As(err, &decodeErr)
}

func fetchReleasesAtom(ctx context.Context, hc *http.Client, rawURL string) ([]atomRelease, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/atom+xml, application/xml;q=0.9, */*;q=0.8")
	req.Header.Set("User-Agent", releaseUserAgent())
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{statusCode: resp.StatusCode, status: resp.Status}
	}
	entries, err := parseReleasesAtom(io.LimitReader(resp.Body, maxAPIResponseSize))
	if err != nil {
		return nil, &atomDecodeError{err: err}
	}
	return entries, nil
}

func parseReleasesAtom(r io.Reader) ([]atomRelease, error) {
	var feed atomFeed
	if err := xml.NewDecoder(r).Decode(&feed); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(feed.Entries))
	out := make([]atomRelease, 0, len(feed.Entries))
	for _, entry := range feed.Entries {
		tag, link := extractAtomTagAndLink(entry)
		if tag == "" || IsDevVersion(tag) {
			continue
		}
		if _, dup := seen[tag]; dup {
			continue
		}
		seen[tag] = struct{}{}
		var updated time.Time
		if ts := strings.TrimSpace(entry.Updated); ts != "" {
			if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
				updated = parsed
			}
		}
		out = append(out, atomRelease{
			Tag:     tag,
			Link:    link,
			Updated: updated,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return newerRelease(out[i].Updated, out[i].Tag, out[j].Updated, out[j].Tag)
	})
	return out, nil
}

func extractAtomTagAndLink(e atomEntry) (string, string) {
	var fallbackLink string
	for _, l := range e.Links {
		href := strings.TrimSpace(l.Href)
		if href == "" {
			continue
		}
		if l.Rel != "" && l.Rel != "alternate" {
			continue
		}
		if fallbackLink == "" {
			fallbackLink = href
		}
		if tag := extractTagFromReleaseURL(href); tag != "" {
			return tag, href
		}
	}
	if _, afterRepo, ok := strings.Cut(strings.TrimSpace(e.ID), ":Repository/"); ok {
		if _, tag, ok := strings.Cut(afterRepo, "/"); ok {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				return tag, fallbackLink
			}
		}
	}
	return "", fallbackLink
}

func extractTagFromReleaseURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	_, rest, ok := strings.Cut(u.EscapedPath(), "/releases/tag/")
	if !ok {
		return ""
	}
	rest = strings.Trim(rest, "/")
	if rest == "" {
		return ""
	}
	tag, err := url.PathUnescape(rest)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(tag)
}

func resolveLatestTagFromWeb(ctx context.Context, noRedirectClient *http.Client, downloadBase, repo string) (string, error) {
	rawURL := fmt.Sprintf("%s/%s/releases/latest", downloadBase, repo)
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", releaseUserAgent())
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return extractTagFromReleaseURL(resp.Header.Get("Location")), nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub returned %s", resp.Status)
	}
	return extractTagFromReleaseURL(resp.Request.URL.String()), nil
}

func assetExists(ctx context.Context, noRedirectClient *http.Client, rawURL string) (bool, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false, err
	}
	if err := requireHTTPSOrLoopback(u); err != nil {
		return false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", mygoUserAgent())
	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if resp.StatusCode == http.StatusOK || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
		return true, nil
	}
	return false, fmt.Errorf("HEAD %s: %s", rawURL, resp.Status)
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
	_, err := getGitHubJSONWithReset(ctx, hc, u, dst, time.Now)
	return err
}

func getGitHubJSONWithReset(ctx context.Context, hc *http.Client, u string, dst any, now func() time.Time) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return time.Time{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", releaseUserAgent())
	resp, err := hc.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return time.Time{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		apiErr := githubAPIError(resp)
		var resetAt time.Time
		if errors.Is(apiErr, errGitHubRateLimit) {
			if now == nil {
				now = time.Now
			}
			resetAt = parseGitHubRateLimitReset(resp, now())
		}
		return resetAt, apiErr
	}
	return time.Time{}, json.NewDecoder(io.LimitReader(resp.Body, maxAPIResponseSize)).Decode(dst)
}

func githubAPIError(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodySize))
	if isGitHubRateLimit(resp, body) {
		return fmt.Errorf("%w (%s)", errGitHubRateLimit, resp.Status)
	}
	return fmt.Errorf("GitHub returned %s", resp.Status)
}

func isGitHubRateLimit(resp *http.Response, body []byte) bool {
	if resp.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if resp.StatusCode != http.StatusForbidden {
		return false
	}
	if strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" {
		return true
	}
	if strings.TrimSpace(resp.Header.Get("Retry-After")) != "" {
		return true
	}
	return strings.Contains(strings.ToLower(string(body)), "rate limit")
}
