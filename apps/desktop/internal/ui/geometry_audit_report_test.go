//go:build !js && !race

package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	if err := os.WriteFile(filepath.Join(dir, "summary.md"), []byte(r.summary()), 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d scenes, %d motion frames skipped, %d observations in %d groups: %s", len(r.Frames), len(r.SkippedMotion), r.Findings, len(r.Groups), path)
	for _, g := range r.Groups {
		t.Logf("%s [%s] %.2f DIP — %s (%d scenes)", g.Scenes[0], g.Rule, g.DeltaDIP, g.Detail, len(g.Scenes))
	}
}

// Keep the Actions summary short. A simulated reservation gives no reliable
// native button center, so leave those measurements in the full report.
func (r *auditReport) summary() string {
	var rows, summary strings.Builder
	const limit = 8
	count := 0
	for _, g := range r.Groups {
		if g.Rule == "caption-axis" {
			continue
		}
		count++
		if count <= limit {
			// Render labels from the UI as plain text, even for Markdown or HTML.
			row := fmt.Sprintf("%.100s (%d)  %s  %.2f DIP  %.160s", g.Scenes[0], len(g.Scenes), g.Rule, g.DeltaDIP, g.Detail)
			fmt.Fprintln(&rows, template.HTMLEscapeString(row))
		}
	}
	fmt.Fprintf(&summary, "### Desktop geometry · advisory\n\nSettled scenes **%d** · Motion samples skipped **%d** · Candidate groups **%d** · Simulated title bar axis hints **%d**\n\n",
		len(r.Frames), len(r.SkippedMotion), count, len(r.Groups)-count)
	if count > 0 {
		fmt.Fprintf(&summary, "First scene (occurrences) · Rule · Deviation · Measurements in DIP\n\n<pre>%s</pre>\n\n", rows.String())
		if count > limit {
			fmt.Fprintf(&summary, "Showing %d of %d groups.\n\n", limit, count)
		}
	}
	summary.WriteString("Compare the same state on the base before reporting a regression. Download the `desktop-geometry` artifact for diagrams and all scene IDs. Run `make ui-geometry-audit` locally for GPU crops.\n")
	return summary.String()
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
<p>{{.Locale}} · {{join .Themes " / "}} · {{.Scale}}× · Settled scenes {{len .Frames}} · Motion samples skipped {{len .SkippedMotion}} · Observations {{.Findings}} · Groups {{len .Groups}}</p>
<p>Compare with the base before reporting a regression. Bounds are in window DIPs. Title bar regions are simulated.</p>
{{if .Groups}}<p>First occurrence of each group · <span style="color:#44edff">Reference</span> · <span style="color:#ff9872">Subject</span></p>
{{if (index .Groups 0).PNG}}<label><input type=checkbox checked> Show guides</label>
{{else}}<p>Geometry diagrams only. Run <code>make ui-geometry-audit</code> locally with a GPU for screenshots.</p>{{end}}{{end}}
{{range .Groups}}<article>
<h2>{{.Rule}} · {{printf "%.2f" .DeltaDIP}} DIP</h2>
<p>{{.Detail}}</p>
<svg width="{{px .Crop.W}}" viewBox="{{.Crop.X}} {{.Crop.Y}} {{.Crop.W}} {{.Crop.H}}" role="img" aria-label="{{.Detail}}">
{{if .PNG}}<image href="{{.PNG}}" x="{{.Crop.X}}" y="{{.Crop.Y}}" width="{{.Crop.W}}" height="{{.Crop.H}}"/>{{end}}
<rect rx="{{.ReferenceRadius}}" x="{{.Reference.X}}" y="{{.Reference.Y}}" width="{{.Reference.W}}" height="{{.Reference.H}}" stroke="#44edff"/>
<rect rx="{{.SubjectRadius}}" x="{{.Subject.X}}" y="{{.Subject.Y}}" width="{{.Subject.W}}" height="{{.Subject.H}}" stroke="#ff9872"/>
{{if or (eq .Rule "row-axis") (eq .Rule "caption-axis")}}
<line x1="{{.Crop.X}}" x2="{{add .Crop.X .Crop.W}}" y1="{{.Reference.Center.Y}}" y2="{{.Reference.Center.Y}}" stroke="#44edff"/>
<line x1="{{.Crop.X}}" x2="{{add .Crop.X .Crop.W}}" y1="{{.Subject.Center.Y}}" y2="{{.Subject.Center.Y}}" stroke="#ff9872"/>
{{else if or (eq .Rule "strip-axis") (eq .Rule "handle-axis")}}
<line x1="{{.Reference.Center.X}}" x2="{{.Reference.Center.X}}" y1="{{.Crop.Y}}" y2="{{add .Crop.Y .Crop.H}}" stroke="#44edff"/>
<line x1="{{.Subject.Center.X}}" x2="{{.Subject.Center.X}}" y1="{{.Crop.Y}}" y2="{{add .Crop.Y .Crop.H}}" stroke="#ff9872"/>
{{end}}</svg>
<details><summary>{{index .Scenes 0}} · {{len .Scenes}} {{if eq (len .Scenes) 1}}occurrence{{else}}occurrences{{end}}</summary>{{join .Scenes " · "}}</details>
</article>{{else}}<p>No candidates in this selection.</p>{{end}}</html>`
