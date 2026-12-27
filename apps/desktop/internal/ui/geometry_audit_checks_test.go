//go:build !js && !race

package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Exercise the scene and accessibility adapters together. The same arbitrary
// controls must be discoverable without any application label or screen ID.
func TestAuditFindsPaintedInsetsAndClippedTargets(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, zoom := range []float32{1, 1.25} {
		for _, gap := range []float32{8, 12} {
			tt := stillTester(func() {
				ui.Column().Style(style.Width(300)).Children(func() {
					ui.Row().Style(style.Width(224), style.Height(48), style.Radius(999), style.Background(style.RGBA(46, 48, 56, 1)),
						style.Align(style.Center), style.Justify(style.End), style.PaddingEnd(gap)).Children(func() {
						ui.ButtonBase().Label("Action").Style(style.Width(72), style.Height(32), style.Radius(999), style.Background(style.RGBA(80, 104, 120, 1)))
					})
					ui.Box().Style(style.Height(18), style.Width(180), style.Overflow(style.Clip)).Children(func() {
						ui.ButtonBase().Label("Truncated").Style(style.Height(34), style.Width(80), style.NoShrink(true), style.Radius(17), style.Background(style.RGBA(46, 48, 56, 1)))
					})
				})
			}, 480, 200)
			tt.SetScale(2)
			tt.SetZoom(zoom)
			tt.Frame()
			cut, ok := tt.AccessByRole(ui.RoleButton, "Truncated")
			if !ok || cut.Bounds.Empty() || cut.Bounds.H >= cut.UnclippedBounds.H {
				t.Fatalf("missing partial clip: %+v", cut)
			}
			f := auditSnapshot(tt, ui.TitleBar{}, 2)
			tt.Close()
			if len(f.Surfaces) != 2 || len(f.Nodes) != 1 || f.Nodes[0].Name != "Action" {
				t.Fatalf("unexpected clip or paint at zoom %.2f: %+v", zoom, f)
			}
			hits := f.inspect()
			if gap == 8 {
				if len(hits) != 0 {
					t.Fatalf("balanced control reported: %+v", hits)
				}
			} else if len(hits) != 1 || hits[0].Rule != "nested-insets" || abs32(hits[0].DeltaDIP-4*zoom) > .01 {
				t.Fatalf("gap %g at zoom %g: %+v", gap, zoom, hits)
			}
		}
	}
}

func TestAuditUsesSeparateGeometryForContentAndDecoration(t *testing.T) {
	t.Parallel()
	// The slider is clear. Only the wider glass extends into the reservation.
	f := auditFrame{Width: 600, Height: 400, Scale: 2, Bar: ui.TitleBar{Right: 100, Height: 50},
		Nodes:    []auditNode{{Rect: ui.Rect{X: 360, Y: 15, W: 135, H: 20}, Role: ui.RoleSlider}},
		Surfaces: []auditSurface{{ui.Rect{X: 340, Y: 6, W: 163, H: 38}, 19}}}
	check := func(rule string, delta float32) {
		t.Helper()
		hits := f.inspect()
		if rule == "" && len(hits) == 0 {
			return
		}
		if len(hits) != 1 || hits[0].Rule != rule || abs32(hits[0].DeltaDIP-delta) > .01 {
			t.Fatalf("want %q %.2f, got %+v", rule, delta, hits)
		}
	}
	check("caption-overlap", 3)
	f.Surfaces = nil
	f.Nodes[0].Y += 3
	check("caption-axis", 3)
	f.Bar.Bottom = 32 // no reliable native center for a partial band
	check("", 0)
	f.Bar = ui.TitleBar{}
	f.Nodes = append(f.Nodes, auditNode{Rect: ui.Rect{X: 318, Y: 10, W: 30, H: 30}, Role: ui.RoleButton})
	check("row-axis", 3)
	f.Nodes[1].Parent = 1
	check("", 0)
	f.Nodes = []auditNode{{Rect: ui.Rect{X: 200, Y: 50, W: 200, H: 200}, Role: ui.RoleImage},
		{Rect: ui.Rect{X: 190, Y: 290, W: 220, H: 20}, Role: ui.RoleSlider}}
	check("media-edges", 10)
	f.Nodes[1].Rect = ui.Rect{X: 200, Y: 290, W: 200, H: 20}
	f.Surfaces = []auditSurface{{ui.Rect{X: 256, Y: 20, W: 32, H: 4}, 2}}
	check("handle-axis", 28)
	f.Surfaces[0].X += 28
	check("", 0)
}

