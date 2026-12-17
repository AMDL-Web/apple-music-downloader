package fontpack

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
	"time"
)

// Handler returns an http.Handler serving the verified WOFF2 font pack and its
// generated stylesheet under /wasm/fonts/. Mount it behind
// http.StripPrefix("/wasm/fonts", ...).
func (m *Manager) Handler() http.Handler {
	allowed := make(map[string]Asset, len(m.assets))
	for _, a := range m.assets {
		allowed[a.Name] = a
	}
	cssBody := Stylesheet(m.assets)
	cssSum := sha256.Sum256([]byte(cssBody))
	cssETag := `"` + hex.EncodeToString(cssSum[:16]) + `"`

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		dir, ok := m.activeBundleDir()
		if !ok {
			h.Set("Cache-Control", "no-store")
			http.Error(w, "font pack not installed", http.StatusNotFound)
			return
		}

		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" || !fs.ValidPath(name) || strings.Contains(name, "/") {
			h.Set("Cache-Control", "no-store")
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		if name == StylesheetName {
			h.Set("Content-Type", "text/css; charset=utf-8")
			h.Set("Cache-Control", "no-cache")
			h.Set("ETag", cssETag)
			http.ServeContent(w, r, StylesheetName, time.Time{}, strings.NewReader(cssBody))
			return
		}

		asset, ok := allowed[name]
		if !ok {
			h.Set("Cache-Control", "no-store")
			http.Error(w, "not found", http.StatusNotFound)
			return
		}

		root, err := os.OpenRoot(dir)
		if err != nil {
			h.Set("Cache-Control", "no-store")
			http.Error(w, "font pack unavailable", http.StatusNotFound)
			return
		}
		defer root.Close()

		f, err := root.Open(asset.Name)
		if err != nil {
			h.Set("Cache-Control", "no-store")
			http.Error(w, "font asset unavailable", http.StatusNotFound)
			return
		}
		defer f.Close()

		switch path.Ext(asset.Name) {
		case ".woff2":
			h.Set("Content-Type", "font/woff2")
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		case ".otf":
			h.Set("Content-Type", "font/otf")
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		default:
			h.Set("Content-Type", "text/plain; charset=utf-8")
			h.Set("Cache-Control", "public, max-age=86400")
		}
		etag := asset.SHA256
		if len(etag) > 32 {
			etag = etag[:32]
		}
		h.Set("ETag", `"`+etag+`"`)
		http.ServeContent(w, r, asset.Name, time.Time{}, f)
	})
}
