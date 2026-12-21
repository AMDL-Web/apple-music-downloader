package ui

import (
	"math"
	"runtime"
	"slices"
	"strconv"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

// Fixed-step geometry for dual-section sortable lists (In use above, Not used
// below). Every row in a list shares one height at fixed steps, so each item's
// position follows from the order alone and the pointer's Y determines where a
// dragged row lands. All rows remain children of one box: MyGo keys an element
// by its parent, so moving a row between parents would end its drag.
const (
	orderRow = 36
	orderGap = 4
	// orderHead is the room from the first block's foot to the second's
	// top, with the second's name in it.
	orderHead = 30
	// orderLanding is how long a released row takes to spring to its slot,
	// about orderMotion's spring.
	orderLanding = 600 * time.Millisecond
)

var (
	orderMotion       = ui.Snappy
	orderSlide        = &ui.Transition{Position: true, Colors: true, Animation: orderMotion}
	orderColor        = &ui.Transition{Colors: true, Animation: orderMotion}
	codecOrderMetrics = orderMetrics{row: orderRow, gap: orderGap, head: orderHead}
)

// moveHint tells assistive technology how the keyboard moves an ordered row.
func moveHint() string {
	if runtime.GOOS == "darwin" {
		return locales.FieldOrderHintMac()
	}
	return locales.FieldOrderHintOther()
}

// orderMetrics holds the fixed-step geometry of one dual-section sortable list.
type orderMetrics struct {
	row, gap, head float32
}

// orderBlocks are the extents of the two blocks (in use above, unused below).
// An empty block keeps one row's room as a drop target.
type orderBlocks struct {
	row, gap          float32
	onH, offTop, offH float32
}

func (m orderMetrics) blocks(n, unused int) orderBlocks {
	span := func(k int) float32 {
		k = max(k, 1)
		return 2*padControl + float32(k)*m.row + float32(k-1)*m.gap
	}
	b := orderBlocks{row: m.row, gap: m.gap, onH: span(n), offH: span(unused)}
	b.offTop = b.onH + m.head
	return b
}

func (b orderBlocks) height() float32 { return b.offTop + b.offH }

// top is where the i-th row of a block starts.
func (b orderBlocks) top(inUse bool, i int) float32 {
	y := padControl + float32(i)*(b.row+b.gap)
	if !inUse {
		y += b.offTop
	}
	return y
}

func where(on, off []string, v string) (inUse bool, i int) {
	if i := slices.Index(on, v); i >= 0 {
		return true, i
	}
	return false, slices.Index(off, v)
}

// place moves item to the slot whose row middle is nearest y, keeping at least
// least items in use. It depends on y alone so a sibling sliding under a still
// pointer cannot bounce it back.
func (m orderMetrics) place(on, off []string, item string, y float32, least int) ([]string, []string) {
	other := func(v string) bool { return v == item }
	on, off = slices.DeleteFunc(slices.Clone(on), other), slices.DeleteFunc(slices.Clone(off), other)
	best, inUse, at := math.Inf(1), true, len(on)
	try := func(use bool, i int) {
		n, u := len(on), len(off)
		if use {
			n++
		} else {
			u++
		}
		if n < least {
			return
		}
		mid := m.blocks(n, u).top(use, i) + m.row/2
		if d := math.Abs(float64(mid - y)); d < best {
			best, inUse, at = d, use, i
		}
	}
	for i := range len(on) + 1 {
		try(true, i)
	}
	for i := range len(off) + 1 {
		try(false, i)
	}
	if inUse {
		return slices.Insert(on, at, item), off
	}
	return on, slices.Insert(off, at, item)
}

// placeCodec moves item to the place whose row's middle is nearest y,
// keeping at least least codecs in use.
func placeCodec(on, off []string, item string, y float32, least int) ([]string, []string) {
	return codecOrderMetrics.place(on, off, item, y, least)
}

// moveCodec moves v one place up (by -1) or down (1), from one block to
// the other at the line between them, keeping at least least items in
// use, and reports whether it moved.
func moveCodec(on, off []string, v string, by, least int) ([]string, []string, bool) {
	on, off = slices.Clone(on), slices.Clone(off)
	use, i := where(on, off, v)
	j := i + by
	switch {
	case i < 0:
		return on, off, false
	case use && j >= 0 && j < len(on):
		on[i], on[j] = on[j], on[i]
	case use && j == len(on) && len(on) > least:
		return on[:i], slices.Insert(off, 0, v), true
	case !use && j >= 0 && j < len(off):
		off[i], off[j] = off[j], off[i]
	case !use && j < 0:
		return append(on, v), off[1:], true
	default:
		return on, off, false
	}
	return on, off, true
}

// orderDrag holds the shared drag, hover-order, and spring-landing state of a
// dual-section sortable list (used by both audio codec priority and the DRM
// credential pool).
type orderDrag struct {
	item         string
	on, off      []string
	press        string
	grabX, grabY float32
	needGrab     bool
	lastAt       ui.Point
	dragW        float32
	dragAt       *ui.Signal[ui.Point]
	box          ui.Element
	dragRow      ui.Element
	field        *configField
	metrics      orderMetrics
	landed       string
	land         s.Transform
	landAt       time.Time
	landGen      uint64
	cancelLand   func()
}

// drmOrderDrag aliases orderDrag so both dual-section lists share one state
// representation without duplicating drag or landing logic.
type drmOrderDrag = orderDrag

func (d *orderDrag) ensureSignals() {
	if d.dragAt == nil {
		d.dragAt = ui.NewSignal(ui.Point{})
	}
}

func (d *orderDrag) activeMetrics() orderMetrics {
	if d.metrics.row > 0 {
		return d.metrics
	}
	return codecOrderMetrics
}

func clampDragGrab(v, hi float32) float32 {
	if hi <= 0 {
		return v
	}
	return max(0, min(v, hi))
}

func (d *orderDrag) setDragAt(at ui.Point) {
	if d.needGrab && d.dragRow.Valid() {
		rb := d.dragRow.Bounds()
		if rb.W > 0 {
			d.grabX = clampDragGrab(at.X-rb.X, rb.W)
			d.grabY = clampDragGrab(at.Y-rb.Y, rb.H)
		}
		d.needGrab = false
	}
	d.lastAt = at
	if d.dragAt != nil {
		d.dragAt.Set(at)
	}
}

// settle lets the dragged row go with the pointer at (px, py) in the list box,
// computing its spring-landing offset from its resting slot in on and off.
func (d *orderDrag) settle(now time.Time, on, off []string, px, py float32) {
	use, i := where(on, off, d.item)
	d.landGen++
	d.landed, d.landAt = d.item, now
	d.land = s.Transform{
		X: px - d.grabX - padControl,
		Y: py - d.grabY - d.activeMetrics().blocks(len(on), len(off)).top(use, i),
	}
	d.item = ""
	d.press = ""
	d.needGrab = false
}

func (d *orderDrag) scheduleLandClear(c *ui.Context, onClear func()) {
	if d.cancelLand != nil {
		d.cancelLand()
	}
	gen := d.landGen
	d.cancelLand = c.After(orderLanding, func() {
		if d.landGen == gen {
			d.landed = ""
			if onClear != nil {
				onClear()
			}
		}
	})
}

func (d *orderDrag) cancelAt(c *ui.Context, item string, at ui.Point, saved func() ([]string, []string), notify func()) {
	if item == "" || (d.item != item && d.landed != item) || !d.box.Valid() {
		return
	}
	d.item = item
	d.setDragAt(at)
	origin := d.box.Bounds()
	px, py := at.X-origin.X, at.Y-origin.Y
	on, off := saved()
	d.settle(c.Now(), on, off, px, py)
	d.scheduleLandClear(c, notify)
	if notify != nil {
		notify()
	}
}

// dualOrderConfig configures one dual-section sortable drag-and-drop list
// (In use above, Not used below) parameterized by its drag payload type T.
type dualOrderConfig[T ~string] struct {
	boxKey       string
	keyPrefix    string
	rowKeyPrefix string
	unusedKey    string
	rowPadX      float32
	metrics      orderMetrics
	min          int
	state        *orderDrag
	locked       func() bool
	watch        func()
	saved        func() (on, off []string)
	canonicalOff func(on []string) []string
	commit       func(on []string)
	notifyDrag   func()
	notifyCommit func()
	mountRows    func(renderRow func(id string))
	rowLabel     func(id string) string
	rowOpacity   func(id string, pos func() (bool, int, []string, []string)) float32
	rowBody      func(id string, pos func() (bool, int, []string, []string))
	beforeToggle func(id string)
	afterToggle  func(id string)
	isTouch      func() bool
	isPhone      func() bool
}

func (cfg *dualOrderConfig[T]) isLocked() bool {
	return cfg.locked != nil && cfg.locked()
}

func (cfg *dualOrderConfig[T]) touch() bool {
	return cfg.isTouch != nil && cfg.isTouch()
}

func (cfg *dualOrderConfig[T]) phone() bool {
	return cfg.isPhone != nil && cfg.isPhone()
}

func (cfg *dualOrderConfig[T]) curLists() (on, off []string) {
	cfg.watch()
	if cfg.state.item != "" {
		return cfg.state.on, cfg.state.off
	}
	return cfg.saved()
}

// renderDualOrderList renders a two-block sortable list with drag-and-drop,
// spring landing, dashed target/empty slots, keyboard Alt+Up/Down, move buttons
// and enable/disable toggle.
func renderDualOrderList[T ~string](cfg dualOrderConfig[T]) {
	c := ui.Current()
	d := cfg.state
	d.ensureSignals()
	d.metrics = cfg.metrics

	curLists := cfg.curLists
	blocks := func() orderBlocks {
		on, off := curLists()
		return cfg.metrics.blocks(len(on), len(off))
	}

	ui.OnCleanup(func() {
		if d.cancelLand != nil {
			d.cancelLand()
			d.cancelLand = nil
		}
	})
	scheduleLandClear := func() {
		d.scheduleLandClear(c, cfg.notifyDrag)
	}

	boxH := ui.AnimateTo(func() float32 { return blocks().height() }, orderMotion)
	box := ui.Box().Key(cfg.boxKey).Ref(&d.box).FocusGroup(ui.Vertical).Style(
		s.Height(func() s.Length { return s.Px(snapAnimatedHeight(c, boxH.Get(), boxH.Target())) }),
	)

	// Unused items have no persisted order, so keep the unused block in its
	// canonical order while hovering and settling; releasing a dragged unused
	// item then springs smoothly from the pointer straight back to its slot.
	place := func(on, off []string, item string, y float32) ([]string, []string) {
		nextOn, _ := cfg.metrics.place(on, off, item, y, cfg.min)
		return nextOn, cfg.canonicalOff(nextOn)
	}

	box.OnDragMove(func(v T, at ui.Point) {
		if cfg.isLocked() || string(v) != d.item {
			return
		}
		d.setDragAt(at)
		origin := box.Bounds()
		py := at.Y - origin.Y
		nextOn, nextOff := place(d.on, d.off, d.item, py-d.grabY+cfg.metrics.row/2)
		if !slices.Equal(nextOn, d.on) || !slices.Equal(nextOff, d.off) {
			d.on, d.off = nextOn, nextOff
			cfg.notifyDrag()
		}
	})
	box.OnDrop(func(v T, at ui.Point) {
		if cfg.isLocked() {
			return
		}
		item := string(v)
		// MyGo 1.0 fires OnDragging(false) before OnDrop on release, which
		// settles d.item into d.landed while keeping d.on/d.off intact.
		if item == "" || (d.item != item && d.landed != item) {
			return
		}
		d.item = item
		d.setDragAt(at)
		origin := box.Bounds()
		px, py := at.X-origin.X, at.Y-origin.Y
		d.on, d.off = place(d.on, d.off, item, py-d.grabY+cfg.metrics.row/2)
		on, off := d.on, d.off
		d.settle(c.Now(), on, off, px, py)
		scheduleLandClear()
		saved, _ := cfg.saved()
		if !slices.Equal(on, saved) {
			cfg.commit(slices.Clone(on))
		}
		cfg.notifyDrag()
		if cfg.notifyCommit != nil {
			cfg.notifyCommit()
		}
	})

	box.Children(func() {
		// Dashed drop target when the enabled block can be empty (min == 0).
		if cfg.min == 0 {
			ui.Show(func() bool {
				on, _ := curLists()
				return len(on) == 0
			}, func() {
				ui.Box().Key(cfg.keyPrefix+"used-empty").Style(
					s.Position(s.Absolute), s.Top(padControl),
					s.Left(padControl), s.Right(padControl), s.Height(cfg.metrics.row),
					s.Radius(radiusControl), s.BorderWidth(1), s.BorderStyle(s.Dashed), s.BorderColor(adaptiveInk.Line2),
				).PassThrough(true)
			})
		}

		ui.Text(locales.FieldNotUsed()).Key(cfg.keyPrefix+"not-used").Style(
			s.FontSize(12), s.FontWeight(600), s.TextColor(adaptiveInk.Muted),
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(blocks().onH + 9) }),
			s.Left(0),
			ui.Animate(orderSlide),
		)

		ui.Show(func() bool {
			_, off := curLists()
			return len(off) == 0
		}, func() {
			ui.Box().Key(cfg.unusedKey).Style(
				s.Position(s.Absolute), s.Top(func() s.Length { return s.Px(blocks().offTop + padControl) }),
				s.Left(padControl), s.Right(padControl), s.Height(cfg.metrics.row),
				s.Radius(radiusControl), s.BorderWidth(1), s.BorderStyle(s.Dashed), s.BorderColor(adaptiveInk.Line2),
			).PassThrough(true)
		})

		cfg.mountRows(func(id string) {
			renderDualOrderRow(c, &cfg, box, id, curLists, scheduleLandClear)
		})

		// Insertion slot drawn where the dragged row will land.
		ui.Show(func() bool {
			cfg.watch()
			return d.item != ""
		}, func() {
			ui.Box().Key(cfg.keyPrefix+"slot").Style(
				s.Position(s.Absolute),
				s.Top(func() s.Length {
					cfg.watch()
					if d.item == "" {
						return s.Px(0)
					}
					use, i := where(d.on, d.off, d.item)
					return s.Px(cfg.metrics.blocks(len(d.on), len(d.off)).top(use, i))
				}),
				s.Left(padControl), s.Right(padControl), s.Height(cfg.metrics.row),
				s.Radius(radiusControl), s.Background(adaptiveInk.AccentSoft),
				s.BorderWidth(1.5), s.BorderColor(adaptiveInk.Accent), s.BorderStyle(s.Dashed),
				ui.Animate(orderSlide),
			).PassThrough(true)
		})
	})
}

