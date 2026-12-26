package ui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/spatial"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/locales"
)

const (
	spatialMixRadius = float32(2.19327927) // room half-extent in meters
	spatialFloorZ    = float32(-1.12)      // acoustic floor plane below ear level (meters)
	spatialTrailLen  = 36
	spatialTrailBand = 8

	// First-person HUD clearances keep directional cues out of the compass and
	// the persistent bottom transport/ribbon without adding another panel.
	spatialFPTopClear    = float32(104)
	spatialFPBottomClear = float32(108)
	spatialFPEdgeInset   = float32(28)
)

// AMDL's own spatial palette: harmonizes with albumLight, frosted deckGlass,
// qAccent sapphire-periwinkle, and Hi-Res / Atmos champagne gold.
var (
	spatialGold   = s.Hex("#efc579")
	spatialGoldHi = s.Hex("#fff4d1")
	spatialIce    = s.Hex("#93a8ff")
	spatialEarL   = s.Hex("#7cc8ff")
	spatialEarR   = s.Hex("#f4a6b8")
)

// Curated aurora/glass acoustic hues (degrees) — harmonious over cover light
// rather than raw high-saturation rainbow primaries.
var spatialPaletteHues = [...]float32{
	205, // glacial sky
	228, // sapphire periwinkle
	182, // lagoon cyan
	256, // iris mist
	338, // rose quartz
	26,  // warm apricot
	158, // seafoam
	286, // lavender
	196, // ice teal
	44,  // champagne amber
	218, // cerulean
	316, // orchid pearl
	168, // aqua mint
	14,  // coral mist
	242, // twilight indigo
	52,  // soft gold
}

type vec3 struct{ x, y, z float32 }

func (v vec3) add(o vec3) vec3 { return vec3{v.x + o.x, v.y + o.y, v.z + o.z} }
func (v vec3) sub(o vec3) vec3 { return vec3{v.x - o.x, v.y - o.y, v.z - o.z} }
func (v vec3) mul(k float32) vec3 {
	return vec3{v.x * k, v.y * k, v.z * k}
}
func (v vec3) dot(o vec3) float32 { return v.x*o.x + v.y*o.y + v.z*o.z }
func (v vec3) cross(o vec3) vec3 {
	return vec3{v.y*o.z - v.z*o.y, v.z*o.x - v.x*o.z, v.x*o.y - v.y*o.x}
}
func (v vec3) len() float32 {
	return float32(math.Sqrt(float64(v.x*v.x + v.y*v.y + v.z*v.z)))
}
func (v vec3) norm() vec3 {
	l := v.len()
	if l < 1e-6 {
		return vec3{}
	}
	return vec3{v.x / l, v.y / l, v.z / l}
}

func spatialHue(index int, isLFE bool) float32 {
	if isLFE {
		return 42
	}
	return spatialPaletteHues[index%len(spatialPaletteHues)]
}

func spatialChannelTag(obj spatial.SceneObject) string {
	if obj.IsLFE {
		return "LFE"
	}
	if obj.Bed != "" {
		return obj.Bed
	}
	return strconv.Itoa(obj.Index + 1)
}

func spatialChannelTitle(obj spatial.SceneObject) string {
	if obj.IsLFE {
		return "LFE"
	}
	if obj.Bed != "" {
		return obj.Bed
	}
	return locales.PlayerSpatialObjectLabel(obj.Index + 1)
}

func hslColor(hDeg, sat, light, alpha float32) s.Color {
	h := math.Mod(float64(hDeg), 360)
	if h < 0 {
		h += 360
	}
	c := (1 - math.Abs(2*float64(light)-1)) * float64(sat)
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := float64(light) - c/2
	var r, g, b float64
	switch {
	case h < 60:
		r, g, b = c, x, 0
	case h < 120:
		r, g, b = x, c, 0
	case h < 180:
		r, g, b = 0, c, x
	case h < 240:
		r, g, b = 0, x, c
	case h < 300:
		r, g, b = x, 0, c
	default:
		r, g, b = c, 0, x
	}
	toByte := func(v float64) uint8 {
		v = max(0, min(1, v+m))
		return uint8(math.Round(v * 255))
	}
	return s.RGBA(toByte(r), toByte(g), toByte(b), clamp32(alpha, 0, 1))
}

func clamp32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func rmsToLevel(rms float32) (level float32, db float32) {
	if rms <= 1e-6 {
		return 0, -60
	}
	db = float32(20 * math.Log10(float64(rms)))
	if db < -60 {
		return 0, -60
	}
	if db > 0 {
		db = 0
	}
	return (db + 60) / 60, db
}

// spatialCamera handles 3D-to-2D perspective projection for both Orbit and First-Person views.
type spatialCamera struct {
	firstPerson bool
	eye         vec3
	right       vec3
	up          vec3
	forward     vec3
	rect        ui.Rect
	focal       float32
}

func buildSpatialCamera(r ui.Rect, firstPerson bool, camAz, camPitch, camDist, fpvZoom float32, listener vec3, orient spatial.Orientation) spatialCamera {
	cam := spatialCamera{firstPerson: firstPerson, rect: r}
	minDim := min(r.W, r.H)
	if firstPerson {
		cam.eye = vec3{listener.x, listener.y, listener.z + 0.04}
		cam.right, cam.forward, cam.up = listenerBasis(orient)
		cam.focal = minDim * 0.80 / clamp32(fpvZoom, 0.55, 1.7)
		return cam
	}
	// Aim slightly below ear level so the 3D studio dome + overhead height pods
	// float in the visual center between the top bar and the bottom spectrum ribbon.
	target := vec3{listener.x * 0.35, listener.y * 0.35, -0.36}
	cp := float32(math.Cos(float64(camPitch)))
	sp := float32(math.Sin(float64(camPitch)))
	sa := float32(math.Sin(float64(camAz)))
	ca := float32(math.Cos(float64(camAz)))
	offset := vec3{-sa * cp * camDist, -ca * cp * camDist, sp * camDist}
	cam.eye = target.add(offset)
	cam.forward = target.sub(cam.eye).norm()
	cam.right = cam.forward.cross(vec3{0, 0, 1}).norm()
	if cam.right == (vec3{}) {
		cam.right = vec3{1, 0, 0}
	}
	cam.up = cam.right.cross(cam.forward).norm()
	cam.focal = minDim * 0.96
	return cam
}

// listenerBasis computes listener-local right (+X), forward (+Y), and up (+Z)
// matching spatial.Orientation (+yaw turns right, +pitch looks up, +roll tilts right ear down).
func listenerBasis(o spatial.Orientation) (right, forward, up vec3) {
	const deg = math.Pi / 180
	yaw := o.Yaw * deg
	pitch := o.Pitch * deg
	roll := o.Roll * deg
	sy, cy := float32(math.Sin(yaw)), float32(math.Cos(yaw))
	sp, cp := float32(math.Sin(pitch)), float32(math.Cos(pitch))
	sr, cr := float32(math.Sin(roll)), float32(math.Cos(roll))

	forward = vec3{sy * cp, cy * cp, sp}.norm()
	flatRight := vec3{cy, -sy, 0}.norm()
	flatUp := flatRight.cross(forward).norm()
	right = flatRight.mul(cr).sub(flatUp.mul(sr)).norm()
	up = right.cross(forward).norm()
	return right, forward, up
}

func (c spatialCamera) project(p vec3) (sx, sy, depth, scale float32, ok bool) {
	d := p.sub(c.eye)
	cz := d.dot(c.forward)
	if cz < 0.14 {
		return 0, 0, cz, 0, false
	}
	cx := d.dot(c.right)
	cy := d.dot(c.up)
	scale = c.focal / cz
	sx = c.rect.X + c.rect.W*0.5 + cx*scale
	sy = c.rect.Y + c.rect.H*0.5 - cy*scale
	return sx, sy, cz, scale, true
}

// spatialFirstPersonEdgeMarker projects an object to the nearest edge of the
// first-person playfield when it is behind the camera or outside the visible
// safe rectangle. The returned direction points from screen center toward the
// marker, which lets the painter draw a small inward-facing chevron.
func spatialFirstPersonEdgeMarker(r ui.Rect, cam spatialCamera, pos vec3) (ui.Point, float32, float32, bool) {
	safe := ui.Rect{
		X: r.X + spatialFPEdgeInset,
		Y: r.Y + spatialFPTopClear,
		W: max(0, r.W-2*spatialFPEdgeInset),
		H: max(0, r.H-spatialFPTopClear-spatialFPBottomClear),
	}
	if safe.W < 32 || safe.H < 32 {
		return ui.Point{}, 0, 0, false
	}

	sx, sy, depth, _, projected := cam.project(pos)
	if projected && sx >= safe.X && sx <= safe.X+safe.W && sy >= safe.Y && sy <= safe.Y+safe.H {
		return ui.Point{}, 0, 0, false
	}

	d := pos.sub(cam.eye)
	dx := d.dot(cam.right)
	dy := -d.dot(cam.up)
	if math.Hypot(float64(dx), float64(dy)) < 0.01 {
		// A source directly behind the listener has no screen-plane component.
		// Put it at the bottom edge, matching the back half of the compass.
		if depth < 0.14 {
			dy = 1
		} else {
			return ui.Point{}, 0, 0, false
		}
	}
	length := float32(math.Hypot(float64(dx), float64(dy)))
	dx, dy = dx/length, dy/length

	halfW, halfH := safe.W/2, safe.H/2
	tx, ty := float32(math.Inf(1)), float32(math.Inf(1))
	if abs := float32(math.Abs(float64(dx))); abs > 0.001 {
		tx = halfW / abs
	}
	if abs := float32(math.Abs(float64(dy))); abs > 0.001 {
		ty = halfH / abs
	}
	t := min(tx, ty)
	cx, cy := safe.X+halfW, safe.Y+halfH
	return ui.Point{X: cx + dx*t, Y: cy + dy*t}, dx, dy, true
}

type spatialHitOrb struct {
	index  int
	sx, sy float32
	radius float32
	depth  float32
}

type spatialOrbAnim struct {
	initialized bool
	pos         vec3
	level       float32
	db          float32
	silentFor   float32
	trail       [spatialTrailLen]vec3
	trailHead   int
	trailCount  int
}

type spatialDrawItem struct {
	kind  uint8
	index int
	depth float32
}