func TestAuditExcludesDecorationsAndMultilineCards(t *testing.T) {
	t.Parallel()
	f := auditFrame{Scale: 2, Surfaces: []auditSurface{
		{ui.Rect{X: 1, Y: 1, W: 408, H: 68}, 34}, // focus ring
		{ui.Rect{X: 5, Y: 5, W: 400, H: 60}, 30},
		{ui.Rect{X: 20, Y: 20, W: 30, H: 30}, 6}, // square thumbnail
		{ui.Rect{X: 330, Y: 23, W: 60, H: 24}, 4},
	}}
	if hits := f.inspect(); len(hits) != 0 {
		t.Fatalf("decoration: %+v", hits)
	}
	f.Nodes = []auditNode{{Rect: ui.Rect{X: 340, Y: 28, W: 40, H: 14}, Role: ui.RoleText, Name: "K"}}
	if hits := f.inspect(); len(hits) != 1 || hits[0].Reference != f.Surfaces[1].Rect || hits[0].DeltaDIP != 8 {
		t.Fatalf("keycap in nearest shell: %+v", hits)
	}
	f.Surfaces = []auditSurface{{ui.Rect{W: 480, H: 60}, 14}}
	f.Nodes = []auditNode{{Rect: ui.Rect{X: 28, Y: 12, W: 340, H: 18}, Role: ui.RoleText}}
	if hits := f.inspect(); len(hits) != 1 || hits[0].Rule != "line-insets" || hits[0].DeltaDIP != 18 {
		t.Fatalf("top-pinned line: %+v", hits)
	}
	f.Nodes = append(f.Nodes, auditNode{Rect: ui.Rect{X: 28, Y: 30, W: 340, H: 18}, Role: ui.RoleText})
	if hits := f.inspect(); len(hits) != 0 {
		t.Fatalf("multiline content: %+v", hits)
	}
}

func TestAuditStripNeedsAdjacentAxis(t *testing.T) {
	t.Parallel()
	f := auditFrame{Width: 800, Height: 500, Scale: 2}
	for i := range 6 {
		f.Nodes = append(f.Nodes, auditNode{Rect: ui.Rect{X: 30 + float32(i)*33, Y: 380, W: 30, H: 30}, Role: ui.RoleButton, Name: "<Next>"})
	}
	if hits := f.inspect(); len(hits) != 0 {
		t.Fatalf("unanchored list: %+v", hits)
	}
	for _, x := range []float32{746, 24} {
		f.Nodes = append(f.Nodes, auditNode{Rect: ui.Rect{X: x, Y: 430, W: 30, H: 30}, Role: ui.RoleButton})
	}
	hits := f.inspect()
	if len(hits) != 1 || hits[0].Rule != "strip-axis" {
		t.Fatalf("missed offset row: %+v", hits)
	}
	for i := range 6 {
		f.Nodes[i].X += hits[0].DeltaDIP
	}
	if after := f.inspect(); len(after) != 0 {
		t.Fatalf("centered strip: %+v", after)
	}
	dir := t.TempDir()
	r := auditReport{Scale: f.Scale, Groups: []auditGroup{{auditHit: hits[0], Scenes: []string{"test"}, PNG: "test.png", Crop: ui.Rect{W: f.Width, H: f.Height}}}}
	r.write(t, dir)
	data, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if html := string(data); strings.Contains(html, "<Next>") || !strings.Contains(html, "&lt;Next&gt;") || !strings.Contains(html, "<line ") {
		t.Fatalf("invalid caption or missing axis in report: %s", html)
	}
}

func TestAuditIgnoresSinglePixelRounding(t *testing.T) {
	t.Parallel()
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		f := auditFrame{Scale: scale, Surfaces: []auditSurface{
			{ui.Rect{X: 400, Y: 100, W: 602, H: 64}, 32},
			{ui.Rect{X: 870 - 1/scale, Y: 108, W: 124, H: 48}, 24},
		}}
		if hits := f.inspect(); len(hits) != 0 {
			t.Fatalf("one pixel at scale %.2f: %+v", scale, hits)
		}
		f.Surfaces[1].X -= 1 / scale
		if hits := f.inspect(); len(hits) != 1 || hits[0].Rule != "nested-insets" {
			t.Fatalf("two pixels at scale %.2f: %+v", scale, hits)
		}
	}
}

func TestAuditHeadlessReportSeparatesSimulatedAxes(t *testing.T) {
	t.Parallel()
	r := auditReport{Scale: 2}
	add := func(rule, label string) {
		hit := auditHit{Rule: rule, Detail: label, DeltaDIP: 2,
			Reference: ui.Rect{W: 240, H: 60}, Subject: ui.Rect{X: 170, Y: 10, W: 58, H: 40}}
		r.Groups = append(r.Groups, auditGroup{auditHit: hit, Scenes: []string{"idle", "hover"}, Crop: hit.Reference})
	}
	add("caption-axis", "uncertain")
	add("nested-insets", "</pre><img src=x>")
	for range 8 {
		add("row-axis", "nearby")
	}
	dir := t.TempDir()
	r.write(t, dir)
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	summary := read("summary.md")
	if strings.Contains(summary, "uncertain") || strings.Contains(summary, "<img") ||
		strings.Count(summary, "idle (2)") != 8 || !strings.Contains(summary, "nested-insets") {
		t.Fatalf("unexpected Actions summary: %s", summary)
	}
	html := read("index.html")
	if strings.Contains(html, "<image ") || !strings.Contains(html, "uncertain") ||
		strings.Count(html, "<rect ") != 2*len(r.Groups) || !strings.Contains(html, "hover") {
		t.Fatalf("headless report omitted geometry or pointed to a missing crop: %s", html)
	}
}
