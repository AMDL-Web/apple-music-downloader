//go:build !js && !race

package ui

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"
)

// Each hypothesis comes from one settled frame. Names are for diagnostics only.
type auditHit struct {
	Rule, Detail                   string
	DeltaDIP                       float32
	Reference, Subject             ui.Rect
	ReferenceRadius, SubjectRadius float32 `json:",omitempty"`
}

func (f auditFrame) inspect() []auditHit {
	var hits []auditHit
	// Layout can snap by half a DIP. Comparing two independently snapped
	// paint edges can cost up to a whole device pixel.
	// Allow for float32 cancellation when converting fractional scales.
	tol := max(float32(.5), 1/f.Scale) + .001
	for _, box := range f.Surfaces {
		if box.H < 22 || box.W < 1.7*box.H {
			continue
		}
		if box.Radius >= .35*box.H {
			hits = append(hits, f.nested(box, tol)...)
		} else if box.H >= 36 && box.W >= 4*box.H {
			if h, ok := f.singleLine(box.Rect); ok {
				hits = append(hits, h)
			}
		}
	}
	for i, n := range f.Nodes {
		if (n.Role == ui.RoleImage || n.Role == ui.RoleGroup) && n.W >= 128 && abs32(n.W-n.H) <= 1 {
			hits = append(hits, f.media(n, tol)...)
		}
		if !gpuDiffInteractiveRole(n.Role) || n.H < 16 || n.H > 72 {
			continue
		}
		hits = append(hits, f.caption(n, tol)...)
		for _, peer := range f.Nodes[i+1:] {
			if n.Parent != peer.Parent || !gpuDiffInteractiveRole(peer.Role) || peer.H < 16 || peer.H > 72 {
				continue
			}
			short := min(n.H, peer.H)
			gap := max(n.X-peer.X-peer.W, peer.X-n.X-n.W)
			d := abs32(n.Center().Y - peer.Center().Y)
			// Adjacent, non-overlapping targets in the same vertical band.
			// Neither nested hit boxes nor the next wrapped line qualify.
			if gap >= 0 && gap <= short && d > tol && d <= short/4 {
				hits = append(hits, auditHit{
					Rule: "row-axis", DeltaDIP: d, Reference: n.Rect, Subject: peer.Rect,
					Detail: fmt.Sprintf("%q and %q: centers Y %.2f / %.2f", n.Name, peer.Name, n.Center().Y, peer.Center().Y),
				})
			}
		}
	}
	return append(hits, f.strips(tol)...)
}

// A compact strip of repeated buttons can drift as a unit, leaving every
// pair aligned. Only suggest an axis if a nearby, symmetric row of controls
// spans the window. A left-aligned list alone supplies no such evidence.
func (f auditFrame) strips(tol float32) []auditHit {
	type row struct {
		ui.Rect
		parent int
		items  []auditNode
	}
	var rows []row
	for _, n := range f.Nodes {
		if n.Role != ui.RoleButton || n.H < 16 || n.H > 72 {
			continue
		}
		i := slices.IndexFunc(rows, func(r row) bool {
			return r.parent == n.Parent && abs32(r.Center().Y-n.Center().Y) <= .5
		})
		if i < 0 {
			rows = append(rows, row{n.Rect, n.Parent, []auditNode{n}})
			continue
		}
		r := &rows[i]
		end := max(r.X+r.W, n.X+n.W)
		r.X = min(r.X, n.X)
		r.W = end - r.X
		r.items = append(r.items, n)
	}
	var hits []auditHit
	for _, r := range rows {
		if len(r.items) < 5 || r.W > .75*f.Width {
			continue
		}
		slices.SortFunc(r.items, func(a, b auditNode) int { return cmp.Compare(a.X, b.X) })
		squares := 0
		prev := r.X
		for _, n := range r.items {
			if n.X < prev || n.X-prev > r.H/2 || abs32(n.H-r.H) > tol {
				squares = 0
				break
			}
			if abs32(n.W-n.H) <= tol {
				squares++
			}
			prev = n.X + n.W
		}
		if squares < len(r.items)-1 {
			continue
		}
		for _, anchor := range rows {
			if r.parent != anchor.parent || anchor.W < .8*f.Width || abs32(anchor.Center().X-f.Width/2) > tol ||
				abs32(anchor.Center().Y-r.Center().Y) > 3*r.H || !anchor.Intersect(r.Rect).Empty() {
				continue
			}
			if d := abs32(r.Center().X - anchor.Center().X); d > tol {
				hits = append(hits, auditHit{
					Rule: "strip-axis", DeltaDIP: d, Reference: anchor.Rect, Subject: r.Rect,
					Detail: fmt.Sprintf("%q … %q vs adjacent row: centers X %.2f / %.2f",
						r.items[0].Name, r.items[len(r.items)-1].Name, r.Center().X, anchor.Center().X),
				})
			}
			break
		}
	}
	return hits
}

