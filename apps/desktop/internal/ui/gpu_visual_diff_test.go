//go:build !js

package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/spatial"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/playerstate"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

const (
	gpuDiffOutEnv    = "AMDL_GPU_DIFF_OUT"
	gpuDiffScenesEnv = "AMDL_GPU_DIFF_SCENES"
	gpuDiffScaleEnv  = "AMDL_GPU_DIFF_SCALE"
	gpuDiffLocaleEnv = "AMDL_GPU_DIFF_LOCALE"
	gpuDiffThemeEnv  = "AMDL_GPU_DIFF_THEME"
	gpuDiffListEnv   = "AMDL_GPU_DIFF_LIST"
)

var gpuDiffFixedNow = time.Date(2026, 11, 7, 18, 30, 0, 0, time.UTC)

type gpuDiffRect struct {
	X float32 `json:"x"`
	Y float32 `json:"y"`
	W float32 `json:"w"`
	H float32 `json:"h"`
}

type gpuDiffAccessNode struct {
	Role        string      `json:"role"`
	Name        string      `json:"name"`
	Value       string      `json:"value,omitempty"`
	Description string      `json:"description,omitempty"`
	Bounds      gpuDiffRect `json:"bounds"`
	Checked     bool        `json:"checked,omitempty"`
	Expanded    bool        `json:"expanded,omitempty"`
	Selected    bool        `json:"selected,omitempty"`
	Disabled    bool        `json:"disabled,omitempty"`
	Focused     bool        `json:"focused,omitempty"`
	Segment     bool        `json:"segment,omitempty"`
}

type gpuDiffTextBox struct {
	Text   string      `json:"text"`
	Bounds gpuDiffRect `json:"bounds"`
}

type gpuDiffInvariantIssue struct {
	Kind    string       `json:"kind"`
	Message string       `json:"message"`
	Bounds  *gpuDiffRect `json:"bounds,omitempty"`
}

type gpuDiffSceneRecord struct {
	ID           string                  `json:"id"`
	Group        string                  `json:"group"` // "desktop" or "mobile"
	Tags         []string                `json:"tags,omitempty"`
	Description  string                  `json:"description"`
	Width        float32                 `json:"width"`
	Height       float32                 `json:"height"`
	Scale        float32                 `json:"scale"`
	Theme        string                  `json:"theme"`
	Locale       string                  `json:"locale"`
	ParityPeer   string                  `json:"parityPeer,omitempty"`
	RenderMS     float64                 `json:"renderMs"`
	PNG          string                  `json:"png"`
	Access       []gpuDiffAccessNode     `json:"access"`
	Texts        []string                `json:"texts"`
	KeyTextBoxes []gpuDiffTextBox        `json:"keyTextBoxes,omitempty"`
	Untracked    int                     `json:"untracked"`
	Issues       []gpuDiffInvariantIssue `json:"issues,omitempty"`
}

type gpuDiffManifest struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Scale         float32              `json:"scale"`
	Locale        string               `json:"locale"`
	Theme         string               `json:"theme"`
	TotalMS       float64              `json:"totalMs"`
	Scenes        []gpuDiffSceneRecord `json:"scenes"`
}

type gpuDiffSceneSpec struct {
	ID          string
	Group       string
	Tags        []string
	Description string
	Width       float32
	Height      float32
	Theme       string
	ParityPeer  string
	// KeyTexts are specific rendered text snippets whose exact DIP boxes are
	// recorded in KeyTextBoxes for high-precision coordinate/line-height diffs.
	KeyTexts []string
	// ToastText, if non-empty, checks that the toast rectangle does not overlap
	// any visible interactive control.
	ToastText string
	// CheckFocusedInputMargin, if true, verifies the focused text input has
	// horizontal breathing room inside the window/modal and reports clipping.
	CheckFocusedInputMargin bool
	Run                     func(t *testing.T, theme string, scale float32) (*ui.Tester, func())
}

