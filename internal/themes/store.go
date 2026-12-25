package themes

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	selectionFile = "selection.json"
	themesSubdir  = "custom"
	assetsSubdir  = "assets"

	// MaxAssetDimension caps width or height of uploaded theme images (covers
	// up to 8K UHD 7680x4320 while blocking OOM image bombs).
	MaxAssetDimension = 8192
	// MaxAssetPixels caps total decoded pixel count (~160 MiB RGBA peak) so
	// high-dimension solid-color images cannot OOM Desktop or WASM clients.
	MaxAssetPixels = 40_000_000
)

// ValidateAssetDimensions rejects non-positive or excessive image dimensions
// before full pixel decoding allocates unbounded memory.
func ValidateAssetDimensions(width, height int) error {
	if width <= 0 || height <= 0 {
		return ErrUnsupported
	}
	if width > MaxAssetDimension || height > MaxAssetDimension {
		return fmt.Errorf("%w: image dimensions %dx%d exceed %dpx side limit", ErrTooLarge, width, height, MaxAssetDimension)
	}
	if int64(width)*int64(height) > MaxAssetPixels {
		return fmt.Errorf("%w: image dimensions %dx%d exceed %d pixel limit", ErrTooLarge, width, height, MaxAssetPixels)
	}
	return nil
}

// Store persists custom themes, active theme selection, and uploaded
// background assets. When dir is empty (NewMemoryStore), state lives purely in
// memory (for demo mode and unit tests).
type Store struct {
	mu             sync.RWMutex
	dir            string
	defaultThemeID string
	active         Selection
	themes         map[string]Theme
	memAssets      map[string][]byte
	now            func() time.Time
}

// NewStore opens or initializes a file-backed theme store rooted at dir.
func NewStore(dir string) (*Store, error) {
	return NewStoreWithDefault(dir, "default")
}

