package ui

import (
	"fmt"
	"math"
	"runtime"
	"slices"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

// queueRow is a job row's height in the queue. Up next places its rows by
// it, as the codec list does (orderfield.go), so a dragged job's place
// follows from the pointer's height.
const (
	queueRow      = 65
	queueRowPhone = 76
)

func (a *App) queueRowHeight() float32 {
	if a.isPhone() {
		return queueRowPhone
	}
	return queueRow
}

func (a *App) queueRowHeightNow() float32 {
	if a.isPhoneNow() {
		return queueRowPhone
	}
	return queueRow
}

// queueRowMotion is a bounded, zero-overshoot glide for queue rows and Up next
// height changes: keeping brisk tail velocity avoids the multi-frame quiet tail
// and 1px snap of underdamped springs while keeping all sliding rows in
// pixel-exact lockstep.
var queueRowMotion = ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.CubicBezier(0.25, 0.1, 0.55, 0.92)}

// queueSlide moves the drop slot of Up next in lockstep with its rows, while
// leaving hover colors instant.
var queueSlide = ui.Animate(&ui.Transition{Position: true, Animation: queueRowMotion})

// queueHint tells assistive technology how the keyboard moves a queued job.
func queueHint() string {
	if runtime.GOOS == "darwin" {
		return locales.QueueOrderHintMac()
	}
	return locales.QueueOrderHintOther()
}

// jobDrag is the queued job a row of Up next drags.
type jobDrag string

// queueDrag is a queued job dragged through Up next: which, the queued
// jobs' order as it goes, and where the pointer took its row. rows is the
// box of rows. landed is the job let go last, whose row slides from where
// its copy was (land) to its place.
type queueDrag struct {
	item         string
	order        []string
	press        string
	grabX, grabY float32
	needGrab     bool
	dragW        float32
	dragAt       *ui.Signal[ui.Point]
	dragRow      ui.Element
	rows         ui.Element
	compact      func() bool
	running      int
	landed       string
	land         style.Transform
	landAt       time.Time
	landGen      uint64
	lastAt       ui.Point
	dropped      bool
	cancelLand   func()
}

func (d *queueDrag) ensureSignals() {
	if d.dragAt == nil {
		d.dragAt = ui.NewSignal(ui.Point{})
	}
}