func renderDualOrderRow[T ~string](
	c *ui.Context,
	cfg *dualOrderConfig[T],
	box ui.Element,
	id string,
	curLists func() ([]string, []string),
	scheduleLandClear func(),
) {
	d := cfg.state
	pos := func() (use bool, i int, on, off []string) {
		on, off = curLists()
		use, i = where(on, off, id)
		return use, i, on, off
	}
	targetTop := func() float32 {
		use, i, on, off := pos()
		return cfg.metrics.blocks(len(on), len(off)).top(use, i)
	}

	// Animate all vertical row motion (sibling slides, button/keyboard moves,
	// and drop/cancel landings) through one LivePose spring so layout
	// transitions and landing offsets never double up.
	animX := ui.NewAnimated(0, orderMotion)
	animY := ui.NewAnimated(0, orderMotion)
	prevTop := ui.Untrack(targetTop)
	var seenLandGen uint64
	type rowAnimState struct {
		top     float32
		landGen uint64
		dragged bool
	}
	ui.Watch(func() rowAnimState {
		top := targetTop()
		var gen uint64
		if d.landed == id {
			gen = d.landGen
		}
		return rowAnimState{top: top, landGen: gen, dragged: d.item == id}
	}, func(st, _ rowAnimState) {
		switch {
		case st.landGen != 0 && st.landGen != seenLandGen:
			seenLandGen = st.landGen
			prevTop = st.top
			animX.Jump(d.land.X)
			animY.Jump(d.land.Y)
			animX.Set(0)
			animY.Set(0)
		case st.dragged:
			prevTop = st.top
			animX.Jump(0)
			animY.Jump(0)
		case st.top != prevTop:
			delta := (prevTop + animY.Peek()) - st.top
			prevTop = st.top
			animY.Jump(delta)
			animY.Set(0)
		}
	})

	row := ui.Row().Key(cfg.rowKeyPrefix+id).Focusable().
		Label(func() string { return cfg.rowLabel(id) }).
		Description(moveHint()).
		Value(func() string {
			use, i, on, _ := pos()
			if use {
				return locales.FieldOrderInUse(i+1, len(on))
			}
			return locales.FieldNotUsed()
		}).
		Style(
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(targetTop()) }),
			s.Left(padControl), s.Right(padControl), s.Height(cfg.metrics.row),
			s.Padding(0, cfg.rowPadX), s.Gap(10), s.Radius(radiusControl),
			s.Align(s.Center), s.Background(func() s.Color {
				if use, _, _, _ := pos(); use {
					return adaptiveInk.Raise2
				}
				return s.Transparent
			}),
			s.Cursor(s.CursorGrab),
			s.ZIndex(func() int {
				cfg.watch()
				if d.landed == id && c.Now().Sub(d.landAt) < orderLanding {
					return 2
				}
				return 1
			}),
			ui.LiveOpacity(func() float32 {
				cfg.watch()
				if d.item == id {
					return 0
				}
				if cfg.rowOpacity != nil {
					return cfg.rowOpacity(id, pos)
				}
				return 1
			}),
			ui.LivePose(ui.AnimatedPose{X: animX, Y: animY}),
			s.Dynamic(func() s.Attr {
				cfg.watch()
				if d.item == "" {
					return s.Hover(s.Background(adaptiveInk.Track))
				}
				return s.Of()
			}),
			ui.Animate(orderColor),
		).Drag(T(id))

	row.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			d.press, d.grabX, d.grabY = id, ev.X, ev.Y
			d.lastAt = ev.Window
		case ui.PointerRelease:
			// Do not clear d.press on PointerCancel: MyGo 1.0 fires
			// PointerCancel right before OnDragging(true) when a press turns
			// into a drag.
			if d.press == id && d.item == "" {
				d.press = ""
			}
		}
	})
	row.OnDragging(func(dragging bool) {
		if cfg.isLocked() {
			return
		}
		switch {
		case dragging && d.item == "":
			on, off := cfg.saved()
			d.item, d.on, d.off, d.landed = id, slices.Clone(on), slices.Clone(off), ""
			d.dragRow = row
			rb := row.Bounds()
			d.dragW = rb.W
			if d.press != id {
				d.needGrab = true
				d.grabX, d.grabY = rb.W/2, cfg.metrics.row/2
				if d.grabX <= 0 {
					d.grabX = cfg.metrics.row
				}
				d.lastAt = ui.Point{X: rb.X + d.grabX, Y: rb.Y + d.grabY}
			} else {
				d.needGrab = false
			}
			if d.dragAt != nil {
				d.dragAt.Set(d.lastAt)
			}
			cfg.notifyDrag()
		case !dragging && d.item == id:
			origin := box.Bounds()
			px, py := d.lastAt.X-origin.X, d.lastAt.Y-origin.Y
			on, off := cfg.saved()
			d.settle(c.Now(), on, off, px, py)
			scheduleLandClear()
			cfg.notifyDrag()
		}
	})
	row.OnDragMissed(func(at ui.Point) {
		d.cancelAt(c, id, at, cfg.saved, cfg.notifyDrag)
	})

	commitOrder := func(next []string) {
		cfg.commit(next)
		if cfg.notifyCommit != nil {
			cfg.notifyCommit()
		}
	}

	for _, mv := range []struct {
		key ui.Key
		by  int
	}{{ui.KeyUp, -1}, {ui.KeyDown, 1}} {
		by := mv.by
		row.OnShortcut(ui.Alt, mv.key, func() {
			if cfg.isLocked() || d.item != "" {
				return
			}
			on, off := cfg.saved()
			if next, _, ok := moveCodec(on, off, id, by, cfg.min); ok {
				commitOrder(next)
			}
		})
	}

	row.Children(func() {
		ui.Text(func() string {
			use, i, _, _ := pos()
			if !use {
				return ""
			}
			return strconv.Itoa(i + 1)
		}).Style(
			s.Font(MonoFont), s.FontSize(11.5), s.FontWeight(500),
			s.FontFeatures("tnum"), s.SingleLine(true),
			s.TextColor(adaptiveInk.Accent), s.Width(14),
		)

		cfg.rowBody(id, pos)

		ui.Show(func() bool {
			use, _, on, _ := pos()
			return use && len(on) > 1
		}, func() {
			moveBtn := func(key string, lblFn func() string, ic *ui.SVG, by int, disabledFn func() bool) {
				b := ui.ButtonBase().Key(key).Label(lblFn).Tooltip(lblFn).Disabled(disabledFn).DimDisabled(false).Style(
					s.Dynamic(func() s.Attr {
						if cfg.touch() {
							return s.Of(s.Width(34), s.Height(34))
						}
						return s.Of(s.Width(22), s.Height(22))
					}),
					s.Radius(radiusInner),
					s.Align(s.Center), s.Justify(s.Center),
					ui.LiveOpacity(func() float32 {
						if disabledFn() {
							return 0.3
						}
						return 1
					}),
					s.Dynamic(func() s.Attr {
						if disabledFn() {
							return s.Of()
						}
						return s.Of(s.Cursor(s.CursorPointer), s.Hover(s.Background(adaptiveInk.Track)))
					}),
				)
				b.OnClick(func() {
					if disabledFn() {
						return
					}
					on, off := cfg.saved()
					if next, _, ok := moveCodec(on, off, id, by, cfg.min); ok {
						commitOrder(next)
					}
				})
				b.Children(func() {
					ui.Icon(ic).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
				})
			}
			moveBtn(cfg.keyPrefix+"up-"+id, func() string { return locales.FieldOrderMoveUp(cfg.rowLabel(id)) }, icChevronUp, -1, func() bool {
				_, i, _, _ := pos()
				return cfg.isLocked() || i == 0
			})
			moveBtn(cfg.keyPrefix+"down-"+id, func() string { return locales.FieldOrderMoveDown(cfg.rowLabel(id)) }, icChevron, 1, func() bool {
				_, i, on, _ := pos()
				return cfg.isLocked() || i == len(on)-1
			})
		})

		if cfg.beforeToggle != nil {
			cfg.beforeToggle(id)
		}

		togDisabled := func() bool {
			use, _, on, _ := pos()
			return cfg.isLocked() || (use && len(on) <= cfg.min)
		}
		togLabel := func() string {
			use, _, _, _ := pos()
			if use {
				return locales.FieldOrderDisable(cfg.rowLabel(id))
			}
			return locales.FieldOrderEnable(cfg.rowLabel(id))
		}
		tog := ui.ButtonBase().Key(cfg.keyPrefix+"toggle-"+id).Label(togLabel).Tooltip(togLabel).Disabled(togDisabled).DimDisabled(false).Style(
			s.Dynamic(func() s.Attr {
				if cfg.touch() {
					return s.Of(s.Width(34), s.Height(34))
				}
				return s.Of(s.Width(22), s.Height(22))
			}),
			s.Radius(radiusInner),
			s.Align(s.Center), s.Justify(s.Center),
			ui.LiveOpacity(func() float32 {
				if togDisabled() {
					return 0.35
				}
				return 1
			}),
			s.Dynamic(func() s.Attr {
				if togDisabled() {
					return s.Of()
				}
				return s.Of(s.Cursor(s.CursorPointer), s.Hover(s.Background(adaptiveInk.Track)))
			}),
		)
		tog.OnClick(func() {
			if togDisabled() {
				return
			}
			use, _, on, _ := pos()
			if use {
				commitOrder(slices.DeleteFunc(slices.Clone(on), func(x string) bool { return x == id }))
			} else {
				commitOrder(append(slices.Clone(on), id))
			}
		})
		tog.Children(func() {
			ui.Icon(func() *ui.SVG {
				use, _, _, _ := pos()
				if use {
					return icMinus
				}
				return icPlus
			}).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
		})
		if cfg.afterToggle != nil {
			cfg.afterToggle(id)
		}

		ui.Show(func() bool { return !cfg.phone() }, func() {
			ui.Icon(icGrip).Style(s.FontSize(13), s.TextColor(adaptiveInk.Faint))
		})
	})
}