// NewStoreWithDefault opens or initializes a file-backed theme store rooted at
// dir, falling back to defaultThemeID (when it names a built-in preset) before
// the user saves an explicit theme selection.
func NewStoreWithDefault(dir, defaultThemeID string) (*Store, error) {
	def := strings.TrimSpace(defaultThemeID)
	if !IsBuiltin(def) {
		def = "default"
	}
	s := &Store{
		dir:            dir,
		defaultThemeID: def,
		active:         Selection{ThemeID: def},
		themes:         map[string]Theme{},
		now:            time.Now,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// NewMemoryStore creates an in-memory theme store with no disk I/O.
func NewMemoryStore() *Store {
	return &Store{
		active:    Selection{ThemeID: "default"},
		themes:    map[string]Theme{},
		memAssets: map[string][]byte{},
		now:       time.Now,
	}
}

func (s *Store) load() error {
	if s.dir == "" {
		return nil
	}
	// Load selection.json if present.
	rawSel, err := os.ReadFile(filepath.Join(s.dir, selectionFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read theme selection: %w", err)
	}
	if len(rawSel) > 0 {
		var sel Selection
		if err := json.Unmarshal(rawSel, &sel); err == nil {
			s.active = sel
		}
	}
	// Load custom/*.json themes.
	entries, err := os.ReadDir(filepath.Join(s.dir, themesSubdir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read custom themes dir: %w", err)
	}
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(s.dir, themesSubdir, ent.Name()))
		if err != nil {
			continue
		}
		var t Theme
		if err := json.Unmarshal(raw, &t); err != nil {
			continue
		}
		if err := NormalizeAndValidate(&t); err != nil || IsBuiltin(t.ID) {
			continue
		}
		s.themes[t.ID] = t
	}
	s.normalizeSelectionLocked()
	return nil
}

func (s *Store) existsLocked(id string) bool {
	if IsBuiltin(id) {
		return true
	}
	_, ok := s.themes[id]
	return ok
}

func (s *Store) fallbackThemeID() string {
	if IsBuiltin(s.defaultThemeID) {
		return s.defaultThemeID
	}
	return "default"
}

func (s *Store) normalizeSelectionLocked() {
	if s.active.ThemeID == "" || !s.existsLocked(s.active.ThemeID) {
		s.active.ThemeID = s.fallbackThemeID()
	}
	if s.active.LightThemeID != "" && !s.existsLocked(s.active.LightThemeID) {
		s.active.LightThemeID = ""
	}
	if s.active.DarkThemeID != "" && !s.existsLocked(s.active.DarkThemeID) {
		s.active.DarkThemeID = ""
	}
}

// Snapshot returns the current active selection and all saved custom themes
// sorted by name then id.
func (s *Store) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := make([]Theme, 0, len(s.themes))
	for _, t := range s.themes {
		list = append(list, t.Clone())
	}
	sort.Slice(list, func(i, j int) bool {
		li, lj := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if li != lj {
			return li < lj
		}
		return list[i].ID < list[j].ID
	})
	return Snapshot{
		Active: s.active,
		Themes: list,
	}
}

// SetActive updates the synced active theme selection.
func (s *Store) SetActive(sel Selection) (Selection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sel.ThemeID = strings.TrimSpace(sel.ThemeID)
	sel.LightThemeID = strings.TrimSpace(sel.LightThemeID)
	sel.DarkThemeID = strings.TrimSpace(sel.DarkThemeID)
	if sel.ThemeID == "" {
		sel.ThemeID = "default"
	}
	if !s.existsLocked(sel.ThemeID) {
		return Selection{}, fmt.Errorf("%w: unknown theme_id %q", ErrNotFound, sel.ThemeID)
	}
	if sel.LightThemeID != "" && !s.existsLocked(sel.LightThemeID) {
		return Selection{}, fmt.Errorf("%w: unknown light_theme_id %q", ErrNotFound, sel.LightThemeID)
	}
	if sel.DarkThemeID != "" && !s.existsLocked(sel.DarkThemeID) {
		return Selection{}, fmt.Errorf("%w: unknown dark_theme_id %q", ErrNotFound, sel.DarkThemeID)
	}
	if err := s.writeSelectionLocked(sel); err != nil {
		return Selection{}, err
	}
	s.active = sel
	return s.active, nil
}

// Put validates and stores a custom theme under id.
func (s *Store) Put(id string, t Theme) (Theme, error) {
	id = strings.TrimSpace(id)
	if err := ValidateID(id); err != nil {
		return Theme{}, err
	}
	if IsBuiltin(id) {
		return Theme{}, fmt.Errorf("%w: cannot overwrite built-in theme %q", ErrInvalid, id)
	}
	t.ID = id
	if err := NormalizeAndValidate(&t); err != nil {
		return Theme{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.UpdatedAt = s.now().UTC().Truncate(time.Second)
	if s.dir != "" {
		raw, err := json.MarshalIndent(t, "", "  ")
		if err != nil {
			return Theme{}, err
		}
		path := filepath.Join(s.dir, themesSubdir, id+".json")
		if err := writeAtomic(path, append(raw, '\n'), 0o600); err != nil {
			return Theme{}, err
		}
	}
	stored := t.Clone()
	s.themes[id] = stored
	return stored.Clone(), nil
}

// Delete removes custom theme id, resetting active selection entries that
// pointed to it.
func (s *Store) Delete(id string) error {
	id = strings.TrimSpace(id)
	if err := ValidateID(id); err != nil {
		return err
	}
	if IsBuiltin(id) {
		return fmt.Errorf("%w: cannot delete built-in theme %q", ErrInvalid, id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.themes[id]; !ok {
		return fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if s.dir != "" {
		path := filepath.Join(s.dir, themesSubdir, id+".json")
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	delete(s.themes, id)
	prev := s.active
	s.normalizeSelectionLocked()
	if s.active != prev {
		_ = s.writeSelectionLocked(s.active)
	}
	return nil
}

// SaveAsset validates raw image bytes (PNG/JPEG/WebP), stores them
// content-addressed by SHA-256, and returns asset metadata.
func (s *Store) SaveAsset(data []byte) (AssetMeta, error) {
	if len(data) == 0 {
		return AssetMeta{}, fmt.Errorf("%w: empty image body", ErrInvalid)
	}
	if len(data) > MaxAssetBytes {
		return AssetMeta{}, fmt.Errorf("%w: maximum %d bytes", ErrTooLarge, MaxAssetBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return AssetMeta{}, ErrUnsupported
	}
	if err := ValidateAssetDimensions(cfg.Width, cfg.Height); err != nil {
		return AssetMeta{}, err
	}
	var ext, ct string
	switch format {
	case "png":
		ext, ct = "png", "image/png"
	case "jpeg":
		ext, ct = "jpg", "image/jpeg"
	case "webp":
		ext, ct = "webp", "image/webp"
	default:
		return AssetMeta{}, ErrUnsupported
	}
	sum := sha256.Sum256(data)
	assetID := hex.EncodeToString(sum[:]) + "." + ext

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir != "" {
		dst := filepath.Join(s.dir, assetsSubdir, assetID)
		if _, err := os.Stat(dst); errors.Is(err, fs.ErrNotExist) {
			if err := writeAtomic(dst, data, 0o600); err != nil {
				return AssetMeta{}, err
			}
		} else if err != nil {
			return AssetMeta{}, err
		}
	} else {
		cp := make([]byte, len(data))
		copy(cp, data)
		s.memAssets[assetID] = cp
	}
	return AssetMeta{
		AssetID:     assetID,
		URL:         AssetURL(assetID),
		ContentType: ct,
		Width:       cfg.Width,
		Height:      cfg.Height,
		Bytes:       int64(len(data)),
	}, nil
}

// ReadAsset returns the stored image bytes and MIME type for assetID.
func (s *Store) ReadAsset(assetID string) ([]byte, string, error) {
	if err := ValidateAssetID(assetID); err != nil {
		return nil, "", ErrAssetNotFound
	}
	ct := contentTypeForAsset(assetID)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.dir == "" {
		raw, ok := s.memAssets[assetID]
		if !ok {
			return nil, "", ErrAssetNotFound
		}
		cp := make([]byte, len(raw))
		copy(cp, raw)
		return cp, ct, nil
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, assetsSubdir, assetID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", ErrAssetNotFound
	}
	if err != nil {
		return nil, "", err
	}
	return raw, ct, nil
}

func contentTypeForAsset(assetID string) string {
	switch filepath.Ext(assetID) {
	case ".png":
		return "image/png"
	case ".jpg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	default:
		return "application/octet-stream"
	}
}

func (s *Store) writeSelectionLocked(sel Selection) error {
	if s.dir == "" {
		return nil
	}
	raw, err := json.MarshalIndent(sel, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(s.dir, selectionFile), append(raw, '\n'), 0o600)
}

func writeAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