type spatialDomeKey struct {
	wPx, hPx    int
	scale       float32
	firstPerson bool
	camAz       float32
	camPitch    float32
	camDist     float32
	fpvZoom     float32
	walkX       float32
	walkY       float32
	yaw         float64
	pitch       float64
	roll        float64
}

type spatialStageState struct {
	firstPerson     *ui.Signal[bool]
	tour            *ui.Signal[bool]
	walk            *ui.Signal[bool]
	focus           *ui.Signal[float64]
	height          *ui.Signal[float64]
	hovered         *ui.Signal[int] // -1 = none
	mixSig          *ui.Signal[spatial.ObjectMix]
	poseText        *ui.Signal[string]
	statusText      *ui.Signal[string]
	sceneActive     *ui.Signal[bool]
	objCount        *ui.Signal[int]
	inPaint         bool
	pendingPose     string
	pendingStatus   string
	pendingObjCount int
	pendingObjValid bool

	// Camera & listener state (UI thread only)
	camAz    float32
	camPitch float32
	camDist  float32
	fpvZoom  float32

	yaw, pitch, roll float64
	walkX, walkY     float32
	promptBlur       spatialPromptBlurCache
	walkKeys         [4]bool // W, A, S, D

	// Live smoothed telemetry state
	lastSnap       spatial.SceneSnapshot
	lastSnapFrame  int64
	hasSnap        bool
	lastTick       time.Time
	lastHUDPush    time.Time
	lastChipPush   time.Time
	pulseClock     float64
	orbs           [spatial.MaxObjects]spatialOrbAnim
	speakerLevels  [12]float32
	lastChipLevels [spatial.MaxObjects]float32
	lastChipMix    spatial.ObjectMix
	lastChipHover  int
	lfeLevel       float32
	hits           []spatialHitOrb
	drawItems      []spatialDrawItem
	calloutIdx     []int
	stops2         [2]ui.GradientStop
	stops3         [3]ui.GradientStop
	canvasEl       ui.Element
	chipEls        [spatial.MaxObjects]ui.Element
	// Cached static offscreen dome & shaped text layouts (optionally shared
	// across pane toggles via spatialStageCache so re-entry skips FBO rebuilds).
	cache          *spatialStageCache
	textCache      map[spatialTextKey]*ui.TextLayout
	textCacheScale float32
	domeCanvas     *ui.Canvas
	domeKey        spatialDomeKey
	domeVals       *shader.Values
	gimbalVals     *shader.Values
	lineRects      []ui.Rect
	lineData       []float32

	// Zero-allocation reusable closure state for GPU-rotated line segments.
	segPainter *ui.Painter
	segRect    ui.Rect
	segCol     s.Color
	segRad     float32
	segDraw    func()

	// Active pointer drag
	dragging    bool
	dragButton  int
	dragShift   bool
	dragStartX  float32
	dragStartY  float32
	dragLastX   float32
	dragLastY   float32
	dragMoved   bool
	lastHoverAt ui.Point
}

// spatialStageCache retains the static dome FBO and shaped text layouts across
// Spatial <-> Lyrics switches within a single Now Playing modal session.
type spatialStageCache struct {
	domeCanvas     *ui.Canvas
	domeKey        spatialDomeKey
	textCache      map[spatialTextKey]*ui.TextLayout
	textCacheScale float32
}

func newSpatialStageState(cache *spatialStageCache) *spatialStageState {
	st := &spatialStageState{
		firstPerson:   ui.NewSignal(false),
		tour:          ui.NewSignal(false),
		walk:          ui.NewSignal(false),
		focus:         ui.NewSignal(0.0),
		height:        ui.NewSignal(1.0),
		hovered:       ui.NewSignal(-1),
		mixSig:        ui.NewSignal(spatial.ObjectMix{}),
		poseText:      ui.NewSignal("+0° · +0°"),
		statusText:    ui.NewSignal(""),
		sceneActive:   ui.NewSignal(false),
		objCount:      ui.NewSignal(0),
		camAz:         0.0,
		camPitch:      0.52,
		camDist:       9.3,
		fpvZoom:       1.0,
		lastChipHover: -1,
		hits:          make([]spatialHitOrb, 0, spatial.MaxObjects),
		drawItems:     make([]spatialDrawItem, 0, spatial.MaxObjects+13),
		calloutIdx:    make([]int, 0, 4),
		lineRects:     make([]ui.Rect, 0, 32),
		lineData:      make([]float32, 0, 32*spatialSegStride),
		cache:         cache,
	}
	if cache != nil {
		if cache.textCache == nil {
			cache.textCache = make(map[spatialTextKey]*ui.TextLayout, 64)
		}
		st.textCache = cache.textCache
		st.textCacheScale = cache.textCacheScale
		st.domeCanvas = cache.domeCanvas
		st.domeKey = cache.domeKey
	} else {
		st.textCache = make(map[spatialTextKey]*ui.TextLayout, 64)
	}
	st.segDraw = func() {
		st.segPainter.Fill(st.segRect, st.segCol, st.segRad)
	}
	return st
}

// needsAnimation reports whether the 3D stage has live audio, motion, or
// unfinished decay/trail evaporation requiring another animation frame.
// Once paused and settled (~0.35 s), the canvas drops to 0 fps / 0% CPU.
func (st *spatialStageState) needsAnimation(playing bool) bool {
	if playing || st.dragging || st.tour.Peek() ||
		st.walkKeys[0] || st.walkKeys[1] || st.walkKeys[2] || st.walkKeys[3] {
		return true
	}
	if st.lfeLevel > 0.004 {
		return true
	}
	for _, lv := range st.speakerLevels {
		if lv > 0.004 {
			return true
		}
	}
	for i := range st.orbs {
		if st.orbs[i].level > 0.004 || st.orbs[i].trailCount > 0 {
			return true
		}
	}
	return false
}

type spatialTextKey struct {
	text   string
	size10 uint16 // font size * 10
	weight uint16
	tnum   bool
}

// shapeText caches shaped layouts across animation frames so WebAssembly never
// invokes Canvas2D measureText on every 60fps tick for static stage labels.
func (st *spatialStageState) shapeText(paint *ui.Painter, text string, size float32, weight int, tnum bool) *ui.TextLayout {
	sc := paint.Scale()
	if sc != st.textCacheScale {
		clear(st.textCache)
		st.textCacheScale = sc
		if st.cache != nil {
			st.cache.textCacheScale = sc
		}
	}
	k := spatialTextKey{
		text:   text,
		size10: uint16(math.Round(float64(size) * 10)),
		weight: uint16(weight),
		tnum:   tnum,
	}
	if tl, ok := st.textCache[k]; ok {
		return tl
	}
	if len(st.textCache) > 256 {
		clear(st.textCache)
	}
	var attr s.Attr
	if tnum {
		attr = s.Of(s.FontSize(size), s.FontWeight(weight), s.FontFeatures("tnum"))
	} else {
		attr = s.Of(s.FontSize(size), s.FontWeight(weight))
	}
	tl := paint.ShapeText(text, attr, 0)
	st.textCache[k] = tl
	return tl
}

func (st *spatialStageState) resetView() {
	st.camAz = 0.0
	st.camPitch = 0.52
	st.camDist = 9.3
	st.fpvZoom = 1.0
	st.yaw, st.pitch, st.roll = 0, 0, 0
	st.walkX, st.walkY = 0, 0
	st.tour.Set(false)
	st.updatePoseText()
}

func (st *spatialStageState) resetTrails() {
	for i := range st.orbs {
		st.orbs[i] = spatialOrbAnim{}
	}
	st.speakerLevels = [12]float32{}
	st.lfeLevel = 0
}

func (st *spatialStageState) updatePoseText() {
	var text string
	if st.walkX != 0 || st.walkY != 0 {
		text = fmt.Sprintf("%+.0f° · %+.0f° · (%+.1f, %+.1f)", st.yaw, st.pitch, st.walkX*spatialMixRadius, st.walkY*spatialMixRadius)
	} else {
		text = fmt.Sprintf("%+.0f° · %+.0f°", st.yaw, st.pitch)
	}
	if st.inPaint {
		st.pendingPose = text
	} else {
		st.poseText.Set(text)
	}
}

func (st *spatialStageState) publishPending() {
	if st.pendingPose != "" && st.pendingPose != st.poseText.Peek() {
		st.poseText.Set(st.pendingPose)
	}
	if st.pendingStatus != "" && st.pendingStatus != st.statusText.Peek() {
		st.statusText.Set(st.pendingStatus)
	}
	if st.pendingObjValid && st.pendingObjCount != st.objCount.Peek() {
		st.objCount.Set(st.pendingObjCount)
	}
	st.pendingPose, st.pendingStatus = "", ""
	st.pendingObjValid = false
}

