package ui

import (
	"fmt"
	"strings"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
	"github.com/egoist/mygo/ui"
)

// heroJob is the job whose palette lights the queue: the one downloading
// now, else the one that finished last. The album page asks for it too,
// while it flies in over the queue, for the light it turns from.
func (a *App) heroJob() *store.Job {
	if j := a.Store.Now(); j != nil {
		return j
	}
	if f := a.Store.Finished(); len(f) > 0 {
		return f[0]
	}
	return nil
}

// backdrop lights the top of the main column with the palette of what the
// screen shows: the album page's, home's link or first result, the queue
// hero's. A screen without one eases the light out. While the album page
// comes in or goes out, the light turns with it, from the screen under it
// to the page's, over the whole column at once.
func (a *App) backdrop(c *ui.Context, k *Tokens) {
	b := a.screenBackdrop(c, k, a.Screen)
	if f := &a.fly; f.moving {
		under := a.Screen
		if under == ScreenAlbum {
			under = f.under
		}
		from := a.screenBackdrop(c, k, under)
		b = paletteBackdrop(k, a.screenPalette(c, ScreenAlbum), false)
		b.From, b.Mix = &from, f.light()
		if f.grow {
			// The page brings its own light (growSurface); the screen under
			// it keeps its own, as a mix, so that the light it keeps at rest
			// starts again where the flight ends rather than easing there.
			b, b.From, b.Mix = from, &from, 0
		}
	}
	b.Flat = a.FlatBackdrop
	b.Show(c)
}

// screenBackdrop is the light of what s shows. The queue's reaches past
// the discs' blur, as home's does: its bar lets the light fade into the
// list's ground (groundRise), which a band ending at the album page's
// height would cut across.
func (a *App) screenBackdrop(c *ui.Context, k *Tokens, s Screen) widgets.Backdrop {
	b := paletteBackdrop(k, a.screenPalette(c, s), s == ScreenHome)
	if s == ScreenQueue {
		b.Height = backdropReach
	}
	return b
}

// screenPalette is the palette of what s shows, if any.
func (a *App) screenPalette(c *ui.Context, s Screen) Palette {
	switch s {
	case ScreenAlbum:
		return a.pagePalette(c)
	case ScreenHome:
		return a.homePalette()
	case ScreenQueue:
		if j := a.heroJob(); j != nil {
			// A compact queue hero shows the still cover.
			return jobPalette(j, !a.heroCompact(c) && a.motionShown(c, j.MotionArtworkURL))
		}
	}
	return Palette{}
}

// backdropReach is the height past which the discs' blur has faded out.
const backdropReach = 560

// paletteBackdrop lights the top of the main column with pal, or eases the
// light out without one. Home's band reaches past the discs' blur, so the
// light fades out above the results instead of ending in a line; the
// album page's ends under its opaque list.
func paletteBackdrop(k *Tokens, pal Palette, home bool) widgets.Backdrop {
	strength, height := float32(0.55), float32(420)
	switch {
	case home && k.Dark:
		strength, height = 0.45, backdropReach
	case home:
		strength, height = 0.22, backdropReach
	case !k.Dark:
		strength = 0.28
	}
	b := widgets.Backdrop{Ground: k.Ground, Strength: strength, Height: height}
	if pal.OK {
		b.Light, b.Deep = backdropColors(k.Ground, pal.Bg, strength, ui.Hex("#05081f"), 0.65, min(strength*1.45, 1), k.Dark, true)
	}
	return b
}

// heroColors are the text colors over a hero lit by pal.
type heroColors struct {
	title, meta, label, accent ui.Color
	// ink is the album's deep color, for text on a title-colored button.
	ink ui.Color
}

