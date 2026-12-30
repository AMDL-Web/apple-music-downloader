package wallpaper

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"amdl/internal/themes"
)

const (
	wallpaperDiskLimit      = 64 << 20
	wallpaperDiskTouchEvery = time.Hour
	themeAssetPathPrefix    = "/api/v1/themes/assets/"
)

type diskCache struct {
	dir string
	mu  sync.Mutex
}

// WithDisk persists fetched and uploaded custom wallpaper image bytes in dir
// across restarts (bounded to 64 MiB LRU). Content-addressed theme assets are
// stored by their SHA-256 asset ID and verified on read.
func (wc *Cache) WithDisk(dir string) *Cache {
	if wc == nil || strings.TrimSpace(dir) == "" {
		return wc
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Warn("wallpaper disk cache unavailable", "dir", dir, "err", err)
		return wc
	}
	wc.Mu.Lock()
	wc.disk = &diskCache{dir: dir}
	wc.Mu.Unlock()
	go wc.disk.trim(wallpaperDiskLimit)
	return wc
}

// ExtractThemeAssetID extracts and validates a content-addressed theme asset ID
// from either a bare ID, a relative "/api/v1/themes/assets/<id>" path, or a
// full backend URL ending in "/api/v1/themes/assets/<id>".
func ExtractThemeAssetID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if themes.ValidateAssetID(s) == nil {
		return s
	}
	if strings.HasPrefix(s, themeAssetPathPrefix) {
		id := strings.TrimPrefix(s, themeAssetPathPrefix)
		if themes.ValidateAssetID(id) == nil {
			return id
		}
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	idx := strings.Index(u.Path, themeAssetPathPrefix)
	if idx < 0 {
		return ""
	}
	id := strings.TrimPrefix(u.Path[idx:], themeAssetPathPrefix)
	if themes.ValidateAssetID(id) == nil {
		return id
	}
	return ""
}

// StableImageKey maps a wallpaper URL to a backend-scoped stable cache key.
// Theme assets stay pinned to (scope + assetID) across localhost random port
// restarts and cold-start client=nil -> connected transitions, while distinct
// backend scopes remain isolated in memory.
func StableImageKey(scope, rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	if assetID := ExtractThemeAssetID(trimmed); assetID != "" {
		if scope != "" {
			return scope + "\x00asset:" + assetID
		}
		return "asset:" + assetID
	}
	return trimmed
}

func diskEntryName(rawURLOrID string) (name, assetID string) {
	if id := ExtractThemeAssetID(rawURLOrID); id != "" {
		return id, id
	}
	trimmed := strings.TrimSpace(rawURLOrID)
	if trimmed == "" {
		return "", ""
	}
	sum := sha256.Sum256([]byte(trimmed))
	return "url-" + hex.EncodeToString(sum[:16]), ""
}

func assetDigestMatches(assetID string, data []byte) bool {
	hexPart, _, ok := strings.Cut(assetID, ".")
	if !ok || len(hexPart) != sha256.Size*2 {
		return false
	}
	sum := sha256.Sum256(data)
	return strings.EqualFold(hex.EncodeToString(sum[:]), hexPart)
}

func (d *diskCache) get(rawURLOrID string) ([]byte, bool) {
	if d == nil {
		return nil, false
	}
	name, assetID := diskEntryName(rawURLOrID)
	if name == "" {
		return nil, false
	}
	p := filepath.Join(d.dir, name)
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	info, statErr := f.Stat()
	data, err := io.ReadAll(io.LimitReader(f, wallpaperMaxBytes+1))
	_ = f.Close()
	if err != nil || len(data) == 0 || len(data) > wallpaperMaxBytes {
		_ = os.Remove(p)
		return nil, false
	}
	if assetID != "" && !assetDigestMatches(assetID, data) {
		_ = os.Remove(p)
		return nil, false
	}
	if statErr == nil && time.Since(info.ModTime()) >= wallpaperDiskTouchEvery {
		now := time.Now()
		_ = os.Chtimes(p, now, now)
	}
	return data, true
}

func (d *diskCache) put(rawURLOrID string, data []byte) {
	if d == nil || len(data) == 0 || len(data) > wallpaperMaxBytes {
		return
	}
	name, assetID := diskEntryName(rawURLOrID)
	if name == "" {
		return
	}
	if assetID != "" && !assetDigestMatches(assetID, data) {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return
	}
	dst := filepath.Join(d.dir, name)
	if _, err := os.Stat(dst); err == nil && assetID != "" {
		now := time.Now()
		_ = os.Chtimes(dst, now, now)
		return
	}
	f, err := os.CreateTemp(d.dir, ".wall-*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return
	}
	go d.trim(wallpaperDiskLimit)
}

func (d *diskCache) trim(limit int64) {
	if d == nil || limit <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		mod  time.Time
	}
	var items []item
	var total int64
	for _, de := range entries {
		if de.IsDir() || strings.HasPrefix(de.Name(), ".") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		sz := info.Size()
		total += sz
		items = append(items, item{
			path: filepath.Join(d.dir, de.Name()),
			size: sz,
			mod:  info.ModTime(),
		})
	}
	if total <= limit {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.Before(items[j].mod) })
	for _, it := range items {
		if total <= limit {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}

// PutDisk writes raw image bytes directly into the disk cache under rawURLOrID
// (used right after uploading a custom theme background asset).
func (wc *Cache) PutDisk(rawURLOrID string, raw []byte) {
	if wc == nil {
		return
	}
	wc.Mu.Lock()
	disk := wc.disk
	wc.Mu.Unlock()
	if disk != nil {
		disk.put(rawURLOrID, raw)
	}
}

// PrewarmDisk synchronously decodes a disk-cached wallpaper (and builds its
// active blur pair when blur > 0) before the window's first frame so custom
// wallpaper themes render on frame 0 with zero reveal delay or color flash.
func (wc *Cache) PrewarmDisk(cacheKey, rawURLOrID string, blur float32) bool {
	if wc == nil {
		return false
	}
	cacheKey = strings.TrimSpace(cacheKey)
	if cacheKey == "" {
		return false
	}
	wc.Mu.Lock()
	disk := wc.disk
	existing := wc.Entries[cacheKey]
	wc.Mu.Unlock()
	if existing != nil && wc.HasImage(existing) {
		if blur > 0 && wc.HasSmall(existing) {
			wc.BlurPair(existing, blur)
		}
		return true
	}
	if disk == nil {
		return false
	}
	raw, ok := disk.get(rawURLOrID)
	if !ok {
		return false
	}
	needFull := blur <= 0
	ent, err := DecodeWallpaperEntry(raw, needFull)
	if err != nil || ent == nil {
		return false
	}
	ent.fetchURL = strings.TrimSpace(rawURLOrID)
	if blur > 0 && len(ent.Small) > 0 && ent.Sw > 0 && ent.Sh > 0 {
		wc.BlurPair(ent, blur)
	}
	wc.Mu.Lock()
	wc.deleteErrLocked(cacheKey)
	wc.PutLocked(cacheKey, ent)
	wc.Mu.Unlock()
	return true
}
