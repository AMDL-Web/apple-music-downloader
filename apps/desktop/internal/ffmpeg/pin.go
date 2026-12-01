package ffmpeg

import (
	"net/url"
	"regexp"
	"strings"
)

const (
	// BuildsRepo is the repository publishing AMDL's minimal LGPL FFmpeg builds.
	BuildsRepo = "AMDL-Web/ffmpeg-builds"
	// LicenseName is the license of the managed FFmpeg builds.
	LicenseName = "LGPL-2.1-or-later"
)

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PlatformPin identifies one platform's verified minimal LGPL FFmpeg ZIP.
type PlatformPin struct {
	Asset  string
	URL    string
	SHA256 string
	Size   int64
}

// Valid reports whether p carries a complete asset name, URL, SHA-256, and size.
func (p PlatformPin) Valid() bool {
	return p.Asset != "" && p.URL != "" && hexSHA256.MatchString(p.SHA256) && p.Size > 0
}

// Pin describes one verified AMDL-Web/ffmpeg-builds release across desktop platforms.
type Pin struct {
	Repo      string
	Tag       string
	Version   string
	License   string
	Platforms map[string]PlatformPin
}

// PlatformKey formats goos and goarch as the release manifest key.
func PlatformKey(goos, goarch string) string {
	return goos + "-" + goarch
}

// Platform returns the verified PlatformPin for goos/goarch, if published and valid.
func (p Pin) Platform(goos, goarch string) (PlatformPin, bool) {
	if p.Tag == "" || p.Version == "" || len(p.Platforms) == 0 {
		return PlatformPin{}, false
	}
	plat, ok := p.Platforms[PlatformKey(goos, goarch)]
	if !ok || !plat.Valid() {
		return PlatformPin{}, false
	}
	return plat, true
}

// ReleaseURL returns the GitHub release page carrying the binaries and
// corresponding LGPL source archives.
func (p Pin) ReleaseURL() string {
	repo := p.Repo
	if repo == "" {
		repo = BuildsRepo
	}
	if strings.TrimSpace(p.Tag) == "" {
		return "https://github.com/" + repo + "/releases"
	}
	return "https://github.com/" + repo + "/releases/tag/" + url.PathEscape(p.Tag)
}

// BuiltinPin is the compiled-in verified minimal LGPL FFmpeg release.
// v1 trusts only this compiled-in pin (no unverified remote manifest).
var BuiltinPin = Pin{
	Repo:    BuildsRepo,
	Tag:     "ffmpeg-8.1.4-amdl.1",
	Version: "8.1.4",
	License: LicenseName,
	Platforms: map[string]PlatformPin{
		"darwin-arm64": {
			Asset:  "ffmpeg-8.1.4-darwin-arm64.zip",
			URL:    "https://github.com/AMDL-Web/ffmpeg-builds/releases/download/ffmpeg-8.1.4-amdl.1/ffmpeg-8.1.4-darwin-arm64.zip",
			SHA256: "27f98911261f73733f2bf3aa9eab454a144a0b265681836d465883fa3e34e2b7",
			Size:   2608337,
		},
		"darwin-amd64": {
			Asset:  "ffmpeg-8.1.4-darwin-amd64.zip",
			URL:    "https://github.com/AMDL-Web/ffmpeg-builds/releases/download/ffmpeg-8.1.4-amdl.1/ffmpeg-8.1.4-darwin-amd64.zip",
			SHA256: "139e25835d6da232bd5f05042df12aeb6b8793c5d42f6bb55e89ad1773fbbdc2",
			Size:   2874841,
		},
		"linux-amd64": {
			Asset:  "ffmpeg-8.1.4-linux-amd64.zip",
			URL:    "https://github.com/AMDL-Web/ffmpeg-builds/releases/download/ffmpeg-8.1.4-amdl.1/ffmpeg-8.1.4-linux-amd64.zip",
			SHA256: "e07101c1e926ec799886719b5766834552530ea3bb024125e38a92d5a6ba7f95",
			Size:   3371884,
		},
		"windows-amd64": {
			Asset:  "ffmpeg-8.1.4-windows-amd64.zip",
			URL:    "https://github.com/AMDL-Web/ffmpeg-builds/releases/download/ffmpeg-8.1.4-amdl.1/ffmpeg-8.1.4-windows-amd64.zip",
			SHA256: "fef8be23723c2bfc5d67075be0f517d188051b5e295a6992637621cc970f0809",
			Size:   3214073,
		},
	},
}
