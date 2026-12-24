//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/render"
)

func TestParsePreviewOptions(t *testing.T) {
	t.Parallel()

	scenes, listOnly, err := parsePreviewScenes("")
	if err != nil || listOnly || len(scenes) != 2 {
		t.Fatalf("default scenes = (%d, list=%v, err=%v), want 2 default scenes", len(scenes), listOnly, err)
	}
	if scenes[0].ID != "queue-hero-to-detail" || scenes[1].ID != "detail-to-queue-hero" {
		t.Fatalf("unexpected default scene IDs: %q, %q", scenes[0].ID, scenes[1].ID)
	}

	allScenes, listOnly, err := parsePreviewScenes("all")
	if err != nil || listOnly || len(allScenes) != len(previewSceneRegistry) {
		t.Fatalf("all scenes = (%d, list=%v, err=%v), want %d", len(allScenes), listOnly, err, len(previewSceneRegistry))
	}

	bandingScenes, listOnly, err := parsePreviewScenes("banding")
	if err != nil || listOnly || len(bandingScenes) != 8 {
		t.Fatalf("banding scenes = (%d, list=%v, err=%v), want 8", len(bandingScenes), listOnly, err)
	}

	_, listOnly, err = parsePreviewScenes("list")
	if err != nil || !listOnly {
		t.Fatalf("list scenes = (list=%v, err=%v), want list=true", listOnly, err)
	}

	if _, _, err := parsePreviewScenes("nonexistent-scene"); err == nil {
		t.Fatal("expected error for unknown scene ID")
	}

	for _, tc := range []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "png", false},
		{"PNG", "png", false},
		{"jpg", "jpg", false},
		{"jpeg", "jpg", false},
		{"webp", "", true},
	} {
		got, err := parsePreviewFormat(tc.in)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Errorf("parsePreviewFormat(%q) = (%q, %v), want (%q, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}

	for _, tc := range []struct {
		in      string
		want    render.Renderer
		wantErr bool
	}{
		{"", render.Auto, false},
		{"auto", render.Auto, false},
		{"gpu", render.GPU, false},
		{"cpu", render.CPU, false},
		{"metal", render.Auto, true},
	} {
		got, err := parsePreviewRenderer(tc.in)
		if (err != nil) != tc.wantErr || (!tc.wantErr && got != tc.want) {
			t.Errorf("parsePreviewRenderer(%q) = (%v, %v), want (%v, err=%v)", tc.in, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestRunPreviewDemoQueueHeroRoundTrip(t *testing.T) {
	// Serial: wrap the real scene's setup, not its click or frame timing.
	i := slices.IndexFunc(previewSceneRegistry, func(s previewScene) bool { return s.ID == "queue-hero-to-detail" })
	if i < 0 {
		t.Fatal("missing queue-hero-to-detail scene")
	}
	scene := &previewSceneRegistry[i]
	initScene := scene.Init
	defer func() { scene.Init = initScene }()
	scene.Init = func(a *App) error {
		if err := initScene(a); err != nil {
			return err
		}
		// Exercise the cold cache even on fast machines. A quiet preview
		// queue can still have decodes in flight, and a thumbnail isn't
		// enough: a late hero starts a 220ms reveal during frames 0..1.
		a.view.Art.ReleaseDecoded()
		const heroPx = 2 * 196 // queue_hero.go, non-compact cover
		hero := a.store.Now()
		if hero == nil || hero.ArtworkURL == "" {
			return fmt.Errorf("missing demo queue hero artwork")
		}
		_, release := a.view.Art.Hold(hero.ArtworkURL, heroPx)
		defer release()
		deadline := time.Now().Add(shotTimeout)
		for a.view.Art.Peek(hero.ArtworkURL, heroPx) == nil {
			if time.Now().After(deadline) {
				return fmt.Errorf("timed out decoding queue hero %s", hero.ID)
			}
			time.Sleep(time.Millisecond)
			a.preview.drain(a)
		}
		return nil
	}
	outDir := t.TempDir()
	err := Run(Options{
		Demo:            true,
		Theme:           "dark",
		Lang:            "en",
		Size:            "1280x800",
		Scale:           0.5,
		ScaleSet:        true,
		Preview:         outDir,
		PreviewScenes:   "queue-hero-to-detail,detail-to-queue-hero",
		PreviewFPS:      60,
		PreviewFrames:   8,
		PreviewTrigger:  2,
		PreviewFormat:   "png",
		PreviewRenderer: "cpu",
		fastShaders:     true,
	})
	if err != nil {
		t.Fatalf("Run(-preview) failed: %v", err)
	}

	rawManifest, err := os.ReadFile(filepath.Join(outDir, "manifest.json"))
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var manifest previewManifest
	if err := json.Unmarshal(rawManifest, &manifest); err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	if len(manifest.Scenes) != 2 {
		t.Fatalf("manifest scenes = %d, want 2", len(manifest.Scenes))
	}

	for _, sc := range manifest.Scenes {
		rawMeta, err := os.ReadFile(filepath.Join(sc.After, "meta.json"))
		if err != nil {
			t.Fatalf("read %s meta.json: %v", sc.ID, err)
		}
		var meta previewSceneMeta
		if err := json.Unmarshal(rawMeta, &meta); err != nil {
			t.Fatalf("parse %s meta.json: %v", sc.ID, err)
		}
		if meta.TriggerFrame != 2 {
			t.Errorf("%s trigger_frame = %d, want 2", sc.ID, meta.TriggerFrame)
		}
		if meta.ClickX == nil || meta.ClickY == nil || *meta.ClickX <= 0 || *meta.ClickY <= 0 {
			t.Errorf("%s expected real positive click coordinates, got (%v, %v)", sc.ID, meta.ClickX, meta.ClickY)
		}
		// Pre-trigger frames 0..1 should remain nearly static (allowing only
		// tiny ambient indicators on an actively running demo job), while
		// post-trigger F7 must show a substantial screen transition.
		f0 := decodePNGPixels(t, filepath.Join(sc.After, "frame_0000.png"))
		f1 := decodePNGPixels(t, filepath.Join(sc.After, "frame_0001.png"))
		f7 := decodePNGPixels(t, filepath.Join(sc.After, "frame_0007.png"))
		preDiff := changedPixelRatio(f0, f1)
		postDiff := changedPixelRatio(f1, f7)
		if preDiff > 0.005 {
			t.Errorf("%s pre-trigger changed pixel ratio = %.4f, want <= 0.005", sc.ID, preDiff)
		}
		if postDiff < 0.015 || postDiff <= preDiff*5 {
			t.Errorf("%s post-trigger changed pixel ratio = %.4f (pre=%.4f), want clear transition after F2", sc.ID, postDiff, preDiff)
		}
	}
}

func decodePNGPixels(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	b := img.Bounds()
	out := make([]byte, 0, b.Dx()*b.Dy()*4)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl, a := img.At(x, y).RGBA()
			out = append(out, byte(r>>8), byte(g>>8), byte(bl>>8), byte(a>>8))
		}
	}
	return out
}

func changedPixelRatio(a, b []byte) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 1
	}
	total := len(a) / 4
	changed := 0
	for i := 0; i+3 < len(a); i += 4 {
		if diffByte(a[i], b[i]) > 4 || diffByte(a[i+1], b[i+1]) > 4 || diffByte(a[i+2], b[i+2]) > 4 {
			changed++
		}
	}
	return float64(changed) / float64(total)
}

func diffByte(x, y byte) byte {
	if x > y {
		return x - y
	}
	return y - x
}

func TestRunPreviewMixedLibraryAndSearchWarmup(t *testing.T) {
	outDir := t.TempDir()
	err := Run(Options{
		Demo:            true,
		Theme:           "dark",
		Lang:            "en",
		Size:            "1280x800",
		Scale:           0.5,
		ScaleSet:        true,
		Preview:         outDir,
		PreviewScenes:   "library-album-ready,release-date-toggle",
		PreviewFPS:      60,
		PreviewFrames:   6,
		PreviewTrigger:  2,
		PreviewFormat:   "png",
		PreviewRenderer: "cpu",
		fastShaders:     true,
	})
	if err != nil {
		t.Fatalf("mixed library + search preview warmup failed: %v", err)
	}
	for _, id := range []string{"library-album-ready", "release-date-toggle"} {
		raw, err := os.ReadFile(filepath.Join(outDir, id, "meta.json"))
		if err != nil {
			t.Fatalf("read %s meta.json: %v", id, err)
		}
		var meta previewSceneMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			t.Fatalf("parse %s meta.json: %v", id, err)
		}
		if id == "library-album-ready" && len(meta.StatROIs) != 4 {
			t.Errorf("library-album-ready stat_rois = %v, want 4 ROIs", meta.StatROIs)
		}
	}
}
