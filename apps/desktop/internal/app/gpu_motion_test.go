//go:build !js

package app

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	const scenes = "queue-hero-to-detail,detail-to-queue-hero,queue-wall-to-detail,detail-to-queue-wall,library-album-ready,theme-switch,settings-tabs,home-to-queue"
	err = Run(Options{
		Demo: true, DataDir: t.TempDir(), Theme: "dark", Lang: "en",
		Size: "1280x800", Scale: .5, ScaleSet: true,
		Preview: out, PreviewRenderer: "auto",
		PreviewScenes: scenes,
		PreviewFPS:    defaultPreviewFPS, PreviewFrames: frames, PreviewTrigger: trigger,
	})
	if err != nil {
		t.Fatal(err)
	}
	loadMeta := func(id string) previewSceneMeta {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(out, id, "meta.json"))
		if err != nil {
			t.Fatal(err)
		}
		var meta previewSceneMeta
		if err := json.Unmarshal(raw, &meta); err != nil {
			t.Fatal(err)
		}
		return meta
	}
	sampleSeq := func(id string, roi image.Rectangle) [][]byte {
		t.Helper()
		dir := filepath.Join(out, id)
		seq := make([][]byte, frames)
		for i := range seq {
			seq[i] = sampleMotion(t, filepath.Join(dir, fmt.Sprintf("frame_%04d.png", i)), roi)
		}
		return seq
	}
	check := func(id string, roi image.Rectangle) (start, end []byte) {
		t.Helper()
		meta := loadMeta(id)
		theme := id == "theme-switch"
		noClick := theme || id == "library-album-ready"
		clicked := meta.ClickX != nil && meta.ClickY != nil && *meta.ClickX > 0 && *meta.ClickY > 0
		if meta.Renderer != gpu || meta.TriggerFrame != trigger || (!noClick && !clicked) {
			t.Fatalf("%s: unexpected capture: %+v", id, meta)
		}
		seq := sampleSeq(id, roi)
		if err := checkMotion(seq, trigger, theme); err != nil {
			t.Errorf("%s %v: %v", id, roi, err)
		}
		return seq[trigger-1], seq[frames-1]
	}

	// Pixel regions at 0.5x. Compare landings to this run's actual covers,
	// not platform-specific goldens or a particular animation curve.
	hero := image.Rect(120, 30, 260, 170)
	lowerSeam := image.Rect(120, 195, 620, 385)
	queue, detail := check("queue-hero-to-detail", hero)
	backFrom, backTo := check("detail-to-queue-hero", hero)
	_, fromHome := check("home-to-queue", hero)
	if d, q, h := motionDiff(detail, backFrom), motionDiff(queue, backTo), motionDiff(queue, fromHome); max(d, q, h) > 1 {
		t.Errorf("hero endpoint mismatch: detail=%.2f back=%.2f from home=%.2f", d, q, h)
	}
	// Solid-theme Queue <-> Detail lower seam continuity (guards #503/#504).
	if err := checkMotion(sampleSeq("queue-hero-to-detail", lowerSeam), trigger, false); err != nil {
		t.Errorf("queue-hero-to-detail lower seam %v: %v", lowerSeam, err)
	}
	if err := checkMotion(sampleSeq("detail-to-queue-hero", lowerSeam), trigger, false); err != nil {
		t.Errorf("detail-to-queue-hero lower seam %v: %v", lowerSeam, err)
	}

	// Wallpaper-mode Queue recentWall <-> Detail roundtrip (guards #713 shadow flicker).
	wallQueue, wallDetail := check("queue-wall-to-detail", hero)
	wallBackFrom, wallBackTo := check("detail-to-queue-wall", hero)
	if d, q := motionDiff(wallDetail, wallBackFrom), motionDiff(wallQueue, wallBackTo); max(d, q) > 1.5 {
		t.Errorf("wallpaper wall endpoint mismatch: detail=%.2f back=%.2f", d, q)
	}
	if err := checkMotion(sampleSeq("queue-wall-to-detail", lowerSeam), trigger, false); err != nil {
		t.Errorf("queue-wall-to-detail lower seam %v: %v", lowerSeam, err)
	}
	if err := checkMotion(sampleSeq("detail-to-queue-wall", lowerSeam), trigger, false); err != nil {
		t.Errorf("detail-to-queue-wall lower seam %v: %v", lowerSeam, err)
	}

	// Apple Library album SearchReady 4-figure synchronized fade (guards #499/#181/#238).
	libMeta := loadMeta("library-album-ready")
	if libMeta.Renderer != gpu || libMeta.TriggerFrame != trigger || len(libMeta.StatROIs) != 4 {
		t.Fatalf("library-album-ready: unexpected capture meta %+v", libMeta)
	}
	statSeqs := make([][][]byte, 4)
	for i, rawROI := range libMeta.StatROIs {
		roi, err := parsePixelROI(rawROI)
		if err != nil {
			t.Fatalf("library-album-ready stat ROI %d (%q): %v", i, rawROI, err)
		}
		statSeqs[i] = sampleSeq("library-album-ready", roi)
	}
	if err := checkStatLockstep(statSeqs, trigger); err != nil {
		t.Errorf("library-album-ready stat lockstep: %v", err)
	}

	check("theme-switch", image.Rect(0, 0, 110, 400))     // sidebar
	check("settings-tabs", image.Rect(240, 45, 620, 370)) // scrolling form, not tab highlight
}

