//go:build !js && !race

package ui

import "github.com/egoist/mygo/ui"

// A frame is intentionally independent of screen names, labels and goldens.
// Both the access tree and the painted boxes below use window DIPs.
type auditFrame struct {
	Width, Height, Scale float32
	Bar                  ui.TitleBar
	Nodes                []auditNode
	Surfaces             []auditSurface
}

type auditNode struct {
	ui.Rect
	Role   ui.AccessRole
	Name   string
	Parent int
}

type auditSurface struct {
	ui.Rect
	Radius float32
}

// Use the device scale supplied to SetScale. Scene.Scale also includes
// content zoom, while access bounds already include that zoom.
func auditSnapshot(tt *ui.Tester, bar ui.TitleBar, scale float32) auditFrame {
	s := tt.Scene()
	f := auditFrame{Width: float32(s.Width) / scale, Height: float32(s.Height) / scale, Scale: scale, Bar: bar}
	for _, n := range gpuDiffSnapshotAccess(tt) {
		a := n.Info
		// A clipped target is not a smaller, misaligned sibling.
		if !gpuDiffIsVisibleNode(a) || n.Raw.W-a.Bounds.W > .5 || n.Raw.H-a.Bounds.H > .5 {
			continue
		}
		f.Nodes = append(f.Nodes, auditNode{n.Raw, a.Role, a.Name, n.Parent})
	}
	// The scene op type is internal to MyGo. Keep the wire values here, and
	// exercise them with real painted elements in the integration test.
	const (
		fill     = 0
		pushClip = 4
		popClip  = 5
	)
	clips := []ui.Rect{{W: f.Width, H: f.Height}}
	seen := map[auditSurface]bool{}
	for _, op := range s.Ops {
		if op.Kind == popClip {
			clips = clips[:len(clips)-1]
			continue
		}
		if op.Kind != pushClip && op.Kind != fill {
			continue
		}
		r := op.Transform.Bounds(op.Rect)
		b := ui.Rect{X: r.X / scale, Y: r.Y / scale, W: r.W / scale, H: r.H / scale}
		clip := clips[len(clips)-1]
		if op.Kind == pushClip {
			clips = append(clips, clip.Intersect(b))
			continue
		}
		if b.Empty() || b.H > 96 || b.W < 12 || op.Color.A == 0 && op.Paint == 0 && (op.Border[0] == 0 || op.BorderColor.A == 0) {
			continue
		}
		if _, _, translation := op.Transform.Translation(); op.Transform.Set && !translation {
			continue
		}
		if shown := b.Intersect(clip); shown.W < b.W-.5 || shown.H < b.H-.5 {
			continue
		}
		// A radius like 999 means a pill. Compare the fitted radius, not the
		// style token. Ignore asymmetric corners and square separators.
		radius := min(abs32(op.Radii[0])/scale, min(b.W, b.H)/2)
		if radius <= 0 {
			continue
		}
		uniform := true
		for _, rad := range op.Radii[1:] {
			if abs32(min(abs32(rad)/scale, min(b.W, b.H)/2)-radius) > .5 {
				uniform = false
			}
		}
		box := auditSurface{b, radius}
		if uniform && !seen[box] {
			seen[box] = true
			f.Surfaces = append(f.Surfaces, box)
		}
	}
	return f
}