func (f auditFrame) nested(outer auditSurface, tol float32) []auditHit {
	var hits []auditHit
	for _, inner := range f.Surfaces {
		if inner.H < max(14, .32*outer.H) || inner.W < inner.H-.5 || inner.H > outer.H-2 {
			continue
		}
		top, bottom := inner.Y-outer.Y, outer.Y+outer.H-inner.Y-inner.H
		left, right := inner.X-outer.X, outer.X+outer.W-inner.X-inner.W
		side, edge := "left", min(left, right)
		if right < left {
			side = "right"
		}
		// Only infer a relationship near one rounded end. A surrounding
		// focus ring, middle segment, or unrelated row isn't the container.
		if min(top, bottom, edge) < 0 || edge > max(top, bottom)+outer.H*.15 || abs32(top-bottom) > .35*outer.H || inner.W > outer.W*.85 {
			continue
		}
		if f.hasCloserShell(outer, inner) {
			continue
		}
		spread := max(top, bottom, edge) - min(top, bottom, edge)
		dr := abs32(outer.Radius - inner.Radius - (top+bottom)/2)
		if spread > tol || dr > tol {
			// A keycap can have the wrong radius. Conversely a thumbnail or a
			// level meter inside a control can be any shape. In the absence of
			// matching curvature require actual text or a matching hit box.
			label, semantic := f.surfaceContent(inner.Rect)
			if dr > tol && !semantic {
				continue
			}
			hits = append(hits, auditHit{
				Rule: "nested-insets", DeltaDIP: max(spread, dr), Reference: outer.Rect, Subject: inner.Rect,
				ReferenceRadius: outer.Radius, SubjectRadius: inner.Radius,
				Detail: fmt.Sprintf("%s: top %.2f, bottom %.2f, %s %.2f, radii %.2f / %.2f (radius error %.2f)", label, top, bottom, side, edge, outer.Radius, inner.Radius, dr),
			})
		}
	}
	return hits
}

func (f auditFrame) surfaceContent(box ui.Rect) (string, bool) {
	for _, n := range f.Nodes {
		if !rectWithin(n.Rect, box, 1) {
			continue
		}
		if n.Role == ui.RoleText || (gpuDiffInteractiveRole(n.Role) && rectWithin(box, n.Rect, 1)) {
			return fmt.Sprintf("%q", n.Name), true
		}
	}
	return "rounded surface", false
}

func (f auditFrame) hasCloserShell(outer, inner auditSurface) bool {
	for _, shell := range f.Surfaces {
		if shell.W > inner.W && shell.W < outer.W && shell.H < outer.H && shell.H > inner.H &&
			rectWithin(shell.Rect, outer.Rect, .5) && rectWithin(inner.Rect, shell.Rect, .5) {
			return true
		}
	}
	return false
}

// Use the line box rather than the glyph ink. Multiple lines or different
// baselines in a card make the intended axis ambiguous.
func (f auditFrame) singleLine(card ui.Rect) (auditHit, bool) {
	var line auditNode
	for _, n := range f.Nodes {
		if n.Role != ui.RoleText || n.W < card.W*.25 || !rectWithin(n.Rect, card, 0) {
			continue
		}
		if !line.Empty() || n.H > card.H*.6 {
			return auditHit{}, false
		}
		line = n
	}
	if line.Empty() {
		return auditHit{}, false
	}
	for _, n := range f.Nodes {
		if (n.Role == ui.RoleText || gpuDiffInteractiveRole(n.Role)) && rectWithin(n.Rect, card, 0) && abs32(n.Center().Y-line.Center().Y) > 1 {
			return auditHit{}, false
		}
	}
	top, bottom := line.Y-card.Y, card.Y+card.H-line.Y-line.H
	d := abs32(top - bottom)
	return auditHit{
		Rule: "line-insets", DeltaDIP: d, Reference: card, Subject: line.Rect,
		Detail: fmt.Sprintf("%q: top %.2f / bottom %.2f", line.Name, top, bottom),
	}, d > 1.5
}