func heroColorsFor(pal Palette, k *Tokens) heroColors {
	h := heroColors{title: k.Fg, meta: k.Muted, label: k.Accent, accent: AccentFor(pal, k), ink: k.Ink}
	if !pal.OK {
		return h
	}
	b := paletteBackdrop(k, pal, false)
	da := min(b.Strength*1.45, 1)
	lightBg := b.Ground.Mix(b.Light, b.Strength)
	deepBg := b.Ground.Mix(b.Deep, da)
	bothBg := lightBg.Mix(b.Deep, da)
	samples := [4]ui.Color{b.Ground, lightBg, deepBg, bothBg}
	h.title = ReadableOn(pal.Text1, k, samples[:]...)
	// Stat labels and units render hc.meta at 0.8 alpha over the backdrop.
	h.meta = readableWithAlpha(pal.Text2, 0.8, k, samples[:]...)
	h.label = ReadableOn(pal.Text3, k, samples[:]...)
	inkOK := func(ink ui.Color) bool {
		if Contrast(ink, h.title) < 4.5 {
			return false
		}
		// artButton drops to 0.92 opacity on hover, blending with the backdrop.
		for _, bg := range samples {
			if Contrast(bg.Mix(ink, 0.92), bg.Mix(h.title, 0.92)) < 4.5 {
				return false
			}
		}
		return true
	}
	if deep := pal.Bg.Mix(ui.Hex("#05081f"), 0.6); inkOK(deep) {
		h.ink = deep
	} else if !inkOK(h.ink) {
		h.ink = ReadableOn(h.ink, k, h.title)
	}
	return h
}

// heroPart names one of a hero's colors as it eases (heroColors.eased).
type heroPart int

// eased eases h from the colors a hero showed before, as the backdrop eases
// its light: the text follows a new palette, or the theme's colors without
// one, rather than switching at once. The queue's hero and the album page's
// head share them, as they share the album they open on.
func (h heroColors) eased(c *ui.Context) heroColors {
	r := c.Root()
	for i, col := range []*ui.Color{&h.title, &h.meta, &h.label, &h.accent, &h.ink} {
		*col = r.AnimateColor(heroPart(i), *col, ui.Smooth)
	}
	return h
}

// jobQuality labels what a job's tracks are downloaded as, from the first
// track that has picked a codec.
func jobQuality(j *store.Job) string {
	for _, it := range j.Items {
		if specKnown(it) {
			return format.Quality(it.Codec, it.BitDepth, it.SampleRate, it.Bitrate)
		}
	}
	return ""
}

// isHiRes gives a quality the gold tag: the design gilds every 24-bit ALAC,
// 24/48 included.
func isHiRes(q string) bool { return strings.HasPrefix(q, "ALAC 24/") }

// The window heights, in DIPs, below which the queue's top gives up room
// so the list under it keeps three rows of jobs (65 DIPs each): under
// heroShort the full hero, whose list starts 476 DIPs down, takes its
// compact form, as in a narrow window; under wallShort the recent covers,
// with which the compact hero's list starts 417 down, go too.
const (
	heroShort = 476 + 3*65
	wallShort = 417 + 3*65
)

// heroCompact reports whether the queue's hero takes its compact form: in
// a narrow window or a short one.
func (a *App) heroCompact(c *ui.Context) bool {
	_, h := c.Size()
	return a.compact || h < heroShort
}

// queueSnap holds the last rendered content of a queue filter tab so switching
// tabs can crossfade from a live PassThrough underlay without MyGo's exit ghost
// stripping ui.List scroll state.
type queueSnap struct {
	tab     store.Tab
	state   string
	rows    []store.QueueRow
	more    bool
	adds    []domain.PendingAdd
	running []*store.Job
	queued  []*store.Job
	err     string
	latest  bool
}

// queueForm holds the Queue screen's per-tab list states and crossfade state.
type queueForm struct {
	lists     map[store.Tab]*ui.ListState
	lastState string
	fadeInAt  time.Time
	shown     *queueSnap
	leave     *queueSnap
	leaveAt   time.Time
}

func (a *App) queueListState(tab store.Tab) *ui.ListState {
	if a.qf.lists == nil {
		a.qf.lists = map[store.Tab]*ui.ListState{}
	}
	ls := a.qf.lists[tab]
	if ls == nil {
		ls = &ui.ListState{}
		a.qf.lists[tab] = ls
	}
	return ls
}

func queueScrollKey(tab store.Tab) string { return fmt.Sprintf("queue-%d", tab) }

