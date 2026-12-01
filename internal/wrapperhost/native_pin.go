package wrapperhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// NativeLiteRepo builds and publishes the self-contained native-lite runtimes
// for darwin/arm64, linux/amd64, and windows/amd64.
const NativeLiteRepo = "AMDL-Web/native-lite"

// NativeLiteRunner is Installed.Runner when amdl supervises native-lite-server
// processes directly without QEMU or an external wrapper-manager binary.
const NativeLiteRunner = "native-lite"

// nativeLiteDir is the built-in native-lite hub's account state directory
// under Home.Dir: instances.json and instances/<id>/. Like data.img it holds
// the signed-in accounts, so only a purge removes it.
const nativeLiteDir = "native-lite"

// qemuBackupImageName is the preserved copy of data.img left behind when a
// QEMU install migrates to native-lite, allowing rollback with --qemu.
const qemuBackupImageName = "data-qemu-backup.img"

// NativeProtocolVersion is the native-lite CLI protocol version spoken by this
// amdl build (via github.com/AMDL-Web/amcore-go/wrapperhost NativeHub).
const NativeProtocolVersion = 2

// NativeManifestURL serves the current protocol-v2 native-lite runtime pin as
// JSON, kept on the wrapper-pins branch beside wrapper-manager-guest.json.
const NativeManifestURL = "https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/wrapper-pins/native-lite-runtime-v2.json"

// NativePlatformPin identifies one platform's self-contained native-runtime zip.
type NativePlatformPin struct {
	Asset  string `json:"asset"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// AssetInfo converts p into a Download Asset.
func (p NativePlatformPin) AssetInfo() Asset {
	return Asset{URL: p.URL, SHA256: p.SHA256, Size: p.Size}
}

func (p NativePlatformPin) valid() error {
	if p.Asset == "" || p.URL == "" || !hexSHA.MatchString(p.SHA256) || p.Size <= 0 {
		return fmt.Errorf("the native-lite asset pin for %q is incomplete", p.Asset)
	}
	return nil
}

// NativePin pins one AMDL-Web/native-lite release across its supported platforms.
type NativePin struct {
	ProtocolVersion int                          `json:"protocol_version"`
	Repo            string                       `json:"repo,omitempty"`
	Tag             string                       `json:"tag"`
	Commit          string                       `json:"commit"`
	BuiltAt         string                       `json:"built_at,omitempty"`
	Platforms       map[string]NativePlatformPin `json:"platforms"`
}

// BuiltinNative is the fallback protocol-v2 native-lite pin compiled into this
// amdl build. CurrentNativePin prefers NativeManifestURL when it answers with a
// valid protocol-v2 pin.
var BuiltinNative = NativePin{
	ProtocolVersion: NativeProtocolVersion,
	Repo:            NativeLiteRepo,
	Tag:             "runtime-fcae52cfc1dd",
	Commit:          "fcae52cfc1dd0d9b71021f050cd5ee5c48701324",
	BuiltAt:         "2026-12-01T23:03:07Z",
	Platforms: map[string]NativePlatformPin{
		"darwin-arm64": {
			Asset:  "native-runtime-darwin-arm64.zip",
			URL:    "https://github.com/AMDL-Web/native-lite/releases/download/runtime-fcae52cfc1dd/native-runtime-darwin-arm64.zip",
			SHA256: "3e6083bf25e570780bc39b86053763b2a09f40cbfd25382c40355fa6ec50dc05",
			Size:   32876622,
		},
		"linux-amd64": {
			Asset:  "native-runtime-linux-amd64.zip",
			URL:    "https://github.com/AMDL-Web/native-lite/releases/download/runtime-fcae52cfc1dd/native-runtime-linux-amd64.zip",
			SHA256: "9ca19f534fa0bef0fd2a6edecb3a3d94647d628b950d0e44d1f7b0448865a93c",
			Size:   30388850,
		},
		"windows-amd64": {
			Asset:  "native-runtime-windows-amd64.zip",
			URL:    "https://github.com/AMDL-Web/native-lite/releases/download/runtime-fcae52cfc1dd/native-runtime-windows-amd64.zip",
			SHA256: "47d26aaed62973c6c6b5fa76b0cd510822405c385744fe88a3e7a7d6ce3449c7",
			Size:   32174544,
		},
	},
}

// NativeLiteHost reports whether goos/goarch can run native-lite-server
// directly without QEMU or Linux user namespaces.
func NativeLiteHost(goos, goarch string) bool {
	return (goos == "darwin" && goarch == "arm64") ||
		(goos == "linux" && goarch == "amd64") ||
		(goos == "windows" && goarch == "amd64")
}

// NativePlatformKey formats goos and goarch as native-lite's manifest key.
func NativePlatformKey(goos, goarch string) string {
	return goos + "-" + goarch
}

// Platform returns the platform pin for goos/goarch.
func (p NativePin) Platform(goos, goarch string) (NativePlatformPin, error) {
	key := NativePlatformKey(goos, goarch)
	plat, ok := p.Platforms[key]
	if !ok {
		return NativePlatformPin{}, fmt.Errorf("no native-lite runtime is published for %s", key)
	}
	if err := plat.valid(); err != nil {
		return NativePlatformPin{}, err
	}
	return plat, nil
}

func (p NativePin) valid(goos, goarch string) error {
	if p.ProtocolVersion != NativeProtocolVersion {
		return fmt.Errorf("unsupported native-lite protocol_version %d (want %d)", p.ProtocolVersion, NativeProtocolVersion)
	}
	if p.Tag == "" || len(p.Commit) < 12 {
		return fmt.Errorf("the native-lite pin for commit %q is incomplete", p.Commit)
	}
	_, err := p.Platform(goos, goarch)
	return err
}

// CurrentNativePin returns the published native-lite pin for goos/goarch when
// NativeManifestURL answers with a valid one, else BuiltinNative, saying which.
func CurrentNativePin(ctx context.Context, c *http.Client, goos, goarch string) (NativePin, string, error) {
	if p, err := fetchNativePin(ctx, c, NativeManifestURL); err == nil && p.valid(goos, goarch) == nil {
		return p, "manifest", nil
	}
	if err := BuiltinNative.valid(goos, goarch); err != nil {
		return NativePin{}, "", fmt.Errorf("no current native-lite runtime download for %s: %w; "+
			"download native-runtime-%s.zip from %s and run amdl wrapper import <zip>",
			NativePlatformKey(goos, goarch), err, NativePlatformKey(goos, goarch), NativeLiteRepo)
	}
	return BuiltinNative, "builtin", nil
}

func fetchNativePin(ctx context.Context, c *http.Client, rawURL string) (NativePin, error) {
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return NativePin{}, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return NativePin{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return NativePin{}, fmt.Errorf("%s: %s", rawURL, resp.Status)
	}
	var p NativePin
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&p); err != nil {
		return NativePin{}, err
	}
	return p, nil
}

func nativeServerBinary(goos string) string {
	if goos == "windows" {
		return "native-lite-server.exe"
	}
	return "native-lite-server"
}

func nativeSentinelFile(goos string) string {
	switch goos {
	case "darwin":
		return "runtime/wrapper-main"
	case "windows":
		return "libdrm_client.dll"
	default:
		return "libdrm_client.so"
	}
}

func isNativeExecutable(goos, relPath string) bool {
	if goos == "windows" {
		return false
	}
	if relPath == "native-lite-server" || relPath == "runtime/wrapper-main" {
		return true
	}
	return strings.HasSuffix(relPath, ".so") || strings.HasSuffix(relPath, ".dylib")
}