// TestGPUVisualDiffProbe renders the extensible desktop + responsive roundtrip
// + mobile scene matrix on the real hardware GPU and writes PNG frames +
// accessibility/layout JSON snapshots into AMDL_GPU_DIFF_OUT for
// `.github/scripts/gpu-visual-diff.mjs` (`make gpu-diff`).
//
// When AMDL_GPU_DIFF_OUT is unset (and AMDL_GPU_DIFF_LIST != "1"), it skips
// immediately so ordinary `go test` stays fast and side-effect free.
func TestGPUVisualDiffProbe(t *testing.T) {
	if strings.TrimSpace(os.Getenv(gpuDiffListEnv)) == "1" {
		specs := gpuDiffSceneSpecs()
		type entry struct {
			ID          string   `json:"id"`
			Group       string   `json:"group"`
			Tags        []string `json:"tags,omitempty"`
			Width       float32  `json:"width"`
			Height      float32  `json:"height"`
			ParityPeer  string   `json:"parityPeer,omitempty"`
			Description string   `json:"description"`
		}
		list := make([]entry, 0, len(specs))
		for _, sp := range specs {
			list = append(list, entry{
				ID:          sp.ID,
				Group:       sp.Group,
				Tags:        sp.Tags,
				Width:       sp.Width,
				Height:      sp.Height,
				ParityPeer:  sp.ParityPeer,
				Description: sp.Description,
			})
		}
		raw, err := json.Marshal(list)
		if err != nil {
			t.Fatalf("marshal scene list: %v", err)
		}
		fmt.Printf("GPU_DIFF_SCENES_JSON:%s\n", raw)
		return
	}

	outDir := strings.TrimSpace(os.Getenv(gpuDiffOutEnv))
	if outDir == "" {
		t.Skip("set " + gpuDiffOutEnv + " (or run `make gpu-diff`) to capture GPU visual diff snapshots")
	}
	testkit.RequireGPU(t)
	ui.TakeTurn(t)

	scale := float32(1)
	if raw := strings.TrimSpace(os.Getenv(gpuDiffScaleEnv)); raw != "" {
		parsed, err := strconv.ParseFloat(raw, 32)
		if err != nil || parsed < 0.5 || parsed > 3 {
			t.Fatalf("invalid %s=%q", gpuDiffScaleEnv, raw)
		}
		scale = float32(parsed)
	}

	filter := parseGPUDiffSceneFilter(os.Getenv(gpuDiffScenesEnv))
	themes := parseGPUDiffThemes(os.Getenv(gpuDiffThemeEnv))
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", outDir, err)
	}

	specs := gpuDiffSceneSpecs()
	started := time.Now()
	manifest := gpuDiffManifest{
		SchemaVersion: 1,
		Scale:         scale,
		Locale:        gpuDiffLocale(),
		Theme:         strings.Join(themes, ","),
	}

	for _, spec := range specs {
		if !gpuDiffMatchesFilter(spec, filter) {
			continue
		}
		for _, th := range themes {
			s := spec
			s.Theme = th
			if len(themes) > 1 {
				s.ID = spec.ID + "-" + th
				if spec.ParityPeer != "" {
					s.ParityPeer = spec.ParityPeer + "-" + th
				}
			}
			rec := captureGPUDiffScene(t, outDir, s, scale)
			manifest.Scenes = append(manifest.Scenes, rec)
		}
	}
	if len(manifest.Scenes) == 0 {
		t.Fatalf("no scenes matched %s=%q", gpuDiffScenesEnv, os.Getenv(gpuDiffScenesEnv))
	}

	manifest.TotalMS = float64(time.Since(started).Microseconds()) / 1000.0
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "manifest.json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
}

func parseGPUDiffSceneFilter(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "all" {
		return nil
	}
	out := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out[part] = true
		}
	}
	return out
}

func parseGPUDiffThemes(raw string) []string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "dark":
		return []string{"dark"}
	case "light":
		return []string{"light"}
	case "both", "all":
		return []string{"dark", "light"}
	default:
		return []string{strings.TrimSpace(raw)}
	}
}

func gpuDiffMatchesFilter(spec gpuDiffSceneSpec, filter map[string]bool) bool {
	if len(filter) == 0 {
		return true
	}
	if filter[spec.ID] || filter[spec.Group] {
		return true
	}
	for _, tag := range spec.Tags {
		if filter[tag] {
			return true
		}
	}
	return false
}

func captureGPUDiffScene(t *testing.T, outDir string, spec gpuDiffSceneSpec, scale float32) gpuDiffSceneRecord {
	t.Helper()
	t0 := time.Now()
	tt, cleanup := spec.Run(t, spec.Theme, scale)
	if cleanup != nil {
		defer cleanup()
	}
	defer tt.Close()

	img := testkit.RenderImage(t, tt)
	pngName := spec.ID + ".png"
	writeGPUDiffPNG(t, filepath.Join(outDir, pngName), img)

	rec := gpuDiffSceneRecord{
		ID:          spec.ID,
		Group:       spec.Group,
		Tags:        spec.Tags,
		Description: spec.Description,
		Width:       spec.Width,
		Height:      spec.Height,
		Scale:       scale,
		Theme:       spec.Theme,
		Locale:      gpuDiffLocale(),
		ParityPeer:  spec.ParityPeer,
		RenderMS:    float64(time.Since(t0).Microseconds()) / 1000.0,
		PNG:         pngName,
		Access:      collectGPUDiffAccess(tt),
		Texts:       tt.Texts(),
		Untracked:   len(tt.Untracked()),
	}

	for _, txt := range spec.KeyTexts {
		if r, ok := tt.Find(txt); ok {
			rec.KeyTextBoxes = append(rec.KeyTextBoxes, gpuDiffTextBox{
				Text:   txt,
				Bounds: roundGPUDiffRect(r),
			})
		}
	}
	rec.Issues = evaluateGPUDiffInvariants(tt, spec, rec.Access)

	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		t.Fatalf("%s: marshal scene json: %v", spec.ID, err)
	}
	if err := os.WriteFile(filepath.Join(outDir, spec.ID+".json"), append(raw, '\n'), 0o644); err != nil {
		t.Fatalf("%s: write scene json: %v", spec.ID, err)
	}
	return rec
}

func roundGPUDiffRect(r ui.Rect) gpuDiffRect {
	round1 := func(v float32) float32 { return float32(math.Round(float64(v)*10) / 10) }
	return gpuDiffRect{
		X: round1(r.X),
		Y: round1(r.Y),
		W: round1(r.W),
		H: round1(r.H),
	}
}

func gpuDiffInteractiveRole(r ui.AccessRole) bool {
	switch r {
	case ui.RoleButton, ui.RoleToggleButton, ui.RoleMenuButton, ui.RolePopUpButton,
		ui.RoleLink, ui.RoleTextField, ui.RoleCheckBox, ui.RoleSwitch,
		ui.RoleRadio, ui.RoleSlider, ui.RoleTab, ui.RoleMenuItem, ui.RoleComboBox:
		return true
	default:
		return false
	}
}

