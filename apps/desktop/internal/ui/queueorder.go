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
	"amdl/internal/domain"
)

// queueRow is a job row's height in the queue. Up next places its rows by
// it, as the codec list does (orderfield.go), so a dragged job's place
// follows from the pointer's height.
const queueRow = 65

// queueSlide moves the rows of Up next as the codec list's do, but leaves
// their colors to change at once on hover, as the queue's other rows do.
var queueSlide = ui.Animate(&ui.Transition{Position: true, Animation: orderMotion})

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
	d.land = style.Transform{
		X: (at.X - b.X) - d.grabX,
		Y: (at.Y - b.Y) - d.grabY - float32(d.running+atIdx)*queueRow,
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
	rest := slices.DeleteFunc(slices.Clone(order), func(id string) bool { return id == item })
	at := int(math.Floor(float64((y - float32(running)*queueRow) / queueRow)))
	return slices.Insert(rest, max(0, min(at, len(rest))), item)
}

func (a *App) upNextJobs() (running []*store.Job, order []string, byID map[string]*store.Job) {
	s := a.Store
	for _, j := range s.Jobs {
		if j.Status == domain.JobRunning {
			running = append(running, j)
		}
	}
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
func (a *App) upNext(k *Ink, compact func() bool) {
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
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
		if d.item != "" {
			_, _, byID := a.upNextJobs()
			if byID[d.item] == nil {
				d.item = ""
			}
		}
	})
	ui.Column().Key("up-next").Children(func() {
		ui.Row().Style(style.Padding(14, 18, 6, 18), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.DynamicOn(func() [2]int {
				_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
				running, order, _ := a.upNextJobs()
				return [2]int{len(running), len(order)}
			}, func(counts [2]int) {
				nRun, nOrd := counts[0], counts[1]
				switch {
				case nRun > 0 && nOrd > 0:
					ui.Text(locales.QueueOrderActive()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(k.Muted))
					metaText(locales.QueueOrderRunningQueued(nRun, nOrd), 11).Style(style.TextColor(k.Faint))
				case nRun > 0:
					ui.Text(locales.QueueOrderDownloading()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(k.Muted))
					if nRun > 1 {
						mono(fmt.Sprint(nRun), 11).Style(style.TextColor(k.Faint))
					}
				default:
					ui.Text(locales.QueueOrderUpNext()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(k.Muted))
					if nOrd > 0 {
						mono(fmt.Sprint(nOrd), 11).Style(style.TextColor(k.Faint))
					}
				}
			})
		})

		boxH := ui.AnimateTo(func() float32 {
			_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
			running, order, _ := a.upNextJobs()
			return float32(len(running)+len(order)) * queueRow
		}, orderMotion)

		box := ui.Box().Key("up-next-rows").Ref(&d.rows).Style(
			style.Height(func() style.Length { return style.Px(boxH.Get()) }),
		)
		box.Children(func() {
			ui.For(func() []string {
				_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
				running, _, _ := a.upNextJobs()
				ids := make([]string, len(running))
				for i, j := range running {
					ids[i] = j.ID
				}
				return ids
			}, func(id string) string { return id }, func(id string) {
				a.jobRow(k, id, a.Store.Job(id), compact, func(row ui.Element) {
					row.Style(
						style.Position(style.Absolute),
						style.Top(func() style.Length {
							_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
							running, _, _ := a.upNextJobs()
							idx := slices.IndexFunc(running, func(j *store.Job) bool { return j.ID == id })
							if idx < 0 {
								idx = 0
							}
							return style.Px(float32(idx) * queueRow)
						}),
						style.Left(0), style.Right(0), style.Height(queueRow),
						queueSlide,
					)
				})
			})

			ui.For(func() []string {
				_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
				_, order, _ := a.upNextJobs()
				return order
			}, func(id string) string { return id }, func(id string) {
				a.jobRow(k, id, a.Store.Job(id), compact, func(row ui.Element) {
					a.queuedRow(k, row, id)
				})
			})

			ui.Show(func() bool {
				_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
				return a.qd.item != ""
			}, func() {
				ui.Box().Key("slot").Style(
					style.Position(style.Absolute),
					style.Top(func() style.Length {
						_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
						running, order, _ := a.upNextJobs()
						idx := slices.Index(order, a.qd.item)
						if idx < 0 {
							idx = 0
						}
						return style.Px(float32(len(running)+idx)*queueRow + 4)
					}),
					style.Left(10), style.Right(10), style.Height(queueRow-8),
					style.Radius(radiusControl), style.Background(k.AccentSoft),
					style.BorderWidth(1.5), style.BorderColor(k.Accent), style.BorderStyle(style.Dashed),
					queueSlide,
				).PassThrough(true)
			})
		})
	})
}

