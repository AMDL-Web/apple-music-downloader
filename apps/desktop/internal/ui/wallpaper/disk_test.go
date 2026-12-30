package wallpaper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func makeTestPNG(t *testing.T, r, g, b uint8) ([]byte, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]) + ".png"
}

func TestStableImageKeyCrossPortAndScopeIsolation(t *testing.T) {
	t.Parallel()
	_, assetID := makeTestPNG(t, 40, 80, 160)
	rel := "/api/v1/themes/assets/" + assetID
	p1 := "http://127.0.0.1:41001/api/v1/themes/assets/" + assetID
	p2 := "http://127.0.0.1:52999/api/v1/themes/assets/" + assetID

	k0 := StableImageKey("standalone", rel)
	k1 := StableImageKey("standalone", p1)
	k2 := StableImageKey("standalone", p2)
	if k0 != k1 || k1 != k2 {
		t.Fatalf("same-scope theme asset keys drifted across ports: %q vs %q vs %q", k0, k1, k2)
	}
	other := StableImageKey("remote:https://other.example", p1)
	if other == k1 {
		t.Fatalf("distinct backend scopes collided on same memory key: %q", other)
	}
}

func TestDiskCachePrewarmFrame0AndNoNegativeCacheBeforeConnect(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	raw, assetID := makeTestPNG(t, 30, 60, 120)
	rel := "/api/v1/themes/assets/" + assetID
	key := StableImageKey("standalone", rel)

	// 1. Before any disk entry exists and without a backend client, GetEntry
	// stays pending without writing a negative error entry.
	cold := NewCache().WithDisk(dir)
	ent, errText := cold.GetEntry(key, nil, rel, false, nil)
	if ent != nil || errText != "" {
		t.Fatalf("cold disk miss without client = (ent:%v err:%q), want (nil, \"\")", ent != nil, errText)
	}
	if _, cachedErr := cold.GetCached(key); cachedErr != "" {
		t.Fatalf("cold disk miss wrote negative error cache: %q", cachedErr)
	}

	// 2. Store asset on disk; a fresh process cache prewarms frame 0
	// synchronously with both stats and blur pair ready before connect.
	cold.PutDisk(assetID, raw)
	restarted := NewCache().WithDisk(dir)
	if !restarted.PrewarmDisk(key, rel, 18) {
		t.Fatal("PrewarmDisk returned false for persisted theme asset")
	}
	prewarmed, errText := restarted.GetCached(key)
	if errText != "" || !restarted.HasImage(prewarmed) || !restarted.EntryStats(prewarmed).HasStats {
		t.Fatalf("prewarmed entry incomplete: ent=%v err=%q", prewarmed, errText)
	}
	if pair := restarted.PeekBlur(prewarmed, 18); pair == nil || pair.Hi == nil || pair.Lo == nil {
		t.Fatal("PrewarmDisk did not precompute active blur pair for frame 0")
	}

	// 3. Connecting later with a new localhost port hits the same memory entry
	// with zero network fetches and updates fetchURL/fetchFn for EnsureFull.
	var fetches atomic.Int32
	portURL := "http://127.0.0.1:54321" + rel
	got, errText := restarted.GetEntry(key, func(context.Context, string) ([]byte, error) {
		fetches.Add(1)
		return raw, nil
	}, portURL, false, nil)
	if errText != "" || got != prewarmed {
		t.Fatalf("post-connect GetEntry did not reuse prewarmed entry: got=%p want=%p err=%q", got, prewarmed, errText)
	}
	if fetches.Load() != 0 {
		t.Fatalf("unexpected network fetches on prewarmed hit: %d", fetches.Load())
	}
	restarted.Mu.Lock()
	updatedURL := got.fetchURL
	restarted.Mu.Unlock()
	if updatedURL != portURL {
		t.Fatalf("entry fetchURL = %q, want updated port URL %q", updatedURL, portURL)
	}

	// 4. Corrupted content-addressed file on disk is rejected by SHA-256 check
	// and evicted instead of serving tampered bytes.
	tampered, _ := makeTestPNG(t, 200, 10, 10)
	if err := os.WriteFile(filepath.Join(dir, assetID), tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	verify := NewCache().WithDisk(dir)
	if verify.PrewarmDisk(key, rel, 0) {
		t.Fatal("PrewarmDisk accepted tampered content-addressed asset")
	}
	if _, statErr := os.Stat(filepath.Join(dir, assetID)); !os.IsNotExist(statErr) {
		t.Fatalf("corrupted disk asset was not evicted: err=%v", statErr)
	}

	// 5. Mutable external HTTP(S) URLs are never persisted to disk.
	extDir := t.TempDir()
	extCache := NewCache().WithDisk(extDir)
	extURL := "https://cdn.example.com/mutable-wallpaper.png"
	extCache.PutDisk(extURL, raw)
	entries, err := os.ReadDir(extDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("mutable external URL was written to disk cache: %d files", len(entries))
	}
	if extCache.PrewarmDisk(StableImageKey("standalone", extURL), extURL, 0) {
		t.Fatal("PrewarmDisk unexpectedly succeeded for uncached external URL")
	}
}