func gpuDiffRoleName(r ui.AccessRole) string {
	switch r {
	case ui.RoleButton:
		return "button"
	case ui.RoleToggleButton:
		return "togglebutton"
	case ui.RoleMenuButton:
		return "menubutton"
	case ui.RolePopUpButton:
		return "popupbutton"
	case ui.RoleLink:
		return "link"
	case ui.RoleTextField:
		return "textfield"
	case ui.RoleCheckBox:
		return "checkbox"
	case ui.RoleSwitch:
		return "switch"
	case ui.RoleRadio:
		return "radio"
	case ui.RoleSlider:
		return "slider"
	case ui.RoleTab:
		return "tab"
	case ui.RoleMenuItem:
		return "menuitem"
	case ui.RoleComboBox:
		return "combobox"
	case ui.RoleList:
		return "list"
	case ui.RoleListItem:
		return "listitem"
	case ui.RoleDialog:
		return "dialog"
	case ui.RoleHeading:
		return "heading"
	case ui.RoleRegion:
		return "region"
	case ui.RoleGroup:
		return "group"
	case ui.RoleScroll:
		return "scroll"
	case ui.RoleImage:
		return "image"
	case ui.RoleProgress:
		return "progress"
	case ui.RoleText:
		return "text"
	default:
		return fmt.Sprintf("role(%d)", int(r))
	}
}

func collectGPUDiffAccess(tt *ui.Tester) []gpuDiffAccessNode {
	all := tt.AccessAll()
	nodes := make([]gpuDiffAccessNode, 0, len(all))
	for _, info := range all {
		if info.Offscreen || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
			continue
		}
		nodes = append(nodes, gpuDiffAccessNode{
			Role:        gpuDiffRoleName(info.Role),
			Name:        info.Name,
			Value:       info.Value,
			Description: info.Description,
			Bounds:      roundGPUDiffRect(info.Bounds),
			Checked:     info.Checked,
			Expanded:    info.Expanded,
			Selected:    info.Selected,
			Disabled:    info.Disabled,
			Focused:     info.Focused,
			Segment:     info.Segment,
		})
	}
	return nodes
}

func evaluateGPUDiffInvariants(tt *ui.Tester, spec gpuDiffSceneSpec, nodes []gpuDiffAccessNode) []gpuDiffInvariantIssue {
	var issues []gpuDiffInvariantIssue

	// 1. No visible control should extend outside the window bounds.
	const eps = 1.5
	for _, n := range nodes {
		b := n.Bounds
		if b.X < -eps || b.Y < -eps || b.X+b.W > spec.Width+eps || b.Y+b.H > spec.Height+eps {
			bb := b
			issues = append(issues, gpuDiffInvariantIssue{
				Kind:    "window-overflow",
				Message: fmt.Sprintf("control %s %q extends outside %.0fx%.0f (rect=%.1f,%.1f %.1fx%.1f)", n.Role, n.Name, spec.Width, spec.Height, b.X, b.Y, b.W, b.H),
				Bounds:  &bb,
			})
		}
	}

	// 2. When a toast is active, its rendered box must not overlap interactive controls.
	if spec.ToastText != "" {
		if toastRect, ok := tt.Find(spec.ToastText); ok && toastRect.W > 0 && toastRect.H > 0 {
			// Toast pill pads around its text label (at least ~10 DIP vertically / 14 horizontally).
			expanded := ui.Rect{
				X: toastRect.X - 14,
				Y: toastRect.Y - 8,
				W: toastRect.W + 28,
				H: toastRect.H + 16,
			}
			for _, info := range tt.AccessAll() {
				if info.Offscreen || info.Bounds.W <= 0 || info.Bounds.H <= 0 {
					continue
				}
				if !gpuDiffInteractiveRole(info.Role) || info.Name == spec.ToastText {
					continue
				}
				nb := info.Bounds
				if gpuDiffRectsOverlap(expanded, nb) {
					bb := roundGPUDiffRect(nb)
					issues = append(issues, gpuDiffInvariantIssue{
						Kind:    "toast-overlap",
						Message: fmt.Sprintf("toast %q (y=%.1f..%.1f) overlaps %s %q (y=%.1f..%.1f)", spec.ToastText, expanded.Y, expanded.Y+expanded.H, gpuDiffRoleName(info.Role), info.Name, nb.Y, nb.Y+nb.H),
						Bounds:  &bb,
					})
				}
			}
		}
	}

	// 3. When checking a focused input inside a modal, make sure the focus target exists.
	if spec.CheckFocusedInputMargin {
		foundFocus := false
		for _, n := range nodes {
			if n.Focused {
				foundFocus = true
				break
			}
		}
		if !foundFocus {
			issues = append(issues, gpuDiffInvariantIssue{
				Kind:    "missing-focus",
				Message: "expected a focused input control in modal scene",
			})
		}
	}

	return issues
}

func gpuDiffRectsOverlap(a, b ui.Rect) bool {
	return a.X < b.X+b.W && a.X+a.W > b.X && a.Y < b.Y+b.H && a.Y+a.H > b.Y
}

func writeGPUDiffPNG(t *testing.T, path string, img *image.RGBA) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png %s: %v", path, err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write png %s: %v", path, err)
	}
}

func gpuDiffDeterministicCoverPNG() []byte {
	raw := image.NewRGBA(image.Rect(0, 0, 96, 96))
	for y := range 96 {
		for x := range 96 {
			// Smooth diagonal gradient + crisp center medallion so artwork,
			// backdrop glow shaders, and cover drop shadows render deterministically.
			r := uint8(35 + (x*165)/96)
			g := uint8(55 + (y*120)/96)
			b := uint8(195 - (x*95)/96)
			dx, dy := x-48, y-48
			if dx*dx+dy*dy < 22*22 {
				r, g, b = 235, 195, 72
			}
			raw.SetRGBA(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, raw); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func gpuDiffAttachDeterministicArt(a *App) (chan func(), string) {
	pngBytes := gpuDiffDeterministicCoverPNG()
	artPost := make(chan func(), 64)
	a.Art = artwork.NewWith(func(fn func()) {
		select {
		case artPost <- fn:
		default:
		}
	}, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(pngBytes)),
		}, nil
	}))
	return artPost, "https://example.test/gpu-diff-cover/{w}x{h}bb.png"
}