func (st *spatialStageState) step(now time.Time, snap spatial.SceneSnapshot, hasSnap bool, playing bool, tracking bool, pushPose func(spatial.Orientation), pushTuning func()) {
	dt := float32(1.0 / 60.0)
	if !st.lastTick.IsZero() {
		d := float32(now.Sub(st.lastTick).Seconds())
		if d > 0 {
			dt = clamp32(d, 1.0/180.0, 0.05)
		}
	}
	st.lastTick = now
	if playing {
		st.pulseClock += float64(dt)
	}

	var moveF, moveR float32
	if st.walkKeys[0] {
		moveF += 1
	}
	if st.walkKeys[2] {
		moveF -= 1
	}
	if st.walkKeys[3] {
		moveR += 1
	}
	if st.walkKeys[1] {
		moveR -= 1
	}
	if moveF != 0 || moveR != 0 {
		const walkSpeed = float32(1.05)
		yawRad := st.yaw * math.Pi / 180
		sy, cy := float32(math.Sin(yawRad)), float32(math.Cos(yawRad))
		dx := (moveF*sy + moveR*cy) * walkSpeed * dt
		dy := (moveF*cy - moveR*sy) * walkSpeed * dt
		st.walkX = clamp32(st.walkX+dx, -2.2, 2.2)
		st.walkY = clamp32(st.walkY+dy, -2.2, 2.2)
		pushTuning()
		st.updatePoseText()
	}

	if st.tour.Peek() && !tracking && !st.dragging {
		st.yaw += 24.0 * float64(dt)
		if st.yaw > 180 {
			st.yaw -= 360
		}
		pushPose(spatial.Orientation{Yaw: st.yaw, Pitch: st.pitch, Roll: st.roll})
	} else if tracking && hasSnap {
		st.yaw = snap.Orientation.Yaw
		st.pitch = snap.Orientation.Pitch
		st.roll = snap.Orientation.Roll
	}

	if hasSnap {
		if st.hasSnap && st.lastSnap.Objects > 0 {
			rate := int64(max(snap.SampleRate, 48000))
			delta := snap.Frame - st.lastSnapFrame
			if delta < -spatial.Samples*4 || delta > rate*2 {
				st.resetTrails()
			}
		}
		st.lastSnap = snap
		st.lastSnapFrame = snap.Frame
		st.hasSnap = true
		if snap.Objects != st.objCount.Peek() {
			st.pendingObjCount = snap.Objects
			st.pendingObjValid = true
		}
	}
	if !st.hasSnap {
		return
	}

	lfeRaw, _ := rmsToLevel(st.lastSnap.LFERMS)
	if !playing {
		lfeRaw = 0
	}
	lfeRate := float32(4)
	if lfeRaw > st.lfeLevel {
		lfeRate = 30
	}
	st.lfeLevel += (lfeRaw - st.lfeLevel) * (1 - float32(math.Exp(float64(-dt*lfeRate))))

	posAlpha := 1 - float32(math.Exp(float64(-dt*18)))
	atkAlpha := 1 - float32(math.Exp(float64(-dt*30)))
	relAlpha := 1 - float32(math.Exp(float64(-dt*4)))

	for i := range st.speakerLevels {
		raw, _ := rmsToLevel(st.lastSnap.SpeakerRMS[i])
		if !playing {
			raw = 0
		}
		a := relAlpha
		if raw > st.speakerLevels[i] {
			a = atkAlpha
		}
		st.speakerLevels[i] += (raw - st.speakerLevels[i]) * a
	}

	count := min(st.lastSnap.Objects, spatial.MaxObjects)
	for i := range count {
		obj := st.lastSnap.Object[i]
		anim := &st.orbs[i]
		if !obj.Active || obj.IsLFE {
			anim.level *= (1 - relAlpha)
			anim.silentFor += dt
			if anim.trailCount > 0 {
				anim.trailCount = max(0, anim.trailCount-2)
			}
			continue
		}
		target := vec3{obj.X * spatialMixRadius, obj.Y * spatialMixRadius, obj.Z * spatialMixRadius}
		isBed := obj.Bed != ""
		hasSignal := playing && obj.Gain > 0 && obj.RMS > 1e-5

		if !anim.initialized {
			// In Dolby Atmos OAMD, silent/priming frames before a dynamic object
			// enters frequently encode raw (0, 0, 0), which maps to front-left
			// (-1, +1, 0). Defer initializing dynamic objects until real audio
			// arrives so they bloom in place at their true 3D coordinates.
			if !isBed && !hasSignal {
				anim.level = 0
				anim.db = -60
				anim.trailCount = 0
				continue
			}
			anim.pos = target
			anim.initialized = true
			anim.silentFor = 0
			anim.trailCount = 0
		} else if isBed || hasSignal {
			jumpDist := target.sub(anim.pos).len()
			if (!isBed && anim.silentFor > 0.25 && jumpDist > 0.65) || jumpDist > 2.2 {
				anim.pos = target
				anim.trailCount = 0
			} else {
				anim.pos = vec3{
					anim.pos.x + (target.x-anim.pos.x)*posAlpha,
					anim.pos.y + (target.y-anim.pos.y)*posAlpha,
					anim.pos.z + (target.z-anim.pos.z)*posAlpha,
				}
			}
			if hasSignal {
				anim.silentFor = 0
			} else {
				anim.silentFor += dt
			}
		} else {
			// Preserve last real audible position while silent/paused so silent
			// OAMD reset frames cannot drag orbs back toward front-left.
			anim.silentFor += dt
		}

		raw, db := rmsToLevel(obj.RMS)
		if !playing || obj.Gain <= 0 {
			raw, db = 0, -60
		}
		a := relAlpha
		if raw > anim.level {
			a = atkAlpha
		}
		anim.level += (raw - anim.level) * a
		anim.db = db

		if playing && obj.Audible && hasSignal && anim.level > 0.04 {
			anim.trail[anim.trailHead] = anim.pos
			anim.trailHead = (anim.trailHead + 1) % spatialTrailLen
			if anim.trailCount < spatialTrailLen {
				anim.trailCount++
			}
		} else if !obj.Audible {
			anim.trailCount = 0
		} else if anim.trailCount > 0 && (!playing || !hasSignal || anim.level < 0.03) {
			anim.trailCount = max(0, anim.trailCount-2)
		}
	}

	if now.Sub(st.lastHUDPush) >= 160*time.Millisecond {
		st.lastHUDPush = now
		st.updatePoseText()
		activeObj := st.lastSnap.Objects
		if st.lastSnap.LFE >= 0 && activeObj > 0 {
			activeObj--
		}
		layoutTag := stringsUpperLayout(st.lastSnap.Layout)
		target := layoutTag
		if st.lastSnap.Head != "" && st.lastSnap.Layout == spatial.Binaural {
			target = st.lastSnap.Head
		}
		st.pendingStatus = locales.PlayerSpatialStatus(activeObj, target)
	}
}

func stringsUpperLayout(l spatial.Layout) string {
	switch l {
	case spatial.Binaural:
		return locales.PlayerBinaural()
	case "":
		return "EC-3"
	default:
		return string(l)
	}
}

func (st *spatialStageState) hitOrbAt(x, y float32) int {
	best := -1
	bestDepth := float32(math.Inf(1))
	for _, h := range st.hits {
		dx, dy := x-h.sx, y-h.sy
		r := max(h.radius+5, 16)
		if d2 := dx*dx + dy*dy; d2 <= r*r && h.depth <= bestDepth {
			bestDepth = h.depth
			best = h.index
		}
	}
	return best
}

func (st *spatialStageState) paint(paint *ui.Painter, r ui.Rect) {
	if r.W < 4 || r.H < 4 {
		return
	}
	// AMDL's own GPU-dithered living albumLight backdrop sits right behind this
	// transparent stage canvas so colors stay 100% unified with Now Playing
	// with zero secondary 8-bit banding.

	fpv := st.firstPerson.Peek()
	listener := vec3{st.walkX * spatialMixRadius, st.walkY * spatialMixRadius, 0}
	orient := spatial.Orientation{Yaw: st.yaw, Pitch: st.pitch, Roll: st.roll}
	cam := buildSpatialCamera(r, fpv, st.camAz, st.camPitch, st.camDist, st.fpvZoom, listener, orient)

	paint.Clip(r, 0, func() {
		if paint.Accelerated() {
			// GPU path: render all dome rings, hemispherical meridian ribs,
			// live LFE floor ripples, and directional Focus range arcs
			// analytically in a single fragment pass (exact pure circles at
			// any zoom, drag/tour cadence, or HiDPI scale with zero dome FBO).
			if !fpv {
				st.paintFocusFieldGlow(paint, cam, listener, orient, float32(st.focus.Peek()))
			}
			st.paintAcousticDomeShader(paint, r, cam, listener, orient, fpv)
			st.paintAcousticDomeTicks(paint, cam, 1)
			st.flushSegs(paint)
			if !fpv {
				st.paintFocusFieldRays(paint, cam, listener, orient, float32(st.focus.Peek()))
			}
		} else {
			// Software fallback (headless tests / non-accelerated surfaces):
			// retain full-subdivision rings without interactive decimation.
			st.paintAcousticDomeCached(paint, r, fpv, listener, orient)
			st.paintLFERipples(paint, cam, listener)
			if !fpv {
				st.paintFocusField(paint, cam, listener, orient, float32(st.focus.Peek()))
			}
		}
		// Paint 3D studio monitors and floating sound objects across the full
		// stage without an inner horizontal scissor so high-elevation object
		// halos attenuate naturally instead of slicing off at the top bar.
		st.paintEntities(paint, cam, fpv, listener, orient)
		if !fpv {
			st.paintCardinalMarkers(paint, cam)
		}
		if fpv {
			st.paintFirstPersonEdgeIndicators(paint, r, cam)
			st.paintFirstPersonHUD(paint, r)
		}
	})
}

// paintAcousticDomeCached renders the high-subdivision static acoustic dome
// into an offscreen Canvas on software/headless renderers whenever the
// viewport size or camera changes, turning steady-state frames into a single
// textured blit. Accelerated GPU renderers bypass this FBO completely via
// spatialDomeShader.
func (st *spatialStageState) paintAcousticDomeCached(paint *ui.Painter, r ui.Rect, fpv bool, listener vec3, orient spatial.Orientation) {
	sc := paint.Scale()
	if sc <= 0 {
		sc = 1
	}
	wPx := max(1, int(math.Round(float64(r.W*sc))))
	hPx := max(1, int(math.Round(float64(r.H*sc))))
	key := spatialDomeKey{
		wPx:         wPx,
		hPx:         hPx,
		scale:       sc,
		firstPerson: fpv,
		camAz:       st.camAz,
		camPitch:    st.camPitch,
		camDist:     st.camDist,
		fpvZoom:     st.fpvZoom,
		walkX:       st.walkX,
		walkY:       st.walkY,
	}
	if fpv {
		key.yaw, key.pitch, key.roll = orient.Yaw, orient.Pitch, orient.Roll
	}
	if st.domeCanvas == nil || st.domeKey != key {
		if st.domeCanvas == nil || st.domeKey.wPx != wPx || st.domeKey.hPx != hPx {
			st.domeCanvas = ui.NewCanvas(wPx, hPx)
		}
		pxRect := ui.Rect{W: float32(wPx), H: float32(hPx)}
		pxCam := buildSpatialCamera(pxRect, fpv, st.camAz, st.camPitch, st.camDist, st.fpvZoom, listener, orient)
		st.domeCanvas.Draw(paint, func(cp *ui.Painter) {
			st.paintAcousticDome(cp, pxCam, sc)
		})
		st.domeKey = key
		if st.cache != nil {
			st.cache.domeCanvas = st.domeCanvas
			st.cache.domeKey = key
		}
	}
	paint.Image(st.domeCanvas.Bitmap(), r, ui.FillBox)
}

