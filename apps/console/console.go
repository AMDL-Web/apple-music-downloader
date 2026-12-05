// Package console serves the embedded web console: a no-build Preact+htm
// single-page app that reads only the public /api/v1 API. The files under
// static/ are exactly what the browser runs; design invariants are checked in
// tools/repocheck/console_test.go.
package console

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:static
var embedded embed.FS

// ContentSecurityPolicy is sent with every console response. The app loads
// scripts and styles only from its own origin, artwork from Apple's CDNs
// (https:), and motion artwork as video (https:, blob:), reading its HLS
// playlists from Apple's motion CDN (connect-src). Inline scripts and
// style attributes are blocked, so the app sets dynamic colors through the
// CSSOM only.
const ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' https: data:; media-src 'self' https: blob:; connect-src 'self' https://mvod.itunes.apple.com; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

const (
	indexFile = "index.html"
	entryJS   = "js/main.js"
	// vendorDir holds third-party files whose names carry their version, so
	// their bytes never change under a name and browsers may cache them forever.
	vendorDir = "vendor/"
	// versionPrefix is the serve-time content-addressed URL prefix injected
	// into index.html so every asset can be cached immutably without a build step.
	versionPrefix = "v/"
)

var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".mjs":  "text/javascript; charset=utf-8",
	".svg":  "image/svg+xml",
	".json": "application/json",
	".png":  "image/png",
	".ico":  "image/x-icon",
	".txt":  "text/plain; charset=utf-8",
}

var compressibleExts = map[string]bool{
	".html": true,
	".css":  true,
	".js":   true,
	".mjs":  true,
	".svg":  true,
	".json": true,
	".txt":  true,
}

var (
	htmlAttrURL      = regexp.MustCompile(`\b(src|href)="([^"]*)"`)
	htmlPreloadTag   = regexp.MustCompile(`<link\s+rel="modulepreload"\s+href="([^"]+)"\s*>`)
	staticImportSpec = regexp.MustCompile(`(?m)(?:^\s*import\s+(?:[^'"]*?\s+from\s+)?|^\s*export\s+[^'"]*?\s+from\s+)['"]([^'"]+)['"]`)
)

type asset struct {
	body        []byte
	etag        string
	gzipBody    []byte
	gzipETag    string
	contentType string
	immutable   bool
}

type assetBundle struct {
	files     map[string]asset
	buildHash string
}

var (
	assetsOnce sync.Once
	bundle     assetBundle
	assetsErr  error
)

func buildAsset(name string, body []byte, ctype string, immutable bool) (asset, error) {
	sum := sha256.Sum256(body)
	etagHex := hex.EncodeToString(sum[:16])
	a := asset{
		body:        body,
		etag:        `"` + etagHex + `"`,
		contentType: ctype,
		immutable:   immutable,
	}
	if compressibleExts[path.Ext(name)] && len(body) > 0 {
		var buf bytes.Buffer
		zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if err != nil {
			return asset{}, fmt.Errorf("console: init gzip for %s: %w", name, err)
		}
		if _, err := zw.Write(body); err != nil {
			_ = zw.Close()
			return asset{}, fmt.Errorf("console: compress %s: %w", name, err)
		}
		if err := zw.Close(); err != nil {
			return asset{}, fmt.Errorf("console: finish gzip for %s: %w", name, err)
		}
		if buf.Len() < len(body) {
			a.gzipBody = buf.Bytes()
			a.gzipETag = `"` + etagHex + `-gzip"`
		}
	}
	return a, nil
}

// reachableModules walks static relative ES module imports starting at entry
// in deterministic BFS order (lexically sorted per depth) and returns every
// statically reachable module other than entry itself.
func reachableModules(files map[string]asset, entry string) []string {
	if _, ok := files[entry]; !ok {
		return nil
	}
	seen := map[string]bool{entry: true}
	frontier := []string{entry}
	var ordered []string
	for len(frontier) > 0 {
		var next []string
		for _, cur := range frontier {
			src := string(files[cur].body)
			dir := path.Dir(cur)
			for _, m := range staticImportSpec.FindAllStringSubmatch(src, -1) {
				spec := m[1]
				if !strings.HasPrefix(spec, "./") && !strings.HasPrefix(spec, "../") {
					continue
				}
				target := path.Clean(path.Join(dir, spec))
				if seen[target] {
					continue
				}
				if ext := path.Ext(target); ext != ".js" && ext != ".mjs" {
					continue
				}
				if _, ok := files[target]; !ok {
					continue
				}
				seen[target] = true
				next = append(next, target)
			}
		}
		sort.Strings(next)
		ordered = append(ordered, next...)
		frontier = next
	}
	return ordered
}

