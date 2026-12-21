package app

import "github.com/egoist/mygo/ui"

// keyboardOcclusionThreshold avoids treating tiny browser toolbar/subpixel
// differences between canvas height and visualViewport height as a virtual
// keyboard.
const keyboardOcclusionThreshold = 40

// computeWebSafeArea combines CSS env(safe-area-inset-*) values with optional
// virtual-keyboard occlusion measured against the actual rendered canvas height.
//
// When a browser resizes the canvas/layout viewport to match visualViewport (for
// example Android Chrome with interactive-widget=resizes-content), canvasBottom
// delta stays ~0 so the keyboard height is never double-counted. When the canvas
// remains at layout-viewport height while the soft keyboard covers its lower
// edge (common on iOS Safari), the covered bottom strip is returned as
// max(cssBottom, occlusion) rather than summing the two.
func computeWebSafeArea(cssTop, cssRight, cssBottom, cssLeft, canvasH, visualTop, visualH float32) ui.Insets {
	clamp := func(v float32) float32 {
		if v < 0 {
			return 0
		}
		return v
	}
	in := ui.Insets{
		Top:    clamp(cssTop),
		Right:  clamp(cssRight),
		Bottom: clamp(cssBottom),
		Left:   clamp(cssLeft),
	}
	if canvasH > 0 && visualH > 0 {
		coveredBottom := canvasH - (clamp(visualTop) + visualH)
		if coveredBottom > keyboardOcclusionThreshold && coveredBottom > in.Bottom {
			in.Bottom = coveredBottom
		}
	}
	return in
}