func (a *App) beginQueueCrossfade(c *ui.Context) {
	q := &a.qf
	if !a.PageMotion || c.Preferences().ReduceMotion || q.shown == nil || q.shown.state == "reading" {
		q.leave = nil
		return
	}
	snap := *q.shown
	q.leave = &snap
	q.leaveAt = c.Now()
}

func (a *App) queueTabSnapshot(tab store.Tab, hasLatest bool) queueSnap {
	s := a.Store
	// All and Active lead with Up next, in the order the jobs run; the rows
	// below follow, newest activity first.
	var running, queued []*store.Job
	if tab == store.TabAll || tab == store.TabActive {
		for _, j := range s.Jobs {
			if j.Status == domain.JobRunning {
				running = append(running, j)
			}
		}
		queued = s.Queued()
	}
	rows, more := s.QueueRows(tab)
	l := s.Queue.List(tab)
	var adds []domain.PendingAdd
	if tab == store.TabFailed {
		adds = s.Queue.Adds
	}
	upNext := len(running)+len(queued) > 0
	state := "list"
	switch {
	case upNext || len(rows) > 0 || len(adds) > 0:
	case tab != store.TabActive && l.Status == store.SearchFailed:
		state = "failed"
	case tab != store.TabActive && l.Status != store.SearchReady:
		// The first read is out; what it brings takes the room.
		state = "reading"
	default:
		state = "empty"
	}
	return queueSnap{
		tab:     tab,
		state:   state,
		rows:    rows,
		more:    more,
		adds:    adds,
		running: running,
		queued:  queued,
		err:     l.Err,
		latest:  hasLatest,
	}
}

