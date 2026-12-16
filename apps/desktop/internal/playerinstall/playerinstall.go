//go:build !js

// Package playerinstall manages the optional native player. Only Install
// and Update contact the network. The desktop build supplies both the
// download URL and checksum independently of the connected backend.
package playerinstall

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo/netproxy"

	"amdl/internal/buildinfo"
)

const (
	downloadBase = "https://github.com/AMDL-Web/apple-music-downloader/releases/download/"
	maxBytes     = 128 << 20
	dirName      = "player"
)

// desktop-build stamps the final asset hashes into the signed desktop app
// with -X. A single MyGo invocation can package more than one architecture.
var releasePins string

type release struct {
	tag, pins string
}

var (
	current    = release{buildinfo.Get().Version, releasePins}
	playerName = executable("amdl-player")
)

func executable(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// Path is the only executable location. Never search PATH or shipped resources.
func Path(data string) string {
	if data == "" {
		return ""
	}
	return filepath.Join(data, dirName, playerName)
}

func (r release) asset() (name, digest string) {
	stem := "amdl-player-" + r.tag + "-" + runtime.GOOS + "-" + runtime.GOARCH
	name = executable(stem)
	for pin := range strings.SplitSeq(r.pins, ",") {
		if sum, ok := strings.CutPrefix(pin, name+"="); ok {
			if b, err := hex.DecodeString(sum); err == nil && len(b) == sha256.Size {
				// A rebuild of one tag can have a different signing timestamp.
				// Keep both downloads addressable by the desktops that pin them.
				return executable(stem + "-" + sum), sum
			}
		}
	}
	return "", ""
}

// Anchor all file operations under the user data directory, including when
// an existing player directory has been replaced with a symlink.
func openDir(data string, create bool) (*os.Root, error) {
	if data == "" {
		return nil, errors.New("missing desktop data directory")
	}
	if create {
		if err := os.MkdirAll(data, 0o700); err != nil {
			return nil, err
		}
	}
	root, err := os.OpenRoot(data)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir(dirName, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	info, err := root.Lstat(dirName)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
		return nil, errors.New("unsafe player directory")
	}
	return root.OpenRoot(dirName)
}

// Installed verifies the on-disk player against this desktop release, without
// downloading a replacement. Call at startup and before launch, not per frame.
func Installed(data string) bool {
	return current.installed(data)
}

// Present is weaker than Installed: an outdated binary can still be removed
// after an app update, but it must not be launched.
func Present(data string) bool {
	dir, err := openDir(data, false)
	if err != nil {
		return false
	}
	defer dir.Close()
	info, err := dir.Lstat(playerName)
	return err == nil && info.Mode().IsRegular()
}

func (r release) installed(data string) bool {
	dir, err := openDir(data, false)
	if err != nil {
		return false
	}
	defer dir.Close()
	info, err := dir.Lstat(playerName)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return false
	}
	perm := info.Mode().Perm()
	if runtime.GOOS != "windows" && (perm&0o100 == 0 || perm&0o022 != 0) {
		return false
	}
	if r.tag == "dev" && r.pins == "" {
		return true // go run with a manually built, local player
	}
	_, digest := r.asset()
	if digest == "" {
		return false
	}
	f, err := dir.Open(playerName)
	if err != nil {
		return false
	}
	defer f.Close()
	return verify(io.Discard, f, digest) == nil
}

func verify(dst io.Writer, src io.Reader, digest string) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, maxBytes+1))
	if err != nil {
		return err
	}
	if n == 0 || n > maxBytes || hex.EncodeToString(h.Sum(nil)) != digest {
		return errors.New("player failed SHA-256 verification")
	}
	return nil
}

// Install downloads only the player pinned by this desktop build. A failed
// download or replacement leaves any previous executable untouched.
func Install(ctx context.Context, data string) error {
	return current.install(ctx, data, netproxy.Transport())
}

// CanUpdate is false for local development builds without a release pin.
func CanUpdate() bool {
	_, digest := current.asset()
	return digest != ""
}

// Update never opts a new user in. The app calls it once at startup for a
// mismatched installation and again only when the user requests a retry.
func Update(ctx context.Context, data string) error {
	return current.download(ctx, data, netproxy.Transport(), true)
}

func (r release) install(ctx context.Context, data string, transport http.RoundTripper) error {
	return r.download(ctx, data, transport, false)
}

func (r release) download(ctx context.Context, data string, transport http.RoundTripper, update bool) error {
	asset, digest := r.asset()
	if digest == "" {
		return errors.New("this build has no matching player download")
	}
	dir, err := openDir(data, !update)
	if err != nil {
		return err
	}
	defer dir.Close()
	var previous os.FileInfo
	if update {
		previous, err = dir.Lstat(playerName)
		if err != nil || !previous.Mode().IsRegular() {
			return errors.New("player no longer installed")
		}
		if r.installed(data) {
			return nil // another instance already updated
		}
	}
	client := http.Client{
		Transport: transport,
		Timeout:   5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 5 || req.URL.Scheme != "https" || req.URL.Host != "release-assets.githubusercontent.com" {
				return errors.New("unexpected player download redirect")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloadBase+r.tag+"/"+asset, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("player download: HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return errors.New("player download too large")
	}
	tmp := ".install-" + rand.Text()
	f, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer dir.Remove(tmp)
	err = verify(f, resp.Body, digest)
	if err == nil {
		err = f.Chmod(0o700)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if update {
		// Do not undo a concurrent uninstall or replace a newer installation.
		info, err := dir.Lstat(playerName)
		if err != nil || !os.SameFile(previous, info) {
			return errors.New("player installation changed during update")
		}
	}
	return dir.Rename(tmp, playerName)
}

// Remove deletes only the player, not the surrounding data or playback cache.
func Remove(data string) error {
	dir, err := openDir(data, false)
	if err == nil {
		defer dir.Close()
		err = dir.Remove(playerName)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
