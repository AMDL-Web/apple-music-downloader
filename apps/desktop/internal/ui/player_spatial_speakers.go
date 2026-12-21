package ui

import (
	"math"

	"github.com/SyngUp/amcore-hiro-go/player/spatial"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type spatialSpeakerKind uint8

const (
	speakerMonitor spatialSpeakerKind = iota
	speakerCeiling
	speakerSub
)

type spatialSpeakerSpec struct {
	ch        int
	label     string
	pos       vec3
	kind      spatialSpeakerKind
	worldSize float32
}

const (
	spatialSpeakerRadius   = spatialMixRadius * 1.18
	spatialCeilingRadius   = spatialSpeakerRadius * 0.70710678 // exact cos(45°) on speaker sphere
	spatialCeilingZ        = spatialSpeakerRadius * 0.70710678 // exact sin(45°) on speaker sphere
	spatialSubFloorOffsetZ = float32(0.44)
)

func speakerPosAz(azDeg, radius, z float32) vec3 {
	rad := float64(azDeg) * math.Pi / 180
	// Azimuth 0° = Front (+Y), +90° = Right (+X), -90° = Left (-X).
	return vec3{
		x: float32(math.Sin(rad)) * radius,
		y: float32(math.Cos(rad)) * radius,
		z: z,
	}
}

var (
	spatialSpeakers51  = buildSpatialSpeakers(spatial.Surround51)
	spatialSpeakers71  = buildSpatialSpeakers(spatial.Surround71)
	spatialSpeakers512 = buildSpatialSpeakers(spatial.Surround512)
	spatialSpeakers714 = buildSpatialSpeakers(spatial.Surround714)
)

// spatialSpeakersForLayout returns the cached physical/virtual studio speaker
// array matching spatial.Layout channel ordering in amcore-hiro-go/player/spatial.
func spatialSpeakersForLayout(layout spatial.Layout) []spatialSpeakerSpec {
	switch layout {
	case spatial.Surround51:
		return spatialSpeakers51
	case spatial.Surround71:
		return spatialSpeakers71
	case spatial.Surround512:
		return spatialSpeakers512
	default:
		return spatialSpeakers714
	}
}

func buildSpatialSpeakers(layout spatial.Layout) []spatialSpeakerSpec {
	const (
		rEar  = spatialSpeakerRadius
		rTop  = spatialCeilingRadius
		zTop  = spatialCeilingZ
		zSub  = spatialFloorZ + spatialSubFloorOffsetZ
		szMon = float32(0.38)
		szTop = float32(0.38)
		szSub = float32(0.44)
	)
	base51 := []spatialSpeakerSpec{
		{ch: 0, label: "L", pos: speakerPosAz(-30, rEar, 0), kind: speakerMonitor, worldSize: szMon},
		{ch: 1, label: "R", pos: speakerPosAz(30, rEar, 0), kind: speakerMonitor, worldSize: szMon},
		{ch: 2, label: "C", pos: speakerPosAz(0, rEar, 0), kind: speakerMonitor, worldSize: szMon},
		{ch: 3, label: "LFE", pos: speakerPosAz(0, rEar*1.16, zSub), kind: speakerSub, worldSize: szSub},
	}
	switch layout {
	case spatial.Surround51:
		return append(base51,
			spatialSpeakerSpec{ch: 4, label: "Ls", pos: speakerPosAz(-110, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 5, label: "Rs", pos: speakerPosAz(110, rEar, 0), kind: speakerMonitor, worldSize: szMon},
		)
	case spatial.Surround71:
		return append(base51,
			spatialSpeakerSpec{ch: 4, label: "Lb", pos: speakerPosAz(-135, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 5, label: "Rb", pos: speakerPosAz(135, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 6, label: "Ls", pos: speakerPosAz(-90, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 7, label: "Rs", pos: speakerPosAz(90, rEar, 0), kind: speakerMonitor, worldSize: szMon},
		)
	case spatial.Surround512:
		return append(base51,
			spatialSpeakerSpec{ch: 4, label: "Ls", pos: speakerPosAz(-110, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 5, label: "Rs", pos: speakerPosAz(110, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 6, label: "Tfl", pos: speakerPosAz(-45, rTop, zTop), kind: speakerCeiling, worldSize: szTop},
			spatialSpeakerSpec{ch: 7, label: "Tfr", pos: speakerPosAz(45, rTop, zTop), kind: speakerCeiling, worldSize: szTop},
		)
	default:
		// Binaural renders internally through a full 7.1.4 virtual studio rig
		// matching SADIE II HRIR speaker directions (±30°/0°/±90°/±135° ear,
		// ±45°/±135° at +45° elevation overhead).
		return append(base51,
			spatialSpeakerSpec{ch: 4, label: "Lb", pos: speakerPosAz(-135, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 5, label: "Rb", pos: speakerPosAz(135, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 6, label: "Ls", pos: speakerPosAz(-90, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 7, label: "Rs", pos: speakerPosAz(90, rEar, 0), kind: speakerMonitor, worldSize: szMon},
			spatialSpeakerSpec{ch: 8, label: "Tfl", pos: speakerPosAz(-45, rTop, zTop), kind: speakerCeiling, worldSize: szTop},
			spatialSpeakerSpec{ch: 9, label: "Tfr", pos: speakerPosAz(45, rTop, zTop), kind: speakerCeiling, worldSize: szTop},
			spatialSpeakerSpec{ch: 10, label: "Tbl", pos: speakerPosAz(-135, rTop, zTop), kind: speakerCeiling, worldSize: szTop},
			spatialSpeakerSpec{ch: 11, label: "Tbr", pos: speakerPosAz(135, rTop, zTop), kind: speakerCeiling, worldSize: szTop},
		)
	}
}

// speakerBasis returns an orthonormal (right, fwd, up) frame for a speaker
// aimed squarely at the central listening origin (0, 0, 0).
func speakerBasis(sp spatialSpeakerSpec) (right, fwd, up vec3) {
	if sp.kind == speakerCeiling {
		fwd = vec3{-sp.pos.x, -sp.pos.y, -sp.pos.z}.norm()
	} else {
		fwd = vec3{-sp.pos.x, -sp.pos.y, 0}.norm()
	}
	if fwd == (vec3{}) {
		fwd = vec3{0, -1, 0}
	}
	worldUp := vec3{0, 0, 1}
	right = fwd.cross(worldUp).norm()
	if right == (vec3{}) {
		right = vec3{1, 0, 0}
	}
	up = right.cross(fwd).norm()
	return right, fwd, up
}

// paintStudioSpeaker draws a clean 3D perspective wireframe cube placeholder
// oriented accurately toward the acoustic center (0, 0, 0), without floor
// stands, ceiling stems, or sprites.
func (st *spatialStageState) paintStudioSpeaker(paint *ui.Painter, cam spatialCamera, sp spatialSpeakerSpec, level float32) {
	sx, sy, depth, scale, ok := cam.project(sp.pos)
	if !ok {
		return
	}

	right, fwd, up := speakerBasis(sp)
	toCam := cam.eye.sub(sp.pos).norm()

	halfExtent := float32(0.16)
	if sp.kind == speakerSub {
		halfExtent = 0.19
	}
	halfW, halfD, halfH := halfExtent, halfExtent, halfExtent

	// Reactive acoustic tint (cool sapphire-ice shifting toward champagne gold when driven).
	accent := spatialIce
	if sp.kind == speakerSub {
		accent = spatialGold
	} else if level > 0.25 {
		accent = accent.Mix(spatialGold, clamp32((level-0.25)/0.55, 0, 0.80))
	}
	depthAlpha := clamp32(1.14-depth*0.028, 0.65, 1.0)

	// 1. Subtle reactive acoustic bloom behind active placeholder housing.
	size := clamp32(sp.worldSize*scale, 22, 88)
	half := size * 0.5
	bloomAlpha := float32(0.07) + level*0.42
	bloomR := half * (1.35 + level*0.55)
	if cam.firstPerson {
		bloomAlpha = float32(0.04) + level*0.26
		bloomR = half * (1.15 + level*0.35)
	}
	st.stops3[0] = ui.GradientStop{At: 0, Color: accent.Alpha(bloomAlpha)}
	st.stops3[1] = ui.GradientStop{At: 0.55, Color: accent.Alpha(bloomAlpha * 0.24)}
	st.stops3[2] = ui.GradientStop{At: 1, Color: accent.Alpha(0)}
	paint.FillRadialGradient(ui.Rect{X: sx - bloomR, Y: sy - bloomR, W: 2 * bloomR, H: 2 * bloomR}, ui.RadialGradient{
		Center: ui.Point{X: 0.5, Y: 0.5},
		Radius: bloomR,
		Stops:  st.stops3[:],
	}, bloomR)

	// 2. True 3D perspective-projected architectural speaker box (8 corners, 12 edges).
	// Corners 0..3 = front acoustic baffle (+fwd), corners 4..7 = rear cabinet (-fwd).
	var corners [8]struct {
		x, y float32
		ok   bool
	}
	var minY, maxY, maxX float32
	minY = math.MaxFloat32
	maxY = -math.MaxFloat32
	maxX = -math.MaxFloat32
	allOK := true
	idx := 0
	for _, fd := range [2]float32{halfD, -halfD} {
		for _, hz := range [2]float32{halfH, -halfH} {
			for _, wr := range [2]float32{-halfW, halfW} {
				p := sp.pos.add(fwd.mul(fd)).add(up.mul(hz)).add(right.mul(wr))
				px, py, _, _, pok := cam.project(p)
				corners[idx] = struct {
					x, y float32
					ok   bool
				}{px, py, pok}
				if pok {
					minY = min(minY, py)
					maxY = max(maxY, py)
					maxX = max(maxX, px)
				} else {
					allOK = false
				}
				idx++
			}
		}
	}

	if allOK {
		// True 3D visibility-aware wireframe cube (no axis-aligned 2D AABB smudge
		// behind tilted boxes): hidden back edges stay whisper-thin for spatial
		// depth while visible front/side/top edges stay crisp and architectural.
		// Corner indices:
		//   Front (+fwd): 0=(+H,-W) 1=(+H,+W) 2=(-H,-W) 3=(-H,+W)
		//   Rear  (-fwd): 4=(+H,-W) 5=(+H,+W) 6=(-H,-W) 7=(-H,+W)
		showFront := fwd.dot(toCam) > 0
		showRear := !showFront
		showTop := up.dot(toCam) > 0
		showBot := !showTop
		showRight := right.dot(toCam) > 0
		showLeft := !showRight

		hiddenCol := s.RGBA(205, 218, 240, (0.14+level*0.10)*depthAlpha)
		visCol := s.RGBA(224, 234, 250, (0.42+level*0.28)*depthAlpha)
		frontCol := s.RGBA(240, 246, 255, (0.58+level*0.36)*depthAlpha)
		if level > 0.25 || sp.kind == speakerSub {
			frontCol = frontCol.Mix(accent, clamp32(0.40+level*0.52, 0, 0.88))
		}

		// Each of the 12 cube edges belongs to 2 adjacent faces: visible if either
		// adjacent face points toward the camera.
		type cubeEdge struct {
			a, b    int
			visible bool
			isFront bool
		}
		edges := [12]cubeEdge{
			// Rear face edges
			{4, 5, showRear || showTop, false},
			{5, 7, showRear || showRight, false},
			{7, 6, showRear || showBot, false},
			{6, 4, showRear || showLeft, false},
			// Side depth ribs
			{0, 4, showTop || showLeft, false},
			{1, 5, showTop || showRight, false},
			{2, 6, showBot || showLeft, false},
			{3, 7, showBot || showRight, false},
			// Front acoustic baffle perimeter
			{0, 1, showFront || showTop, true},
			{1, 3, showFront || showRight, true},
			{3, 2, showFront || showBot, true},
			{2, 0, showFront || showLeft, true},
		}
		drawDriver := func(behind bool) {
			baffleCenter := sp.pos.add(fwd.mul(halfD))
			wx, wy, _, wscale, wok := cam.project(baffleCenter)
			if !wok {
				return
			}
			radWorld := float32(0.092)
			if sp.kind == speakerSub {
				radWorld = 0.115
			}
			wr := clamp32(radWorld*wscale, 3.5, 16)
			fillAlpha := float32(0.78) * depthAlpha
			ringAlpha := (0.52 + level*0.46) * depthAlpha
			if behind {
				// Seen through the transparent wireframe cabinet from behind:
				// keep the front baffle driver clearly visible without heavy
				// opaque fill blocking the interior ribs.
				fillAlpha = float32(0.42) * depthAlpha
				ringAlpha = (0.44 + level*0.40) * depthAlpha
			}
			paint.Fill(ui.Rect{X: wx - wr, Y: wy - wr, W: 2 * wr, H: 2 * wr},
				s.RGBA(8, 11, 18, fillAlpha), wr)
			paint.Border(ui.Rect{X: wx - wr, Y: wy - wr, W: 2 * wr, H: 2 * wr},
				accent.Alpha(ringAlpha), 1.35, wr)
		}

		// Draw in true 3D transparent-wireframe order:
		// - When looking from behind (!showFront), the front baffle and its
		//   driver aperture sit on the far side of the open wireframe cage, so
		//   paint them first and layer nearer side/rear ribs cleanly in front.
		// - When looking from the front (showFront), paint hidden/rear/side
		//   wireframe ribs first, then the front driver aperture and baffle.
		if !showFront {
			for _, e := range edges {
				if e.visible {
					continue
				}
				a, b := corners[e.a], corners[e.b]
				st.queueSeg(paint, a.x, a.y, b.x, b.y, 0.85, hiddenCol)
			}
			for _, e := range edges {
				if !e.visible || !e.isFront {
					continue
				}
				a, b := corners[e.a], corners[e.b]
				st.queueSeg(paint, a.x, a.y, b.x, b.y, 1.35+level*0.35, frontCol)
			}
			st.flushSegs(paint)
			drawDriver(true)
			for _, e := range edges {
				if !e.visible || e.isFront {
					continue
				}
				a, b := corners[e.a], corners[e.b]
				st.queueSeg(paint, a.x, a.y, b.x, b.y, 1.10+level*0.20, visCol)
			}
			st.flushSegs(paint)
		} else {
			for _, e := range edges {
				if e.visible {
					continue
				}
				a, b := corners[e.a], corners[e.b]
				st.queueSeg(paint, a.x, a.y, b.x, b.y, 0.85, hiddenCol)
			}
			for _, e := range edges {
				if !e.visible || e.isFront {
					continue
				}
				a, b := corners[e.a], corners[e.b]
				st.queueSeg(paint, a.x, a.y, b.x, b.y, 1.10+level*0.20, visCol)
			}
			st.flushSegs(paint)
			drawDriver(false)
			for _, e := range edges {
				if !e.visible || !e.isFront {
					continue
				}
				a, b := corners[e.a], corners[e.b]
				st.queueSeg(paint, a.x, a.y, b.x, b.y, 1.45+level*0.45, frontCol)
			}
			st.flushSegs(paint)
		}

		// Subtle inward acoustic aiming tick pointing from front baffle toward listener.
		bafflePt := sp.pos.add(fwd.mul(halfD))
		aimTip := sp.pos.add(fwd.mul(halfD + 0.18 + level*0.12))
		if ax0, ay0, _, _, ok0 := cam.project(bafflePt); ok0 {
			if ax1, ay1, _, _, ok1 := cam.project(aimTip); ok1 {
				st.paintSeg(paint, ax0, ay0, ax1, ay1, 1.1+level*0.5, accent.Alpha((0.26+level*0.48)*depthAlpha))
			}
		}
	}

	// 4. Minimal architectural channel badge (brightens gold when driven).
	if size >= 22 {
		tagCol := s.RGBA(255, 255, 255, 0.60+level*0.36)
		if level > 0.35 || (sp.kind == speakerSub && level > 0.20) {
			tagCol = spatialGold.Alpha(0.78 + level*0.22)
		}
		tl := st.shapeText(paint, sp.label, 10, 650, false)
		pillW := tl.Width + 10
		pillH := tl.Height + 3
		lx := sx - pillW/2
		var ly float32
		if allOK {
			ly = maxY + 5
			if sp.kind == speakerCeiling || (sp.label == "C" && !cam.firstPerson) {
				ly = minY - pillH - 5
			} else if sp.kind == speakerSub && !cam.firstPerson {
				lx = maxX + 6
				ly = (minY+maxY)/2 - pillH/2
			}
		} else {
			ly = sy + half*0.78
			if sp.kind == speakerCeiling || (sp.label == "C" && !cam.firstPerson) {
				ly = sy - half*0.78 - pillH
			}
		}
		pill := ui.Rect{X: lx, Y: ly, W: pillW, H: pillH}
		paint.Fill(pill, s.RGBA(10, 14, 24, 0.66), pillH/2)
		paint.Border(pill, tagCol.Alpha(0.34), 0.8, pillH/2)
		paint.Text(tl, lx+5, ly+1.5, tagCol)
	}
}