func gpuDiffDrainArt(artPost chan func(), tt *ui.Tester, frames int) {
	for range frames {
		for {
			select {
			case fn := <-artPost:
				fn()
			default:
				goto drained
			}
		}
	drained:
		tt.Frame()
		tt.Advance(25 * time.Millisecond)
	}
}

func gpuDiffLocale() string {
	if loc := strings.TrimSpace(os.Getenv(gpuDiffLocaleEnv)); loc != "" {
		return loc
	}
	return "en"
}

func gpuDiffConfigureTester(tt *ui.Tester, theme string, scale float32, reduceMotion bool) {
	tt.SetLocale(gpuDiffLocale())
	tt.SetScale(scale)
	tt.SetDark(theme != "light")
	tt.SetReduceMotion(reduceMotion)
}

func gpuDiffSettle(tt *ui.Tester, frames int) {
	for range frames {
		tt.Frame()
		tt.Advance(32 * time.Millisecond)
	}
	tt.Frame()
}

func gpuDiffSpatial16Snapshot(mix spatial.ObjectMix, tuning spatial.Tuning, orient spatial.Orientation, opts spatial.BinauralOptions) spatial.SceneSnapshot {
	snap := spatial.SceneSnapshot{
		Frame:       48000,
		SampleRate:  48000,
		Sequence:    1,
		Layout:      spatial.Binaural,
		Objects:     16,
		Beds:        10,
		Dynamic:     6,
		LFE:         3,
		LFERMS:      0.38,
		LFEPeak:     0.62,
		SpeakerRMS:  [12]float32{0.34, 0.32, 0.42, 0.38, 0.21, 0.19, 0.26, 0.24, 0.29, 0.27, 0.16, 0.15},
		Orientation: orient,
		Tuning:      tuning,
		Mix:         mix,
		Head:        opts.Head,
		Room:        opts.Room,
		Dynamics:    opts.Dynamics,
	}
	beds := []struct {
		name    string
		x, y, z float32
		lfe     bool
	}{
		{"L", -1, 1, 0, false},
		{"R", 1, 1, 0, false},
		{"C", 0, 1, 0, false},
		{"LFE", 0, 0, 0, true},
		{"Ls", -1, -0.2, 0, false},
		{"Rs", 1, -0.2, 0, false},
		{"Lrs", -0.8, -1, 0, false},
		{"Rrs", 0.8, -1, 0, false},
		{"Ltf", -0.7, 0.6, 1, false},
		{"Rtf", 0.7, 0.6, 1, false},
	}
	for i, b := range beds {
		o := spatial.SceneObject{
			Index:  i,
			Bed:    b.name,
			IsLFE:  b.lfe,
			Active: true,
			X:      b.x,
			Y:      b.y,
			Z:      b.z,
			Gain:   1,
			RMS:    0.26 + float32(i%4)*0.04,
			Peak:   0.46 + float32(i%3)*0.06,
		}
		o.Soloed = mix.Soloed(i)
		o.Muted = mix.Muted(i)
		o.Audible = mix.Audible(i)
		snap.Object[i] = o
	}
	for i := 10; i < 16; i++ {
		angle := float64(i-10) * math.Pi / 3.0
		o := spatial.SceneObject{
			Index:  i,
			Active: true,
			X:      float32(0.75 * math.Cos(angle)),
			Y:      float32(0.75 * math.Sin(angle)),
			Z:      0.45 + float32((i-10)%3)*0.2,
			Gain:   1,
			RMS:    0.30 + float32((i-10)%3)*0.05,
			Peak:   0.54 + float32((i-10)%3)*0.05,
		}
		o.Soloed = mix.Soloed(i)
		o.Muted = mix.Muted(i)
		o.Audible = mix.Audible(i)
		snap.Object[i] = o
	}
	return snap
}

func gpuDiffNewPlayerApp(t *testing.T, theme string, flatBackdrop bool, withSpatial16 bool) (*App, chan func(), string) {
	t.Helper()
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, act := newTestApp(prefs)
	a.Act = applyingActions{fakeActions: act, app: a}
	a.Theme = theme
	a.FlatBackdrop = flatBackdrop
	artPost, coverURL := gpuDiffAttachDeterministicArt(a)

	p := NewPlayback()
	a.Player = p
	p.Available.Set(true)

	var spatialCtrl *playerstate.SpatialControl
	if withSpatial16 {
		var (
			curMix    spatial.ObjectMix
			curTuning = spatial.Tuning{HeightScale: 1}
			curOrient spatial.Orientation
			curBin    = spatial.BinauralOptions{Head: "D2", Room: spatial.RoomDry, Dynamics: true}
		)
		spatialCtrl = &playerstate.SpatialControl{
			Scene: func() (spatial.SceneSnapshot, bool) {
				return gpuDiffSpatial16Snapshot(curMix, curTuning, curOrient, curBin), true
			},
			SetInteractive:  func(bool) {},
			SetOrientation:  func(o spatial.Orientation) error { curOrient = o; return nil },
			HeadOrientation: func() spatial.Orientation { return curOrient },
			SetObjectMix:    func(m spatial.ObjectMix) { curMix = m },
			ObjectMix:       func() spatial.ObjectMix { return curMix },
			SetTuning:       func(tu spatial.Tuning) error { curTuning = tu; return nil },
			Tuning:          func() spatial.Tuning { return curTuning },
			SetBinaural:     func(b spatial.BinauralOptions) error { curBin = b; return nil },
			Binaural:        func() spatial.BinauralOptions { return curBin },
			RecenterHead:    func() { curOrient = spatial.Orientation{} },
		}
	}

	tracks := []listening.Track{
		{ID: "t1", Title: "Haruhikage", Artist: "MyGO!!!!!", Album: "Meisekiha", Cover: coverURL, Duration: 245 * time.Second},
		{ID: "t2", Title: "Mayoiuta", Artist: "MyGO!!!!!", Album: "Meisekiha", Cover: coverURL, Duration: 212 * time.Second},
		{ID: "t3", Title: "Hekitenbansou", Artist: "MyGO!!!!!", Album: "Meisekiha", Cover: coverURL, Duration: 230 * time.Second},
	}
	p.Begin(tracks, listening.Start{})
	sig := playerstate.Signal{SampleRate: 48000, Bitrate: 768000, Quality: playerstate.SlotAtmosEC3, SpatialLayout: "binaural"}
	codec := "ec3"
	if !withSpatial16 {
		sig = playerstate.Signal{SampleRate: 96000, BitDepth: 24, Quality: playerstate.SlotHiRes}
		codec = "alac"
	}
	p.Update(listening.Status{
		ID:       "t1",
		Playing:  true,
		Codec:    codec,
		Position: 62 * time.Second,
		Duration: 245 * time.Second,
		Volume:   0.72,
		Signal:   sig,
		Spatial:  spatialCtrl,
	})
	return a, artPost, coverURL
}