// queueScreen is the main screen: the album downloading now, or else the
// one that finished last, the covers of those before it, then the queue:
// what runs and waits, then amdl's records and the stations' runs, one row
// each, newest activity first.
func (a *App) queueScreen(c *ui.Context, k *Tokens, compact bool) {
	s := a.Store
	if s.Conn.Phase == client.Offline {
		a.offlineBanner(c, k)
	}
	tab := store.Tab(a.Tab)
	if s.Loaded {
		s.OpenQueue(tab)
		if a.tabShown != a.Tab {
			a.beginQueueCrossfade(c)
			a.tabShown = a.Tab
			s.ShowQueueTab(tab)
		}
	}
	// Loaded waits for the queue's counts and lists as for the feed, so
	// neither pops in after the first frame.
	if !s.Loaded {
		if s.Conn.Phase != client.Offline {
			a.loadingState(c, k)
		}
		return
	}
	finished := s.Finished()
	var latest *store.Job
	if j := s.Now(); j != nil {
		a.hero(c, k, j, a.heroCompact(c))
	} else if len(finished) > 0 {
		latest = finished[0]
		a.latestHero(c, k, latest, a.heroCompact(c))
	}
	if _, h := c.Size(); h >= wallShort {
		a.recentWall(c, k, finished, latest, compact)
	}
	activeCount := s.QueueCount(store.TabActive)
	doneCount := s.QueueCount(store.TabDone)
	failedCount := s.QueueCount(store.TabFailed)
	tabs := []string{
		locales.QueueTabAll(),
		locales.QueueTabActive(fmt.Sprint(activeCount)),
		locales.QueueTabDone(fmt.Sprint(doneCount)),
		locales.QueueTabFailed(fmt.Sprint(failedCount)),
	}
	// Each count keeps the room of two digits, so a count going from 9 to 10
	// moves no tab.
	roomCount := func(n int) string {
		if n >= 100 {
			return fmt.Sprint(n)
		}
		return "00"
	}
	room := []string{
		locales.QueueTabAll(),
		locales.QueueTabActive(roomCount(activeCount)),
		locales.QueueTabDone(roomCount(doneCount)),
		locales.QueueTabFailed(roomCount(failedCount)),
	}
	// The bar's ground rises from clear at its top to the list's at its
	// bottom, so the light over the hero ends in the bar rather than at
	// its edge.
	top := ui.Row(c).Padding(14, 18, 10, 18).Gap(12).AlignItems(ui.Center).LinearGradient(groundRise(k))
	// The list's top, which the album page's lower panel flies from.
	a.flyEdge(top)
	var snap queueSnap
	top.Children(func() {
		display(c, locales.NavQueue(), 22).SingleLine()
		var tabColors map[int]ui.Color
		if s.QueueCount(store.TabFailed) > 0 {
			tabColors = map[int]ui.Color{int(store.TabFailed): k.Bad}
		}
		prev := a.Tab
		segmentedRoom(c, k, "tabs", &a.Tab, tabs, room, tabColors)
		if a.Tab != prev {
			a.beginQueueCrossfade(c)
			a.tabShown = a.Tab
			tab = store.Tab(a.Tab)
			s.ShowQueueTab(tab)
		}
		snap = a.queueTabSnapshot(tab, latest != nil)
		upNext := len(snap.running)+len(snap.queued) > 0
		ui.Spacer(c)
		// As tall as a button whatever it holds, so Done's Download missing
		// moves nothing.
		ui.Row(c).Height(30).Gap(10).AlignItems(ui.Center).MinWidth(0).Shrink(1).Children(func() {
			switch {
			case tab == store.TabDone:
				a.missingBar(c, k)
			case !compact && !upNext && len(snap.rows) > 0:
				ui.Text(c, locales.QueueNewestFirst()).FontSize(12).TextColor(k.Muted)
			}
			a.clearMenuButton(c, k, compact)
		})
	})
	qf := &a.qf
	if qf.lastState == "reading" && snap.state != "reading" {
		qf.fadeInAt = c.Now()
	}
	qf.lastState = snap.state
	if snap.state != "reading" {
		cur := snap
		qf.shown = &cur
	} else {
		qf.shown = nil
		qf.leave = nil
	}

	var leaving bool
	var inAlpha, outAlpha float32
	if snap.state != "reading" && qf.leave != nil && qf.leave.tab != tab {
		leaving, inAlpha, outAlpha = a.crossfadeAlphas(c, qf.leaveAt)
		if !leaving {
			qf.leave = nil
		}
	} else if !a.PageMotion || c.Preferences().ReduceMotion {
		qf.leave = nil
	}

	ui.Box(c.Key("queue-stage")).Grow(1).MinHeight(0).Children(func() {
		if leaving {
			lv := qf.leave
			ui.Column(c.Key(fmt.Sprintf("queue-leave-%d-%s", lv.tab, lv.state))).
				Absolute().Top(0).Left(0).Right(0).Bottom(0).PassThrough().Opacity(outAlpha).Children(func() {
				a.queueSnapContent(c, k, *lv, compact, true)
			})
		}
		shown := ui.Column(c.Key(fmt.Sprintf("queue-%d-%s", tab, snap.state))).
			Absolute().Top(0).Left(0).Right(0).Bottom(0)
		switch {
		case leaving:
			shown.Opacity(inAlpha)
		case a.PageMotion:
			t := ui.ElementTransition{Animation: &groupFade, Colors: true}
			if !qf.fadeInAt.IsZero() && c.Now().Equal(qf.fadeInAt) {
				t.Enter = &fadeOut
			}
			shown.Transition(t)
		}
		shown.Children(func() {
			a.queueSnapContent(c, k, snap, compact, false)
		})
	})
}

func (a *App) queueSnapContent(c *ui.Context, k *Tokens, snap queueSnap, compact, leaving bool) {
	switch snap.state {
	case "failed":
		queueFailed(c, k, snap.err, func() { a.Store.RetryQueue(snap.tab) })
	case "empty":
		a.emptyQueue(c, k, snap.latest)
	case "list":
		a.queueList(c, k, snap.tab, snap.rows, snap.more, snap.adds, snap.running, snap.queued, compact, leaving)
	}
}

