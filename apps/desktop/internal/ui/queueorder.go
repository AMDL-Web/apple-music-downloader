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
	rows         ui.Element
	running      int
	landed       string
	land         style.Transform
	landAt       time.Time
	landGen      uint64
	lastAt       ui.Point
	dropped      bool
	cancelLand   func()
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
func (a *App) upNext(k *Tokens, compact func() bool) {
	d := &a.qd
	ui.OnCleanup(func() {
		if d.cancelLand != nil {
			d.cancelLand()
			d.cancelLand = nil
		}
	})
	ui.Effect(func() {
		_ = a.sig.rev.Get()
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
				_ = a.sig.rev.Get()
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
			_ = a.sig.rev.Get()
			running, order, _ := a.upNextJobs()
			return float32(len(running)+len(order)) * queueRow
		}, orderMotion)

		box := ui.Box().Key("up-next-rows").Ref(&d.rows).Style(
			style.Height(func() style.Length { return style.Px(boxH.Get()) }),
		)
		box.Children(func() {
			ui.For(func() []string {
				_ = a.sig.rev.Get()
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
							_ = a.sig.rev.Get()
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
				_ = a.sig.rev.Get()
				_, order, _ := a.upNextJobs()
				return order
			}, func(id string) string { return id }, func(id string) {
				a.jobRow(k, id, a.Store.Job(id), compact, func(row ui.Element) {
					a.queuedRow(k, row, id)
				})
			})

			ui.Show(func() bool {
				_ = a.sig.rev.Get()
				return a.qd.item != ""
			}, func() {
				ui.Box().Key("slot").Style(
					style.Position(style.Absolute),
					style.Top(func() style.Length {
						_ = a.sig.rev.Get()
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
func (a *App) queuedRow(k *Tokens, row ui.Element, id string) {
	c := ui.Current()
	s, d := a.Store, &a.qd

	landX := ui.NewAnimated(0, orderMotion)
	landY := ui.NewAnimated(0, orderMotion)
	var seenLandGen uint64
	ui.Watch(func() uint64 {
		_ = a.sig.rev.Get()
		if d.landed == id {
			return d.landGen
		}
		return 0
	}, func(gen, _ uint64) {
		if gen != 0 && gen != seenLandGen {
			seenLandGen = gen
			landX.Jump(d.land.X)
			landY.Jump(d.land.Y)
			landX.Set(0)
			landY.Set(0)
		}
	})

	row.Style(
		style.Position(style.Absolute),
		style.Top(func() style.Length {
			_ = a.sig.rev.Get()
			running, order, _ := a.upNextJobs()
			idx := slices.Index(order, id)
			if idx < 0 {
				idx = 0
			}
			return style.Px(float32(len(running)+idx) * queueRow)
		}),
		style.Left(0), style.Right(0), style.Height(queueRow),
		style.Cursor(style.CursorGrab),
		style.ZIndex(func() int {
			_ = a.sig.rev.Get()
			if d.landed == id && !d.landAt.IsZero() && c.Now().Sub(d.landAt) < orderLanding {
				return 2
			}
			return 0
		}),
		style.Dynamic(func() style.Attr {
			_ = a.sig.rev.Get()
			if d.item == id {
				return style.Of(
					style.Background(k.Raise), style.Radius(radiusControl),
					style.BorderWidth(1), style.BorderColor(k.Line2),
					style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: style.RGBA(0, 0, 0, 0.35)}),
				)
			}
			return style.Attr{}
		}),
		ui.LiveOpacity(func() float32 {
			_ = a.sig.rev.Get()
			if d.item == id {
				return 0
			}
			return 1
		}),
		ui.LivePose(ui.AnimatedPose{X: landX, Y: landY}),
		queueSlide,
	).Drag(jobDrag(id)).Description(queueHint()).Value(func() string {
		_ = a.sig.rev.Get()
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
		case ui.PointerRelease, ui.PointerCancel:
			if d.press == id && d.item == "" {
				d.press = ""
			}
		}
	})

	row.OnDragging(func(dragging bool) {
		if dragging {
			_, order, _ := a.upNextJobs()
			d.item, d.order, d.landed, d.dropped = id, slices.Clone(order), "", false
			if d.press != id {
				d.grabX, d.grabY = queueRow, queueRow/2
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
				gen := d.landGen
				d.landed, d.landAt = d.item, c.Now()
				if d.cancelLand != nil {
					d.cancelLand()
				}
				d.cancelLand = c.After(orderLanding, func() {
					if d.landGen == gen {
						d.landed = ""
						a.Sync()
					}
				})
			}
			d.item = ""
			a.Sync()
		}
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
	list.OnDragMove(func(v jobDrag, at ui.Point) {
		if d.item == "" || string(v) != d.item || !d.rows.Valid() {
			return
		}
		d.lastAt = at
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
		d.lastAt = at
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
			gen := d.landGen
			d.landed, d.landAt = id, c.Now()
			if d.cancelLand != nil {
				d.cancelLand()
			}
			d.cancelLand = c.After(orderLanding, func() {
				if d.landGen == gen {
					d.landed = ""
					a.Sync()
				}
			})
		}
		idx := slices.Index(d.order, id)
		d.dropped = true
		d.item = ""
		if idx >= 0 {
			a.Store.MoveJob(id, idx)
		}
		a.Sync()
	})
}