// paintAcousticDomeTicks queues the 24 radial polar degree ticks along the
// studio speaker ring on the floor plane (batched via DrawInstances on GPU).
func (st *spatialStageState) paintAcousticDomeTicks(paint *ui.Painter, cam spatialCamera, strokeScale float32) {
	for i := range 24 {
		a := float64(i) * math.Pi / 12
		ca, sa := float32(math.Cos(a)), float32(math.Sin(a))
		major := i%6 == 0
		inner := spatialSpeakerRadius - 0.11
		outer := spatialSpeakerRadius + 0.11
		col := s.RGBA(255, 255, 255, 0.16)
		if major {
			inner = spatialSpeakerRadius - 0.18
			outer = spatialSpeakerRadius + 0.18
			col = s.RGBA(255, 255, 255, 0.28)
		}
		if i == 6 { // +Y Front
			col = spatialGold.Alpha(0.80)
		}
		if x0, y0, x1, y1, ok := clipSegment3D(cam, vec3{ca * inner, sa * inner, spatialFloorZ}, vec3{ca * outer, sa * outer, spatialFloorZ}); ok {
			st.queueSeg(paint, x0, y0, x1, y1, 1.1*strokeScale, col)
		}
	}
}

// paintAcousticDomeLines draws both the radial ticks and the orthogonal floor
// cross-axes for the software fallback path (GPU renders floor axes inside
// spatialDomeShader).
func (st *spatialStageState) paintAcousticDomeLines(paint *ui.Painter, cam spatialCamera, strokeScale float32) {
	st.paintAcousticDomeTicks(paint, cam, strokeScale)
	st.flushSegs(paint)

	// Soft orthogonal cross-axis guidelines on floor.
	axisCol := s.RGBA(255, 255, 255, 0.065)
	st.paintLine3D(paint, cam, vec3{-3.25, 0, spatialFloorZ}, vec3{3.25, 0, spatialFloorZ}, strokeScale, axisCol)
	st.paintLine3D(paint, cam, vec3{0, -3.25, spatialFloorZ}, vec3{0, 3.25, spatialFloorZ}, strokeScale, axisCol)
}

// paintAcousticDome draws AMDL's signature architectural acoustic polar stage
// for the software fallback path using high-subdivision rotated quads.
func (st *spatialStageState) paintAcousticDome(paint *ui.Painter, cam spatialCamera, strokeScale float32) {
	drawHorizontalCircle := func(rad, z, width float32, col s.Color, segs int, dashed bool) {
		w := width * strokeScale
		var prevX, prevY float32
		var hasPrev bool
		for i := range segs + 1 {
			a := float64(i) * 2 * math.Pi / float64(segs)
			x := float32(math.Cos(a)) * rad
			y := float32(math.Sin(a)) * rad
			sx, sy, _, _, ok := cam.project(vec3{x, y, z})
			if !ok {
				hasPrev = false
				continue
			}
			if hasPrev && (!dashed || i%2 == 1) {
				if dashed {
					st.paintSeg(paint, prevX, prevY, sx, sy, w, col)
				} else {
					st.paintPolySeg(paint, prevX, prevY, sx, sy, w, col)
				}
			}
			prevX, prevY, hasPrev = sx, sy, true
		}
	}

	// Concentric polar floor rings aligned to mix sphere & studio speaker perimeter.
	// High subdivision keeps chord sagitta < 0.1 px (visually exact ellipses).
	drawHorizontalCircle(1.05, spatialFloorZ, 1.0, s.RGBA(255, 255, 255, 0.08), 96, false)
	drawHorizontalCircle(spatialMixRadius, spatialFloorZ, 1.0, s.RGBA(255, 255, 255, 0.12), 120, false)
	drawHorizontalCircle(spatialSpeakerRadius, spatialFloorZ, 1.25, s.RGBA(255, 255, 255, 0.22), 128, false)
	drawHorizontalCircle(3.25, spatialFloorZ, 0.9, s.RGBA(255, 255, 255, 0.075), 144, false)

	st.paintAcousticDomeLines(paint, cam, strokeScale)

	// Elevated acoustic dome: ear-level speaker horizon ring, overhead coaxial
	// dashed ring, and two graceful hemispherical meridian ribs meeting overhead.
	m := spatialSpeakerRadius
	drawHorizontalCircle(m, 0, 1.0, s.RGBA(255, 255, 255, 0.13), 128, false)
	drawHorizontalCircle(spatialCeilingRadius, spatialCeilingZ, 1.0, s.RGBA(255, 255, 255, 0.13), 96, true)

	// Hemispherical meridian arcs (Left-Right and Front-Back) on the true
	// speaker sphere of radius m so 45° elevation height pods sit right on the dome.
	drawMeridian := func(dir vec3, col s.Color) {
		const arcSegs = 72
		var prevX, prevY float32
		var hasPrev bool
		for i := range arcSegs + 1 {
			t := float64(i) * math.Pi / float64(arcSegs)
			horiz := float32(math.Cos(t)) * m
			z := float32(math.Sin(t)) * m
			sx, sy, _, _, ok := cam.project(vec3{dir.x * horiz, dir.y * horiz, z})
			if !ok {
				hasPrev = false
				continue
			}
			if hasPrev {
				st.paintPolySeg(paint, prevX, prevY, sx, sy, strokeScale, col)
			}
			prevX, prevY, hasPrev = sx, sy, true
		}
	}
	drawMeridian(vec3{1, 0, 0}, s.RGBA(255, 255, 255, 0.08))
	drawMeridian(vec3{0, 1, 0}, s.RGBA(255, 255, 255, 0.08))
}

// paintCardinalMarkers draws crisp compass landmarks after 3D entities so
// labels remain cleanly legible and well outside the dynamic object envelope.
func (st *spatialStageState) paintCardinalMarkers(paint *ui.Painter, cam spatialCamera) {
	cardinals := [4]struct {
		label string
		pos   vec3
		col   s.Color
	}{
		{locales.PlayerSpatialFront(), vec3{0, spatialSpeakerRadius * 1.03, 0.96}, spatialGold.Alpha(0.95)},
		{locales.PlayerSpatialBack(), vec3{0, -3.25, spatialFloorZ}, s.RGBA(255, 255, 255, 0.50)},
		{locales.PlayerSpatialLeft(), vec3{-4.45, 0, spatialFloorZ}, s.RGBA(255, 255, 255, 0.50)},
		{locales.PlayerSpatialRight(), vec3{4.45, 0, spatialFloorZ}, s.RGBA(255, 255, 255, 0.50)},
	}
	for _, c := range cardinals {
		sx, sy, _, _, ok := cam.project(c.pos)
		if !ok {
			continue
		}
		tl := st.shapeText(paint, c.label, 11.5, 650, false)
		paint.Text(tl, sx-tl.Width/2, sy-tl.Height/2, c.col)
	}
}

func (st *spatialStageState) paintLFERipples(paint *ui.Painter, cam spatialCamera, listener vec3) {
	if st.hasSnap && st.lastSnap.LFE >= 0 && !st.mixSig.Peek().Audible(st.lastSnap.LFE) {
		return
	}
	lfe := st.lfeLevel
	if lfe < 0.01 {
		return
	}
	const segs = 80
	drawRing := func(rad, width, alpha float32) {
		col := spatialGold.Alpha(clamp32(alpha, 0, 1))
		var prevX, prevY float32
		var hasPrev bool
		for i := range segs + 1 {
			a := float64(i) * 2 * math.Pi / segs
			x := listener.x + float32(math.Cos(a))*rad
			y := listener.y + float32(math.Sin(a))*rad
			sx, sy, _, _, ok := cam.project(vec3{x, y, spatialFloorZ + 0.01})
			if !ok {
				hasPrev = false
				continue
			}
			if hasPrev {
				st.paintPolySeg(paint, prevX, prevY, sx, sy, width, col)
			}
			prevX, prevY, hasPrev = sx, sy, true
		}
	}
	drawRing(0.56+lfe*0.85, 1.3+lfe*2.2, 0.20+lfe*0.56)
	if lfe > 0.18 {
		drawRing(0.88+lfe*1.38, 1.0+lfe*1.1, (lfe-0.18)*0.36)
	}
}

func focusFieldParams(orient spatial.Orientation, focus float32) (flatFwd, flatRight vec3, length float32, halfAngle float64, tint s.Color) {
	right, fwd, _ := listenerBasis(orient)
	flatFwd = vec3{fwd.x, fwd.y, 0}.norm()
	if flatFwd == (vec3{}) {
		flatFwd = vec3{0, 1, 0}
	}
	flatRight = vec3{right.x, right.y, 0}.norm()
	if flatRight == (vec3{}) {
		flatRight = vec3{1, 0, 0}
	}
	length = 1.65 + focus*1.60
	halfAngle = float64(0.48 - focus*0.22)
	tint = spatialIce
	if focus > 0.05 {
		tint = spatialIce.Mix(spatialGold, clamp32(focus*0.78, 0, 0.78))
	}
	return flatFwd, flatRight, length, halfAngle, tint
}

func (st *spatialStageState) paintFocusFieldGlow(paint *ui.Painter, cam spatialCamera, listener vec3, orient spatial.Orientation, focus float32) {
	flatFwd, _, length, _, tint := focusFieldParams(orient, focus)
	midPt := listener.add(flatFwd.mul(length * 0.48))
	if mx, my, _, mscale, mok := cam.project(midPt); mok {
		beamR := clamp32(length*0.44*mscale, 24, 170)
		alpha := float32(0.08) + focus*0.24
		st.stops3[0] = ui.GradientStop{At: 0, Color: tint.Alpha(alpha)}
		st.stops3[1] = ui.GradientStop{At: 0.65, Color: tint.Alpha(alpha * 0.24)}
		st.stops3[2] = ui.GradientStop{At: 1, Color: tint.Alpha(0)}
		paint.FillRadialGradient(ui.Rect{X: mx - beamR, Y: my - beamR, W: 2 * beamR, H: 2 * beamR}, ui.RadialGradient{
			Center: ui.Point{X: 0.5, Y: 0.5},
			Radius: beamR,
			Stops:  st.stops3[:],
		}, beamR)
	}
}

func (st *spatialStageState) paintFocusFieldRays(paint *ui.Painter, cam spatialCamera, listener vec3, orient spatial.Orientation, focus float32) {
	flatFwd, flatRight, length, halfAngle, tint := focusFieldParams(orient, focus)
	ox, oy, _, _, ok := cam.project(listener)
	if !ok {
		return
	}
	rayAlpha := float32(0.14) + focus*0.44
	for _, sign := range [2]float64{-1, 1} {
		a := sign * halfAngle
		dir := flatFwd.mul(float32(math.Cos(a))).add(flatRight.mul(float32(math.Sin(a))))
		tip := listener.add(dir.mul(length))
		if tx, ty, _, _, tok := cam.project(tip); tok {
			st.paintSeg(paint, ox, oy, tx, ty, 1.0+focus*0.35, tint.Alpha(rayAlpha))
		}
	}
}