// queueList is the queue's list of filter tab: Up next, the failed adds,
// then rows, one each, newest activity first, page after page.
func (a *App) queueList(c *ui.Context, k *Tokens, tab store.Tab, rows []store.QueueRow, more bool, adds []domain.PendingAdd, running, queued []*store.Job, compact, leaving bool) {
	s := a.Store
	l := s.Queue.List(tab)
	upNext := len(running)+len(queued) > 0
	// The list's items: Up next as one, the failed adds as one, the
	// heading of the rest, then the rest one by one, and the row that says
	// a next page failed.
	type part int
	const (
		partUpNext part = iota
		partAdds
		partEarlier
		partRow
		partMore
	)
	var parts []part
	if upNext {
		parts = append(parts, partUpNext)
	}
	if len(adds) > 0 {
		parts = append(parts, partAdds)
	}
	if upNext && len(rows) > 0 {
		parts = append(parts, partEarlier)
	}
	head := len(parts)
	failedMore := more && l.More == store.PageFailed
	n := head + len(rows)
	if failedMore {
		n++
	}
	// The list fades under the bar above it (fadeEdges), over the ground,
	// not the backdrop behind the page.
	var list ui.Element
	key := queueScrollKey(tab)
	ui.Box(c.Key("queue-area-" + key)).Grow(1).MinHeight(0).Background(k.Ground).Children(func() {
		st := a.scrollState(c, key)
		ls := a.queueListState(tab)
		ls.Key = func(i int) any {
			switch {
			case i >= head+len(rows):
				return "more"
			case i >= head:
				r := rows[i-head]
				if r.Record != nil {
					return r.Record.Ref
				}
				return r.Run.ID
			case parts[i] == partUpNext:
				return "up-next"
			case parts[i] == partAdds:
				return "adds"
			}
			return "earlier"
		}
		list = ui.List(c.Key(key), ls, n, func(i int) {
			switch {
			case i >= head+len(rows):
				ui.Row(c.Key("more")).Height(44).Gap(10).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
					ui.Text(c, locales.SearchCouldNotLoadMore()).FontSize(12).TextColor(k.Bad)
					if button(c, k, buttonGhost, locales.ActionTryAgain(), nil).Clicked() {
						s.MoreQueue(tab)
					}
				})
			case i >= head:
				a.queueRow(c, k, rows[i-head], compact)
			case parts[i] == partUpNext:
				a.upNext(c, k, running, queued, compact)
			case parts[i] == partAdds:
				a.failedAdds(c, k, adds)
			default:
				ui.Row(c).Padding(18, 18, 6, 18).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, locales.QueueEarlier()).FontSize(12).FontWeight(650).TextColor(k.Muted)
					ui.Spacer(c)
					if !compact {
						ui.Text(c, locales.QueueNewestFirst()).FontSize(12).TextColor(k.Faint)
					}
				})
			}
		}).Absolute().Top(0).Left(0).Right(0).Bottom(0).TrackScroll(st)
		a.fadeEdges(list, st)
		if !leaving {
			a.noteView(list)
			// The next page is read as the end of the list comes near.
			if more && l.More == store.PageIdle && st.MaxY-st.Y < loadAhead {
				s.MoreQueue(tab)
			}
		}
	})
	if !leaving {
		a.settleQueueDrag(c, list)
	}
}

// groundRise is the ground going from clear at the top to opaque at the
// bottom, an inward ramp where a lit band meets an opaque list.
func groundRise(k *Tokens) ui.LinearGradient {
	stops := make([]ui.GradientStop, 0, 9)
	for i := range 9 {
		t := float32(i) / 8
		// Smoothstep, so that neither end shows a crease.
		stops = append(stops, ui.GradientStop{Color: k.Ground.Alpha(t * t * (3 - 2*t)), At: t})
	}
	return ui.LinearGradient{Angle: 180, Stops: stops}
}

