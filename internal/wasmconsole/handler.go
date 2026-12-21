package wasmconsole

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// ContentSecurityPolicy is sent with every /wasm/ response.
//
// Differences from the classic console CSP (apps/console):
//   - script-src includes 'wasm-unsafe-eval' for WebAssembly.instantiateStreaming
//     (no 'unsafe-eval' needed since LYJW131/mygo replaces new Function("")).
//   - style-src includes 'unsafe-inline' because mygo/internal/web injects its
//     host stylesheet and inline window styles at runtime.
//   - connect-src allows https: because artwork.Cache and motion.Cache fetch
//     Apple Music covers and HLS playlists/MP4s via browser fetch().
//   - media-src allows https: and blob: for animated motion covers.
const ContentSecurityPolicy = "default-src 'self'; script-src 'self' 'wasm-unsafe-eval'; " +
	"style-src 'self' 'unsafe-inline'; img-src 'self' https: data: blob:; " +
	"media-src 'self' https: blob:; connect-src 'self' https:; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// PreferenceCookie names the cookie remembering which console ("wasm" or
// "console") GET / redirects to.
const PreferenceCookie = "amdl_console"

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".wasm": "application/wasm",
	".png":  "image/png",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
	".json": "application/json",
}

// Handler returns an http.Handler serving the active WASM console bundle.
// Mount it behind http.StripPrefix("/wasm", ...). When no valid bundle is
// installed for the running backend, root requests redirect back to ../console/
// so stale bookmarks or preference cookies never dead-end.
func (m *Manager) Handler() http.Handler {
	return http.HandlerFunc(m.serve)
}

func (m *Manager) serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	dir, manifest, ok := m.activeBundle()
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	if !ok {
		if name == "index.html" {
			h.Set("Cache-Control", "no-store")
			h.Set("Location", "../console/")
			w.WriteHeader(http.StatusFound)
			return
		}
		h.Set("Cache-Control", "no-store")
		http.Error(w, "wasm console not installed", http.StatusNotFound)
		return
	}
	if !fs.ValidPath(name) || strings.Contains(name, "/") {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	// Serve the WASM binary with pre-compressed Content-Encoding when accepted.
	if name == manifest.WASMFile {
		m.serveWASM(w, r, dir, manifest)
		return
	}

	trustedName, ok := allowedAsset(manifest, name)
	if !ok && m.customDir != "" {
		// In --wasm-dir dev/preview mode, an in-place rebuild within the same
		// mtime tick and byte length can change asset hashes without tripping
		// os.Stat; force one reload before returning 404.
		if dir2, manifest2, ok2 := m.reloadCustomBundle(); ok2 {
			dir, manifest = dir2, manifest2
			if name == manifest.WASMFile {
				m.serveWASM(w, r, dir, manifest)
				return
			}
			trustedName, ok = allowedAsset(manifest, name)
		}
	}
	if !ok {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	defer root.Close()
	body, err := root.ReadFile(trustedName)
	if err != nil {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ctype := contentTypes[path.Ext(trustedName)]
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	h.Set("Content-Type", ctype)
	if trustedName == "index.html" {
		h.Set("Cache-Control", "no-cache")
	} else {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	sum := sha256.Sum256(body)
	h.Set("ETag", `"`+hex.EncodeToString(sum[:16])+`"`)
	http.ServeContent(w, r, trustedName, time.Time{}, strings.NewReader(string(body)))
}

func allowedAsset(manifest Manifest, name string) (string, bool) {
	switch name {
	case "index.html":
		return "index.html", true
	case manifest.LoaderFile:
		return manifest.LoaderFile, name != ""
	case manifest.BootJSFile:
		return manifest.BootJSFile, name != ""
	case manifest.BootCSSFile:
		return manifest.BootCSSFile, name != ""
	case manifest.ArtworkWorkerFile:
		return manifest.ArtworkWorkerFile, name != ""
	case manifest.WorkletJSFile:
		return manifest.WorkletJSFile, name != ""
	case manifest.IconFile:
		return manifest.IconFile, name != ""
	default:
		return "", false
	}
}

func (m *Manager) serveWASM(w http.ResponseWriter, r *http.Request, dir string, manifest Manifest) {
	h := w.Header()
	h.Set("Content-Type", "application/wasm")
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Add("Vary", "Accept-Encoding")

	etagBase := manifest.WASMSha256
	if len(etagBase) > 32 {
		etagBase = etagBase[:32]
	}
	if etagBase == "" {
		etagBase = manifest.WASMFile
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "wasm binary unavailable", http.StatusNotFound)
		return
	}
	defer root.Close()

	// Prefer Brotli if a pre-compressed .br file is present and accepted.
	if manifest.WASMBrotli != "" && r.Header.Get("Range") == "" && acceptsEncoding(r.Header.Values("Accept-Encoding"), "br") {
		if f, err := root.Open(manifest.WASMBrotli); err == nil {
			defer f.Close()
			h.Set("Content-Encoding", "br")
			h.Set("ETag", `"`+etagBase+`-br"`)
			http.ServeContent(w, r, manifest.WASMFile, time.Time{}, f)
			return
		}
	}

	f, err := root.Open(manifest.WASMGzipFile)
	if err != nil {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "wasm binary unavailable", http.StatusNotFound)
		return
	}
	defer f.Close()

	// Fast path: stream the pre-compressed .wasm.gz directly (zero CPU).
	if r.Header.Get("Range") == "" && acceptsEncoding(r.Header.Values("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		h.Set("ETag", `"`+etagBase+`-gzip"`)
		http.ServeContent(w, r, manifest.WASMFile, time.Time{}, f)
		return
	}

	// Fallback for clients that do not advertise Accept-Encoding: gzip:
	// decompress on the fly.
	etag := `"` + etagBase + `"`
	h.Set("ETag", etag)
	if matchETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if manifest.WASMRawBytes > 0 {
		h.Set("Content-Length", strconv.FormatInt(manifest.WASMRawBytes, 10))
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "corrupt wasm archive", http.StatusInternalServerError)
		return
	}
	defer zr.Close()
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, zr)
}

func matchETag(inm, etag string) bool {
	if inm == "" {
		return false
	}
	for part := range strings.SplitSeq(inm, ",") {
		p := strings.TrimSpace(part)
		if p == "*" || p == etag || strings.TrimPrefix(p, "W/") == etag {
			return true
		}
	}
	return false
}

// acceptsEncoding reports whether Accept-Encoding allows target with q > 0.
func acceptsEncoding(values []string, target string) bool {
	for _, header := range values {
		for item := range strings.SplitSeq(header, ",") {
			part := strings.TrimSpace(item)
			if part == "" {
				continue
			}
			enc, params, hasParams := strings.Cut(part, ";")
			enc = strings.TrimSpace(enc)
			if !strings.EqualFold(enc, target) {
				continue
			}
			if !hasParams {
				return true
			}
			q := 1.0
			for param := range strings.SplitSeq(params, ";") {
				k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
				if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
					continue
				}
				parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
				if err != nil {
					q = 0
				} else {
					q = parsed
				}
			}
			return q > 0
		}
	}
	return false
}