func (st *spatialStageState) paintFocusField(paint *ui.Painter, cam spatialCamera, listener vec3, orient spatial.Orientation, focus float32) {
	flatFwd, flatRight, length, halfAngle, tint := focusFieldParams(orient, focus)
	if _, _, _, _, ok := cam.project(listener); !ok {
		return
	}
	st.paintFocusFieldGlow(paint, cam, listener, orient, focus)
	st.paintFocusFieldRays(paint, cam, listener, orient, focus)
	// Concentric directional range arcs when Focus is active (software path;
	// GPU path renders these analytically inside spatialDomeShader).
	arcCount := 1
	if focus > 0.15 {
		arcCount = 3
	}
	for k := range arcCount {
		frac := float32(k+1) / float32(arcCount)
		rad := length * (0.42 + 0.58*frac)
		arcAlpha := (0.10 + focus*0.34) * (1.1 - 0.55*frac)
		const steps = 48
		var prevX, prevY float32
		var hasPrev bool
		for i := range steps + 1 {
			a := -halfAngle + 2*halfAngle*float64(i)/steps
			dir := flatFwd.mul(float32(math.Cos(a))).add(flatRight.mul(float32(math.Sin(a))))
			px, py, _, _, pok := cam.project(listener.add(dir.mul(rad)))
			if !pok {
				hasPrev = false
				continue
			}
			if hasPrev {
				st.paintPolySeg(paint, prevX, prevY, px, py, 1.0, tint.Alpha(arcAlpha))
			}
			prevX, prevY, hasPrev = px, py, true
		}
	}
}

func (st *spatialStageState) paintEntities(paint *ui.Painter, cam spatialCamera, fpv bool, listener vec3, orient spatial.Orientation) {
	const (
		entityOrb uint8 = iota
		entityRig
		entitySpeaker
	)
	speakers := spatialSpeakersForLayout(st.lastSnap.Layout)
	items := st.drawItems[:0]
	if !fpv {
		if _, _, d, _, ok := cam.project(listener); ok {
			items = append(items, spatialDrawItem{kind: entityRig, depth: d})
		}
	}
	for i, sp := range speakers {
		if _, _, d, _, ok := cam.project(sp.pos); ok {
			items = append(items, spatialDrawItem{kind: entitySpeaker, index: i, depth: d})
		}
	}
	st.hits = st.hits[:0]
	if st.hasSnap {
		count := min(st.lastSnap.Objects, spatial.MaxObjects)
		for i := range count {
			obj := st.lastSnap.Object[i]
			if !obj.Active || obj.IsLFE {
				continue
			}
			anim := &st.orbs[i]
			if !anim.initialized && obj.Bed == "" {
				continue
			}
			pos := anim.pos
			if !anim.initialized {
				pos = vec3{obj.X * spatialMixRadius, obj.Y * spatialMixRadius, obj.Z * spatialMixRadius}
			}
			if _, _, d, _, ok := cam.project(pos); ok {
				items = append(items, spatialDrawItem{kind: entityOrb, index: i, depth: d})
			}
		}
	}
	slices.SortFunc(items, func(a, b spatialDrawItem) int {
		if a.depth > b.depth {
			return -1
		}
		if a.depth < b.depth {
			return 1
		}
		return 0
	})
	st.drawItems = items

	hovered := st.hovered.Peek()
	mix := st.mixSig.Peek()

	// Precompute projected orb positions & radii so background orbs can hide
	// their center digits when partially eclipsed by a closer foreground orb.
	type orbProj struct {
		ok        bool
		sx, sy    float32
		depth     float32
		radius    float32
		edgeAlpha float32
	}
	var proj [spatial.MaxObjects]orbProj
	topClear := cam.rect.Y + 72
	botClear := cam.rect.Y + cam.rect.H - 108
	for _, it := range items {
		if it.kind != entityOrb {
			continue
		}
		obj := st.lastSnap.Object[it.index]
		anim := &st.orbs[it.index]
		pos := anim.pos
		if !anim.initialized {
			pos = vec3{obj.X * spatialMixRadius, obj.Y * spatialMixRadius, obj.Z * spatialMixRadius}
		}
		sx, sy, depth, scale, ok := cam.project(pos)
		if !ok {
			continue
		}
		worldR := 0.088 + 0.21*anim.level
		sr := clamp32(worldR*scale, 4.5, 42)
		edgeAlpha := float32(1)
		if fpv {
			// Smoothly attenuate objects entering the top 64px header or bottom dock zone.
			if topDist := (sy - sr) - topClear; topDist < 36 {
				edgeAlpha = min(edgeAlpha, clamp32((topDist+12)/48, 0, 1))
			}
			if botDist := botClear - (sy + sr); botDist < 28 {
				edgeAlpha = min(edgeAlpha, clamp32((botDist+10)/38, 0, 1))
			}
		}
		if edgeAlpha <= 0.02 {
			continue
		}
		proj[it.index] = orbProj{ok: true, sx: sx, sy: sy, depth: depth, radius: sr, edgeAlpha: edgeAlpha}
	}

	isTagOccluded := func(idx int) bool {
		p := proj[idx]
		for j := range proj {
			if j == idx || !proj[j].ok || proj[j].depth >= p.depth {
				continue
			}
			dx, dy := proj[j].sx-p.sx, proj[j].sy-p.sy
			minGap := proj[j].radius + 6
			if dx*dx+dy*dy < minGap*minGap {
				return true
			}
		}
		return false
	}

	// Paint subtle acoustic energy beams from hovered, soloed, or peak-transient
	// sound emitters to the closest driven studio monitor speakers before orbs.
	for _, it := range items {
		if it.kind != entityOrb {
			continue
		}
		p := proj[it.index]
		if !p.ok || !mix.Audible(it.index) {
			continue
		}
		lvl := st.orbs[it.index].level
		isHov := hovered == it.index
		isSolo := mix.Soloed(it.index)
		if !isHov && !isSolo && lvl < 0.44 {
			continue
		}
		st.paintAcousticBeams(paint, cam, speakers, it.index, p.sx, p.sy, p.edgeAlpha, isHov || isSolo)
	}

	calloutIdx := st.calloutIdx[:0]
	for _, it := range items {
		switch it.kind {
		case entityRig:
			st.paintListenerGimbal(paint, cam, listener, orient)
		case entitySpeaker:
			sp := speakers[it.index]
			var lvl float32
			if sp.ch >= 0 && sp.ch < len(st.speakerLevels) {
				lvl = st.speakerLevels[sp.ch]
			}
			if sp.kind == speakerSub && st.lfeLevel > lvl {
				lvl = st.lfeLevel
			}
			st.paintStudioSpeaker(paint, cam, sp, lvl)
		default:
			p := proj[it.index]
			if !p.ok {
				continue
			}
			isHov := hovered == it.index
			st.paintObjectOrb(paint, cam, it.index, p.sx, p.sy, p.depth, p.radius, p.edgeAlpha, isHov, mix)
			if isHov || mix.Soloed(it.index) {
				calloutIdx = append(calloutIdx, it.index)
			}
		}
	}

	// Paint floating micro-index tags in a front-to-back pass with 2D bounding-box
	// collision avoidance so close/neighboring objects (e.g. 8 and 9) never overlap.
	var orbCoreBuf [spatial.MaxObjects]ui.Rect
	orbCores := orbCoreBuf[:0]
	for i := range proj {
		p := proj[i]
		if !p.ok {
			continue
		}
		cr := clamp32(p.radius*0.36, 3.6, 13.5) + 1
		orbCores = append(orbCores, ui.Rect{X: p.sx - cr, Y: p.sy - cr, W: 2 * cr, H: 2 * cr})
	}
	var placedBuf [spatial.MaxObjects]ui.Rect
	placedTags := placedBuf[:0]
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.kind != entityOrb {
			continue
		}
		idx := it.index
		p := proj[idx]
		if !p.ok || p.edgeAlpha <= 0.35 {
			continue
		}
		isHov := hovered == idx
		soloed := mix.Soloed(idx)
		if isHov || soloed || isTagOccluded(idx) || !mix.Audible(idx) {
			continue
		}
		level := st.orbs[idx].level
		if level <= 0.14 {
			continue
		}
		obj := st.lastSnap.Object[idx]
		tl := st.shapeText(paint, spatialChannelTag(obj), 9.5, 650, true)
		coreR := clamp32(p.radius*0.36, 3.6, 13.5)
		rect, ok := placeSpatialTagRect(p.sx, p.sy, coreR, level, tl.Width, tl.Height, placedTags, orbCores)
		if !ok {
			continue
		}
		placedTags = append(placedTags, rect)
		paint.Text(tl, rect.X, rect.Y, s.RGBA(255, 255, 255, (0.58+0.30*level)*p.edgeAlpha))
	}

	// Paint hover/solo callout pills in a top foreground pass so they are never clipped by siblings.
	for _, idx := range calloutIdx {
		p := proj[idx]
		st.paintOrbCallout(paint, idx, p.sx, p.sy, p.radius, mix.Soloed(idx))
	}
	st.calloutIdx = calloutIdx
}

