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

// The codec list's rows have one height at fixed steps, so where a codec
// shows follows from the order alone, and the pointer's height says where
// a dragged one goes. All rows are children of one element: MyGo keys an
// element by its parent, and a row moving to another parent would end its
// drag.
const (
	orderRow = 36
	orderGap = 4
	// orderHead is the room from the first block's foot to the second's
	// top, with the second's name in it.
	orderHead = 30
	// orderLanding is how long a codec let go takes to reach its place,
	// about orderMotion's spring.
	orderLanding = 600 * time.Millisecond
)

var (
	orderMotion = ui.Snappy
	orderSlide  = &ui.Transition{Position: true, Colors: true, Animation: orderMotion}
	orderColor  = &ui.Transition{Colors: true, Animation: orderMotion}
)

// moveHint tells assistive technology how the keyboard moves a codec.
func moveHint() string {
	if runtime.GOOS == "darwin" {
		return locales.FieldOrderHintMac()
	}
	return locales.FieldOrderHintOther()
}

// codecDrag is the codec a row of the codec list drags.
type codecDrag string

// orderDrag is a codec dragged through the codec list: which, the order as
// it goes, and where the pointer took its row. landed is the codec let go
// last, whose row slides from where its copy was (land) to its place.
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
	landed       string
	land         s.Transform
	landAt       time.Time
	landGen      uint64
	cancelLand   func()
}