func (d *queueDrag) setDragAt(at ui.Point) {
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

func (a *App) scheduleQueueLandClear(c *ui.Context) {
	d := &a.qd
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

func (a *App) cancelQueueDragAt(c *ui.Context, id string, at ui.Point) {
	d := &a.qd
	if id == "" || (d.item != id && d.landed != id) || !d.rows.Valid() {
		return
	}
	d.setDragAt(at)
	b := d.rows.Bounds()
	q := a.Store.Queued()
	atIdx := slices.IndexFunc(q, func(j *store.Job) bool { return j.ID == id })
	if atIdx < 0 {
		atIdx = max(0, slices.Index(d.order, id))
	}
	rowH := a.queueRowHeightNow()
	d.land = style.Transform{
		X: (at.X - b.X) - d.grabX,
		Y: (at.Y - b.Y) - d.grabY - float32(d.running+atIdx)*rowH,
	}
	d.landGen++
	d.landed, d.landAt = id, c.Now()
	d.item = ""
	d.press = ""
	d.needGrab = false
	a.scheduleQueueLandClear(c)
	a.Sync()
}

// placeJob puts item among the queued jobs, below running rows that do not
// move, in the place whose row holds y, the middle of the dragged copy.
func placeJob(order []string, item string, y float32, running int) []string {
	return placeJobWith(order, item, y, running, queueRow)
}

func placeJobWith(order []string, item string, y float32, running int, rowH float32) []string {
	rest := slices.DeleteFunc(slices.Clone(order), func(id string) bool { return id == item })
	at := int(math.Floor(float64((y - float32(running)*rowH) / rowH)))
	return slices.Insert(rest, max(0, min(at, len(rest))), item)
}

func (a *App) upNextJobs() (running []*store.Job, order []string, byID map[string]*store.Job) {
	s := a.Store
	running = s.RunningJobs()
	queued := s.Queued()
	order = make([]string, len(queued))
	byID = make(map[string]*store.Job, len(queued))
	for i, j := range queued {
		order[i], byID[j.ID] = j.ID, j
	}
	d := &a.qd
	d.running = len(running)
	if d.item != "" {
		// The queue as it changes underneath: a job that started leaves,
		// one that was added comes last.
		live := slices.DeleteFunc(slices.Clone(d.order), func(id string) bool { return byID[id] == nil })
		for _, id := range order {
			if !slices.Contains(live, id) {
				live = append(live, id)
			}
		}
		if slices.Contains(live, d.item) {
			d.order, order = live, live
		}
	}
	return running, order, byID
}

// upNext is the jobs that run and those that wait, in the order they will
// run: the running ones first, which stay put, then the queued, which drag
// to another place, or move with Option-Up and Option-Down.
func (a *App) upNext(compact func() bool) {
	d := &a.qd
	d.ensureSignals()
	d.compact = compact
	ui.OnCleanup(func() {
		if d.cancelLand != nil {
			d.cancelLand()
			d.cancelLand = nil
		}
	})
	ui.Effect(func() {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revQueueDrag.Get()
		if d.item != "" {
			_, _, byID := a.upNextJobs()
			if byID[d.item] == nil {
				d.item = ""
			}
		}
	})
	c := ui.Current()
	itemsStore := a.upNextStore()
	ui.Column().Key("up-next").Children(func() {
		ui.Row().Style(style.Padding(14, 18, 6, 18), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.DynamicOn(func() [2]int {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revQueueDrag.Get()
				running, order, _ := a.upNextJobs()
				return [2]int{len(running), len(order)}
			}, func(counts [2]int) {
				nRun, nOrd := counts[0], counts[1]
				switch {
				case nRun > 0 && nOrd > 0:
					ui.Text(locales.QueueOrderActive()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(adaptiveInk.Muted))
					metaText(locales.QueueOrderRunningQueued(nRun, nOrd), 11).Style(style.TextColor(adaptiveInk.Faint))
				case nRun > 0:
					ui.Text(locales.QueueOrderDownloading()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(adaptiveInk.Muted))
					if nRun > 1 {
						mono(fmt.Sprint(nRun), 11).Style(style.TextColor(adaptiveInk.Faint))
					}
				default:
					ui.Text(locales.QueueOrderUpNext()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(adaptiveInk.Muted))
					if nOrd > 0 {
						mono(fmt.Sprint(nOrd), 11).Style(style.TextColor(adaptiveInk.Faint))
					}
				}
			})
		})

		targetBoxH := func() float32 {
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revQueueDrag.Get()
			running, order, _ := a.upNextJobs()
			return float32(len(running)+len(order)) * a.queueRowHeight()
		}
		boxH := ui.NewAnimated(ui.Untrack(targetBoxH), queueRowMotion)
		ui.Watch(targetBoxH, func(h, _ float32) {
			if !a.PageMotion || c.Preferences().ReduceMotion {
				boxH.Jump(h)
				return
			}
			boxH.Animate(h, ctxSlowed(c, queueRowMotion))
		})

		box := ui.Box().Key("up-next-rows").Ref(&d.rows).Style(
			style.Height(func() style.Length { return style.Px(snapAnimatedHeight(c, boxH.Get(), boxH.Target())) }),
			style.Overflow(func() style.OverflowMode {
				_ = a.sig.revQueueDrag.Get()
				if d.item != "" || d.landed != "" {
					return style.Visible
				}
				return style.Clip
			}),
		)
		box.Children(func() {
			// Render running and queued rows in one unified ForStore so a
			// queued job promoted to running keeps its mounted element and
			// glides smoothly from slot 1 to slot 0 in lockstep with boxH.
			ui.ForStore(itemsStore, func(s upNextJobSnap) string { return s.ID }, func(item *ui.Store[upNextJobSnap]) {
				id := item.Peek().ID
				a.jobRow(id, a.Store.Job(id), compact, func(row ui.Element) {
					a.upNextRow(row, id, item)
				})
			})

			ui.Show(func() bool {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revQueueDrag.Get()
				return a.qd.item != ""
			}, func() {
				ui.Box().Key("slot").Style(
					style.Position(style.Absolute),
					style.Top(func() style.Length {
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revQueueDrag.Get()
						running, order, _ := a.upNextJobs()
						idx := slices.Index(order, a.qd.item)
						if idx < 0 {
							idx = 0
						}
						return style.Px(float32(len(running)+idx)*a.queueRowHeight() + 4)
					}),
					style.Left(10), style.Right(10), style.Height(func() style.Length { return style.Px(a.queueRowHeight() - 8) }),
					style.Radius(radiusControl), style.Background(adaptiveInk.AccentSoft),
					style.BorderWidth(1.5), style.BorderColor(adaptiveInk.Accent), style.BorderStyle(style.Dashed),
					queueSlide,
				).PassThrough(true)
			})
		})
	})
}

// upNextRow lays out one row of Up next (either running or queued), animating
// slot moves, queue-to-running promotions, and drag landings through one
// LivePose spring so rows never teleport or leave gaps while boxH resizes.
func (a *App) upNextRow(row ui.Element, id string, item *ui.Store[upNextJobSnap]) {
	c := ui.Current()
	s, d := a.Store, &a.qd

	slotTop := func(st *upNextJobSnap) float32 {
		rowH := a.queueRowHeight()
		if st.Running {
			return float32(st.Index) * rowH
		}
		return float32(st.RunningCount+st.Index) * rowH
	}
	topMemo := ui.NewMemo(func() float32 {
		st := item.Get()
		return slotTop(&st)
	})
	runningMemo := item.Select(func(st *upNextJobSnap) bool { return st.Running })

	// Animate all vertical row motion (sibling slides, queued->running
	// promotion, keyboard/menu moves, and drop/cancel landings) through one
	// bounded LivePose track so rows never overshoot, cross, or double up.
	animX := ui.NewAnimated(0, queueRowMotion)
	animY := ui.NewAnimated(0, queueRowMotion)
	prevTop := ui.Untrack(topMemo.Get)
	var seenLandGen uint64
	type queueRowAnimState struct {
		top     float32
		landGen uint64
		dragged bool
	}
	animState := item.Select(func(st *upNextJobSnap) queueRowAnimState {
		return queueRowAnimState{
			top:     slotTop(st),
			landGen: st.LandGen,
			dragged: st.Dragged,
		}
	})
	ui.Watch(animState.Get, func(st, _ queueRowAnimState) {
		switch {
		case st.landGen != 0 && st.landGen != seenLandGen:
			seenLandGen = st.landGen
			prevTop = st.top
			if !a.PageMotion || c.Preferences().ReduceMotion {
				animX.Jump(0)
				animY.Jump(0)
				return
			}
			anim := ctxSlowed(c, queueRowMotion)
			animX.Jump(d.land.X)
			animY.Jump(d.land.Y)
			animX.Animate(0, anim)
			animY.Animate(0, anim)
		case st.dragged:
			prevTop = st.top
			animX.Jump(0)
			animY.Jump(0)
		case st.top != prevTop:
			delta := (prevTop + animY.Peek()) - st.top
			prevTop = st.top
			if !a.PageMotion || c.Preferences().ReduceMotion {
				animY.Jump(0)
				return
			}
			animY.Jump(delta)
			animY.Animate(0, ctxSlowed(c, queueRowMotion))
		}
	})

	zIdxMemo := item.Select(func(st *upNextJobSnap) int {
		if st.LandGen != 0 && st.LandAtNano != 0 && c.Now().Sub(time.Unix(0, st.LandAtNano)) < orderLanding {
			return 2
		}
		return 0
	})
	draggedMemo := item.Select(func(st *upNextJobSnap) bool { return st.Dragged })
	posMemo := item.Select(func(st *upNextJobSnap) [2]int {
		if st.Running {
			return [2]int{}
		}
		return [2]int{st.Index, st.QueuedCount}
	})

	rowAttrs := []style.Attr{
		style.Position(style.Absolute),
		style.Top(func() style.Length { return style.Px(topMemo.Get()) }),
		style.Left(0), style.Right(0), style.Height(func() style.Length { return style.Px(a.queueRowHeight()) }),
		style.Cursor(func() style.CursorShape {
			if runningMemo.Get() || a.isTouch() {
				return style.CursorPointer
			}
			return style.CursorGrab
		}),
		style.ZIndex(zIdxMemo.Get),
		ui.LiveOpacity(func() float32 {
			if draggedMemo.Get() {
				return 0
			}
			return 1
		}),
		ui.LivePose(func() style.Transform {
			return style.Transform{
				X: snapAnimatedOffset(c, animX.Get()),
				Y: snapAnimatedOffset(c, animY.Get()),
			}
		}),
	}
	if a.PageMotion {
		rowAttrs = append(rowAttrs, style.Dynamic(func() style.Attr {
			_ = a.sig.revTune.Get()
			if c.Preferences().ReduceMotion {
				return style.Attr{}
			}
			tr := a.tune.slowedTransition(ui.Transition{
				Animation:    ui.Animation{Duration: 90 * time.Millisecond, Ease: ui.EaseOut},
				Opacity:      true,
				ExitDuration: 90 * time.Millisecond,
				ExitEase:     ui.EaseOut,
			})
			exitAttr := style.Exit(style.Opacity(0))
			if runtime.GOOS != "js" {
				exitAttr = style.Exit(style.Of(style.Opacity(0), style.Blur(4)))
			}
			return style.Of(
				exitAttr,
				ui.Animate(&tr),
			)
		}))
	}
	row.Style(rowAttrs...).DragFrom(func() any {
		if runningMemo.Peek() || a.isTouchNow() {
			return nil
		}
		return jobDrag(id)
	}).Description(func() string {
		if runningMemo.Get() || a.isTouch() {
			return ""
		}
		return queueHint()
	}).Value(func() string {
		p := posMemo.Get()
		if p[1] <= 0 {
			return ""
		}
		return locales.QueueOrderPosition(p[0]+1, p[1])
	})

	row.OnPointer(func(ev ui.PointerEvent) {
		if runningMemo.Peek() || a.isTouchNow() {
			return
		}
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
		if dragging && (runningMemo.Peek() || a.isTouchNow()) {
			return
		}
		rowH := a.queueRowHeightNow()
		if dragging {
			_, order, _ := a.upNextJobs()
			d.item, d.order, d.landed, d.dropped = id, slices.Clone(order), "", false
			d.dragRow = row
			rb := row.Bounds()
			d.dragW = rb.W
			if d.press != id {
				d.needGrab = true
				d.grabX, d.grabY = rb.W/2, rowH/2
				if d.grabX <= 0 {
					d.grabX = rowH
				}
				d.lastAt = ui.Point{X: rb.X + d.grabX, Y: rb.Y + d.grabY}
			} else {
				d.needGrab = false
			}
			if d.dragAt != nil {
				d.dragAt.Set(d.lastAt)
			}
			a.Sync()
			return
		}
		if d.item == id {
			if d.rows.Valid() && !d.dropped {
				b := d.rows.Bounds()
				// On cancel/Escape, the row returns to its committed store slot,
				// not the preview drag slot.
				q := s.Queued()
				at := slices.IndexFunc(q, func(j *store.Job) bool { return j.ID == id })
				if at < 0 {
					at = max(0, slices.Index(d.order, d.item))
				}
				d.land = style.Transform{
					X: (d.lastAt.X - b.X) - d.grabX,
					Y: (d.lastAt.Y - b.Y) - d.grabY - float32(d.running+at)*rowH,
				}
				d.landGen++
				d.landed, d.landAt = d.item, c.Now()
				a.scheduleQueueLandClear(c)
			}
			d.item = ""
			d.press = ""
			d.needGrab = false
			a.Sync()
		}
	})
	row.OnDragMissed(func(at ui.Point) {
		a.cancelQueueDragAt(c, id, at)
	})

	for _, mv := range []ui.Key{ui.KeyUp, ui.KeyDown, ui.KeyHome, ui.KeyEnd} {
		key := mv
		row.OnShortcut(ui.Alt, key, func() {
			if runningMemo.Peek() || d.item != "" {
				return
			}
			q := s.Queued()
			at := slices.IndexFunc(q, func(j *store.Job) bool { return j.ID == id })
			if at < 0 {
				return
			}
			var to int
			switch key {
			case ui.KeyUp:
				to = at - 1
			case ui.KeyDown:
				to = at + 1
			case ui.KeyHome:
				to = 0
			case ui.KeyEnd:
				to = len(q) - 1
			}
			if to >= 0 && to < len(q) && to != at {
				s.MoveJob(id, to)
				a.Sync()
			}
		})
	}
}

// bindQueueDrop binds drag-over and drop handlers on the queue list so a
// dragged queued job previews its target slot and commits on drop.
func (a *App) bindQueueDrop(list ui.Element) {
	c := ui.Current()
	d := &a.qd
	d.ensureSignals()
	list.OnDragMove(func(v jobDrag, at ui.Point) {
		if d.item == "" || string(v) != d.item || !d.rows.Valid() {
			return
		}
		d.setDragAt(at)
		py := at.Y - d.rows.Bounds().Y
		rowH := a.queueRowHeightNow()
		next := placeJobWith(d.order, d.item, py-d.grabY+rowH/2, d.running, rowH)
		if !slices.Equal(next, d.order) {
			d.order = next
			a.Sync()
		}
	})
	list.OnDrop(func(v jobDrag, at ui.Point) {
		id := string(v)
		// MyGo 1.0 fires OnDragging(false) before OnDrop on release, which
		// moves d.item into d.landed while keeping d.order intact.
		if id == "" || (d.item != id && d.landed != id) {
			return
		}
		d.setDragAt(at)
		if d.rows.Valid() {
			b := d.rows.Bounds()
			px, py := at.X-b.X, at.Y-b.Y
			rowH := a.queueRowHeightNow()
			d.order = placeJobWith(d.order, id, py-d.grabY+rowH/2, d.running, rowH)
			idx := slices.Index(d.order, id)
			if idx < 0 {
				idx = 0
			}
			d.land = style.Transform{X: px - d.grabX, Y: py - d.grabY - float32(d.running+idx)*rowH}
			d.landGen++
			d.landed, d.landAt = id, c.Now()
			a.scheduleQueueLandClear(c)
		}
		idx := slices.Index(d.order, id)
		d.dropped = true
		d.item = ""
		d.press = ""
		d.needGrab = false
		if idx >= 0 {
			a.Store.MoveJob(id, idx)
		}
		a.Sync()
	})
}

// bindQueueRoot tracks queued-job drags outside the queue list so the lifted
// ghost follows the pointer across the window and a release outside the list
// returns the row to its committed slot without reordering.
func (a *App) bindQueueRoot(root ui.Element) {
	c := ui.Current()
	d := &a.qd
	d.ensureSignals()
	root.OnDragMove(func(v jobDrag, at ui.Point) {
		if d.item == "" || string(v) != d.item {
			return
		}
		d.setDragAt(at)
	})
	root.OnDrop(func(v jobDrag, at ui.Point) {
		a.cancelQueueDragAt(c, string(v), at)
	})
}

// queueDragGhost paints the lifted floating copy of the queued job currently
// being dragged while its stationary row stays hidden in place.
func (a *App) queueDragGhost() {
	d := &a.qd
	d.ensureSignals()
	ui.Show(func() bool {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revQueueDrag.Get()
		return d.item != "" && a.Store.Job(d.item) != nil
	}, func() {
		curJob := func() *store.Job {
			if j := a.Store.Job(d.item); j != nil {
				return j
			}
			return &store.Job{}
		}
		isCompact := func() bool {
			if d.compact != nil {
				return d.compact()
			}
			return false
		}
		ui.Row().Key("queue-drag-ghost").IgnoreInput(true).Style(
			style.Position(style.Absolute), style.Top(0), style.Left(0),
			style.Width(func() style.Length {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revQueueDrag.Get()
				return style.Px(d.dragW)
			}),
			style.Height(func() style.Length { return style.Px(a.queueRowHeight()) }),
			style.Padding(10, 18), style.Gap(14), style.Align(style.Center),
			style.Background(adaptiveInk.Raise), style.Radius(radiusControl),
			style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: style.RGBA(0, 0, 0, 0.35)}),
			style.Opacity(0.85),
			style.ZIndex(50),
			ui.LivePose(func() style.Transform {
				p := d.dragAt.Get()
				return style.Transform{X: p.X - d.grabX, Y: p.Y - d.grabY}
			}),
		).Children(func() {
			a.rowCover(func() rowCoverState {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revQueueDrag.Get()
				j := curJob()
				return rowCoverState{url: j.ArtworkURL, pal: jobPalette(j, false), color: 1, dim: 0}
			})
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(func() string {
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revQueueDrag.Get()
					return curJob().Name()
				}).Style(style.FontSize(13.5), style.FontWeight(600), style.Ellipsis("…"), style.SingleLine(true))
				a.rowSubFn(func() string {
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revQueueDrag.Get()
					return a.liveJobSubtitle(curJob())
				}, func() string {
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revQueueDrag.Get()
					_ = a.sig.revServer.Get()
					return a.region(curJob().Storefront)
				})
			})
			ui.Column().Style(style.Width(220), style.Gap(6)).Children(func() {
				c := ui.Current()
				widgets.ShowAlbumBar("ghost-bar", func() widgets.AlbumBar {
					_ = a.jobRev(d.item)
					_ = a.sig.revJobStatus.Get()
					_ = a.sig.revQueueDrag.Get()
					j := curJob()
					al, _ := a.jobAlbum(j)
					return widgets.AlbumBar{
						Album:     al,
						Completed: adaptiveInk.OK,
						Skipped:   adaptiveInk.Skip,
						Failed:    adaptiveInk.Bad,
						Cancelled: adaptiveInk.Muted,
						Working:   AccentFor(jobPalette(j, false), a.rawTokens(c)),
						Live:      adaptiveInk.Fg.Alpha(0.32),
						Track:     adaptiveInk.Track,
						Still:     true,
					}
				})
				ui.Row().Children(func() {
					monoFn(func() string {
						_ = a.jobRev(d.item)
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revQueueDrag.Get()
						return a.jobCount(curJob())
					}, 11).Style(style.TextColor(adaptiveInk.Muted))
					ui.Spacer()
					metaTextFn(func() string {
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revQueueDrag.Get()
						j := curJob()
						note, _ := a.jobNote(j, isCompact())
						return note
					}, 11).Style(style.TextColor(func() style.Color {
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revQueueDrag.Get()
						j := curJob()
						_, col := a.jobNote(j, isCompact())
						return col
					}), style.Ellipsis("…"))
				})
			})
			ui.Show(func() bool { return !isCompact() }, func() {
				ui.Row().Style(style.Width(pillColumn), style.Align(style.Center)).Children(func() {
					ui.DynamicOn(func() store.Phase {
						_ = a.sig.revJobStatus.Get()
						_ = a.sig.revQueueDrag.Get()
						return curJob().Phase()
					}, func(_ store.Phase) {
						statusPill(curJob())
					})
				})
			})
			ui.Box().Style(
				style.Width(28), style.Height(28), style.Radius(radiusControl),
				style.Align(style.Center), style.Justify(style.Center),
			).Children(func() {
				ui.Icon(icMore).Style(style.FontSize(16), style.TextColor(adaptiveInk.Faint))
			})
		})
	})
}