// paintListenerGimbal draws AMDL's architectural frosted-glass spatial listener
// rig: a luminous frosted core sphere inside a 3D-tilted azimuth gimbal ring,
// sculpted L/R acoustic earcup nodes, and a champagne-gold forward pointer.
func (st *spatialStageState) paintListenerGimbal(paint *ui.Painter, cam spatialCamera, listener vec3, orient spatial.Orientation) {
	sx, sy, depth, scale, ok := cam.project(listener)
	if !ok {
		return
	}
	// Anchor drop line + soft circular floor shadow (true diagonal GPU segment).
	if fx, fy, _, fscale, fok := cam.project(vec3{listener.x, listener.y, spatialFloorZ}); fok {
		st.paintSeg(paint, sx, sy, fx, fy, 1, s.RGBA(255, 255, 255, 0.18))
		rx := clamp32(0.30*fscale, 4, 22)
		ry := rx * 0.42
		paint.Fill(ui.Rect{X: fx - rx, Y: fy - ry, W: 2 * rx, H: 2 * ry}, s.RGBA(4, 8, 16, 0.42), ry)
	}

	right, fwd, up := listenerBasis(orient)
	coreR := clamp32(0.24*scale, 6, 30)
	const ringR = float32(0.40)

	// Paint back/front half of the tilted 3D azimuth gimbal ring.
	drawGimbalHalf := func(back bool) {
		if paint.Accelerated() {
			st.paintGimbalHalfShader(paint, cam, listener, up, sx, sy, depth, scale, ringR, back)
			return
		}
		const segs = 64
		col := s.RGBA(255, 255, 255, 0.34)
		if back {
			col = s.RGBA(255, 255, 255, 0.16)
		}
		var prevX, prevY float32
		var hasPrev bool
		for i := range segs + 1 {
			a := float64(i) * 2 * math.Pi / segs
			p := listener.add(right.mul(float32(math.Cos(a)) * ringR)).add(fwd.mul(float32(math.Sin(a)) * ringR))
			px, py, pd, _, pok := cam.project(p)
			if !pok || (back && pd <= depth) || (!back && pd > depth) {
				hasPrev = false
				continue
			}
			if hasPrev {
				st.paintPolySeg(paint, prevX, prevY, px, py, 1.5, col)
			}
			prevX, prevY, hasPrev = px, py, true
		}
	}

	// Acoustic earcup pods + champagne-gold forward heading marker.
	type rigPart struct {
		kind  string
		pos   vec3
		depth float32
	}
	parts := [4]rigPart{
		{"earL", listener.sub(right.mul(ringR)), 0},
		{"earR", listener.add(right.mul(ringR)), 0},
		{"fwd", listener.add(fwd.mul(ringR + 0.05)), 0},
		{"zenith", listener.add(up.mul(0.22)), 0},
	}
	for i := range parts {
		_, _, d, _, _ := cam.project(parts[i].pos)
		parts[i].depth = d
	}

	drawPart := func(p rigPart) {
		px, py, _, pscale, pok := cam.project(p.pos)
		if !pok {
			return
		}
		switch p.kind {
		case "earL", "earR":
			er := clamp32(0.115*pscale, 3.5, 13)
			col := spatialEarL
			tag := "L"
			if p.kind == "earR" {
				col = spatialEarR
				tag = "R"
			}
			st.stops2[0] = ui.GradientStop{At: 0, Color: col.Alpha(0.35)}
			st.stops2[1] = ui.GradientStop{At: 1, Color: col.Alpha(0)}
			paint.FillRadialGradient(ui.Rect{X: px - er*1.7, Y: py - er*1.7, W: er * 3.4, H: er * 3.4}, ui.RadialGradient{
				Center: ui.Point{X: 0.5, Y: 0.5}, Radius: er * 1.7,
				Stops: st.stops2[:],
			}, er*1.7)
			box := ui.Rect{X: px - er, Y: py - er, W: 2 * er, H: 2 * er}
			paint.Fill(box, col.Alpha(0.92), er)
			paint.Border(box, s.RGBA(255, 255, 255, 0.55), 1, er)
			if er >= 6.5 {
				tl := st.shapeText(paint, tag, float32(math.Round(float64(max(7.5, er*0.95)))), 750, false)
				paint.Text(tl, px-tl.Width/2, py-tl.Height/2, s.RGBA(12, 16, 26, 0.94))
			}
		case "fwd":
			// Champagne-gold directional chevron pointer drawn with pure GPU quads.
			tip := p.pos.add(fwd.mul(0.14))
			leftWing := p.pos.sub(fwd.mul(0.05)).sub(right.mul(0.08))
			rightWing := p.pos.sub(fwd.mul(0.05)).add(right.mul(0.08))
			tx, ty, _, _, ok1 := cam.project(tip)
			lx, ly, _, _, ok2 := cam.project(leftWing)
			rx, ry, _, _, ok3 := cam.project(rightWing)
			if ok1 && ok2 && ok3 {
				st.queueSeg(paint, lx, ly, tx, ty, 2.2, spatialGold)
				st.queueSeg(paint, rx, ry, tx, ty, 2.2, spatialGold)
				st.flushSegs(paint)
				paint.Fill(ui.Rect{X: tx - 2.5, Y: ty - 2.5, W: 5, H: 5}, spatialGold, 2.5)
			}
		case "zenith":
			zr := clamp32(0.055*pscale, 2, 5.5)
			paint.Fill(ui.Rect{X: px - zr, Y: py - zr, W: 2 * zr, H: 2 * zr}, s.RGBA(255, 255, 255, 0.52), zr)
		}
	}

	drawGimbalHalf(true)
	for _, p := range parts {
		if p.depth > depth {
			drawPart(p)
		}
	}

	// Frosted-glass central acoustic sphere with soft halo and specular crescent.
	glowR := coreR * 2.1
	st.stops2[0] = ui.GradientStop{At: 0, Color: spatialIce.Alpha(0.26)}
	st.stops2[1] = ui.GradientStop{At: 1, Color: spatialIce.Alpha(0)}
	paint.FillRadialGradient(ui.Rect{X: sx - glowR, Y: sy - glowR, W: 2 * glowR, H: 2 * glowR}, ui.RadialGradient{
		Center: ui.Point{X: 0.5, Y: 0.5}, Radius: glowR,
		Stops: st.stops2[:],
	}, glowR)
	coreBox := ui.Rect{X: sx - coreR, Y: sy - coreR, W: 2 * coreR, H: 2 * coreR}
	st.stops3[0] = ui.GradientStop{At: 0, Color: s.RGBA(246, 250, 255, 0.96)}
	st.stops3[1] = ui.GradientStop{At: 0.58, Color: s.RGBA(172, 194, 232, 0.88)}
	st.stops3[2] = ui.GradientStop{At: 1, Color: s.RGBA(76, 94, 134, 0.86)}
	paint.FillRadialGradient(coreBox, ui.RadialGradient{
		Center: ui.Point{X: 0.34, Y: 0.28},
		Radius: coreR * 1.18,
		Stops:  st.stops3[:],
	}, coreR)
	paint.Border(coreBox, s.RGBA(255, 255, 255, 0.52), 1.2, coreR)

	drawGimbalHalf(false)
	for _, p := range parts {
		if p.depth <= depth {
			drawPart(p)
		}
	}
}

// paintAcousticBeams draws restrained luminous acoustic coupling lines from a
// spatial sound emitter toward the top 1–2 studio speakers closest to its 3D
// direction, visually revealing which monitors are actively reproducing it.
func (st *spatialStageState) paintAcousticBeams(paint *ui.Painter, cam spatialCamera, speakers []spatialSpeakerSpec, index int, ox, oy, edgeAlpha float32, emphasize bool) {
	obj := st.lastSnap.Object[index]
	anim := &st.orbs[index]
	pos := anim.pos
	if !anim.initialized {
		pos = vec3{obj.X * spatialMixRadius, obj.Y * spatialMixRadius, obj.Z * spatialMixRadius}
	}
	dir := pos.norm()
	if dir == (vec3{}) {
		return
	}
	// Pick top 2 non-LFE speakers aligned with this object's 3D direction.
	type cand struct {
		sp  spatialSpeakerSpec
		sim float32
	}
	var top [2]cand
	for _, sp := range speakers {
		if sp.kind == speakerSub {
			continue
		}
		sim := dir.dot(sp.pos.norm())
		if sim <= 0.25 {
			continue
		}
		if sim > top[0].sim {
			top[1] = top[0]
			top[0] = cand{sp: sp, sim: sim}
		} else if sim > top[1].sim {
			top[1] = cand{sp: sp, sim: sim}
		}
	}
	hue := spatialHue(index, obj.IsLFE)
	lvl := anim.level
	limit := 1
	if emphasize {
		limit = 2
	}
	for i := range limit {
		c := top[i]
		if c.sim <= 0.25 {
			continue
		}
		sx, sy, _, _, ok := cam.project(c.sp.pos)
		if !ok {
			continue
		}
		weight := clamp32((c.sim-0.25)/0.75, 0, 1)
		alpha := (0.10 + 0.20*lvl) * weight * edgeAlpha
		width := float32(0.95)
		col := hslColor(hue, 0.56, 0.78, alpha)
		if emphasize {
			alpha = (0.24 + 0.34*max(lvl, 0.35)) * weight * edgeAlpha
			width = 1.25
			col = spatialGold.Alpha(clamp32(alpha, 0, 0.68))
		}
		st.paintSeg(paint, ox, oy, sx, sy, width, col)
	}
}

