package themes

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"testing"
)

func syntheticPNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	writeChunk := func(typ string, data []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
		buf.Write(lenBuf[:])
		buf.WriteString(typ)
		buf.Write(data)
		crc := crc32.NewIEEE()
		_, _ = crc.Write([]byte(typ))
		_, _ = crc.Write(data)
		var crcBuf [4]byte
		binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
		buf.Write(crcBuf[:])
	}
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	writeChunk("IHDR", ihdr[:])
	writeChunk("IEND", nil)
	return buf.Bytes()
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 3))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestStoreCRUDAndPersistence(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	snap := st.Snapshot()
	if snap.Active.ThemeID != "default" || len(snap.Themes) != 0 {
		t.Fatalf("initial snapshot = %+v, want default with 0 custom themes", snap)
	}

	// Built-in overwrite & delete must fail.
	if _, err := st.Put("default", Theme{Name: "Hack", Dark: &Colors{Ground: "#000", Surface: "#111", Fg: "#fff", Muted: "#888", Accent: "#09f"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Put built-in err = %v, want ErrInvalid", err)
	}
	if err := st.Delete("oled"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Delete built-in err = %v, want ErrInvalid", err)
	}

	// Upload a PNG wallpaper and attach it to a custom theme.
	meta, err := st.SaveAsset(tinyPNG(t))
	if err != nil {
		t.Fatalf("SaveAsset: %v", err)
	}
	if meta.Width != 4 || meta.Height != 3 || meta.ContentType != "image/png" {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	// Duplicate upload deduplicates cleanly.
	meta2, err := st.SaveAsset(tinyPNG(t))
	if err != nil || meta2.AssetID != meta.AssetID {
		t.Fatalf("dedup SaveAsset = (%+v, %v), want %q", meta2, err, meta.AssetID)
	}
	// Invalid payload rejected.
	if _, err := st.SaveAsset([]byte("not an image")); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("SaveAsset invalid = %v, want ErrUnsupported", err)
	}

	blur := float32(16)
	dim := float32(0.55)
	saved, err := st.Put("my-vinyl", Theme{
		Name:     "My Vinyl",
		Backdrop: "subtle",
		Dark: &Colors{
			Ground:  "#141210",
			Surface: "#1f1b18",
			Fg:      "#f4eee6",
			Muted:   "#a99e92",
			Accent:  "system",
		},
		Background: &Background{
			Mode:    "image",
			AssetID: meta.AssetID,
			Blur:    &blur,
			Dim:     &dim,
		},
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if saved.Version != SchemaVersion || saved.ID != "my-vinyl" {
		t.Fatalf("saved = %+v", saved)
	}

	sel, err := st.SetActive(Selection{ThemeID: "my-vinyl", LightThemeID: "warm-vinyl"})
	if err != nil {
		t.Fatalf("SetActive: %v", err)
	}
	if sel.ThemeID != "my-vinyl" || sel.LightThemeID != "warm-vinyl" {
		t.Fatalf("active = %+v", sel)
	}

	// Reload from disk and verify persistence + asset readability.
	st2, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reload NewStore: %v", err)
	}
	snap2 := st2.Snapshot()
	if snap2.Active != sel || len(snap2.Themes) != 1 || snap2.Themes[0].ID != "my-vinyl" {
		t.Fatalf("reloaded snapshot = %+v", snap2)
	}
	raw, ct, err := st2.ReadAsset(meta.AssetID)
	if err != nil || ct != "image/png" || len(raw) == 0 {
		t.Fatalf("ReadAsset = (%d bytes, %q, %v)", len(raw), ct, err)
	}
	// Path traversal blocked.
	if _, _, err := st2.ReadAsset("../selection.json"); !errors.Is(err, ErrAssetNotFound) {
		t.Fatalf("ReadAsset traversal err = %v, want ErrAssetNotFound", err)
	}

	// Deleting active custom theme resets ThemeID back to default.
	if err := st2.Delete("my-vinyl"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	snap3 := st2.Snapshot()
	if snap3.Active.ThemeID != "default" || snap3.Active.LightThemeID != "warm-vinyl" || len(snap3.Themes) != 0 {
		t.Fatalf("post-delete snapshot = %+v", snap3)
	}
}

func TestNewStoreWithDefaultRespectsPersistedSelection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	st, err := NewStoreWithDefault(dir, "album-glass")
	if err != nil {
		t.Fatalf("NewStoreWithDefault: %v", err)
	}
	if got := st.Snapshot().Active.ThemeID; got != "album-glass" {
		t.Fatalf("fresh default theme = %q, want album-glass", got)
	}

	// Explicit user switch back to "default" must persist across restarts.
	if _, err := st.SetActive(Selection{ThemeID: "default"}); err != nil {
		t.Fatalf("SetActive default: %v", err)
	}
	reloaded, err := NewStoreWithDefault(dir, "album-glass")
	if err != nil {
		t.Fatalf("reload NewStoreWithDefault: %v", err)
	}
	if got := reloaded.Snapshot().Active.ThemeID; got != "default" {
		t.Fatalf("reloaded theme = %q, want persisted default", got)
	}

	// Unknown default theme falls back safely to "default".
	fallback, err := NewStoreWithDefault(t.TempDir(), "not-a-theme")
	if err != nil {
		t.Fatalf("NewStoreWithDefault fallback: %v", err)
	}
	if got := fallback.Snapshot().Active.ThemeID; got != "default" {
		t.Fatalf("invalid default theme = %q, want default", got)
	}
}

func TestSaveAssetRejectsExcessivePixelDimensions(t *testing.T) {
	t.Parallel()
	st := NewMemoryStore()

	// Real valid wide PNG exceeding max single dimension.
	var wideBuf bytes.Buffer
	if err := png.Encode(&wideBuf, image.NewRGBA(image.Rect(0, 0, 8500, 16))); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "wide 8500x16 exceeds max dimension", raw: wideBuf.Bytes()},
		{name: "synthetic 20000x20000 image bomb", raw: syntheticPNGHeader(20000, 20000)},
		{name: "synthetic 7000x7000 exceeds total pixel cap", raw: syntheticPNGHeader(7000, 7000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if meta, err := st.SaveAsset(tc.raw); !errors.Is(err, ErrTooLarge) {
				t.Fatalf("SaveAsset(%s) = (%+v, %v), want ErrTooLarge", tc.name, meta, err)
			}
		})
	}
}