func (d *orderDrag) ensureSignals() {
	if d.dragAt == nil {
		d.dragAt = ui.NewSignal(ui.Point{})
	}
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

// settle lets the dragged codec go with the pointer at (px, py) in the
// list, its row laid out in on and off.
func (d *orderDrag) settle(now time.Time, on, off []string, px, py float32) {
	use, i := where(on, off, d.item)
	d.landGen++
	d.landed, d.landAt = d.item, now
	d.land = s.Transform{X: px - d.grabX - padControl, Y: py - d.grabY - blocksFor(len(on), len(off)).top(use, i)}
	d.item = ""
	d.press = ""
	d.needGrab = false
}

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

func (a *App) scheduleOrderLandClear(c *ui.Context) {
	d := &a.set.order
	if d.cancelLand != nil {
		d.cancelLand()
	}
	gen := d.landGen
	d.cancelLand = c.After(orderLanding, func() {
		if d.landGen == gen {
			d.landed = ""
			a.Sync()
		}
	})
}

func (a *App) cancelCodecDragAt(c *ui.Context, item string, at ui.Point) {
	d := &a.set.order
	if item == "" || (d.item != item && d.landed != item) || d.field == nil || !d.box.Valid() {
		return
	}
	d.item = item
	d.setDragAt(at)
	origin := d.box.Bounds()
	px, py := at.X-origin.X, at.Y-origin.Y
	on, off := a.savedCodecLists(d.field)
	d.settle(c.Now(), on, off, px, py)
	a.scheduleOrderLandClear(c)
	a.Sync()
}

// orderBlocks are the extents of the two blocks, those in use and the
// rest, below it. An empty block keeps a row's room to drop into.
type orderBlocks struct{ onH, offTop, offH float32 }

func blocksFor(n, m int) orderBlocks {
	span := func(k int) float32 {
		k = max(k, 1)
		return 2*padControl + float32(k)*orderRow + float32(k-1)*orderGap
	}
	b := orderBlocks{onH: span(n), offH: span(m)}
	b.offTop = b.onH + orderHead
	return b
}

func (b orderBlocks) height() float32 { return b.offTop + b.offH }

// top is where the i-th row of a block starts.
func (b orderBlocks) top(inUse bool, i int) float32 {
	y := padControl + float32(i)*(orderRow+orderGap)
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

// placeCodec moves item to the place whose row's middle is nearest y,
// keeping at least least codecs in use. It depends on y alone, so a row
// moving under a still pointer cannot move it back.
func placeCodec(on, off []string, item string, y float32, least int) ([]string, []string) {
	other := func(v string) bool { return v == item }
	on, off = slices.DeleteFunc(slices.Clone(on), other), slices.DeleteFunc(slices.Clone(off), other)
	best, inUse, at := math.Inf(1), true, len(on)
	try := func(use bool, i int) {
		n, m := len(on), len(off)
		if use {
			n++
		} else {
			m++
		}
		if n < least {
			return
		}
		mid := blocksFor(n, m).top(use, i) + orderRow/2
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

// moveCodec moves v one place up (by -1) or down (1), from one block to
// the other at the line between them, keeping at least least codecs in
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

// orderField orders the codecs in two blocks: those in use, tried from the
// top, and below them the rest. A row drags to its place in either block,
// or moves with the keyboard; a change applies once it lands, and a drag
// let go outside the list, or given up with Escape, changes nothing.
func (a *App) orderField(f *configField, locked func() bool) {
	c := ui.Current()
	d := &a.set.order
	d.ensureSignals()
	d.field = f

	savedLists := func() (on, off []string) {
		return a.savedCodecLists(f)
	}
	curLists := func() (on, off []string) {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revOrderDrag.Get()
		if d.item != "" {
			return d.on, d.off
		}
		return savedLists()
	}
	blocks := func() orderBlocks {
		on, off := curLists()
		return blocksFor(len(on), len(off))
	}

	ui.OnCleanup(func() {
		if d.cancelLand != nil {
			d.cancelLand()
			d.cancelLand = nil
		}
	})
	scheduleLandClear := func() {
		a.scheduleOrderLandClear(c)
	}

	boxH := ui.AnimateTo(func() float32 { return blocks().height() }, orderMotion)

	box := ui.Box().Key(f.key + "-order").Ref(&d.box).FocusGroup(ui.Vertical).Style(
		s.Height(func() s.Length { return s.Px(snapAnimatedHeight(c, boxH.Get(), boxH.Target())) }),
	)
	// Unused codecs have no persisted ordering, so keep the unused block in
	// canonical option order both while hovering and when settling on drop;
	// releasing a dragged unused codec then springs smoothly from the pointer
	// directly back into its true resting slot instead of teleporting.
	place := func(on, off []string, item string, y float32) ([]string, []string) {
		nextOn, _ := placeCodec(on, off, item, y, f.min)
		return nextOn, unusedCodecs(f.options, nextOn)
	}
	box.OnDragMove(func(v codecDrag, at ui.Point) {
		if locked() || string(v) != d.item {
			return
		}
		d.setDragAt(at)
		origin := box.Bounds()
		py := at.Y - origin.Y
		nextOn, nextOff := place(d.on, d.off, d.item, py-d.grabY+orderRow/2)
		if !slices.Equal(nextOn, d.on) || !slices.Equal(nextOff, d.off) {
			d.on, d.off = nextOn, nextOff
			a.Sync()
		}
	})
	box.OnDrop(func(v codecDrag, at ui.Point) {
		if locked() {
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
		d.on, d.off = place(d.on, d.off, item, py-d.grabY+orderRow/2)
		on, off := d.on, d.off
		d.settle(c.Now(), on, off, px, py)
		scheduleLandClear()
		saved, _ := savedLists()
		if !slices.Equal(on, saved) {
			a.Store.SetConfig(f.key, slices.Clone(on))
		}
		a.Sync()
	})

	box.Children(func() {
		ui.Text(locales.FieldNotUsed()).Key("not-used").Style(
			s.FontSize(12), s.FontWeight(600), s.TextColor(adaptiveInk.Muted),
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(blocks().onH + 9) }),
			s.Left(0),
			ui.Animate(orderSlide),
		)
		// The rows and the animated insertion slot already distinguish
		// the two lists. Keep a drop target when the unused list is empty.
		ui.Show(func() bool {
			_, off := curLists()
			return len(off) == 0
		}, func() {
			ui.Box().Key("unused").Style(
				s.Position(s.Absolute), s.Top(func() s.Length { return s.Px(blocks().offTop + padControl) }),
				s.Left(padControl), s.Right(padControl), s.Height(orderRow),
				s.Radius(radiusControl), s.BorderWidth(1), s.BorderStyle(s.Dashed), s.BorderColor(adaptiveInk.Line2),
			).PassThrough(true)
		})
		// Each option stays mounted for the life of the field so drags and
		// keyboard focus stay intact across reorders.
		rows := func(options []option) {
			for _, opt := range options {
				v := valueText(opt.value)
				lbl := opt.Label()
				a.codecRow(f, box, lbl, v, locked, curLists, savedLists, scheduleLandClear)
			}
		}
		// Add the two halves of an offscreen list on separate frames.
		middle := (len(f.options) + 1) / 2
		rows(f.options[:middle])
		a.set.opening.afterGroup(f.section, func() { rows(f.options[middle:]) })
		// Where the dragged codec goes, drawn over its own row, which only
		// its copy shows.
		ui.Show(func() bool {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revOrderDrag.Get()
			return d.item != ""
		}, func() {
			ui.Box().Key("slot").Style(
				s.Position(s.Absolute),
				s.Top(func() s.Length {
					_ = a.sig.revConfig.Get()
					_ = a.sig.revOrderDrag.Get()
					if d.item == "" {
						return s.Px(0)
					}
					use, i := where(d.on, d.off, d.item)
					return s.Px(blocksFor(len(d.on), len(d.off)).top(use, i))
				}),
				s.Left(padControl), s.Right(padControl), s.Height(orderRow),
				s.Radius(radiusControl), s.Background(adaptiveInk.AccentSoft),
				s.BorderWidth(1.5), s.BorderColor(adaptiveInk.Accent), s.BorderStyle(s.Dashed),
				ui.Animate(orderSlide),
			).PassThrough(true)
		})
	})
}

// codecRow is the row of codec v inside the list box.
func (a *App) codecRow(

	f *configField,
	box ui.Element,
	label, v string,
	locked func() bool,
	curLists func() ([]string, []string),
	savedLists func() ([]string, []string),
	scheduleLandClear func(),
) {
	c := ui.Current()
	d := &a.set.order
	pos := func() (use bool, i int, on, off []string) {
		on, off = curLists()
		use, i = where(on, off, v)
		return use, i, on, off
	}
	targetTop := func() float32 {
		use, i, on, off := pos()
		return blocksFor(len(on), len(off)).top(use, i)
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
		if d.landed == v {
			gen = d.landGen
		}
		return rowAnimState{top: top, landGen: gen, dragged: d.item == v}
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
	row := ui.Row().Key("codec-"+v).Focusable().Label(label).Description(moveHint()).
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
			s.Left(padControl), s.Right(padControl), s.Height(orderRow),
			s.Padding(0, 13), s.Gap(10), s.Radius(radiusControl),
			s.Align(s.Center), s.Background(func() s.Color {
				if use, _, _, _ := pos(); use {
					return adaptiveInk.Raise2
				}
				return s.Transparent
			}),
			s.Cursor(s.CursorGrab),
			s.ZIndex(func() int {
				_ = a.sig.revConfig.Get()
				_ = a.sig.revOrderDrag.Get()
				if d.landed == v && c.Now().Sub(d.landAt) < orderLanding {
					return 2
				}
				return 1
			}),
			ui.LiveOpacity(func() float32 {
				_ = a.sig.revConfig.Get()
				_ = a.sig.revOrderDrag.Get()
				if d.item == v {
					return 0
				}
				if v == "aac-classic" && a.localAccountMissing() {
					return 0.5
				}
				if use, i, _, _ := pos(); use && i > 0 && a.configVal("download.codec_alternative") == false {
					return 0.5
				}
				return 1
			}),
			ui.LivePose(ui.AnimatedPose{X: animX, Y: animY}),
			s.Dynamic(func() s.Attr {
				_ = a.sig.revConfig.Get()
				_ = a.sig.revOrderDrag.Get()
				if d.item == "" {
					return s.Hover(s.Background(adaptiveInk.Track))
				}
				return s.Of()
			}),
			ui.Animate(orderColor),
		).Drag(codecDrag(v))

	row.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			d.press, d.grabX, d.grabY = v, ev.X, ev.Y
			d.lastAt = ev.Window
		case ui.PointerRelease:
			// Do not clear d.press on PointerCancel: MyGo 1.0 fires
			// PointerCancel right before OnDragging(true) when a press turns
			// into a drag.
			if d.press == v && d.item == "" {
				d.press = ""
			}
		}
	})
	row.OnDragging(func(dragging bool) {
		if locked() {
			return
		}
		switch {
		case dragging && d.item == "":
			on, off := savedLists()
			d.item, d.on, d.off, d.landed = v, slices.Clone(on), slices.Clone(off), ""
			d.dragRow = row
			rb := row.Bounds()
			d.dragW = rb.W
			if d.press != v {
				d.needGrab = true
				d.grabX, d.grabY = rb.W/2, orderRow/2
				if d.grabX <= 0 {
					d.grabX = orderRow
				}
				d.lastAt = ui.Point{X: rb.X + d.grabX, Y: rb.Y + d.grabY}
			} else {
				d.needGrab = false
			}
			if d.dragAt != nil {
				d.dragAt.Set(d.lastAt)
			}
			a.Sync()
		case !dragging && d.item == v:
			origin := box.Bounds()
			px, py := d.lastAt.X-origin.X, d.lastAt.Y-origin.Y
			on, off := savedLists()
			d.settle(c.Now(), on, off, px, py)
			scheduleLandClear()
			a.Sync()
		}
	})
	row.OnDragMissed(func(at ui.Point) {
		a.cancelCodecDragAt(c, v, at)
	})
	for _, mv := range []struct {
		key ui.Key
		by  int
	}{{ui.KeyUp, -1}, {ui.KeyDown, 1}} {
		by := mv.by
		row.OnShortcut(ui.Alt, mv.key, func() {
			if locked() || d.item != "" {
				return
			}
			on, off := savedLists()
			if next, _, ok := moveCodec(on, off, v, by, f.min); ok {
				a.Store.SetConfig(f.key, next)
				a.Sync()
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
		ui.Text(label).Style(
			s.FontSize(12.5),
			s.TextColor(func() s.Color {
				use, _, _, _ := pos()
				if use {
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
		ui.Show(func() bool {
			use, _, on, _ := pos()
			return use && len(on) > 1
		}, func() {
			moveBtn := func(key, lbl string, ic *ui.SVG, by int, disabledFn func() bool) {
				b := ui.ButtonBase().Key(key).Label(lbl).Tooltip(lbl).Disabled(disabledFn).DimDisabled(false).Style(
					s.Dynamic(func() s.Attr {
						if a.isTouch() {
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
					on, off := savedLists()
					if next, _, ok := moveCodec(on, off, v, by, f.min); ok {
						a.Store.SetConfig(f.key, next)
						a.Sync()
					}
				})
				b.Children(func() {
					ui.Icon(ic).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
				})
			}
			moveBtn("up-"+v, locales.FieldOrderMoveUp(label), icChevronUp, -1, func() bool {
				_, i, _, _ := pos()
				return locked() || i == 0
			})
			moveBtn("down-"+v, locales.FieldOrderMoveDown(label), icChevron, 1, func() bool {
				_, i, on, _ := pos()
				return locked() || i == len(on)-1
			})
		})
		togDisabled := func() bool {
			use, _, on, _ := pos()
			return locked() || (use && len(on) <= f.min)
		}
		togLabel := func() string {
			use, _, _, _ := pos()
			if use {
				return locales.FieldOrderDisable(label)
			}
			return locales.FieldOrderEnable(label)
		}
		tog := ui.ButtonBase().Key("toggle-"+v).Label(togLabel).Tooltip(togLabel).Disabled(togDisabled).DimDisabled(false).Style(
			s.Dynamic(func() s.Attr {
				if a.isTouch() {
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
				next := slices.DeleteFunc(slices.Clone(on), func(x string) bool { return x == v })
				a.Store.SetConfig(f.key, next)
			} else {
				next := append(slices.Clone(on), v)
				a.Store.SetConfig(f.key, next)
			}
			a.Sync()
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
		ui.Show(func() bool { return !a.isPhone() }, func() {
			ui.Icon(icGrip).Style(s.FontSize(13), s.TextColor(adaptiveInk.Faint))
		})
	})
}

// bindOrderRoot tracks codec drags anywhere in the window outside the list
// box so the lifted ghost follows the pointer cleanly and a release outside
// the list returns the row to its saved slot without committing.
func (a *App) bindOrderRoot(root ui.Element) {
	c := ui.Current()
	d := &a.set.order
	d.ensureSignals()
	root.OnDragMove(func(v codecDrag, at ui.Point) {
		if string(v) != d.item {
			return
		}
		d.setDragAt(at)
	})
	root.OnDrop(func(v codecDrag, at ui.Point) {
		a.cancelCodecDragAt(c, string(v), at)
	})
}

// codecDragGhost paints the lifted floating copy of the codec currently being
// dragged. MyGo 1.0 multiplies dragger.paint's 0.75 opacity by the source
// element's own Opacity (0), so the lifted copy is rendered here at the
// window root while the stationary row remains invisible in place.
func (a *App) codecDragGhost() {
	d := &a.set.order
	d.ensureSignals()
	ui.Show(func() bool {
		_ = a.sig.revConfig.Get()
		_ = a.sig.revOrderDrag.Get()
		return d.item != "" && d.field != nil
	}, func() {
		pos := func() (v string, use bool, i int, on []string) {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revOrderDrag.Get()
			v = d.item
			use, i = where(d.on, d.off, v)
			return v, use, i, d.on
		}
		labelOf := func() string {
			_ = a.sig.revConfig.Get()
			_ = a.sig.revOrderDrag.Get()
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
		ui.Row().Key("codec-drag-ghost").IgnoreInput(true).Style(
			s.Position(s.Absolute), s.Top(0), s.Left(0),
			s.Width(func() s.Length {
				_ = a.sig.revConfig.Get()
				_ = a.sig.revOrderDrag.Get()
				return s.Px(d.dragW)
			}),
			s.Height(orderRow),
			s.Padding(0, 12, 0, 12), s.Gap(10), s.Radius(radiusControl),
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
	})
}