func (st *spatialStageState) paintObjectOrb(paint *ui.Painter, cam spatialCamera, index int, sx, sy, depth, sr, edgeAlpha float32, isHovered bool, mix spatial.ObjectMix) {
	obj := st.lastSnap.Object[index]
	anim := &st.orbs[index]

	hue := spatialHue(index, obj.IsLFE)
	audible := mix.Audible(index)
	soloed := mix.Soloed(index)
	muted := mix.Muted(index)
	level := anim.level
	isBed := obj.Bed != ""

	// Keep generous click/hover target even for delicate star-like emitters.
	st.hits = append(st.hits, spatialHitOrb{index: index, sx: sx, sy: sy, radius: max(sr, 12), depth: depth})

	// Silky GPU motion trail.
	if audible && anim.trailCount >= 2 && edgeAlpha > 0.25 {
		st.paintTrail(paint, cam, anim, hue)
	}

	coreR := clamp32(sr*0.36, 3.6, 13.5)
	if !audible || (muted && !soloed) {
		r := max(coreR+4, 7.5)
		ringCol := s.RGBA(255, 255, 255, 0.24*edgeAlpha)
		if isHovered {
			ringCol = s.RGBA(255, 255, 255, 0.78*edgeAlpha)
		}
		paint.Border(ui.Rect{X: sx - r, Y: sy - r, W: 2 * r, H: 2 * r}, ringCol, 1.0, r)
		paint.Fill(ui.Rect{X: sx - 2, Y: sy - 2, W: 4, H: 4}, ringCol, 2)
	} else {
		sat := float32(0.58)
		if isBed {
			sat = 0.42
		}
		// 1. Soft atmospheric acoustic aura (ethereal, never solid plastic).
		haloR := sr * (1.85 + 0.95*level)
		haloAlpha := (0.14 + 0.34*level) * edgeAlpha
		if isHovered || soloed {
			haloAlpha = min(0.68, haloAlpha+0.20*edgeAlpha)
		}
		haloBox := ui.Rect{X: sx - haloR, Y: sy - haloR, W: 2 * haloR, H: 2 * haloR}
		st.stops3[0] = ui.GradientStop{At: 0, Color: hslColor(hue, sat, 0.76, haloAlpha)}
		st.stops3[1] = ui.GradientStop{At: 0.42, Color: hslColor(hue, sat, 0.62, haloAlpha*0.34)}
		st.stops3[2] = ui.GradientStop{At: 1, Color: hslColor(hue, sat, 0.50, 0)}
		paint.FillRadialGradient(haloBox, ui.RadialGradient{
			Center: ui.Point{X: 0.5, Y: 0.5},
			Radius: haloR,
			Stops:  st.stops3[:],
		}, haloR)

		// 2. Breathing concentric acoustic wave ripples expanding with live RMS.
		wavePhase := math.Mod(st.pulseClock*1.15+float64(index)*0.31, 1.0)
		if level > 0.08 || isHovered || soloed {
			r1 := coreR + sr*(0.38+0.62*float32(wavePhase))*(0.45+0.75*level)
			a1 := (1 - float32(wavePhase)) * (0.18 + 0.44*level) * edgeAlpha
			if soloed {
				paint.Border(ui.Rect{X: sx - r1, Y: sy - r1, W: 2 * r1, H: 2 * r1}, spatialGold.Alpha(a1*1.15), 1.15, r1)
			} else {
				paint.Border(ui.Rect{X: sx - r1, Y: sy - r1, W: 2 * r1, H: 2 * r1}, hslColor(hue, sat*0.9, 0.80, a1), 1.0, r1)
			}
		}
		if level > 0.24 || soloed {
			p2 := math.Mod(wavePhase+0.5, 1.0)
			r2 := coreR + sr*(0.42+0.78*float32(p2))*(0.55+0.80*level)
			a2 := (1 - float32(p2)) * (0.14 + 0.34*level) * edgeAlpha
			col2 := hslColor(hue, sat*0.85, 0.82, a2)
			if soloed {
				col2 = spatialGold.Alpha(a2 * 1.1)
			}
			paint.Border(ui.Rect{X: sx - r2, Y: sy - r2, W: 2 * r2, H: 2 * r2}, col2, 0.85, r2)
		}

		// 3. Delicate static structural glass ring (fine acoustic node boundary).
		ringR := coreR + 3.2 + level*4.2
		ringAlpha := (0.28 + 0.34*level) * edgeAlpha
		paint.Border(ui.Rect{X: sx - ringR, Y: sy - ringR, W: 2 * ringR, H: 2 * ringR},
			hslColor(hue, sat*0.8, 0.84, ringAlpha), 0.95, ringR)

		// 4. Translucent radiant star-crystal core (bright white-tinted center).
		coreBox := ui.Rect{X: sx - coreR, Y: sy - coreR, W: 2 * coreR, H: 2 * coreR}
		st.stops3[0] = ui.GradientStop{At: 0, Color: s.RGBA(255, 255, 255, 0.96*edgeAlpha)}
		st.stops3[1] = ui.GradientStop{At: 0.45, Color: hslColor(hue, sat*0.85, 0.78, 0.92*edgeAlpha)}
		st.stops3[2] = ui.GradientStop{At: 1, Color: hslColor(hue, sat, 0.56, 0.25*edgeAlpha)}
		paint.FillRadialGradient(coreBox, ui.RadialGradient{
			Center: ui.Point{X: 0.42, Y: 0.38},
			Radius: coreR * 1.05,
			Stops:  st.stops3[:],
		}, coreR)
	}

	// Champagne-gold Solo ring or crisp white Hover ring.
	outerR := coreR + 6.5 + level*4.0
	if soloed {
		b := ui.Rect{X: sx - outerR, Y: sy - outerR, W: 2 * outerR, H: 2 * outerR}
		paint.Border(b, spatialGold.Alpha(edgeAlpha), 1.8, outerR)
	} else if isHovered {
		b := ui.Rect{X: sx - outerR, Y: sy - outerR, W: 2 * outerR, H: 2 * outerR}
		paint.Border(b, s.RGBA(255, 255, 255, 0.88*edgeAlpha), 1.35, outerR)
	}
}

// rectsOverlapPad reports whether a and b overlap when expanded by pad DIP.
func rectsOverlapPad(a, b ui.Rect, pad float32) bool {
	return a.X < b.X+b.W+pad && a.X+a.W+pad > b.X &&
		a.Y < b.Y+b.H+pad && a.Y+a.H+pad > b.Y
}

// placeSpatialTagRect finds a non-overlapping 2D bounding box for a spatial
// object's micro-index tag around its projected orb center (sx, sy). It prefers
// a quadrant clear of both already-placed tags and sibling orb cores, falling
// back to clear-of-tags-only if a cluster is tight, and returning ok=false if
// all four quadrants collide with existing tags.
func placeSpatialTagRect(sx, sy, coreR, level, tw, th float32, placed, avoidOrbs []ui.Rect) (ui.Rect, bool) {
	gap := coreR + 5.5 + level*3.2
	const tagPad float32 = 3
	const orbPad float32 = 2
	candidates := [4]ui.Rect{
		{X: sx - tw/2, Y: sy + gap, W: tw, H: th},          // below (canonical)
		{X: sx - tw/2, Y: sy - gap - th, W: tw, H: th},     // above
		{X: sx + gap + 2, Y: sy - th/2, W: tw, H: th},      // right
		{X: sx - gap - 2 - tw, Y: sy - th/2, W: tw, H: th}, // left
	}
	hitsPlaced := func(cand ui.Rect) bool {
		for _, r := range placed {
			if rectsOverlapPad(cand, r, tagPad) {
				return true
			}
		}
		return false
	}
	hitsOrb := func(cand ui.Rect) bool {
		for _, r := range avoidOrbs {
			if rectsOverlapPad(cand, r, orbPad) {
				return true
			}
		}
		return false
	}
	for _, cand := range candidates {
		if !hitsPlaced(cand) && !hitsOrb(cand) {
			return cand, true
		}
	}
	for _, cand := range candidates {
		if !hitsPlaced(cand) {
			return cand, true
		}
	}
	return ui.Rect{}, false
}

func (st *spatialStageState) paintOrbCallout(paint *ui.Painter, index int, sx, sy, sr float32, soloed bool) {
	obj := st.lastSnap.Object[index]
	anim := &st.orbs[index]
	title := st.shapeText(paint, spatialChannelTitle(obj), 11, 600, false)
	// dB is deliberately quantized. The static channel title remains a stable
	// cache entry while the live meter only replaces a tiny numeric layout.
	db := float32(math.Round(float64(anim.db)/2) * 2)
	level := st.shapeText(paint, fmt.Sprintf("%.0f dB", db), 11, 600, true)
	pillW := title.Width + level.Width + 10 + 14
	pillH := max(title.Height, level.Height) + 6
	coreR := clamp32(sr*0.36, 3.6, 13.5)
	px := sx - pillW/2
	py := sy - (coreR + 10) - pillH - 6
	pill := ui.Rect{X: px, Y: py, W: pillW, H: pillH}
	paint.Fill(pill, s.RGBA(14, 18, 30, 0.88), pillH/2)
	borderCol := s.RGBA(255, 255, 255, 0.26)
	if soloed {
		borderCol = spatialGold.Alpha(0.85)
	}
	paint.Border(pill, borderCol, 1, pillH/2)
	paint.Text(title, px+7, py+3, deckWhite)
	paint.Text(level, px+7+title.Width+10, py+3, deckWhite)
}

func (st *spatialStageState) paintTrail(paint *ui.Painter, cam spatialCamera, anim *spatialOrbAnim, hue float32) {
	n := anim.trailCount
	if n < 2 {
		return
	}
	// Sample up to ~12 silky GPU chords along the trail so moving objects never
	// rasterize CPU polyline masks or thrash MyGo's WebGL shape atlas.
	step := max(1, n/12)
	oldest := (anim.trailHead - n + spatialTrailLen) % spatialTrailLen
	var prevX, prevY float32
	var hasPrev bool
	for i := 0; i < n; i += step {
		p := anim.trail[(oldest+i)%spatialTrailLen]
		sx, sy, _, _, ok := cam.project(p)
		if !ok {
			hasPrev = false
			continue
		}
		if hasPrev {
			frac := float32(i) / float32(n-1)
			col := hslColor(hue, 0.62, 0.74, 0.30*frac*frac)
			st.queueSeg(paint, prevX, prevY, sx, sy, 1.0+0.6*frac, col)
		}
		prevX, prevY, hasPrev = sx, sy, true
	}
	if hasPrev {
		p := anim.trail[(oldest+n-1)%spatialTrailLen]
		if sx, sy, _, _, ok := cam.project(p); ok {
			st.queueSeg(paint, prevX, prevY, sx, sy, 1.6, hslColor(hue, 0.62, 0.76, 0.30))
		}
	}
	st.flushSegs(paint)
}

func (st *spatialStageState) paintFirstPersonHUD(paint *ui.Painter, r ui.Rect) {
	// Sleek frosted hairline azimuth compass positioned cleanly below the 60px top bar.
	stripW := min(r.W-64, 400)
	if stripW >= 180 {
		cx := r.X + r.W/2
		topY := r.Y + 72
		leftX := cx - stripW/2
		paint.Fill(ui.Rect{X: leftX, Y: topY + 15.5, W: stripW, H: 1}, s.RGBA(255, 255, 255, 0.18), 0.5)
		st.paintFirstPersonCompassDots(paint, cx, topY, stripW)

		// Pure-GPU rotated diamond heading caret.
		paint.Transform(ui.Rotation(45).Then(ui.Translation(cx, topY+12)), func() {
			paint.Fill(ui.Rect{X: -3.2, Y: -3.2, W: 6.4, H: 6.4}, spatialGold, 0.8)
		})

		const halfFOV = 90.0
		for deg := -180; deg < 180; deg += 15 {
			diff := math.Mod(float64(deg)-st.yaw+540, 360) - 180
			if math.Abs(diff) > halfFOV {
				continue
			}
			x := cx + float32(diff/halfFOV)*(stripW/2)
			major := deg%45 == 0
			tickH := float32(4)
			alpha := float32(0.24)
			if major {
				tickH = 7
				alpha = 0.48
			}
			paint.Fill(ui.Rect{X: x - 0.5, Y: topY + 16 - tickH, W: 1, H: tickH}, s.RGBA(255, 255, 255, alpha), 0.5)
			var label string
			col := s.RGBA(255, 255, 255, 0.65)
			switch deg {
			case 0:
				label = locales.PlayerSpatialFront()
				col = spatialGold
			case 90:
				label = locales.PlayerSpatialRight()
			case -90:
				label = locales.PlayerSpatialLeft()
			case -180, 180:
				label = locales.PlayerSpatialBack()
			}
			if label != "" {
				tl := st.shapeText(paint, label, 10.5, 650, false)
				paint.Text(tl, x-tl.Width/2, topY-2, col)
			}
		}
	}

	// Minimal precision center reticle.
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := float32(9.5)
	col := s.RGBA(255, 255, 255, 0.36)
	if hov := st.hovered.Peek(); hov >= 0 && hov < spatial.MaxObjects {
		rad = 13
		col = hslColor(spatialHue(hov, st.lastSnap.Object[hov].IsLFE), 0.72, 0.76, 0.90)
	}
	paint.Border(ui.Rect{X: cx - rad, Y: cy - rad, W: 2 * rad, H: 2 * rad}, col, 1.35, rad)
	paint.Fill(ui.Rect{X: cx - 1.5, Y: cy - 1.5, W: 3, H: 3}, col, 1.5)
}

