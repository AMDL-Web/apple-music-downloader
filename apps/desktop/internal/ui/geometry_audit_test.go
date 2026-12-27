//go:build !js && !race

package ui

import (
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
)

// TestGeometryAudit is a single-revision review tool. It reuses
// the live GPU scene inventory without changing its manifest or pass/fail
// policy. Findings are advisory. A broken capture must still fail the run.
func TestGeometryAudit(t *testing.T) {
	dir := os.Getenv("AMDL_GEOMETRY_AUDIT_OUT")
	if dir == "" {
		t.Skip("set AMDL_GEOMETRY_AUDIT_OUT to inspect settled desktop scenes")
	}
	ui.TakeTurn(t)
	scale := gpuDiffScale(t, 2)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	selector := strings.TrimSpace(os.Getenv(gpuDiffScenesEnv))
	if selector == "" {
		selector = "desktop"
	}
	filter := parseGPUDiffSceneFilter(selector)
	allCaptions := len(filter) == 0 || filter["desktop"] || filter["caption"]
	themes := parseGPUDiffThemes(os.Getenv(gpuDiffThemeEnv))
	report := auditReport{
		Scale: scale, Locale: gpuDiffLocale(), Themes: themes,
		// Keep both JSON arrays iterable even on a clean, single-scene run.
		SkippedMotion: []string{}, Groups: []auditGroup{},
	}
	if !slices.Contains(locales.Supported, report.Locale) {
		t.Fatalf("unsupported locale %q", report.Locale)
	}
	var records []gpuDiffSceneRecord
	for _, th := range themes {
		if th != "dark" && th != "light" {
			t.Fatalf("unsupported theme %q", th)
		}
		s := &gpuDiffSession{t: t, listing: true, scale: scale, filter: filter, seenIDs: map[string]bool{}}
		if len(themes) > 1 {
			s.themeSuffix = "-" + th
		}
		s.inspect = func(tt *ui.Tester, o gpuDiffCaptureOpts) {
			id := o.ID + s.themeSuffix
			if slices.Contains(o.Tags, "motion") {
				report.SkippedMotion = append(report.SkippedMotion, id)
				return
			}
			report.scan(t, dir, id, tt, ui.TitleBar{})
		}
		s.run(th)
		records = append(records, s.records...)
		if allCaptions || strings.Contains(selector, "caption-") {
			auditTitleBars(t, th, scale, func(id string, tt *ui.Tester, bar ui.TitleBar) {
				full := id + s.themeSuffix
				if allCaptions || filter[id] || filter[full] {
					report.scan(t, dir, full, tt, bar)
					records = append(records, gpuDiffSceneRecord{ID: full, BaseID: id, Group: "caption"})
				}
			})
		}
	}
	if unmatched := unmatchedGPUDiffFilters(filter, records); len(unmatched) > 0 {
		t.Fatalf("unknown scene selector: %v", unmatched)
	}
	if len(report.Frames) == 0 {
		t.Fatal("no stationary scenes matched")
	}
	report.write(t, dir)
}

// The inventory normally has no system reservations. Sample both sides,
// a tall split band, partial-height controls and a short trailing band.
// These are inputs, not platform defaults or native pixel measurements.
func auditTitleBars(t *testing.T, theme string, scale float32, visit func(string, *ui.Tester, ui.TitleBar)) {
	probe := func(id string, tt *ui.Tester) {
		gpuDiffConfigureTester(tt, theme, scale, true)
		for i, bar := range []ui.TitleBar{
			{},
			{Height: 46, Right: 108, Bottom: 46}, {Height: 46, Left: 108, Bottom: 46},
			{Height: 66, Left: 44, Right: 92, Bottom: 66},
			{Height: 50, Left: 76, ControlsLeft: 12, Bottom: 32}, {Height: 34, Right: 136, Bottom: 34},
		} {
			tt.SetTitleBar(bar)
			// Wake idle-fading chrome without hovering a toolbar control.
			tt.MoveTo(ui.Point{X: 320 + float32(i), Y: 360})
			tt.Advance(time.Second)
			tt.Frame()
			visit(fmt.Sprintf("%s-L%g-R%g-H%g-B%g", id, bar.Left, bar.Right, bar.Height, bar.Bottom), tt, bar)
		}
	}
	a, _, st, _, _ := setupApp(t, remoteSettings(), mode.Remote)
	defer st.Close()
	a.Theme = theme
	a.Sync()
	probe("caption-setup", st)
	for _, w := range []float32{654, 1024} {
		app, tt := expandedPlayerTester(t, w, 732)
		app.Theme = theme
		app.Sync()
		app.Player.TogglePortraitPane(closedPane)
		probe(fmt.Sprintf("caption-player-%g", w), tt)
	}
}

type auditGroup struct {
	auditHit
	Scenes []string
	PNG    string  `json:",omitempty"`
	Crop   ui.Rect `json:",omitzero"`
}
type auditReport struct {
	Scale                         float32
	Locale                        string
	Themes, Frames, SkippedMotion []string
	Findings                      int
	Groups                        []auditGroup
}

func (r *auditReport) scan(t *testing.T, dir, id string, tt *ui.Tester, bar ui.TitleBar) {
	t.Helper()
	f := auditSnapshot(tt, bar, r.Scale)
	if len(f.Nodes) == 0 || f.Width <= 0 || f.Height <= 0 {
		t.Fatalf("%s: empty geometry snapshot", id)
	}
	r.Frames = append(r.Frames, id)
	for _, h := range f.inspect() {
		r.Findings++
		if i := slices.IndexFunc(r.Groups, func(g auditGroup) bool { return g.auditHit == h }); i >= 0 {
			r.Groups[i].Scenes = append(r.Groups[i].Scenes, id)
			continue
		}
		g := auditGroup{auditHit: h, Scenes: []string{id}}
		pixelBox := h.region(f.Scale, tt.Scene().Width, tt.Scene().Height)
		g.Crop = ui.Rect{X: float32(pixelBox.Min.X) / f.Scale, Y: float32(pixelBox.Min.Y) / f.Scale,
			W: float32(pixelBox.Dx()) / f.Scale, H: float32(pixelBox.Dy()) / f.Scale}
		if os.Getenv(testkit.SkipGPUTestsEnv) != "1" {
			g.PNG = fmt.Sprintf("region-%03d.png", len(r.Groups)+1)
			img := testkit.RenderRegion(t, tt, pixelBox)
			writeGPUDiffPNG(t, filepath.Join(dir, g.PNG), img)
		}
		r.Groups = append(r.Groups, g)
	}
}

func (h auditHit) region(scale float32, width, height int) image.Rectangle {
	a, b := h.Reference, h.Subject
	// Keep enough of the enclosing shell to see the end and both
	// adjacent edges at native detail, even on very wide fields.
	if h.Rule == "nested-insets" {
		if b.Center().X > a.Center().X {
			x := max(a.X, b.X-a.H)
			a.W, a.X = a.X+a.W-x, x
		} else {
			a.W = min(a.W, b.X+b.W+a.H-a.X)
		}
	}
	return image.Rect(
		int(math.Floor(float64((min(a.X, b.X)-12)*scale))),
		int(math.Floor(float64((min(a.Y, b.Y)-12)*scale))),
		int(math.Ceil(float64((max(a.X+a.W, b.X+b.W)+12)*scale))),
		int(math.Ceil(float64((max(a.Y+a.H, b.Y+b.H)+12)*scale))),
	).Intersect(image.Rect(0, 0, width, height))
}