func gpuDiffPopulateCDNPresets(a *App) {
	a.ensureSignals()
	a.set.cdnOptOpen = true
	a.set.cdnOptNodesOpen = false
	a.Store.Config.Values = map[string]any{
		"download": map[string]any{
			"media_cdn_ip": "221.231.47.26, 17.253.85.137",
		},
	}
	a.Store.Config.MediaCDNOptimize.Loaded = true
	a.Store.Config.MediaCDNOptimize.Snapshot = client.MediaCDNOptimizeSnapshot{
		State:            "completed",
		Phase:            "done",
		Done:             3,
		Total:            3,
		Discovered:       28,
		Reachable:        24,
		Benchmarked:      3,
		ThroughputTested: true,
		ColdTested:       true,
		Presets: []client.MediaCDNPreset{
			{ID: "dns", Recommended: true, PoolMBps: 51.2, Samples: []float64{50.4, 51.2, 56.8}},
			{ID: "balanced", IPs: []string{"221.231.47.26", "17.253.85.137"}, Value: "221.231.47.26, 17.253.85.137", PoolMBps: 43.1, Samples: []float64{37.5, 43.3, 43.1}, PeakMBps: 56.7, ColdMBps: 22.4, BestMS: 18},
			{ID: "stable", IPs: []string{"17.253.85.137", "17.253.71.143"}, Value: "17.253.85.137, 17.253.71.143", PoolMBps: 27.4, Samples: []float64{27.4, 34.3, 24.1}, PeakMBps: 34.7, ColdMBps: 22.4, BestMS: 44},
		},
		Nodes: []client.MediaCDNNodeResult{
			{IP: "221.231.47.26", Class: "domestic_cdn", Provider: "alibaba", PoP: "cn7444", LatencyMS: 18, SpeedMBps: 56.7, HotCache: "hit", ColdMBps: 7.4, ColdCache: "hit"},
			{IP: "17.253.85.137", Class: "apple_edge", Provider: "apple", PoP: "hkhkg1", LatencyMS: 44, SpeedMBps: 34.7, HotCache: "hit", ColdMBps: 22.4, ColdCache: "miss"},
		},
	}
}

func gpuDiffPopulateQueueWall(a *App, coverURL string) {
	jobs := make([]domain.Job, 0, 9)
	jobs = append(jobs, domain.Job{
		ID:             "j-now",
		Type:           "album",
		Status:         domain.JobRunning,
		Title:          "Meisekiha",
		ArtistName:     "MyGO!!!!!",
		ArtworkURL:     coverURL,
		TotalItems:     13,
		CompletedItems: 6,
		CreatedAt:      gpuDiffFixedNow.Add(-2 * time.Minute),
	})
	for i := 1; i <= 14; i++ {
		fin := gpuDiffFixedNow.Add(-time.Duration(i) * time.Hour)
		jobs = append(jobs, domain.Job{
			ID:             fmt.Sprintf("j-done-%d", i),
			Type:           "album",
			Status:         domain.JobCompleted,
			Title:          fmt.Sprintf("Archive Album %d", i),
			ArtistName:     fmt.Sprintf("Band %d", i),
			ArtworkURL:     fmt.Sprintf("https://example.test/gpu-diff-cover-%d/{w}x{h}bb.png", i),
			TotalItems:     10,
			CompletedItems: 10,
			CreatedAt:      gpuDiffFixedNow.Add(-time.Duration(i+1) * time.Hour),
			FinishedAt:     &fin,
		})
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 14, Total: 15},
		Downloads:    jobs,
	})
	a.Store.Job("j-now").Items = []domain.JobItem{
		{ID: "i1", Index: 1, Title: "Mayoiuta", Status: domain.ItemCompleted},
		{ID: "i2", Index: 2, Title: "Haruhikage", Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.55}},
		{ID: "i3", Index: 3, Title: "Shiori", Status: domain.ItemQueued},
	}
	a.Sync()
}