// paintFirstPersonCompassDots adds restrained object-color activity dots to
// the existing azimuth strip. It only claims horizontal directions currently
// represented by the strip; objects outside that 180° view are left to the
// edge indicators so the compass never implies a false front-facing position.
func (st *spatialStageState) paintFirstPersonCompassDots(paint *ui.Painter, cx, topY, stripW float32) {
	if !st.hasSnap {
		return
	}
	listener := vec3{st.walkX * spatialMixRadius, st.walkY * spatialMixRadius, 0}
	mix := st.mixSig.Peek()
	for i := 0; i < min(st.lastSnap.Objects, spatial.MaxObjects); i++ {
		obj := st.lastSnap.Object[i]
		anim := &st.orbs[i]
		if !obj.Active || obj.IsLFE || obj.Bed != "" || !obj.Audible ||
			anim.level < 0.04 || !mix.Audible(i) || (mix.Muted(i) && !mix.Soloed(i)) {
			continue
		}
		pos := anim.pos
		if !anim.initialized {
			pos = vec3{obj.X * spatialMixRadius, obj.Y * spatialMixRadius, obj.Z * spatialMixRadius}
		}
		dx, dy := pos.x-listener.x, pos.y-listener.y
		if math.Hypot(float64(dx), float64(dy)) < 0.01 {
			continue
		}
		bearing := math.Atan2(float64(dx), float64(dy))*180/math.Pi - st.yaw
		diff := math.Mod(bearing+540, 360) - 180
		if math.Abs(diff) > 90 {
			continue
		}
		x := cx + float32(diff/90)*(stripW/2)
		y := topY + 15.5
		hue := spatialHue(i, obj.IsLFE)
		level := clamp32(anim.level, 0, 1)
		haloR := 6 + level*8
		st.stops3[0] = ui.GradientStop{At: 0, Color: hslColor(hue, 0.64, 0.78, 0.38+level*0.22)}
		st.stops3[1] = ui.GradientStop{At: 0.55, Color: hslColor(hue, 0.64, 0.66, 0.14+level*0.08)}
		st.stops3[2] = ui.GradientStop{At: 1, Color: hslColor(hue, 0.64, 0.58, 0)}
		paint.FillRadialGradient(ui.Rect{X: x - haloR, Y: y - haloR, W: 2 * haloR, H: 2 * haloR}, ui.RadialGradient{
			Center: ui.Point{X: 0.5, Y: 0.5},
			Radius: haloR,
			Stops:  st.stops3[:],
		}, haloR)
		dotR := 2.2 + level*1.7
		paint.Fill(ui.Rect{X: x - dotR, Y: y - dotR, W: 2 * dotR, H: 2 * dotR},
			hslColor(hue, 0.64, 0.82, 0.72+level*0.24), dotR)
	}
}

// paintFirstPersonEdgeIndicators keeps active moving objects findable after
// they leave the first-person frustum. The marker is intentionally an edge
// halo plus a short inward chevron, not a permanent label or a second panel.
func (st *spatialStageState) paintFirstPersonEdgeIndicators(paint *ui.Painter, r ui.Rect, cam spatialCamera) {
	if !st.hasSnap {
		return
	}
	mix := st.mixSig.Peek()
	for i := 0; i < min(st.lastSnap.Objects, spatial.MaxObjects); i++ {
		obj := st.lastSnap.Object[i]
		anim := &st.orbs[i]
		if !obj.Active || obj.IsLFE || obj.Bed != "" || !obj.Audible ||
			anim.level < 0.04 || !mix.Audible(i) || (mix.Muted(i) && !mix.Soloed(i)) {
			continue
		}
		pos := anim.pos
		if !anim.initialized {
			pos = vec3{obj.X * spatialMixRadius, obj.Y * spatialMixRadius, obj.Z * spatialMixRadius}
		}
		point, dirX, dirY, ok := spatialFirstPersonEdgeMarker(r, cam, pos)
		if !ok {
			continue
		}
		level := clamp32(anim.level, 0, 1)
		hue := spatialHue(i, obj.IsLFE)
		col := hslColor(hue, 0.64, 0.78, 0.68+level*0.24)
		haloR := 16 + level*18
		st.stops3[0] = ui.GradientStop{At: 0, Color: col.Alpha(0.30 + level*0.18)}
		st.stops3[1] = ui.GradientStop{At: 0.48, Color: col.Alpha(0.12 + level*0.08)}
		st.stops3[2] = ui.GradientStop{At: 1, Color: col.Alpha(0)}
		paint.FillRadialGradient(ui.Rect{X: point.X - haloR, Y: point.Y - haloR, W: 2 * haloR, H: 2 * haloR}, ui.RadialGradient{
			Center: ui.Point{X: 0.5, Y: 0.5},
			Radius: haloR,
			Stops:  st.stops3[:],
		}, haloR)

		coreR := 4.5 + level*2.8
		paint.Border(ui.Rect{X: point.X - coreR, Y: point.Y - coreR, W: 2 * coreR, H: 2 * coreR},
			col, 1.15, coreR)
		paint.Fill(ui.Rect{X: point.X - 1.6, Y: point.Y - 1.6, W: 3.2, H: 3.2},
			s.RGBA(255, 255, 255, 0.90), 1.6)

		// The line points back into the playfield; the two short wings make the
		// direction legible even when the marker sits on a busy album backdrop.
		innerX, innerY := point.X-dirX*15, point.Y-dirY*15
		st.queueSeg(paint, point.X, point.Y, innerX, innerY, 1.3, col.Alpha(0.78))
		sideX, sideY := -dirY, dirX
		st.queueSeg(paint,
			innerX+sideX*4.5, innerY+sideY*4.5,
			point.X-dirX*2+sideX*0.8, point.Y-dirY*2+sideY*0.8,
			1.2, col.Alpha(0.74))
		st.queueSeg(paint,
			innerX-sideX*4.5, innerY-sideY*4.5,
			point.X-dirX*2-sideX*0.8, point.Y-dirY*2-sideY*0.8,
			1.2, col.Alpha(0.74))
	}
	st.flushSegs(paint)
}

// paintPolySeg draws a butt-joined chord for smooth high-subdivision circles
// and arcs without rounded-cap alpha doubling at vertices.
func (st *spatialStageState) paintPolySeg(paint *ui.Painter, x0, y0, x1, y1, width float32, col s.Color) {
	dx, dy := x1-x0, y1-y0
	length := float32(math.Hypot(float64(dx), float64(dy)))
	if length < 0.25 || width <= 0 || col.A == 0 {
		return
	}
	deg := float32(math.Atan2(float64(dy), float64(dx)) * 180 / math.Pi)
	st.segPainter = paint
	st.segRect = ui.Rect{X: -0.15, Y: -width / 2, W: length + 0.30, H: width}
	st.segCol = col
	st.segRad = 0
	paint.Transform(ui.Rotation(deg).Then(ui.Translation(x0, y0)), st.segDraw)
	st.segPainter = nil
}

// paintSeg draws an arbitrarily angled anti-aliased segment via a single
// GPU-transformed rounded rect quad with zero per-call heap allocations.
func (st *spatialStageState) paintSeg(paint *ui.Painter, x0, y0, x1, y1, width float32, col s.Color) {
	dx, dy := x1-x0, y1-y0
	length := float32(math.Hypot(float64(dx), float64(dy)))
	if length < 0.5 || width <= 0 || col.A == 0 {
		return
	}
	deg := float32(math.Atan2(float64(dy), float64(dx)) * 180 / math.Pi)
	st.segPainter = paint
	st.segRect = ui.Rect{X: 0, Y: -width / 2, W: length, H: width}
	st.segCol = col
	st.segRad = width / 2
	paint.Transform(ui.Rotation(deg).Then(ui.Translation(x0, y0)), st.segDraw)
	st.segPainter = nil
}

// clipSegment3D clips a 3D world segment against the camera near plane so
// first-person dome lines and spokes stay smooth when crossing behind eye.
func clipSegment3D(cam spatialCamera, a, b vec3) (x0, y0, x1, y1 float32, ok bool) {
	const near = float32(0.16)
	da := a.sub(cam.eye)
	db := b.sub(cam.eye)
	za := da.dot(cam.forward)
	zb := db.dot(cam.forward)
	if za < near && zb < near {
		return 0, 0, 0, 0, false
	}
	pa, pb := a, b
	if za < near {
		t := (near - za) / (zb - za)
		pa = a.add(b.sub(a).mul(t))
	} else if zb < near {
		t := (near - zb) / (za - zb)
		pb = b.add(a.sub(b).mul(t))
	}
	sx0, sy0, _, _, ok0 := cam.project(pa)
	sx1, sy1, _, _, ok1 := cam.project(pb)
	if !ok0 || !ok1 {
		return 0, 0, 0, 0, false
	}
	return sx0, sy0, sx1, sy1, true
}

func (st *spatialStageState) paintLine3D(paint *ui.Painter, cam spatialCamera, a, b vec3, width float32, col s.Color) {
	x0, y0, x1, y1, ok := clipSegment3D(cam, a, b)
	if !ok {
		return
	}
	st.paintSeg(paint, x0, y0, x1, y1, width, col)
}