// jobRow is one job of the queue: cover, names, stage bar with counts,
// status pill, and a menu.
func (a *App) jobRow(c *ui.Context, k *Tokens, j *store.Job, compact bool, place func(row ui.Element)) {
	s := a.Store
	pal := jobPalette(j, false)
	accent := AccentFor(pal, k)
	running := j.Status == domain.JobRunning
	if j.Status == domain.JobCompleted {
		// The feed lists jobs without their tracks, which the quality is
		// read from.
		s.WantTracks(j)
	}
	row := ui.Row(c.Key(a.rowKey(j.ID))).Padding(10, 18).Gap(14).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(k.Line).Focusable().Label(j.Name())
	var hoverInset float32
	if running {
		row.InsetShadow(3, 0, 0, 0, accent)
		hoverInset = 3
	}
	paintRowHover(row, k.Track.Alpha(0.5), hoverInset)
	if place != nil {
		place(row)
	}
	if row.Clicked() {
		a.openingFrom("row:" + j.ID)
		a.OpenJob(j.ID)
	}
	menu := func(m *ui.Menu) { a.jobMenu(m, j) }
	row.ContextMenu(menu)
	row.Children(func() {
		color, dim := float32(0), float32(0.2)
		switch j.Status {
		case domain.JobRunning:
			color = 0.3 + 0.7*float32(j.Progress)
		case domain.JobCompleted:
			color = 1
		case domain.JobFailed, domain.JobCancelled:
			dim = 0.3
		}
		cover := a.rowCover(c, k, j.ArtworkURL, pal, color, dim)
		if a.fly.from != "" {
			a.flySourceCover(cover, "row:"+j.ID, radiusInner, color, dim, 0)
		}
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, j.Name()).FontSize(13.5).FontWeight(600).Ellipsis("…").SingleLine()
			a.rowSub(c, k, a.jobSubtitle(j), a.region(j.Storefront))
		})
		ui.Column(c).Width(220).Gap(6).Children(func() {
			al, resolving := a.jobAlbum(j)
			widgets.AlbumBar{Album: al, Completed: k.OK, Skipped: k.Skip, Failed: k.Bad, Cancelled: k.Muted, Working: accent,
				Live: k.Fg.Alpha(0.32), Track: k.Track, Resolving: resolving && running, Still: a.scrolling(c)}.Show(c, "bar")
			ui.Row(c).Children(func() {
				mono(c, a.jobCount(j), 11).TextColor(k.Muted)
				ui.Spacer(c)
				note, col := rowNote(j, k, a.jobQualityText(j), compact)
				metaText(c, note, 11).TextColor(col).Ellipsis("…")
			})
		})
		if !compact {
			// The column keeps its width whatever the state; the pill in it
			// is as wide as its words.
			ui.Row(c).Width(pillColumn).AlignItems(ui.Center).Children(func() { statusPill(c, k, j) })
		}
		// PopoverMenu would open only for the secondary button.
		more := ui.ButtonBase(c.Key("more")).Size(28, 28).Radius(radiusControl).Center().Label(a.moreActionsLabel())
		col := k.Faint
		if more.Hovered() {
			more.Background(k.Track)
			col = k.Fg
		}
		more.PopoverMenuButton(menu)
		more.Cursor(ui.CursorPointer).Children(func() { ui.Icon(c, icMore).FontSize(16).TextColor(col) })
	})
}

func rowSubtitle(j *store.Job) string {
	parts := []string{j.By()}
	if j.By() != j.Type {
		parts = append(parts, locales.MediaKind(j.Kind()))
	}
	if j.Status == domain.JobCompleted && j.FinishedAt != nil {
		parts = append(parts, locales.QueueFinishedAt(format.Clock(*j.FinishedAt)))
	}
	return strings.Join(parts, " · ")
}

func rowCount(j *store.Job) string {
	if j.TotalItems == 0 {
		return "—"
	}
	s := fmt.Sprintf("%d/%d", j.Done(), j.TotalItems)
	if j.Status == domain.JobRunning {
		s += fmt.Sprintf(" · %d%%", j.Percent())
	}
	return s
}

// rowNote is what the row says of j under its bar: why it failed, or its
// quality. A queued job's wait is said by its pill, or here in a compact
// row, which has none.
func rowNote(j *store.Job, k *Tokens, quality string, compact bool) (string, ui.Color) {
	switch j.Status {
	case domain.JobQueued:
		if !compact {
			return "", k.Muted
		}
		return locales.QueueWaitingForWorker(), k.Muted
	case domain.JobFailed:
		e := j.Error
		if e == "" {
			e = locales.QueueFailedCount(j.FailedItems)
		}
		return e, k.Bad
	case domain.JobCancelled:
		return locales.QueueCancelledLower(), k.Muted
	}
	return quality, k.Muted
}

