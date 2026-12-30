package ui

import (
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/ui/textmorph"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/widgets"
)

// Both the artwork and the growing detail surface start at the visible
// part of the tile. Reuse the list's exact edge profile for feathered clips.
var coverClip = widgets.MustPrepareShader(`package main

var Inset vec4
var Fade vec4
` + uikit.EdgeProfile + `

func mask(d, band float) float {
	if d < 0 { return 0 }
	if band <= 0 { return 1 }
	return edgeInk(d, band)
}

func ColorEffect(pos vec2, color vec4) vec4 {
	end := rectSize() - pos
	return color * mask(pos.x-Inset.x, Fade.x) * mask(pos.y-Inset.y, Fade.y) * mask(end.x-Inset.z, Fade.z) * mask(end.y-Inset.w, Fade.w)
}
`)

var (
	coverClipInset = coverClip.Uniform("Inset")
	coverClipFade  = coverClip.Uniform("Fade")
)

// coverClipMargin is how far beyond its box the clipped cover still draws,
// room for its shadow, which the effect would else cut to the box.
const coverClipMargin = 100

// flightClip is how much of box, the match of the page's cover on the
// screen under it, that screen's scroll containers cut off at the top and
// at the bottom, in DIPs: those of the smallest container (as the frame
// before laid them out) that intersects box. Using intersection rather than
// box's center ensures tiles scrolled more than halfway past a scroll
// viewport's top or bottom edge stay clipped instead of popping unclipped
// over the bar above the list.
func (f *flight) flightClip(box ui.Rect) (top, bottom float32) {
	var view ui.Rect
	views := f.views
	if len(views) == 0 {
		views = f.viewsPrev
	}
	for _, r := range views {
		if r.W <= 0 || r.H <= 0 ||
			box.X+box.W <= r.X || box.X >= r.X+r.W ||
			box.Y+box.H <= r.Y || box.Y >= r.Y+r.H {
			continue
		}
		if view.W == 0 || r.W*r.H < view.W*view.H {
			view = r
		}
	}
	if view.W == 0 {
		return 0, 0
	}
	return max(0, view.Y-box.Y), max(0, box.Y+box.H-(view.Y+view.H))
}

// A negative cut is useful when just the fade, not the hard clip, crosses
// the picture. Empty edges never clip a shadow.
type coverEdge struct{ inset, fade float32 }
type coverMask struct{ left, top, right, bottom coverEdge }

func (m coverMask) visible(box ui.Rect) ui.Rect {
	left, top := max(m.left.inset, 0), max(m.top.inset, 0)
	box.X += left
	box.Y += top
	box.W = max(0, box.W-left-max(m.right.inset, 0))
	box.H = max(0, box.H-top-max(m.bottom.inset, 0))
	return box
}

func (f *flight) coverMask(src ui.Rect) coverMask {
	if f.sourceMask != nil {
		return f.sourceMask(src)
	}
	top, bottom := f.flightClip(src)
	return coverMask{top: coverEdge{inset: top}, bottom: coverEdge{inset: bottom}}
}

func (f *flight) clipCover(src ui.Rect, t, scale float32) ui.ElementEffect {
	return f.coverMask(src).effect(t, scale)
}

func (m coverMask) effect(t, scale float32) ui.ElementEffect {
	if scale <= 0 || t >= .98 || m == (coverMask{}) {
		return nil
	}
	// The effect runs before scale. Release both the clip and the shadow
	// while still moving, without a one-frame jump at the handoff.
	release := textmorph.Smoothstep(.6, .98, t)
	cut := func(edge coverEdge) (float32, float32) {
		if edge.inset+edge.fade <= 0 {
			return -coverClipMargin, 0
		}
		return textmorph.Lerp(edge.inset*(1-t)/scale, -coverClipMargin, release), edge.fade * (1 - t) / scale
	}
	left, lf := cut(m.left)
	top, tf := cut(m.top)
	right, rf := cut(m.right)
	bottom, bf := cut(m.bottom)
	v := coverClip.NewValues().Vec4(coverClipInset, left, top, right, bottom).Vec4(coverClipFade, lf, tf, rf, bf)
	return coverClip.Effect(shader.Options{Values: v, MaxSampleOffset: ui.Point{X: coverClipMargin, Y: coverClipMargin}})
}