func parsePixelROI(raw string) (image.Rectangle, error) {
	parts := strings.Split(strings.TrimSpace(raw), ",")
	if len(parts) != 4 {
		return image.Rectangle{}, fmt.Errorf("want x,y,w,h, got %q", raw)
	}
	var vals [4]int
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return image.Rectangle{}, err
		}
		vals[i] = n
	}
	if vals[2] <= 0 || vals[3] <= 0 {
		return image.Rectangle{}, fmt.Errorf("empty ROI %q", raw)
	}
	return image.Rect(vals[0], vals[1], vals[0]+vals[2], vals[1]+vals[3]), nil
}

// checkStatLockstep verifies that sibling hero figures resolving together on
// SearchReady do not snap on frame 1, flash mid-transition, skip intermediate
// fade frames, or desynchronize across columns (PR #499).
func checkStatLockstep(seqs [][][]byte, trigger int) error {
	if len(seqs) < 2 {
		return fmt.Errorf("need at least 2 stat columns, got %d", len(seqs))
	}
	nFrames := len(seqs[0])
	if trigger < 1 || trigger+6 >= nFrames {
		return fmt.Errorf("insufficient frames (%d) for trigger %d", nFrames, trigger)
	}
	bases := make([]float64, len(seqs))
	intermediate := make([]int, len(seqs))
	for i, seq := range seqs {
		if len(seq) != nFrames {
			return fmt.Errorf("column %d frame count %d != %d", i, len(seq), nFrames)
		}
		src, dst := seq[trigger-1], seq[nFrames-1]
		if pre := motionDiff(seq[0], src); pre > 1.0 {
			return fmt.Errorf("column %d pre-trigger drift %.2f", i, pre)
		}
		if tail := motionDiff(seq[nFrames-2], dst); tail > 1.0 {
			return fmt.Errorf("column %d unsettled tail %.2f", i, tail)
		}
		base := motionDiff(src, dst)
		if base < 0.8 {
			return fmt.Errorf("column %d has no visible settled change (diff=%.2f)", i, base)
		}
		bases[i] = base
	}
	for frame := trigger; frame < nFrames; frame++ {
		ratios := make([]float64, len(seqs))
		lo, hi := 2.0, -1.0
		for i, seq := range seqs {
			rem := motionDiff(seq[frame], seq[nFrames-1]) / bases[i]
			ratios[i] = rem
			if rem > 0.12 && rem < 0.88 && frame < nFrames-2 {
				intermediate[i]++
			}
			if frame == trigger && rem < 0.70 {
				return fmt.Errorf("F%d column %d snapped early: remaining=%.2f < 0.70 (all=%v)", frame, i, rem, ratios)
			}
			if frame > trigger && frame <= trigger+2 && rem < 0.50 {
				return fmt.Errorf("F%d column %d snapped inside enter-delay trough: remaining=%.2f < 0.50 (all=%v)", frame, i, rem, ratios)
			}
			lo = min(lo, rem)
			hi = max(hi, rem)
		}
		maxSpread := 0.30
		if frame <= trigger+3 {
			maxSpread = 0.25
		}
		if hi-lo > maxSpread {
			return fmt.Errorf("F%d columns desynced: remaining=%v spread=%.2f > %.2f", frame, ratios, hi-lo, maxSpread)
		}
	}
	for i, count := range intermediate {
		if count < 2 {
			return fmt.Errorf("column %d skipped fade transition: only %d intermediate frames (want >= 2)", i, count)
		}
	}
	return nil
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
	const stride = 2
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

func TestStatLockstepRejectsSingleSnappingColumn(t *testing.T) {
	t.Parallel()
	// 12 frames, trigger=2: normal columns stay near src(20) at F2/F4, fade at F5..F9, settle at dst(100).
	normal := func() [][]byte {
		return [][]byte{
			{20}, {20}, // F0, F1 pre-trigger
			{22}, {25}, {30}, {40}, {55}, {70}, {82}, {92}, {100}, {100},
		}
	}
	if err := checkStatLockstep([][][]byte{normal(), normal(), normal(), normal()}, 2); err != nil {
		t.Fatalf("expected synchronized columns to pass, got: %v", err)
	}
	// 1. Inject PR #499 regression: column 0 snaps immediately to dst(100) on F2.
	snapped := normal()
	for f := 2; f < len(snapped); f++ {
		snapped[f] = []byte{100}
	}
	if err := checkStatLockstep([][][]byte{snapped, normal(), normal(), normal()}, 2); err == nil {
		t.Error("checkStatLockstep missed column 0 snapping to settled on trigger frame")
	}
	// 2. Single-frame flash on trigger+1 that reverts on trigger+2 must also fail.
	flash := normal()
	flash[3] = []byte{100}
	if err := checkStatLockstep([][][]byte{flash, normal(), normal(), normal()}, 2); err == nil {
		t.Error("checkStatLockstep missed single-frame flash at trigger+1")
	}
	// 3. Delayed simultaneous snap across all 4 columns (zero intermediate fade) must fail.
	delayedSnap := func() [][]byte {
		return [][]byte{
			{20}, {20},
			{20}, {20}, {20}, {20}, {20}, {20}, {20}, {20}, {100}, {100},
		}
	}
	if err := checkStatLockstep([][][]byte{delayedSnap(), delayedSnap(), delayedSnap(), delayedSnap()}, 2); err == nil {
		t.Error("checkStatLockstep missed delayed simultaneous snap with zero intermediate fade")
	}
}