// prepareIndex rewrites relative embedded asset URLs in index.html under
// v/<buildHash>/ for immutable browser caching and injects modulepreload hints
// for every statically reachable JS module so cold loads avoid serial waterfalls.
func prepareIndex(raw string, files map[string]asset, buildHash string) string {
	prefix := versionPrefix + buildHash + "/"
	preloaded := map[string]bool{}
	for _, m := range htmlPreloadTag.FindAllStringSubmatch(raw, -1) {
		preloaded[m[1]] = true
	}
	rewritten := htmlAttrURL.ReplaceAllStringFunc(raw, func(match string) string {
		parts := htmlAttrURL.FindStringSubmatch(match)
		if len(parts) != 3 {
			return match
		}
		attr, ref := parts[1], parts[2]
		if ref == "" || ref == indexFile || strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "data:") ||
			strings.HasPrefix(ref, "#") || strings.Contains(ref, "://") {
			return match
		}
		if _, ok := files[ref]; !ok {
			return match
		}
		return attr + `="` + prefix + ref + `"`
	})

	modules := reachableModules(files, entryJS)
	if len(modules) == 0 {
		return rewritten
	}
	var links strings.Builder
	for _, mod := range modules {
		if preloaded[mod] {
			continue
		}
		links.WriteString(`    <link rel="modulepreload" href="`)
		links.WriteString(prefix)
		links.WriteString(mod)
		links.WriteString("\">\n")
	}
	if links.Len() == 0 {
		return rewritten
	}
	entryTag := `    <script type="module" src="` + prefix + entryJS + `"></script>`
	if idx := strings.Index(rewritten, entryTag); idx >= 0 {
		return rewritten[:idx] + links.String() + rewritten[idx:]
	}
	if idx := strings.Index(rewritten, "</head>"); idx >= 0 {
		return rewritten[:idx] + links.String() + rewritten[idx:]
	}
	return rewritten
}

// loadAssets reads every embedded file once. Embedded files report a zero
// ModTime, so http.FileServer could send neither Last-Modified nor ETag;
// a content hash gives every file a strong ETag instead. Assets are also
// pre-compressed with gzip and served under an immutable build-hash prefix
// referenced from index.html.
func loadAssets() (assetBundle, error) {
	assetsOnce.Do(func() {
		root, err := fs.Sub(embedded, "static")
		if err != nil {
			assetsErr = fmt.Errorf("console: open embedded static dir: %w", err)
			return
		}
		out := map[string]asset{}
		buildHasher := sha256.New()
		assetsErr = fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			body, err := fs.ReadFile(root, name)
			if err != nil {
				return fmt.Errorf("console: read embedded %s: %w", name, err)
			}
			buildHasher.Write([]byte(name))
			buildHasher.Write([]byte{0})
			buildHasher.Write(body)
			buildHasher.Write([]byte{0})

			ctype, ok := contentTypes[path.Ext(name)]
			if !ok {
				ctype = "application/octet-stream"
			}
			a, err := buildAsset(name, body, ctype, strings.HasPrefix(name, vendorDir))
			if err != nil {
				return err
			}
			out[name] = a
			return nil
		})
		if assetsErr != nil {
			return
		}
		buildHash := hex.EncodeToString(buildHasher.Sum(nil)[:6])
		if idx, ok := out[indexFile]; ok {
			prepared := prepareIndex(string(idx.body), out, buildHash)
			a, err := buildAsset(indexFile, []byte(prepared), idx.contentType, false)
			if err != nil {
				assetsErr = err
				return
			}
			out[indexFile] = a
		}
		bundle = assetBundle{
			files:     out,
			buildHash: buildHash,
		}
	})
	return bundle, assetsErr
}

// acceptsGzip reports whether the request's Accept-Encoding headers allow gzip
// with a non-zero quality value.
func acceptsGzip(values []string) bool {
	for _, header := range values {
		for item := range strings.SplitSeq(header, ",") {
			part := strings.TrimSpace(item)
			if part == "" {
				continue
			}
			enc, params, hasParams := strings.Cut(part, ";")
			enc = strings.TrimSpace(enc)
			if !strings.EqualFold(enc, "gzip") {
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

// Handler serves the console's embedded files. It expects request paths
// relative to the console root, so mount it behind http.StripPrefix: "/"
// and "" serve index.html, "/css/base.css" serves static/css/base.css, and
// "/v/<hash>/<file>" serves the immutable build-versioned asset.
// Directories are never listed. Every response, including 304 and 404,
// carries the Content-Security-Policy and the other security headers.
func Handler() http.Handler {
	return http.HandlerFunc(serve)
}

func serve(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", ContentSecurityPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	b, err := loadAssets()
	if err != nil {
		http.Error(w, "console assets unavailable", http.StatusInternalServerError)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = indexFile
	}
	versioned := false
	if rest, ok := strings.CutPrefix(name, versionPrefix); ok {
		hash, assetName, hasSlash := strings.Cut(rest, "/")
		if !hasSlash || hash != b.buildHash || assetName == "" || assetName == indexFile {
			h.Set("Cache-Control", "no-store")
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		name = assetName
		versioned = true
	}
	a, ok := b.files[name]
	if !ok || !fs.ValidPath(name) {
		h.Set("Cache-Control", "no-store")
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h.Set("Content-Type", a.contentType)
	if versioned || a.immutable {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	body := a.body
	etag := a.etag
	if len(a.gzipBody) > 0 {
		h.Add("Vary", "Accept-Encoding")
		if r.Header.Get("Range") == "" && acceptsGzip(r.Header.Values("Accept-Encoding")) {
			h.Set("Content-Encoding", "gzip")
			body = a.gzipBody
			etag = a.gzipETag
		}
	}
	h.Set("ETag", etag)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}