// bindDualOrderRoot tracks drags anywhere in the window outside the list box so
// the lifted ghost follows the pointer cleanly and an outside drop returns the
// row to its saved slot without committing.
func bindDualOrderRoot[T ~string](root ui.Element, d *orderDrag, saved func() ([]string, []string), notify func()) {
	c := ui.Current()
	d.ensureSignals()
	root.OnDragMove(func(v T, at ui.Point) {
		if string(v) != d.item {
			return
		}
		d.setDragAt(at)
	})
	root.OnDrop(func(v T, at ui.Point) {
		d.cancelAt(c, string(v), at, saved, notify)
	})
}

// renderDualOrderGhost paints the lifted floating copy of the row currently
// being dragged. MyGo 1.0 multiplies dragger.paint's 0.75 opacity by the source
// element's own Opacity (0), so the lifted copy is rendered at the window root
// while the stationary row remains invisible in place.
func renderDualOrderGhost(
	key string,
	d *orderDrag,
	metrics orderMetrics,
	watch func(),
	active func() bool,
	body func(pos func() (item string, use bool, i int, on []string)),
) {
	d.ensureSignals()
	ui.Show(func() bool {
		watch()
		return active()
	}, func() {
		pos := func() (item string, use bool, i int, on []string) {
			watch()
			item = d.item
			use, i = where(d.on, d.off, item)
			return item, use, i, d.on
		}
		ui.Row().Key(key).IgnoreInput(true).Style(
			s.Position(s.Absolute), s.Top(0), s.Left(0),
			s.Width(func() s.Length {
				watch()
				return s.Px(d.dragW)
			}),
			s.Height(metrics.row),
			s.Padding(0, 12), s.Gap(10), s.Radius(radiusControl),
			s.Align(s.Center), s.Background(adaptiveInk.Raise2),
			s.BorderWidth(1), s.BorderColor(adaptiveInk.Line2),
			s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.35)}),
			s.Opacity(0.85),
			s.ZIndex(50),
			ui.LivePose(func() s.Transform {
				p := d.dragAt.Get()
				return s.Transform{X: p.X - d.grabX, Y: p.Y - d.grabY}
			}),
		).Children(func() {
			ui.Text(func() string {
				_, use, i, _ := pos()
				if !use {
					return ""
				}
				return strconv.Itoa(i + 1)
			}).Style(
				s.Font(MonoFont), s.FontSize(11.5), s.FontWeight(500),
				s.FontFeatures("tnum"), s.SingleLine(true),
				s.TextColor(adaptiveInk.Accent), s.Width(14),
			)
			body(pos)
			ui.Icon(icGrip).Style(s.FontSize(13), s.TextColor(adaptiveInk.Faint))
		})
	})
}

