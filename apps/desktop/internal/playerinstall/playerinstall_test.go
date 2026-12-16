//go:build !js

package playerinstall

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req), nil
}

func response(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
}

func redirect(url string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusFound, Header: http.Header{"Location": {url}}, Body: http.NoBody,
	}
}

func fixture(payload string) (release, string) {
	tag := "v2.6.0-rc.1"
	name := "amdl-player-" + tag + "-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	pins := fmt.Sprintf("other-target=%x,%s=%x", sha256.Sum256(nil), name, sha256.Sum256([]byte(payload)))
	return release{tag, pins}, name
}

func TestRebuiltReleaseKeepsOriginalDownload(t *testing.T) {
	t.Parallel()
	first, _ := fixture("signed once")
	rebuilt, _ := fixture("signed again")
	original, _ := first.asset()
	replacement, _ := rebuilt.asset()
	if original == replacement {
		t.Fatal("rebuilding this tag would replace the asset pinned by existing desktop copies")
	}
}

func TestInstallVerifyAndRemove(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	const payload = "signed release bytes"
	r, _ := fixture(payload)
	name := executable(fmt.Sprintf("amdl-player-%s-%s-%s-%x", r.tag, runtime.GOOS, runtime.GOARCH, sha256.Sum256([]byte(payload))))
	const cdn = "https://release-assets.githubusercontent.com/asset"
	err := r.install(t.Context(), data, roundTrip(func(req *http.Request) *http.Response {
		switch req.URL.String() {
		case "https://github.com/AMDL-Web/apple-music-downloader/releases/download/v2.6.0-rc.1/" + name:
			return redirect(cdn)
		case cdn:
			return response(payload)
		default:
			t.Fatalf("unexpected download: %s", req.URL)
			return nil
		}
	}))
	if err != nil || !r.installed(data) {
		t.Fatalf("player not installed: %v", err)
	}
	path := Path(data)
	for _, p := range []string{filepath.Dir(path), path} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
			t.Errorf("unsafe permissions on %s: %v", p, info.Mode())
		}
	}
	if err := os.WriteFile(path, []byte("tampered"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r.installed(data) {
		t.Fatal("accepted a modified player")
	}
	if err := r.install(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
		return response(payload)
	})); err != nil || !r.installed(data) {
		t.Fatalf("could not replace a modified player: %v", err)
	}
	unrelated := filepath.Join(filepath.Dir(path), "keep")
	if err := os.WriteFile(unrelated, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := Remove(data); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("player not removed: %v", err)
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Errorf("removed unrelated data: %v", err)
	}
}

func TestPinsBoundToDesktopReleaseAndPlatform(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	r, name := fixture("player")
	if err := r.install(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
		return response("player")
	})); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []release{
		{r.tag, ""},
		{"v2.6.0", r.pins},
		{r.tag, strings.Replace(r.pins, name, "wrong-platform", 1)},
		{r.tag, name + "=bad"},
	} {
		if bad.installed(data) {
			t.Errorf("accepted player with mismatched pin: %+v", bad)
		}
		if err := bad.install(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
			t.Fatal("requested an unpinned player")
			return nil
		})); err == nil {
			t.Error("unmatched pin allowed a download")
		}
	}
	dev := release{tag: "dev"}
	if !dev.installed(data) || dev.install(t.Context(), data, nil) == nil {
		t.Fatal("dev should allow manual installation only")
	}
}

func TestFailedReplacementKeepsExistingPlayer(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"digest", "oversize", "redirect", "downgrade", "status", "canceled"} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			data := t.TempDir()
			r, _ := fixture("new")
			path := Path(data)
			if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("old"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := r.install(ctx, data, roundTrip(func(req *http.Request) *http.Response {
				if req.URL.Host != "github.com" {
					t.Fatalf("followed untrusted redirect: %s", req.URL)
				}
				res := response("new")
				switch failure {
				case "digest":
					return response("wrong")
				case "oversize":
					res.ContentLength = maxBytes + 1
				case "redirect":
					return redirect("https://nas.invalid/player")
				case "downgrade":
					return redirect("http://release-assets.githubusercontent.com/player")
				case "status":
					res.StatusCode = http.StatusNotFound
				case "canceled":
					cancel()
				}
				return res
			}))
			if err == nil {
				t.Fatal("expected installation to fail")
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
				t.Fatalf("previous player changed: %q %v", got, err)
			}
			if entries, err := os.ReadDir(filepath.Dir(path)); err != nil || len(entries) != 1 {
				t.Fatalf("staging files left behind: %v %v", entries, err)
			}
		})
	}
}

func TestRefuseSymlinkedPlayerDirectory(t *testing.T) {
	t.Parallel()
	data, other := t.TempDir(), t.TempDir()
	r, _ := fixture("player")
	dst := filepath.Join(other, filepath.Base(Path(data)))
	if err := os.WriteFile(dst, []byte("player"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Dir(Path(data))); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("creating symlinks not permitted: %v", err)
		}
		t.Fatal(err)
	}
	if r.installed(data) || r.install(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
		return response("player")
	})) == nil || Remove(data) == nil {
		t.Fatal("followed symlink outside data")
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatal(err)
	}
}

func TestLocalPlayerMustBeARealPrivateExecutable(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	if Installed(data) || Installed("") || Path("") != "" {
		t.Fatal("an empty profile must not resolve a player")
	}
	if entries, err := os.ReadDir(data); err != nil || len(entries) != 0 {
		t.Fatalf("inspection modified the profile: %v %v", entries, err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	path := Path(data)
	if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("local build"), 0o600); err != nil {
		t.Fatal(err)
	}
	dev := release{tag: "dev"}
	for _, perm := range []os.FileMode{0o600, 0o777, 0o700} {
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
		if dev.installed(data) != (perm == 0o700) {
			t.Errorf("unexpected detection for permissions %o", perm)
		}
	}
	if err := os.Rename(path, path+".other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path+".other", path); err != nil {
		t.Fatal(err)
	}
	if dev.installed(data) {
		t.Fatal("accepted a symlink as the player")
	}
}

func TestUpgradeRespectsUninstallDuringDownload(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	const payload = "new signed release"
	r, _ := fixture(payload)
	if err := r.install(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
		return response(payload)
	})); err != nil {
		t.Fatal(err)
	}
	next, _ := fixture(payload + " updated")
	err := next.download(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
		if err := Remove(data); err != nil {
			t.Fatal(err)
		}
		return response(payload + " updated")
	}), true)
	if err == nil || Present(data) {
		t.Fatal("a pending upgrade put back a removed player")
	}
}

func TestFollowDesktopReleaseOnlyForExistingOldPlayer(t *testing.T) {
	t.Parallel()
	data := t.TempDir()
	r, _ := fixture("new")
	downloads := 0
	update := func() error {
		return r.download(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
			downloads++
			return response("new")
		}), true)
	}
	_ = update()
	if Present(data) || downloads != 0 {
		t.Fatal("opted in a new user")
	}
	old, _ := fixture("old")
	if err := old.install(t.Context(), data, roundTrip(func(*http.Request) *http.Response {
		return response("old")
	})); err != nil {
		t.Fatal(err)
	}
	if err := update(); err != nil || !r.installed(data) {
		t.Fatalf("did not upgrade to the matching player: %v", err)
	}
	if err := update(); err != nil || downloads != 1 {
		t.Fatalf("downloaded a matching player again: %v (%d downloads)", err, downloads)
	}
	if err := Remove(data); err != nil {
		t.Fatal(err)
	}
	_ = update()
	if Present(data) || downloads != 1 {
		t.Fatal("reinstalled a removed player")
	}
}
