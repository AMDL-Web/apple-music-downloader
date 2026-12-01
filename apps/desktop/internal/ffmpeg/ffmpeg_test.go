package ffmpeg

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	localffmpeg "amdl/internal/local/ffmpeg"
	"amdl/internal/wrapperhost"
)

func TestFindPrecedenceOverrideBundledManagedSystem(t *testing.T) {
	res := t.TempDir()
	dataDir := t.TempDir()
	sysDir := t.TempDir()
	binName := localffmpeg.BinaryName(runtime.GOOS)

	sysBin := filepath.Join(sysDir, binName)
	if err := os.WriteFile(sysBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", sysDir)
	withPackageDirs(t)

	// System only.
	if p, src, err := Find("", "", dataDir); err != nil || src != System || p != sysBin {
		t.Fatalf("system only: (%q, %v, %v), want (%q, System, nil)", p, src, err, sysBin)
	}

	// Managed beats System.
	rel := "versions/ffmpeg-8.1.4-amdl.1/" + binName
	managedBin := filepath.Join(localffmpeg.Dir(dataDir), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(managedBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := localffmpeg.WriteRecord(dataDir, localffmpeg.Record{Version: "8.1.4", RelPath: rel}); err != nil {
		t.Fatal(err)
	}
	if p, src, err := Find("", "", dataDir); err != nil || src != Managed || p != managedBin {
		t.Fatalf("managed over system: (%q, %v, %v), want (%q, Managed, nil)", p, src, err, managedBin)
	}

	// Bundled beats Managed.
	bundled := filepath.Join(res, "bin", binName)
	if err := os.MkdirAll(filepath.Dir(bundled), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundled, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p, src, err := Find("", res, dataDir); err != nil || src != Bundled || p != bundled {
		t.Fatalf("bundled over managed: (%q, %v, %v), want (%q, Bundled, nil)", p, src, err, bundled)
	}

	// Override beats Bundled, and missing override never falls back.
	if p, src, err := Find(sysBin, res, dataDir); err != nil || src != Override || p != sysBin {
		t.Fatalf("override over bundled: (%q, %v, %v), want (%q, Override, nil)", p, src, err, sysBin)
	}
	if _, src, err := Find(filepath.Join(res, "missing"), res, dataDir); err == nil || src != Override {
		t.Fatalf("missing override fell back: src=%v err=%v", src, err)
	}
}

// withPackageDirs makes Find look in dirs after PATH for the rest of the
// test.
func withPackageDirs(t *testing.T, dirs ...string) {
	prev := packageDirs
	packageDirs = dirs
	t.Cleanup(func() { packageDirs = prev })
}

func TestFindWithoutAnyFFmpeg(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	withPackageDirs(t)
	if _, _, err := Find("", t.TempDir(), t.TempDir()); err != ErrNotFound {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// An app opened from Finder has none of Homebrew's directories on PATH.
func TestFindInPackageDirOffPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("package directories are a macOS fallback")
	}
	t.Setenv("PATH", t.TempDir())
	empty, brew := t.TempDir(), t.TempDir()
	want := filepath.Join(brew, "ffmpeg")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	withPackageDirs(t, empty, brew)
	if path, src, err := Find("", t.TempDir(), t.TempDir()); err != nil || src != System || path != want {
		t.Errorf("Find = %q %v %v, want %q from the package directory", path, src, err, want)
	}
}

type zipEntry struct {
	name string
	body []byte
	mode os.FileMode
}

func makeZip(t *testing.T, entries []zipEntry) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestInstallDownloadVerifyProbeAndPreserveVersions(t *testing.T) {
	binName := localffmpeg.BinaryName(runtime.GOOS)
	zip1, sha1 := makeZip(t, []zipEntry{
		{name: binName, body: []byte("fake-ffmpeg-v1"), mode: 0o755},
		{name: "COPYING.LGPLv2.1", body: []byte("LGPL 2.1")},
	})
	zip2, sha2 := makeZip(t, []zipEntry{
		{name: binName, body: []byte("fake-ffmpeg-v2"), mode: 0o755},
		{name: "COPYING.LGPLv2.1", body: []byte("LGPL 2.1")},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.zip":
			_, _ = w.Write(zip1)
		case "/v2.zip":
			_, _ = w.Write(zip2)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	pin1 := Pin{Repo: BuildsRepo, Tag: "ffmpeg-8.1.4-amdl.1", Version: "8.1.4", License: LicenseName}
	plat1 := PlatformPin{Asset: "v1.zip", URL: srv.URL + "/v1.zip", SHA256: sha1, Size: int64(len(zip1))}

	var phases []wrapperhost.Phase
	rec1, err := Install(context.Background(), dataDir, pin1, plat1, func(p wrapperhost.Progress) {
		if len(phases) == 0 || phases[len(phases)-1] != p.Phase {
			phases = append(phases, p.Phase)
		}
	}, InstallOptions{
		Client:       srv.Client(),
		AllowAnyHost: true,
		Probe:        func(context.Context, string) (string, error) { return "8.1.4", nil },
		Now:          func() time.Time { return time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("Install v1: %v", err)
	}
	if len(phases) != 3 || phases[0] != wrapperhost.Downloading || phases[1] != wrapperhost.Verifying || phases[2] != wrapperhost.Unpacking {
		t.Errorf("phases = %v, want [downloading verifying unpacking]", phases)
	}
	gotPath1, src, err := Find("", "", dataDir)
	if err != nil || src != Managed {
		t.Fatalf("Find after v1: (%q, %v, %v)", gotPath1, src, err)
	}
	if rec1.Version != "8.1.4" || rec1.Tag != pin1.Tag {
		t.Errorf("rec1 = %+v", rec1)
	}

	// Installing v2 activates an immutable sibling directory and preserves v1's binary.
	pin2 := Pin{Repo: BuildsRepo, Tag: "ffmpeg-8.1.5-amdl.1", Version: "8.1.5", License: LicenseName}
	plat2 := PlatformPin{Asset: "v2.zip", URL: srv.URL + "/v2.zip", SHA256: sha2, Size: int64(len(zip2))}
	_, err = Install(context.Background(), dataDir, pin2, plat2, nil, InstallOptions{
		Client:       srv.Client(),
		AllowAnyHost: true,
		Probe:        func(context.Context, string) (string, error) { return "8.1.5", nil },
	})
	if err != nil {
		t.Fatalf("Install v2: %v", err)
	}
	gotPath2, src, err := Find("", "", dataDir)
	if err != nil || src != Managed || gotPath2 == gotPath1 {
		t.Fatalf("Find after v2: (%q, %v, %v); prev=%q", gotPath2, src, err, gotPath1)
	}
	if _, err := os.Stat(gotPath1); err != nil {
		t.Errorf("previous immutable version was removed: %v", err)
	}
}

func TestInstallResumeAnd200Fallback(t *testing.T) {
	binName := localffmpeg.BinaryName(runtime.GOOS)
	body, sha := makeZip(t, []zipEntry{
		{name: binName, body: bytes.Repeat([]byte("A"), 4096), mode: 0o755},
		{name: "COPYING.LGPLv2.1", body: []byte("LGPL")},
	})

	for _, ignoreRange := range []bool{false, true} {
		name := "206_resume"
		if ignoreRange {
			name = "200_proxy_fallback"
		}
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rng := r.Header.Get("Range")
				if !ignoreRange && strings.HasPrefix(rng, "bytes=") {
					offStr := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
					off, _ := strconv.Atoi(offStr)
					w.Header().Set("Content-Range", "bytes "+offStr+"-"+strconv.Itoa(len(body)-1)+"/"+strconv.Itoa(len(body)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(body[off:])
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(body)
			}))
			defer srv.Close()

			dataDir := t.TempDir()
			dlDir := filepath.Join(localffmpeg.Dir(dataDir), localffmpeg.DownloadsDir)
			if err := os.MkdirAll(dlDir, 0o755); err != nil {
				t.Fatal(err)
			}
			partial := filepath.Join(dlDir, PlatformKey(runtime.GOOS, runtime.GOARCH)+"-"+sha[:12]+".zip")
			if err := os.WriteFile(partial, body[:len(body)/2], 0o600); err != nil {
				t.Fatal(err)
			}

			pin := Pin{Repo: BuildsRepo, Tag: "ffmpeg-8.1.4-amdl.1", Version: "8.1.4"}
			plat := PlatformPin{Asset: "ff.zip", URL: srv.URL + "/ff.zip", SHA256: sha, Size: int64(len(body))}
			if _, err := Install(context.Background(), dataDir, pin, plat, nil, InstallOptions{
				Client:       srv.Client(),
				AllowAnyHost: true,
				Probe:        func(context.Context, string) (string, error) { return "8.1.4", nil },
			}); err != nil {
				t.Fatalf("Install: %v", err)
			}
		})
	}
}

func TestInstallRejectsOversizedResponseAndBadChecksum(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oversized":
			_, _ = w.Write(bytes.Repeat([]byte("X"), 1024))
		case "/bad":
			_, _ = w.Write([]byte("wrong-bytes"))
		}
	}))
	defer srv.Close()

	pin := Pin{Repo: BuildsRepo, Tag: "ffmpeg-8.1.4-amdl.1", Version: "8.1.4"}
	zeroSHA := strings.Repeat("0", 64)

	for _, tc := range []struct {
		name string
		path string
		size int64
	}{
		{"oversized", "/oversized", 100},
		{"checksum", "/bad", int64(len("wrong-bytes"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			plat := PlatformPin{Asset: "ff.zip", URL: srv.URL + tc.path, SHA256: zeroSHA, Size: tc.size}
			_, err := Install(context.Background(), dataDir, pin, plat, nil, InstallOptions{
				Client:       srv.Client(),
				AllowAnyHost: true,
			})
			if !errors.Is(err, ErrChecksum) {
				t.Fatalf("err = %v, want ErrChecksum", err)
			}
		})
	}
}

func TestInstallRejectsUnsafeArchivesAndProbeMismatch(t *testing.T) {
	binName := localffmpeg.BinaryName(runtime.GOOS)

	cases := []struct {
		name    string
		entries []zipEntry
		probe   string
		wantSub string
	}{
		{
			name: "duplicate_entry",
			entries: []zipEntry{
				{name: binName, body: []byte("a")},
				{name: binName, body: []byte("b")},
			},
			probe:   "8.1.4",
			wantSub: "duplicate",
		},
		{
			name: "symlink_entry",
			entries: []zipEntry{
				{name: binName, body: []byte("/etc/passwd"), mode: os.ModeSymlink | 0o777},
			},
			probe:   "8.1.4",
			wantSub: "non-regular",
		},
		{
			name: "traversal_entry",
			entries: []zipEntry{
				{name: "../evil", body: []byte("x")},
			},
			probe:   "8.1.4",
			wantSub: "unsafe",
		},
		{
			name: "unexpected_file",
			entries: []zipEntry{
				{name: binName, body: []byte("a")},
				{name: "extra.sh", body: []byte("x")},
			},
			probe:   "8.1.4",
			wantSub: "unexpected",
		},
		{
			name: "probe_version_mismatch",
			entries: []zipEntry{
				{name: binName, body: []byte("a")},
			},
			probe:   "7.0.2",
			wantSub: "want \"8.1.4\"",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, sha := makeZip(t, tc.entries)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(w, bytes.NewReader(body))
			}))
			defer srv.Close()

			dataDir := t.TempDir()
			pin := Pin{Repo: BuildsRepo, Tag: "ffmpeg-8.1.4-amdl.1", Version: "8.1.4"}
			plat := PlatformPin{Asset: "ff.zip", URL: srv.URL + "/ff.zip", SHA256: sha, Size: int64(len(body))}
			_, err := Install(context.Background(), dataDir, pin, plat, nil, InstallOptions{
				Client:       srv.Client(),
				AllowAnyHost: true,
				Probe:        func(context.Context, string) (string, error) { return tc.probe, nil },
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantSub)
			}
			if _, _, ok := localffmpeg.Current(dataDir); ok {
				t.Fatal("failed install activated managed ffmpeg")
			}
		})
	}
}

