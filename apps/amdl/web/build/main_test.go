package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedShimsParseAsJSSource(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	for modPath, files := range shims {
		for targetName, shimFile := range files {
			raw, err := assets.ReadFile("shim/" + shimFile)
			if err != nil {
				t.Fatalf("missing embedded shim %s for %s/%s: %v", shimFile, modPath, targetName, err)
			}
			if _, err := parser.ParseFile(fset, targetName, raw, parser.AllErrors); err != nil {
				t.Fatalf("shim %s failed Go syntax check: %v", shimFile, err)
			}
			hasJSConstraint := false
			for _, line := range strings.Split(string(raw), "\n") {
				if expr, err := constraint.Parse(line); err == nil {
					if expr.Eval(func(tag string) bool { return tag == "js" }) &&
						!expr.Eval(func(tag string) bool { return tag == "linux" }) {
						hasJSConstraint = true
						break
					}
				}
			}
			if !hasJSConstraint {
				t.Errorf("shim %s lacks //go:build js constraint", shimFile)
			}
		}
	}
}

func TestWriteIndexHashesAllVersionedAssets(t *testing.T) {
	t.Parallel()
	out := t.TempDir()

	// Missing required asset must fail without writing a broken index.html.
	if err := writeIndex(out); err == nil {
		t.Fatal("writeIndex succeeded with missing assets, want error")
	}
	if _, err := os.Stat(filepath.Join(out, "index.html")); !os.IsNotExist(err) {
		t.Fatalf("failed writeIndex left index.html behind: %v", err)
	}

	contents := make(map[string][]byte, len(versioned))
	for _, name := range versioned {
		body := []byte("asset-body:" + name)
		contents[name] = body
		full := filepath.Join(out, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := writeIndex(out); err != nil {
		t.Fatalf("writeIndex failed: %v", err)
	}
	rendered, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	html := string(rendered)
	for _, name := range versioned {
		sum := sha256.Sum256(contents[name])
		wantRef := `"` + name + "?v=" + hex.EncodeToString(sum[:6]) + `"`
		if !strings.Contains(html, wantRef) {
			t.Errorf("rendered index.html missing %s", wantRef)
		}
		if strings.Contains(html, `"`+name+`"`) {
			t.Errorf("rendered index.html still contains unversioned reference %q", name)
		}
	}

	// Updating one asset must change its hash while keeping other hashes stable.
	updatedBody := []byte("updated-app-js")
	if err := os.WriteFile(filepath.Join(out, "app.js"), updatedBody, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeIndex(out); err != nil {
		t.Fatalf("second writeIndex failed: %v", err)
	}
	rendered2, err := os.ReadFile(filepath.Join(out, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	newSum := sha256.Sum256(updatedBody)
	if !strings.Contains(string(rendered2), `"app.js?v=`+hex.EncodeToString(newSum[:6])+`"`) {
		t.Fatalf("updated app.js hash not reflected in index.html")
	}
	wasmSum := sha256.Sum256(contents["amdl.wasm"])
	if !strings.Contains(string(rendered2), `"amdl.wasm?v=`+hex.EncodeToString(wasmSum[:6])+`"`) {
		t.Fatalf("unchanged amdl.wasm hash drifted in index.html")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func makeTGZ(t *testing.T, entries map[string][]byte) (tgz []byte, integrity string) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, body := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", name, err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("tar write %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	raw := buf.Bytes()
	sum := sha512.Sum512(raw)
	return raw, "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func TestFetchNPMVerifiesIntegrityAndExtractsRequestedFiles(t *testing.T) {
	origTransport := http.DefaultClient.Transport
	t.Cleanup(func() { http.DefaultClient.Transport = origTransport })

	t.Run("scoped_and_unscoped_valid", func(t *testing.T) {
		scopedTGZ, scopedSRI := makeTGZ(t, map[string][]byte{
			"package/lib/xterm.js": []byte("console.log('xterm');"),
			"package/LICENSE":      []byte("MIT"),
			"package/ignored.txt":  []byte("should not be extracted"),
		})
		unscopedTGZ, unscopedSRI := makeTGZ(t, map[string][]byte{
			"package/index.js": []byte("module.exports = 1;"),
		})

		var seenURLs []string
		http.DefaultClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenURLs = append(seenURLs, r.URL.String())
			switch r.URL.String() {
			case "https://registry.npmjs.org/@xterm/xterm/-/xterm-5.5.0.tgz":
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(scopedTGZ))}, nil
			case "https://registry.npmjs.org/plainpkg/-/plainpkg-1.2.3.tgz":
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(unscopedTGZ))}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Body: io.NopCloser(strings.NewReader("nope"))}, nil
			}
		})

		dir := filepath.Join(t.TempDir(), "xterm")
		if err := fetchNPM(dir, "@xterm/xterm", "5.5.0", scopedSRI, map[string]string{
			"package/lib/xterm.js": "xterm.js",
			"package/LICENSE":      "LICENSE",
		}); err != nil {
			t.Fatalf("fetchNPM scoped failed: %v", err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "xterm.js")); err != nil || string(got) != "console.log('xterm');" {
			t.Fatalf("xterm.js = (%q, %v)", got, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "ignored.txt")); !os.IsNotExist(err) {
			t.Fatalf("unrequested file was extracted: %v", err)
		}

		dir2 := filepath.Join(t.TempDir(), "plain")
		if err := fetchNPM(dir2, "plainpkg", "1.2.3", unscopedSRI, map[string]string{
			"package/index.js": "index.js",
		}); err != nil {
			t.Fatalf("fetchNPM unscoped failed: %v", err)
		}
		if len(seenURLs) != 2 {
			t.Fatalf("expected 2 requests, saw %v", seenURLs)
		}
	})

	t.Run("rejects_integrity_mismatch_without_writing", func(t *testing.T) {
		tgz, _ := makeTGZ(t, map[string][]byte{"package/a.js": []byte("tampered")})
		http.DefaultClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(tgz))}, nil
		})
		dir := filepath.Join(t.TempDir(), "out")
		err := fetchNPM(dir, "@xterm/xterm", "5.5.0", "sha512-wronghash", map[string]string{"package/a.js": "a.js"})
		if err == nil || !strings.Contains(err.Error(), "integrity") {
			t.Fatalf("err = %v, want integrity mismatch", err)
		}
		if _, statErr := os.Stat(dir); !os.IsNotExist(statErr) {
			t.Fatalf("integrity failure created output dir: %v", statErr)
		}
	})

	t.Run("rejects_non_200_status", func(t *testing.T) {
		http.DefaultClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusBadGateway, Status: "502 Bad Gateway", Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		err := fetchNPM(t.TempDir(), "@xterm/xterm", "5.5.0", "sha512-unused", map[string]string{"package/a.js": "a.js"})
		if err == nil || !strings.Contains(err.Error(), "502 Bad Gateway") {
			t.Fatalf("err = %v, want 502 Bad Gateway", err)
		}
	})

	t.Run("rejects_missing_expected_entry", func(t *testing.T) {
		tgz, sri := makeTGZ(t, map[string][]byte{"package/only-this.js": []byte("ok")})
		http.DefaultClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(tgz))}, nil
		})
		err := fetchNPM(t.TempDir(), "@xterm/xterm", "5.5.0", sri, map[string]string{
			"package/only-this.js": "only-this.js",
			"package/missing.js":   "missing.js",
		})
		if err == nil || !strings.Contains(err.Error(), "lacks") {
			t.Fatalf("err = %v, want missing entry error", err)
		}
	})

	t.Run("rejects_corrupt_gzip_payload", func(t *testing.T) {
		corrupt := []byte("not-a-gzip-stream")
		sum := sha512.Sum512(corrupt)
		sri := "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
		http.DefaultClient.Transport = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: io.NopCloser(bytes.NewReader(corrupt))}, nil
		})
		if err := fetchNPM(t.TempDir(), "@xterm/xterm", "5.5.0", sri, map[string]string{"package/a.js": "a.js"}); err == nil {
			t.Fatal("expected gzip error on corrupt payload")
		}
	})
}

func TestCopyFileAndGoEnv(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.bin")
	dst := filepath.Join(dir, "dst.bin")
	want := []byte{0x00, 0x01, 0x02, 0xff}
	if err := os.WriteFile(src, want, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := copyFile(src, dst); err != nil {
		t.Fatalf("copyFile: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("copied bytes = (%x, %v), want %x", got, err, want)
	}
	if err := copyFile(filepath.Join(dir, "missing"), dst); err == nil {
		t.Fatal("copyFile succeeded on missing source")
	}

	if goroot, err := goEnv("GOROOT"); err != nil || goroot == "" {
		t.Fatalf("goEnv(GOROOT) = (%q, %v), want non-empty", goroot, err)
	}
	if _, err := goEnv("AMDL_DEFINITELY_UNSET_GOENV_KEY"); err == nil {
		t.Fatal("goEnv succeeded for unknown empty key")
	}
}
