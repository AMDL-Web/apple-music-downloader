//go:build !js

package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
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
)

// TestGeometryAudit is an optional single-revision review tool. It reuses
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
	themes := parseGPUDiffThemes(os.Getenv(gpuDiffThemeEnv))
	report := auditReport{Scale: scale, Locale: gpuDiffLocale(), Themes: themes}
	var records []gpuDiffSceneRecord
	for _, th := range themes {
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
		if len(filter) == 0 || filter["desktop"] || filter["caption"] {
			auditTitleBars(t, th, scale, func(id string, tt *ui.Tester, bar ui.TitleBar) {
				report.scan(t, dir, id+s.themeSuffix, tt, bar)
				records = append(records, gpuDiffSceneRecord{ID: id + s.themeSuffix, Group: "caption"})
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
		if os.Getenv(testkit.SkipGPUTestsEnv) != "1" {
			g.PNG = fmt.Sprintf("region-%03d.png", len(r.Groups)+1)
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
			scale := f.Scale
			pixelBox := image.Rect(
				int(math.Floor(float64((min(a.X, b.X)-12)*scale))),
				int(math.Floor(float64((min(a.Y, b.Y)-12)*scale))),
				int(math.Ceil(float64((max(a.X+a.W, b.X+b.W)+12)*scale))),
				int(math.Ceil(float64((max(a.Y+a.H, b.Y+b.H)+12)*scale))),
			).Intersect(image.Rect(0, 0, tt.Scene().Width, tt.Scene().Height))
			img := testkit.RenderRegion(t, tt, pixelBox)
			writeGPUDiffPNG(t, filepath.Join(dir, g.PNG), img)
			g.Crop = ui.Rect{X: float32(pixelBox.Min.X) / scale, Y: float32(pixelBox.Min.Y) / scale, W: float32(pixelBox.Dx()) / scale, H: float32(pixelBox.Dy()) / scale}
		}
		r.Groups = append(r.Groups, g)
	}
}

func (r *auditReport) write(t *testing.T, dir string) {
	t.Helper()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "report.json"), append(data, '\n'), 0644); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	tmpl, err := template.New("audit").Funcs(template.FuncMap{
		"join": strings.Join,
		"add":  func(a, b float32) float32 { return a + b },
		"px":   func(dip float32) float32 { return dip * r.Scale },
	}).Parse(auditHTML)
	if err != nil {
		t.Fatal(err)
	}
	if err := tmpl.Execute(&out, r); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "index.html")
	if err := os.WriteFile(path, out.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d scenes, %d motion frames skipped, %d observations in %d groups: %s", len(r.Frames), len(r.SkippedMotion), r.Findings, len(r.Groups), path)
	for _, g := range r.Groups {
		t.Logf("%s [%s] %.2f DIP — %s (%d scenes)", g.Scenes[0], g.Rule, g.DeltaDIP, g.Detail, len(g.Scenes))
	}
}

const auditHTML = `<!doctype html><html lang="en"><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>AMDL · Geometry review</title>
<style>
body{font:15px/1.5 system-ui;background:#151619;color:#efeff3;max-width:940px;margin:3em auto;padding:0 20px}
article{padding:1em 0 2em;border-top:1px solid #46484d}h1,h2{letter-spacing:-.02em}h2{font-size:19px}
p,summary{color:#c4c5ce}small{color:#9ea4af}svg{display:block;max-width:100%;overflow:hidden;max-height:480px;background:#24262a}
line{stroke-dasharray:4 4}rect,line{fill:none;stroke-width:1;vector-effect:non-scaling-stroke}summary{cursor:pointer}
label{display:block;margin-bottom:1em}body:has(input:not(:checked)) :is(rect,line){display:none}
</style>
<h1>Geometry review</h1>
<p>{{len .Frames}} scenes at {{.Scale}}× · {{.Locale}} · {{join .Themes " / "}} · {{len .SkippedMotion}} motion frames skipped · {{.Findings}} observations in {{len .Groups}} groups</p>
<p>Review hints only. Bounds are in window DIPs. Title bar regions are simulated. Each crop shows the first occurrence.</p>
{{if and .Groups (index .Groups 0).PNG}}<label><input type=checkbox checked> Mark <span style="color:#44edff">reference</span> and <span style="color:#ff9872">subject</span></label>{{end}}
{{range .Groups}}<article>
<h2>{{.Rule}} · {{printf "%.2f" .DeltaDIP}} DIP</h2>
<p>{{.Detail}}</p>
{{if .PNG}}<svg width="{{px .Crop.W}}" viewBox="{{.Crop.X}} {{.Crop.Y}} {{.Crop.W}} {{.Crop.H}}" role="img" aria-label="{{.Detail}}">
<image href="{{.PNG}}" x="{{.Crop.X}}" y="{{.Crop.Y}}" width="{{.Crop.W}}" height="{{.Crop.H}}"/>
<rect rx="{{.ReferenceRadius}}" x="{{.Reference.X}}" y="{{.Reference.Y}}" width="{{.Reference.W}}" height="{{.Reference.H}}" stroke="#44edff"/>
<rect rx="{{.SubjectRadius}}" x="{{.Subject.X}}" y="{{.Subject.Y}}" width="{{.Subject.W}}" height="{{.Subject.H}}" stroke="#ff9872"/>
{{if or (eq .Rule "row-axis") (eq .Rule "caption-axis")}}
<line x1="{{.Crop.X}}" x2="{{add .Crop.X .Crop.W}}" y1="{{.Reference.Center.Y}}" y2="{{.Reference.Center.Y}}" stroke="#44edff"/>
<line x1="{{.Crop.X}}" x2="{{add .Crop.X .Crop.W}}" y1="{{.Subject.Center.Y}}" y2="{{.Subject.Center.Y}}" stroke="#ff9872"/>
{{else if or (eq .Rule "strip-axis") (eq .Rule "handle-axis")}}
<line x1="{{.Reference.Center.X}}" x2="{{.Reference.Center.X}}" y1="{{.Crop.Y}}" y2="{{add .Crop.Y .Crop.H}}" stroke="#44edff"/>
<line x1="{{.Subject.Center.X}}" x2="{{.Subject.Center.X}}" y1="{{.Crop.Y}}" y2="{{add .Crop.Y .Crop.H}}" stroke="#ff9872"/>
{{end}}</svg>
{{else}}<p>Reference {{.Reference}} · Subject {{.Subject}}</p>{{end}}
<details><summary>{{index .Scenes 0}} · {{len .Scenes}} {{if eq (len .Scenes) 1}}occurrence{{else}}occurrences{{end}}</summary>{{join .Scenes " · "}}</details>
</article>{{else}}<p>No candidates in this selection.</p>{{end}}</html>`