// queuedRow makes row, a queued job's row below running ones, a row that
// drags and moves with the keyboard.
func (a *App) queuedRow(k *Ink, row ui.Element, id string) {
	c := ui.Current()
	s, d := a.Store, &a.qd

	targetTop := func() float32 {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
		running, order, _ := a.upNextJobs()
		idx := slices.Index(order, id)
		if idx < 0 {
			idx = 0
		}
		return float32(len(running)+idx) * queueRow
	}

	// Animate all vertical row motion (sibling slides, keyboard/menu moves,
	// and drop/cancel landings) through one LivePose spring so layout
	// transitions and landing offsets never double up.
	animX := ui.NewAnimated(0, orderMotion)
	animY := ui.NewAnimated(0, orderMotion)
	prevTop := ui.Untrack(targetTop)
	var seenLandGen uint64
	type queueRowAnimState struct {
		top     float32
		landGen uint64
		dragged bool
	}
	ui.Watch(func() queueRowAnimState {
		top := targetTop()
		var gen uint64
		if d.landed == id {
			gen = d.landGen
		}
		return queueRowAnimState{top: top, landGen: gen, dragged: d.item == id}
	}, func(st, _ queueRowAnimState) {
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

	row.Style(
		style.Position(style.Absolute),
		style.Top(func() style.Length { return style.Px(targetTop()) }),
		style.Left(0), style.Right(0), style.Height(queueRow),
		style.Cursor(style.CursorGrab),
		style.ZIndex(func() int {
			_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
			if d.landed == id && !d.landAt.IsZero() && c.Now().Sub(d.landAt) < orderLanding {
				return 2
			}
			return 0
		}),
		ui.LiveOpacity(func() float32 {
			_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
			if d.item == id {
				return 0
			}
			return 1
		}),
		ui.LivePose(ui.AnimatedPose{X: animX, Y: animY}),
	).Drag(jobDrag(id)).Description(queueHint()).Value(func() string {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
		_, order, _ := a.upNextJobs()
		idx := slices.Index(order, id)
		if idx < 0 {
			return ""
		}
		return locales.QueueOrderPosition(idx+1, len(order))
	})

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
		if dragging {
			_, order, _ := a.upNextJobs()
			d.item, d.order, d.landed, d.dropped = id, slices.Clone(order), "", false
			d.dragRow = row
			rb := row.Bounds()
			d.dragW = rb.W
			if d.press != id {
				d.needGrab = true
				d.grabX, d.grabY = rb.W/2, queueRow/2
				if d.grabX <= 0 {
					d.grabX = queueRow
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
					Y: (d.lastAt.Y - b.Y) - d.grabY - float32(d.running+at)*queueRow,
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
			if d.item != "" {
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
		next := placeJob(d.order, d.item, py-d.grabY+queueRow/2, d.running)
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
			d.order = placeJob(d.order, id, py-d.grabY+queueRow/2, d.running)
			idx := slices.Index(d.order, id)
			if idx < 0 {
				idx = 0
			}
			d.land = style.Transform{X: px - d.grabX, Y: py - d.grabY - float32(d.running+idx)*queueRow}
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
func (a *App) queueDragGhost(k *Ink) {
	d := &a.qd
	d.ensureSignals()
	ui.Show(func() bool {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revLocal.Get()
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
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
				return style.Px(d.dragW)
			}),
			style.Height(queueRow),
			style.Padding(10, 18), style.Gap(14), style.Align(style.Center),
			style.Background(k.Raise), style.Radius(radiusControl),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: style.RGBA(0, 0, 0, 0.35)}),
			style.Opacity(0.85),
			style.ZIndex(50),
			ui.LivePose(func() style.Transform {
				p := d.dragAt.Get()
				return style.Transform{X: p.X - d.grabX, Y: p.Y - d.grabY}
			}),
		).Children(func() {
			a.rowCover(k, func() rowCoverState {
				_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
				j := curJob()
				return rowCoverState{url: j.ArtworkURL, pal: jobPalette(j, false), color: 0, dim: 0.2}
			})
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(func() string {
					_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
					return curJob().Name()
				}).Style(style.FontSize(13.5), style.FontWeight(600), style.Ellipsis("…"), style.SingleLine(true))
				a.rowSubFn(k, func() string {
					_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
					return a.jobSubtitle(curJob())
				}, func() string {
					_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
					return a.region(curJob().Storefront)
				})
			})
			ui.Column().Style(style.Width(220), style.Gap(6)).Children(func() {
				c := ui.Current()
				widgets.ShowAlbumBar("ghost-bar", func() widgets.AlbumBar {
					_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
					j := curJob()
					al, _ := a.jobAlbum(j)
					return widgets.AlbumBar{
						Album:     al,
						Completed: k.OK,
						Skipped:   k.Skip,
						Failed:    k.Bad,
						Cancelled: k.Muted,
						Working:   AccentFor(jobPalette(j, false), a.rawTokens(c)),
						Live:      k.Fg.Alpha(0.32),
						Track:     k.Track,
						Still:     true,
					}
				})
				ui.Row().Children(func() {
					monoFn(func() string {
						_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
						return a.jobCount(curJob())
					}, 11).Style(style.TextColor(k.Muted))
					ui.Spacer()
					metaTextFn(func() string {
						_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
						j := curJob()
						note, _ := rowNote(j, k, a.jobQualityText(j), isCompact())
						return note
					}, 11).Style(style.TextColor(func() style.Color {
						_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
						j := curJob()
						_, col := rowNote(j, k, a.jobQualityText(j), isCompact())
						return col
					}), style.Ellipsis("…"))
				})
			})
			ui.Show(func() bool { return !isCompact() }, func() {
				ui.Row().Style(style.Width(pillColumn), style.Align(style.Center)).Children(func() {
					ui.DynamicOn(func() store.Phase {
						_ = a.sig.revJobStatus.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revLocal.Get()
						return curJob().Phase()
					}, func(_ store.Phase) {
						statusPill(k, curJob())
					})
				})
			})
			ui.Box().Style(
				style.Width(28), style.Height(28), style.Radius(radiusControl),
				style.Align(style.Center), style.Justify(style.Center),
			).Children(func() {
				ui.Icon(icMore).Style(style.FontSize(16), style.TextColor(k.Faint))
			})
		})
	})
}
