package updater

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRepo is the GitHub repository whose releases desktop updates read.
	DefaultRepo = "AMDL-Web/apple-music-downloader"
	// DefaultGitHubAPI is the GitHub REST API root.
	DefaultGitHubAPI = "https://api.github.com"

	maxAPIResponseSize = 4 << 20
	releaseUserAgent   = "amdl-desktop"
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

type githubRelease struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	Body        string    `json:"body"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
}

// CheckGitHubRelease checks GitHub Releases for a version newer than current
// without requiring an installed signing key or writable install directory.
// The returned Release has a nil Install function, so the UI offers opening
// the release page instead of installing in place.
func CheckGitHubRelease(ctx context.Context, hc *http.Client, apiBase, repo, current string, prereleases bool) (*Release, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	if apiBase == "" {
		apiBase = DefaultGitHubAPI
	}
	if repo == "" {
		repo = DefaultRepo
	}
	apiBase = strings.TrimSuffix(apiBase, "/")

	var best *githubRelease
	if !prereleases {
		u := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
		var r githubRelease
		if err := getGitHubJSON(ctx, hc, u, &r); err != nil {
			return nil, err
		}
		if !r.Draft && !r.Prerelease && r.TagName != "" {
			best = &r
		}
	} else {
		u := fmt.Sprintf("%s/repos/%s/releases?per_page=20", apiBase, repo)
		var list []githubRelease
		if err := getGitHubJSON(ctx, hc, u, &list); err != nil {
			return nil, err
		}
		for i := range list {
			r := &list[i]
			if r.Draft || r.TagName == "" || IsDevVersion(r.TagName) {
				continue
			}
			if best == nil || CompareVersions(r.TagName, best.TagName) > 0 {
				best = r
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