func TestAllowedDownloadHost(t *testing.T) {
	for _, u := range []string{
		"https://github.com/AMDL-Web/ffmpeg-builds/releases/download/t/a.zip",
		"https://objects.githubusercontent.com/github-production-release-asset/foo",
		"https://release-assets.githubusercontent.com/bar",
	} {
		if err := allowedDownloadHost(u); err != nil {
			t.Errorf("allowedDownloadHost(%q) = %v, want nil", u, err)
		}
	}
	for _, u := range []string{
		"http://github.com/foo",
		"https://evil.example.com/a.zip",
		"https://github.com.evil.com/a.zip",
	} {
		if err := allowedDownloadHost(u); err == nil {
			t.Errorf("allowedDownloadHost(%q) = nil, want error", u)
		}
	}
}

func TestParseVersionAndOutdated(t *testing.T) {
	if got := ParseVersion("ffmpeg version 8.1.4 Copyright (c) 2000-2026\n"); got != "8.1.4" {
		t.Errorf("ParseVersion = %q, want 8.1.4", got)
	}
	if got := ParseVersion("garbage output"); got != "" {
		t.Errorf("ParseVersion garbage = %q, want empty", got)
	}
	if !Outdated("7.0.2") || Outdated("8.0.1") || Outdated("8.1.4") || Outdated("N-12345") {
		t.Errorf("unexpected Outdated results")
	}
}