// ---- Audio codec priority field -------------------------------------------

// codecDrag is the codec a row of the audio quality priority list drags.
type codecDrag string

// unusedCodecs returns all codec options not in on, in their canonical option
// order (matching how persisted settings reconstruct the unused block).
func unusedCodecs(options []option, on []string) []string {
	var rest []string
	for _, o := range options {
		if v := valueText(o.value); !slices.Contains(on, v) {
			rest = append(rest, v)
		}
	}
	return rest
}

func (a *App) savedCodecLists(f *configField) (on, off []string) {
	saved := strs(a.Store.Config.Value(f.key))
	return saved, unusedCodecs(f.options, saved)
}

// orderField orders the audio codecs in two blocks: those in use, tried from
// the top, and below them the rest.
func (a *App) orderField(f *configField, locked func() bool) {
	d := &a.set.order
	d.field = f
	labels := make(map[string]string, len(f.options))
	for _, opt := range f.options {
		labels[valueText(opt.value)] = opt.Label()
	}

	renderDualOrderList(dualOrderConfig[codecDrag]{
		boxKey:       f.key + "-order",
		isTouch:      a.isTouch,
		isPhone:      a.isPhone,
		rowKeyPrefix: "codec-",
		unusedKey:    "unused",
		rowPadX:      13,
		metrics:      codecOrderMetrics,
		min:          f.min,
		state:        d,
		locked:       locked,
		watch: func() {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revOrderDrag.Get()
		},
		saved: func() ([]string, []string) { return a.savedCodecLists(f) },
		canonicalOff: func(on []string) []string {
			return unusedCodecs(f.options, on)
		},
		commit: func(on []string) {
			a.Store.SetConfig(f.key, on)
		},
		notifyDrag:   a.Sync,
		notifyCommit: a.Sync,
		mountRows: func(renderRow func(id string)) {
			// Add the two halves of an offscreen list on separate frames.
			middle := (len(f.options) + 1) / 2
			for _, opt := range f.options[:middle] {
				renderRow(valueText(opt.value))
			}
			a.set.opening.afterGroup(f.section, func() {
				for _, opt := range f.options[middle:] {
					renderRow(valueText(opt.value))
				}
			})
		},
		rowLabel: func(v string) string {
			if lbl, ok := labels[v]; ok {
				return lbl
			}
			return v
		},
		rowOpacity: func(v string, pos func() (bool, int, []string, []string)) float32 {
			if v == "aac-classic" && a.localAccountMissing() {
				return 0.5
			}
			if use, i, _, _ := pos(); use && i > 0 && a.configVal("download.codec_alternative") == false {
				return 0.5
			}
			return 1
		},
		rowBody: func(v string, pos func() (bool, int, []string, []string)) {
			ui.Text(labels[v]).Style(
				s.FontSize(12.5),
				s.TextColor(func() s.Color {
					if use, _, _, _ := pos(); use {
						return adaptiveInk.Fg
					}
					return adaptiveInk.Muted
				}),
				s.Grow(1), s.Shrink(1), s.SingleLine(true), s.Ellipsis("…"),
			)
			if v == "aac-classic" {
				ui.Show(a.localAccountMissing, func() {
					ui.Text(locales.FieldLocalAccountOnly()).Tooltip(locales.SettingsRequiresLocalAccount()).Style(
						s.FontSize(11.5), s.TextColor(adaptiveInk.Faint),
						s.SingleLine(true), s.NoShrink(true),
					)
				})
			}
		},
	})
}

