//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/render"
)

func TestGPUMotion(t *testing.T) {
	if os.Getenv("AMDL_SKIP_GPU_TESTS") == "1" {
		t.Skip("GPU visual test explicitly skipped (AMDL_SKIP_GPU_TESTS=1)")
	}
	// Serial: Run sets process-wide paths and locale.
	t.Setenv("MYGO_LOCALE", "en")
	for _, name := range []mygo.PathName{mygo.PathMusic, mygo.PathUserData, mygo.PathCache, mygo.PathLogs} {
		t.Cleanup(func() { mygo.App.SetPath(name, "") })
	}
	// Forced GPU accepts software Vulkan and WARP. Auto rejects both;
	// fail on its CPU fallback before rendering hundreds of frames.
	var gpu string
	_, err := render.Still(render.Composition{
		Width: 16, Height: 16, Frames: 1, FPS: defaultPreviewFPS, View: func(render.Frame) {},
	}, 0, render.Options{Renderer: render.Auto, Progress: func(p render.Progress) { gpu = p.Renderer }})
	if err != nil {
		t.Fatalf("GPU probe: %v", err)
	}
	if gpu == "" || gpu == "CPU" {
		t.Fatalf("hardware GPU required, got %q", gpu)
	}
	t.Logf("gpu-renderer: %s", gpu)

	out := t.TempDir()
	const trigger, frames = defaultPreviewTrigger, defaultPreviewFrames
	err = Run(Options{
		Demo: true, DataDir: t.TempDir(), Theme: "dark", Lang: "en",
		Size: "1280x800", Scale: .5, ScaleSet: true,
		Preview: out, PreviewRenderer: "auto",
		PreviewScenes: "queue-hero-to-detail,detail-to-queue-hero,theme-switch,settings-tabs,home-to-queue",
		PreviewFPS:    defaultPreviewFPS, PreviewFrames: frames, PreviewTrigger: trigger,
	})
	if err != nil {
		t.Fatal(err)
	}
	check := func(id string, roi image.Rectangle) (start, end []byte) {
		t.Helper()
		dir := filepath.Join(out, id)
		raw, err := os.ReadFile(filepath.Join(dir, "meta.json"))
		if err != nil {
			t.Fatal(err)
		}
		var meta previewSceneMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			t.Fatal(err)
		}
		theme := id == "theme-switch"
		clicked := meta.ClickX != nil && meta.ClickY != nil && *meta.ClickX > 0 && *meta.ClickY > 0
		if meta.Renderer != gpu || meta.TriggerFrame != trigger || (!theme && !clicked) {
			t.Fatalf("%s: unexpected capture: %+v", id, meta)
		}
		seq := make([][]byte, frames)
		for i := range seq {
			seq[i] = sampleMotion(t, filepath.Join(dir, fmt.Sprintf("frame_%04d.png", i)), roi)
		}
		if err := checkMotion(seq, trigger, theme); err != nil {
			t.Errorf("%s %v: %v", id, roi, err)
		}
		return seq[trigger-1], seq[frames-1]
	}

	// Pixel regions at 0.5x. Compare landings to this run's actual covers,
	// not platform-specific goldens or a particular animation curve.
	hero := image.Rect(120, 30, 260, 170)
	queue, detail := check("queue-hero-to-detail", hero)
	backFrom, backTo := check("detail-to-queue-hero", hero)
	_, fromHome := check("home-to-queue", hero)
	if d, q, h := motionDiff(detail, backFrom), motionDiff(queue, backTo), motionDiff(queue, fromHome); max(d, q, h) > 1 {
		t.Errorf("hero endpoint mismatch: detail=%.2f back=%.2f from home=%.2f", d, q, h)
	}
	check("theme-switch", image.Rect(0, 0, 110, 400))     // sidebar
	check("settings-tabs", image.Rect(240, 45, 620, 370)) // scrolling form, not tab highlight
}

func sampleMotion(t *testing.T, path string, roi image.Rectangle) []byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	if !roi.In(img.Bounds()) {
		t.Fatalf("%s: region %v outside %v", path, roi, img.Bounds())
	}
	const stride = 3
	var pix []byte
	for y := roi.Min.Y; y < roi.Max.Y; y += stride {
		for x := roi.Min.X; x < roi.Max.X; x += stride {
			r, g, b, _ := img.At(x, y).RGBA()
			pix = append(pix, byte(r>>8), byte(g>>8), byte(b>>8))
		}
	}
	return pix
}

func motionDiff(a, b []byte) float64 {
	sum := 0
	for i := range a {
		sum += int(diffByte(a[i], b[i]))
	}
	return float64(sum) / float64(len(a))
}

// Compare mean absolute RGB differences (0..255) in one scene-specific region.
func checkMotion(seq [][]byte, trigger int, theme bool) error {
	src, dst := seq[trigger-1], seq[len(seq)-1]
	gap := motionDiff(src, dst)
	if gap < 4 {
		return fmt.Errorf("no clear transition: endpoint difference %.2f", gap)
	}
	black := make([]byte, len(src))
	peak, intermediate := 0.0, 0
	for i, frame := range seq {
		if motionDiff(frame, black) < 4 {
			return fmt.Errorf("F%d: black frame", i)
		}
		from, to := motionDiff(frame, src), motionDiff(frame, dst)
		if i < trigger {
			if from > 1 {
				return fmt.Errorf("F%d: pre-trigger drift %.2f", i, from)
			}
			continue
		}
		if i >= len(seq)-4 && to > 1 {
			return fmt.Errorf("F%d: unsettled tail %.2f", i, to)
		}
		// Relative proximity is 0 at the source and 1 at the destination.
		// Allow local reversals as unrelated rows cross the settings viewport.
		progress := (gap + from - to) / (2 * gap)
		if progress < peak-0.2 {
			return fmt.Errorf("F%d: rollback %.2f -> %.2f", i, peak, progress)
		}
		peak = max(peak, progress)
		if min(from, to) > gap*0.08 {
			intermediate++
		}
	}
	if theme {
		// SetDark switches immediately, without a crossfade.
		if motionDiff(dst, black)-motionDiff(src, black) < 100 {
			return fmt.Errorf("sidebar did not switch from dark to light")
		}
	} else if intermediate < 2 {
		return fmt.Errorf("transition skipped: %d intermediate frames", intermediate)
	}
	return nil
}

func TestMotionRejectsSingleBadFrame(t *testing.T) {
	t.Parallel()
	seq := [][]byte{{20}, {20}, {40}, {60}, {80}, {100}, {100}, {100}, {100}}
	if err := checkMotion(seq, 2, false); err != nil {
		t.Fatal(err)
	}
	seq[2][0] = 0 // black at trigger, before there is progress to lose
	if err := checkMotion(seq, 2, false); err == nil {
		t.Error("missed black frame at F2")
	}
	seq[2][0], seq[4][0] = 40, 20
	if err := checkMotion(seq, 2, false); err == nil {
		t.Error("missed rollback to source at F4")
	}
}