func TestBuiltinPinCoversDesktopPlatforms(t *testing.T) {
	if BuiltinPin.Tag == "" || BuiltinPin.Version == "" || Outdated(BuiltinPin.Version) {
		t.Fatalf("BuiltinPin tag/version invalid: %+v", BuiltinPin)
	}
	for _, target := range [][2]string{
		{"darwin", "arm64"},
		{"darwin", "amd64"},
		{"linux", "amd64"},
		{"windows", "amd64"},
	} {
		plat, ok := BuiltinPin.Platform(target[0], target[1])
		if !ok {
			t.Errorf("BuiltinPin missing platform %s-%s", target[0], target[1])
			continue
		}
		if err := allowedDownloadHost(plat.URL); err != nil {
			t.Errorf("BuiltinPin %s-%s disallowed URL %q: %v", target[0], target[1], plat.URL, err)
		}
	}
}

func TestLiveBuiltinPinInstall(t *testing.T) {
	if os.Getenv("AMDL_LIVE_FFMPEG_TEST") == "" {
		t.Skip("set AMDL_LIVE_FFMPEG_TEST=1 to exercise live GitHub Release download")
	}
	plat, ok := BuiltinPin.Platform(runtime.GOOS, runtime.GOARCH)
	if !ok {
		t.Skipf("no BuiltinPin asset for %s-%s", runtime.GOOS, runtime.GOARCH)
	}
	dir := t.TempDir()
	rec, err := Install(context.Background(), dir, BuiltinPin, plat, nil, InstallOptions{})
	if err != nil {
		t.Fatalf("live Install: %v", err)
	}
	p, src, err := Find("", "", dir)
	if err != nil || src != Managed {
		t.Fatalf("Find after live Install: (%q, %v, %v)", p, src, err)
	}
	v, err := Version(context.Background(), p)
	if err != nil || v != BuiltinPin.Version {
		t.Fatalf("Version(%q) = (%q, %v), want %q", p, v, err, BuiltinPin.Version)
	}
	t.Logf("live verified: path=%s version=%s tag=%s", p, v, rec.Tag)
}