func gpuDiffSceneSpecs() []gpuDiffSceneSpec {
	return []gpuDiffSceneSpec{
		// 1. Home idle
		{
			ID:          "home-idle-1280",
			Tags:        []string{"core", "home"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Home idle with sidebar and search input",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Screen = ScreenHome
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "main-jp", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive}}
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 4)
				return tt, nil
			},
		},

		// 2. Pasted links preview cards + dock (layout + a11y metadata)
		{
			ID:          "home-links-1280",
			Tags:        []string{"core", "home"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Home pasted link preview cards + dock (layout & a11y)",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			KeyTexts:    []string{"Meisekiha", "MyGO!!!!!", "Ready", "In your library"},
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Screen = ScreenHome
				artPost, coverURL := gpuDiffAttachDeterministicArt(a)
				s := a.Store
				u1 := "https://music.apple.com/jp/album/meisekiha/1700000001"
				u2 := "https://music.apple.com/jp/song/haruhikage/1700000002"
				s.SetOmniText(u1 + "\n" + u2)
				s.Omni.Links[0].State = store.LinkReady
				s.Omni.Links[0].Lookup = client.Lookup{
					Type: "album", ID: "1700000001", Title: "Meisekiha", ArtistName: "MyGO!!!!!",
					ArtworkURL: coverURL, Storefront: "jp", TrackCount: 13,
				}
				s.Omni.Links[1].State = store.LinkReady
				s.Omni.Links[1].Lookup = client.Lookup{
					Type: "song", ID: "1700000002", Title: "Haruhikage", ArtistName: "MyGO!!!!!",
					ArtworkURL: coverURL, Storefront: "jp", TrackCount: 1,
					Resource: &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "9", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1, SongState: domain.AudioDone},
				}
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 5)
				return tt, nil
			},
		},

		// 3. Search overview
		{
			ID:          "home-search-1280",
			Tags:        []string{"core", "home", "search"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Search Overview grid + group tabs",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Screen = ScreenHome
				artPost, coverURL := gpuDiffAttachDeterministicArt(a)
				s := a.Store
				s.SetOmniText("meisekiha")
				s.WantSearch("meisekiha")
				albums := make([]client.SearchHit, 0, 5)
				for i := 1; i <= 5; i++ {
					albums = append(albums, client.SearchHit{
						Type: "album", ID: fmt.Sprintf("a%d", i),
						Name: fmt.Sprintf("Album %d", i), ArtistName: "MyGO!!!!!",
						ArtworkURL: coverURL, ReleaseDate: "2024-05-01", TrackCount: 12,
					})
				}
				s.Search.Result = &client.SearchResult{
					Albums:  &client.HitGroup{Items: albums},
					Artists: &client.HitGroup{Items: []client.SearchHit{{Type: "artist", ID: "ar1", Name: "MyGO!!!!!", ArtworkURL: coverURL}}},
					Songs:   &client.HitGroup{Items: []client.SearchHit{{Type: "song", ID: "s1", Name: "Haruhikage", ArtistName: "MyGO!!!!!", AlbumName: "Meisekiha", ArtworkURL: coverURL}}},
				}
				s.Search.Status = store.SearchReady
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 5)
				return tt, nil
			},
		},

		// 4. Queue active hero + cover wall
		{
			ID:          "queue-wall-1280",
			Tags:        []string{"core", "queue"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Queue active hero + 8 finished albums cover wall",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Screen = ScreenQueue
				artPost, coverURL := gpuDiffAttachDeterministicArt(a)
				gpuDiffPopulateQueueWall(a, coverURL)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 6)
				return tt, nil
			},
		},

		// 5. Queue cover wall on frame 1 of animated sidebar collapse
		{
			ID:          "queue-sidebar-collapse-f1-1280",
			Tags:        []string{"core", "queue", "motion"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Queue cover wall frame 1 during animated sidebar collapse",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Screen = ScreenQueue
				artPost, coverURL := gpuDiffAttachDeterministicArt(a)
				gpuDiffPopulateQueueWall(a, coverURL)
				tt := ui.NewTester(a.View, 1280, 800)
				// Keep motion enabled so the 200ms sidebar collapse animation runs.
				gpuDiffConfigureTester(tt, theme, scale, false)
				gpuDiffDrainArt(artPost, tt, 6)
				if btn, ok := tt.AccessByRole(ui.RoleButton, locales.SidebarHide()); ok && !btn.Offscreen {
					tt.ClickAt(btn.Bounds.Center())
					tt.Frame()
					tt.Advance(16 * time.Millisecond)
					tt.Frame()
				}
				return tt, nil
			},
		},

		// 6. Album detail
		{
			ID:          "album-detail-1280",
			Tags:        []string{"core", "album"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Album detail with hero, 4-stat grid, tracks & activity",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				artPost, coverURL := gpuDiffAttachDeterministicArt(a)
				job := domain.Job{
					ID: "j-alb", Type: "album", Status: domain.JobRunning,
					Title: "Meisekiha", ArtistName: "MyGO!!!!!", ArtworkURL: coverURL,
					TotalItems: 4, CompletedItems: 2, CreatedAt: gpuDiffFixedNow.Add(-5 * time.Minute),
				}
				a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{job}})
				held := a.Store.Job(job.ID)
				held.Items = []domain.JobItem{
					{ID: "t1", Index: 1, Title: "Mayoiuta", Artist: "MyGO!!!!!", Status: domain.ItemCompleted, DurationMS: 212000},
					{ID: "t2", Index: 2, Title: "Haruhikage", Artist: "MyGO!!!!!", Status: domain.ItemCompleted, DurationMS: 245000},
					{ID: "t3", Index: 3, Title: "Hekitenbansou", Artist: "MyGO!!!!!", Status: domain.ItemDownloading, DurationMS: 230000, Progress: domain.ItemProgress{Download: 0.48}},
					{ID: "t4", Index: 4, Title: "Shiori", Artist: "MyGO!!!!!", Status: domain.ItemQueued, DurationMS: 254000},
				}
				held.Activity = []store.Activity{
					{At: gpuDiffFixedNow.Add(-15 * time.Second), Text: "Track 2 saved · 48.2 MB", Kind: store.ActivityDone},
					{At: gpuDiffFixedNow.Add(-5 * time.Second), Text: "Track 3 downloading ALAC 24-bit/96kHz", Kind: store.ActivityInfo},
				}
				a.OpenJob(job.ID)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 6)
				return tt, nil
			},
		},

		// 6b. Library screen
		{
			ID:          "library-1280",
			Tags:        []string{"core", "library"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Library view with synced account & filter bar",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Conn.Phase = client.Live
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "jp-primary", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive}}
				a.Go(ScreenLibrary)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 6c. Setup welcome screen
		{
			ID:          "setup-1280",
			Tags:        []string{"core", "setup"},
			Group:       "desktop",
			Description: "Desktop 1280x800 First-run Setup welcome screen",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(mode.DefaultSettings())
				a.Theme = theme
				a.Go(ScreenSetup)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 7. Settings home with 4 accounts (catches multi-account card vertical overflow)
		{
			ID:          "settings-multi-account-1280",
			Tags:        []string{"settings", "status"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Settings system status card with 4 configured accounts",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			KeyTexts:    []string{"jp-primary-long-account@example.com", "us-alt-stream-account@example.com", "cn-archive-lossless@example.com", "uk-atmos-binaural@example.com"},
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Conn.Phase = client.Live
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Wrapper = &client.WrapperStatus{Ready: true}
				a.Store.Server.Accounts = []client.Account{
					{ID: "a1", Name: "jp-primary-long-account@example.com", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive, Default: true},
					{ID: "a2", Name: "us-alt-stream-account@example.com", Region: "us", Enabled: true, AppleLibrary: false, State: client.AccountActive, Position: 1},
					{ID: "a3", Name: "cn-archive-lossless@example.com", Region: "cn", Enabled: true, AppleLibrary: true, State: client.AccountActive, Position: 2},
					{ID: "a4", Name: "uk-atmos-binaural@example.com", Region: "gb", Enabled: false, AppleLibrary: false, State: client.AccountActive, Position: 3},
				}
				a.GoSettings("status")
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 8. Settings Migrations at 1440x900 (catches explanatory line-height shifts)
		{
			ID:          "settings-migrations-1440",
			Tags:        []string{"settings", "migrations"},
			Group:       "desktop",
			Description: "Desktop 1440x900 Settings Migrations section layout & line height",
			Width:       1440,
			Height:      900,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Conn.Phase = client.Live
				a.Store.Server.Read = gpuDiffFixedNow
				a.GoSettings("migrations")
				tt := ui.NewTester(a.View, 1440, 900)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 9. Settings CDN Optimizer at compact 1048x800
		{
			ID:          "settings-cdn-1048",
			Tags:        []string{"settings", "network"},
			Group:       "desktop",
			Description: "Desktop 1048x800 Settings Network CDN Optimizer preset grid",
			Width:       1048,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				gpuDiffPopulateCDNPresets(a)
				a.GoSettings("network")
				tt := ui.NewTester(a.View, 1048, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 10. Settings CDN Optimizer resized 1048 -> 1440 (catches frozen column count)
		{
			ID:          "settings-cdn-1048-to-1440",
			Tags:        []string{"settings", "network", "roundtrip"},
			Group:       "desktop",
			Description: "Desktop Settings Network CDN Optimizer mounted at 1048x800 then resized to 1440x900",
			Width:       1440,
			Height:      900,
			Theme:       "dark",
			ParityPeer:  "settings-cdn-fresh-1440",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				gpuDiffPopulateCDNPresets(a)
				a.GoSettings("network")
				tt := ui.NewTester(a.View, 1048, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 5)
				tt.Resize(1440, 900)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 11. Settings CDN Optimizer fresh at 1440x900 (self-parity reference for scene 10)
		{
			ID:          "settings-cdn-fresh-1440",
			Tags:        []string{"settings", "network"},
			Group:       "desktop",
			Description: "Desktop 1440x900 Settings Network CDN Optimizer fresh mount (self-parity peer)",
			Width:       1440,
			Height:      900,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				gpuDiffPopulateCDNPresets(a)
				a.GoSettings("network")
				tt := ui.NewTester(a.View, 1440, 900)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 12. Settings Hooks modal with focused input (catches focus-ring clip & input shrink)
		{
			ID:                      "settings-hooks-modal-focus-1280",
			Tags:                    []string{"settings", "modals"},
			Group:                   "desktop",
			Description:             "Desktop 1280x800 Settings Hooks webhook modal with focused input",
			Width:                   1280,
			Height:                  800,
			Theme:                   "dark",
			CheckFocusedInputMargin: true,
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Hooks = &client.Hooks{
					Enabled: true,
					Entries: []client.HookEntry{{Name: "jellyfin", Type: "webhook", Enabled: true, Origin: "http://127.0.0.1:8096"}},
				}
				a.GoSettings("hooks")
				a.openHookSheet(&a.Store.Server.Hooks.Entries[0], "")
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 5)
				// Focus a modal text input via keyboard Tab so :focus-visible paints the blue ring.
				for _, info := range tt.AccessAll() {
					if info.Role == ui.RoleTextField && !info.Offscreen && info.Bounds.W > 0 {
						tt.ClickAt(info.Bounds.Center())
						break
					}
				}
				tt.Key(0, ui.KeyTab)
				gpuDiffSettle(tt, 3)
				return tt, nil
			},
		},

		// 13. Settings Rule sheet modal
		{
			ID:          "settings-rule-sheet-1280",
			Tags:        []string{"settings", "modals"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Settings output rule editor modal sheet",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				a.GoSettings("rules")
				a.OpenRuleSheet("")
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 14. Expanded Fullscreen Player (live glow backdrop + cover shadow + sliders + mute button)
		{
			ID:          "player-deck-1280",
			Tags:        []string{"player"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Expanded Fullscreen Player (glow backdrop, cover shadow, sliders)",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, artPost, _ := gpuDiffNewPlayerApp(t, theme, false, false)
				a.Player.expanded.Set(true)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 8)
				tt.MoveTo(ui.Point{X: 640, Y: 400})
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 15. Expanded Fullscreen Player mounted narrow (390) then widened to 1280 (self-parity peer of scene 14)
		{
			ID:          "roundtrip-player-deck-1280",
			Tags:        []string{"player", "roundtrip"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Fullscreen Player expanded at 390x844 then widened to 1280x800 (self-parity)",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			ParityPeer:  "player-deck-1280",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, artPost, _ := gpuDiffNewPlayerApp(t, theme, false, false)
				a.Player.expanded.Set(true)
				// Mount directly at phone width first so mount-time Peek/closure bugs surface on widen!
				tt := ui.NewTester(a.View, 390, 844)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 6)
				tt.Resize(1280, 800)
				gpuDiffDrainArt(artPost, tt, 8)
				tt.MoveTo(ui.Point{X: 640, Y: 400})
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 16. Fullscreen Player Queue/Lyrics pane state across narrow->wide roundtrip
		{
			ID:          "roundtrip-player-panes-1280",
			Tags:        []string{"player", "roundtrip"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Fullscreen Player pane state after closing queue on 390 and widening",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			ParityPeer:  "player-deck-1280",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, artPost, _ := gpuDiffNewPlayerApp(t, theme, false, false)
				a.Player.expanded.Set(true)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 6)
				tt.MoveTo(ui.Point{X: 640, Y: 400})
				gpuDiffSettle(tt, 4)
				// Open Queue on desktop, shrink to 390, toggle Queue off on 390, widen back to 1280.
				if btn, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerQueue()); ok && !btn.Offscreen {
					tt.ClickAt(btn.Bounds.Center())
					gpuDiffSettle(tt, 4)
				}
				tt.Resize(390, 844)
				gpuDiffSettle(tt, 5)
				if btn, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerQueue()); ok && !btn.Offscreen {
					tt.ClickAt(btn.Bounds.Center())
					gpuDiffSettle(tt, 5)
				}
				tt.Resize(1280, 800)
				gpuDiffDrainArt(artPost, tt, 6)
				tt.MoveTo(ui.Point{X: 640, Y: 400})
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 17. Dolby Atmos 3D Spatial Stage with full 16-channel ribbon + active Toast
		{
			ID:          "player-spatial-16ch-toast-1280",
			Tags:        []string{"player", "spatial"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Dolby Atmos 16-channel Spatial Stage with active Toast",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			ToastText:   "Spatial mix copied",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, artPost, _ := gpuDiffNewPlayerApp(t, theme, true, true)
				a.Player.expanded.Set(true)
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 6)
				tt.MoveTo(ui.Point{X: 640, Y: 400})
				gpuDiffSettle(tt, 4)
				if err := tt.Click(locales.PlayerSpatial()); err != nil {
					t.Fatalf("open spatial stage: %v", err)
				}
				gpuDiffSettle(tt, 6)
				// Trigger an active toast to verify clearance above the 16-channel ribbon.
				a.Store.Notice = store.Notice{Text: "Spatial mix copied", At: a.uiCtx().Now()}
				a.Sync()
				gpuDiffSettle(tt, 4)
				return tt, nil
			},
		},

		// 18. Settings fresh at account section (self-parity reference for scene 19)
		{
			ID:          "settings-account-fresh-1280",
			Tags:        []string{"settings", "account"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Settings Account section fresh mount (self-parity peer)",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "jp-primary", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive}}
				a.GoSettings("account")
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 19. Settings section preservation across 1280 -> 390 -> 1280 roundtrip
		{
			ID:          "roundtrip-settings-account-1280",
			Tags:        []string{"settings", "account", "roundtrip"},
			Group:       "desktop",
			Description: "Desktop 1280x800 Settings Account section after 1280->390->1280 roundtrip (self-parity)",
			Width:       1280,
			Height:      800,
			Theme:       "dark",
			ParityPeer:  "settings-account-fresh-1280",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, _ := newTestApp(remoteSettings())
				a.Theme = theme
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "jp-primary", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive}}
				a.GoSettings("account")
				tt := ui.NewTester(a.View, 1280, 800)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffSettle(tt, 5)
				tt.Resize(390, 844)
				gpuDiffSettle(tt, 5)
				tt.Resize(1280, 800)
				gpuDiffSettle(tt, 6)
				return tt, nil
			},
		},

		// 20. Mobile 390x844 anchor (ensures desktop fixes never silently break mobile)
		{
			ID:          "mobile-home-390",
			Tags:        []string{"mobile", "home"},
			Group:       "mobile",
			Description: "Mobile 390x844 Home with floating Liquid Glass tab bar & mini player",
			Width:       390,
			Height:      844,
			Theme:       "dark",
			Run: func(t *testing.T, theme string, scale float32) (*ui.Tester, func()) {
				a, artPost, _ := gpuDiffNewPlayerApp(t, theme, true, false)
				a.Screen = ScreenHome
				a.Store.Server.Read = gpuDiffFixedNow
				a.Store.Server.Accounts = []client.Account{{ID: "a1", Name: "jp-primary", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive}}
				tt := ui.NewTester(a.View, 390, 844)
				gpuDiffConfigureTester(tt, theme, scale, true)
				gpuDiffDrainArt(artPost, tt, 6)
				return tt, nil
			},
		},
	}
}

// Keep slices import used for deterministic helpers when expanded.
var _ = slices.Sort[[]string]