func statusPill(c *ui.Context, k *Tokens, j *store.Job) {
	switch j.Phase() {
	case store.PhaseQueued:
		pill(c, k, pillWait, icClock, locales.QueueStatusQueued())
	case store.PhaseResolving:
		pill(c, k, pillRun, icSearch, locales.QueueStatusResolving())
	case store.PhaseDownloading:
		pill(c, k, pillRun, icDown, locales.QueueStatusDownloading())
	case store.PhaseDecrypting:
		pill(c, k, pillRun, icLock, locales.QueueStatusDecrypting())
	case store.PhaseFinishing:
		pill(c, k, pillRun, icNote, locales.QueueStatusTagging())
	case store.PhaseDone:
		pill(c, k, pillOK, icCheck, locales.QueueStatusDone())
	case store.PhaseFailed:
		pill(c, k, pillBad, icCross, locales.QueueStatusFailed())
	case store.PhaseCancelled:
		pill(c, k, pillWait, icCross, locales.QueueStatusCancelled())
	}
}

// jobMenu is what can be done with j in its state: a record's run takes
// its record's menu, a station's run its own.
func (a *App) jobMenu(m *ui.Menu, j *store.Job) { a.rowMenu(m, a.rowRecord(j), j) }

// revealDir is the folder of j's tracks on this computer, or "" when they
// are on another machine or nowhere yet.
func (a *App) revealDir(j *store.Job) string {
	if a.Settings.Mode != mode.Standalone {
		return ""
	}
	return savedDir(j)
}

// askDelete opens the dialog that deletes j.
func (a *App) askDelete(j *store.Job) { a.deleting, a.deleteOpen = j, true }

// askDeleteRun deletes what a run's page shows: a run of a record is that
// record's row in the queue, so it removes the record with its runs, as the
// row's Remove from amdl does; a run of no record goes alone.
func (a *App) askDeleteRun(j *store.Job) {
	if j.ResourceID == "" {
		a.askDelete(j)
		return
	}
	a.removing = &store.Record{Ref: domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}, Name: j.Name()}
	a.removeOpen = true
}

// deleteDialog confirms a job's delete, which keeps its files.
func (a *App) deleteDialog(c *ui.Context, k *Tokens) {
	j := a.deleting
	if j == nil {
		return
	}
	ui.DialogBase(c.Key("delete"), &a.deleteOpen, func(back, panel ui.Element) {
		back.Background(ui.RGBA(0, 0, 0, 0.45))
		panel.Width(440).Padding(padCard).Gap(12).Radius(radiusCard).Background(k.Raise).Border(1, k.Line2).Shadow(0, 18, 48, 0, ui.RGBA(0, 0, 0, 0.4))
		ui.Text(c, locales.QueueDeleteTitle(clip(j.Name(), 48))).FontSize(15).FontWeight(650).MaxLines(2).Ellipsis("…")
		ui.Text(c, locales.QueueDeleteBody()).FontSize(12.5).TextColor(k.Muted).LineHeight(1.5)
		ui.Row(c).Gap(8).Justify(ui.End).Padding(6, 0, 0, 0).Children(func() {
			if button(c, k, buttonPlain, locales.ActionCancel(), nil).Clicked() {
				a.deleteOpen = false
			}
			ok := button(c, k, buttonPrimary, locales.ActionDelete(), nil)
			ok.Background(k.Bad)
			if ok.Clicked() {
				a.Store.Delete(j.ID)
				a.deleteOpen = false
			}
		})
	})
	if !a.deleteOpen {
		a.deleting = nil
	}
}

// cancelWord is what stopping a run is called: Pause for a record's run,
// which pauses the record, Cancel for a station's.
func cancelWord(j *store.Job) string {
	if j.ResourceID != "" {
		return locales.ActionPause()
	}
	return locales.ActionCancel()
}

// retryWord is what starting a stopped run again is called: Resume for a
// record's cancelled run, which its pause cancelled, else Retry.
func retryWord(j *store.Job) string {
	if j.ResourceID != "" && j.Status == domain.JobCancelled {
		return locales.ActionResume()
	}
	return locales.ActionRetry()
}