func (a *App) bindOrderRoot(root ui.Element) {
	d := &a.set.order
	bindDualOrderRoot[codecDrag](root, d, func() ([]string, []string) {
		if d.field == nil {
			return nil, nil
		}
		return a.savedCodecLists(d.field)
	}, a.Sync)
}

func (a *App) codecDragGhost() {
	d := &a.set.order
	watch := func() {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revOrderDrag.Get()
	}
	renderDualOrderGhost("codec-drag-ghost", d, codecOrderMetrics, watch, func() bool {
		return d.item != "" && d.field != nil
	}, func(pos func() (string, bool, int, []string)) {
		labelOf := func() string {
			watch()
			if d.field == nil {
				return d.item
			}
			for _, o := range d.field.options {
				if valueText(o.value) == d.item {
					return o.Label()
				}
			}
			return d.item
		}
		ui.Text(labelOf).Style(
			s.FontSize(12.5),
			s.TextColor(func() s.Color {
				_, use, _, _ := pos()
				if use {
					return adaptiveInk.Fg
				}
				return adaptiveInk.Muted
			}),
			s.Grow(1), s.Shrink(1), s.SingleLine(true), s.Ellipsis("…"),
		)
		ui.Show(func() bool {
			_, use, _, on := pos()
			return use && len(on) > 1
		}, func() {
			arrow := func(ic *ui.SVG, disabled func() bool) {
				ui.Box().Style(
					s.Width(22), s.Height(22), s.Radius(radiusInner),
					s.Align(s.Center), s.Justify(s.Center),
					ui.LiveOpacity(func() float32 {
						if disabled() {
							return 0.3
						}
						return 1
					}),
				).Children(func() {
					ui.Icon(ic).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
				})
			}
			arrow(icChevronUp, func() bool { _, _, i, _ := pos(); return i == 0 })
			arrow(icChevron, func() bool { _, _, i, on := pos(); return i == len(on)-1 })
		})
		ui.Box().Style(
			s.Width(22), s.Height(22), s.Radius(radiusInner),
			s.Align(s.Center), s.Justify(s.Center),
			ui.LiveOpacity(func() float32 {
				_, use, _, on := pos()
				if use && d.field != nil && len(on) <= d.field.min {
					return 0.35
				}
				return 1
			}),
		).Children(func() {
			ui.Icon(func() *ui.SVG {
				_, use, _, _ := pos()
				if use {
					return icMinus
				}
				return icPlus
			}).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
		})
		ui.Show(func() bool { return !a.isPhone() }, func() {
			ui.Icon(icGrip).Style(s.FontSize(13), s.TextColor(adaptiveInk.Faint))
		})
	})
}