func (f auditFrame) media(square auditNode, tol float32) []auditHit {
	var hits []auditHit
	for _, n := range f.Nodes {
		gap := n.Y - square.Y - square.H
		if n.Parent != square.Parent || n.Role != ui.RoleSlider || n.W < square.W*.6 || n.W > square.W*1.8 ||
			gap < 0 || gap > square.H*.75 || abs32(n.Center().X-square.Center().X) > 2 {
			continue
		}
		left, right := n.X-square.X, n.X+n.W-square.X-square.W
		if d := max(abs32(left), abs32(right)); d > tol {
			hits = append(hits, auditHit{
				Rule: "media-edges", DeltaDIP: d, Reference: square.Rect, Subject: n.Rect,
				Detail: fmt.Sprintf("%q and %q: left %+.2f / right %+.2f", square.Name, n.Name, left, right),
			})
		}
	}
	for _, b := range f.Surfaces {
		// A short, thin pill over a square hero can be a drag handle.
		gap := square.Y - b.Y - b.H
		if b.H < 2 || b.H > 7 || b.W < 5*b.H || b.W > min(16*b.H, square.W*.35) || b.Radius < b.H*.4 ||
			gap < 0 || gap > 64 || b.Y > f.Height*.15 {
			continue
		}
		if d := abs32(b.Center().X - square.Center().X); d > tol && d < square.W/3 {
			hits = append(hits, auditHit{
				Rule: "handle-axis", DeltaDIP: d, Reference: square.Rect, Subject: b.Rect,
				SubjectRadius: b.Radius,
				Detail:        fmt.Sprintf("pill vs %q: centers X %.2f / %.2f", square.Name, b.Center().X, square.Center().X),
			})
		}
	}
	return hits
}

func (f auditFrame) caption(n auditNode, tol float32) []auditHit {
	bar := f.Bar
	bottom := bar.Bottom
	if bottom == 0 {
		bottom = bar.Height
	}
	if n.Y >= bottom {
		return nil
	}
	// A toolbar capsule can extend beyond its target. Choose the smallest
	// enclosing capsule that shares the target's axis.
	var b ui.Rect
	for _, box := range f.Surfaces {
		if box.H >= n.H && box.H <= n.H+20 && box.Radius >= .4*box.H && abs32(box.Center().Y-n.Center().Y) <= tol &&
			rectWithin(n.Rect, box.Rect, tol) && (b.Empty() || box.W*box.H < b.W*b.H) {
			b = box.Rect
		}
	}
	if b.Empty() {
		b = n.Rect
	}
	var hits []auditHit
	for _, zone := range []ui.Rect{{W: bar.Left, H: bottom}, {X: f.Width - bar.Right, W: bar.Right, H: bottom}} {
		if zone.Empty() {
			continue
		}
		cut := zone.Intersect(b)
		if cut.W > tol && cut.H > tol {
			hits = append(hits, auditHit{
				Rule: "caption-overlap", DeltaDIP: cut.W, Reference: zone, Subject: b,
				Detail: fmt.Sprintf("%q: reserved area overlap %.2f x %.2f", n.Name, cut.W, cut.H),
			})
			continue
		}
		// The bottom of a partial-height reservation (e.g. traffic lights)
		// doesn't locate its center. Even a full band is only a visual hint.
		gap := max(b.X-zone.X-zone.W, zone.X-b.X-b.W)
		d := abs32(b.Center().Y - zone.Center().Y)
		if bottom == bar.Height && gap >= 0 && gap <= bar.Height/2 && b.Y+b.H <= bottom && d > tol && d <= b.H/4 {
			hits = append(hits, auditHit{
				Rule: "caption-axis", DeltaDIP: d, Reference: zone, Subject: b,
				Detail: fmt.Sprintf("%q vs simulated band: centers Y %.2f / %.2f", n.Name, b.Center().Y, zone.Center().Y),
			})
		}
	}
	return hits
}
