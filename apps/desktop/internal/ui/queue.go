package ui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// monoFn is mono for reactive text closures.
func monoFn(fn func() string, size float32) ui.Element {
	return ui.Text(fn).Style(monoStyle(size))
}

// metaTextFn is metaText for reactive text closures.
func metaTextFn(fn func() string, size float32) ui.Element {
	if isCJK() {
		return ui.Text(fn).Style(metaCJKStyle(size))
	}
	return monoFn(fn, size)
}

// displayFn is display for reactive text closures.
func displayFn(fn func() string, size float32) ui.Element {
	if isCJK() {
		return ui.Text(fn).Style(style.FontSize(size), style.FontWeight(700), style.LineHeight(1.12))
	}
	return ui.Text(fn).Style(style.FontSize(size), style.FontWeight(800), style.LetterSpacing(-0.02*size), style.LineHeight(1.05))
}

const nowHandoffGrace = 150 * time.Millisecond

// effectiveNowJob returns the currently running job, or briefly holds the
// just-finished running job while a queued job is waiting to be claimed by a
// backend worker so hero, backdrop, recentWall and sidebar nowSlot transition
// directly to the next download without a 1-frame latestHero flash.
func (a *App) effectiveNowJob() *store.Job {
	if j := a.Store.Now(); j != nil {
		return j
	}
	if a.PageMotion && a.nowHandoff != nil && len(a.Store.Queued()) > 0 {
		if c := a.uiCtx(); c != nil && c.Now().Before(a.nowHandoffUntil) {
			return a.nowHandoff
		}
	}
	return nil
}

// bindNowHandoff keeps nowHandoff alive for up to nowHandoffGrace when the
// running job finishes while queued jobs wait to be picked up.
func (a *App) bindNowHandoff(c *ui.Context) {
	var lastNow *store.Job
	var cancel func()
	clearHandoff := func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
		if a.nowHandoff != nil {
			a.nowHandoff = nil
			a.nowHandoffUntil = time.Time{}
			bumpSignal(a.sig.revNowHandoff)
		}
	}
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
			cancel = nil
		}
		a.nowHandoff = nil
		a.nowHandoffUntil = time.Time{}
	})
	type nowState struct {
		nowID   string
		queuedN int
	}
	readState := func() nowState {
		_ = a.sig.revJobStatus.Get()
		id := ""
		if j := a.Store.Now(); j != nil {
			id = j.ID
		}
		return nowState{nowID: id, queuedN: len(a.Store.Queued())}
	}
	if j := a.Store.Now(); j != nil {
		lastNow = j
	}
	ui.Watch(readState, func(st, _ nowState) {
		if st.nowID != "" {
			lastNow = a.Store.Now()
			clearHandoff()
			return
		}
		if st.queuedN == 0 || lastNow == nil || !a.PageMotion || c.Preferences().ReduceMotion {
			lastNow = nil
			clearHandoff()
			return
		}
		if a.nowHandoff == nil {
			a.nowHandoff = lastNow
			dur := a.tune.scaleDuration(nowHandoffGrace)
			a.nowHandoffUntil = c.Now().Add(dur)
			bumpSignal(a.sig.revNowHandoff)
			if cancel != nil {
				cancel()
			}
			cancel = c.After(dur, func() {
				cancel = nil
				if a.Store.Now() == nil && a.nowHandoff != nil {
					a.nowHandoff = nil
					a.nowHandoffUntil = time.Time{}
					bumpSignal(a.sig.revNowHandoff)
				}
			})
		}
	})
}

// heroJob is the job whose palette lights the queue: the one downloading
// now, else the one that finished last. The album page asks for it too,
// while it flies in over the queue, for the light it turns from.
func (a *App) heroJob() *store.Job {
	if j := a.effectiveNowJob(); j != nil {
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
func (a *App) backdrop() {
	c := ui.Current()
	widgets.ShowBackdrop(func() widgets.Backdrop {
		sc := a.sig.screen.Get()
		_ = a.sig.fly.Get()
		switch sc {
		case ScreenHome:
			_ = a.sig.revOmni.Get()
			_ = a.sig.revSearch.Get()
			_ = a.sig.revArtist.Get()
		case ScreenQueue:
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revNowHandoff.Get()
		case ScreenAlbum:
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revNowHandoff.Get()
			_ = a.sig.revAlbum.Get()
		}
		rk := a.rawTokens(c)
		b := a.screenBackdrop(rk, sc)
		if f := &a.fly; f.moving {
			under := a.Screen
			if under == ScreenAlbum {
				under = f.under
			}
			from := a.screenBackdrop(rk, under)
			b = paletteBackdrop(rk, a.screenPalette(ScreenAlbum), false)
			b.From, b.Mix = &from, f.light()
			if f.grow {
				// The page brings its own light (growSurface); the screen under
				// it keeps its own, as a mix, so that the light it keeps at rest
				// starts again where the flight ends rather than easing there.
				b, b.From, b.Mix = from, &from, 0
			}
		}
		b.Flat = a.FlatBackdrop
		return b
	})
}

// screenBackdrop is the light of what s shows. The queue's reaches past
// the discs' blur, as home's does: its bar lets the light fade into the
// list's ground (groundRise), which a band ending at the album page's
// height would cut across.
func (a *App) screenBackdrop(k *Tokens, s Screen) widgets.Backdrop {
	b := paletteBackdrop(k, a.screenPalette(s), s == ScreenHome)
	if s == ScreenQueue {
		b.Height = backdropReach
	}
	return b
}

// screenPalette is the palette of what s shows, if any.
func (a *App) screenPalette(s Screen) Palette {
	switch s {
	case ScreenAlbum:
		return a.pagePalette()
	case ScreenHome:
		return a.homePalette()
	case ScreenQueue:
		if j := a.heroJob(); j != nil {
			// A compact queue hero shows the still cover.
			return jobPalette(j, !a.heroCompact() && a.motionShown(j.MotionArtworkURL))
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
		b.Light, b.Deep = backdropColors(k.Ground, pal.Bg, strength, style.Hex("#05081f"), 0.65, min(strength*1.45, 1), k.Dark, true)
	}
	return b
}

// heroColors are the text colors over a hero lit by pal.
type heroColors struct {
	title, meta, label, accent style.Color
	// ink is the album's deep color, for text on a title-colored button.
	ink style.Color
}

// heroColorsLive holds smoothly animated hero text colors created once per
// mounted hero or album head component.
type heroColorsLive struct {
	title, meta, label, accent, ink *ui.AnimatedColor
}

func (a *App) newHeroColorsLive(c *ui.Context, read func() heroColors) heroColorsLive {
	type keyedHeroColors struct {
		dark bool
		hc   heroColors
	}
	initHC := ui.Untrack(read)
	live := heroColorsLive{
		title:  ui.NewAnimatedColor(initHC.title, ui.Smooth),
		meta:   ui.NewAnimatedColor(initHC.meta, ui.Smooth),
		label:  ui.NewAnimatedColor(initHC.label, ui.Smooth),
		accent: ui.NewAnimatedColor(initHC.accent, ui.Smooth),
		ink:    ui.NewAnimatedColor(initHC.ink, ui.Smooth),
	}
	ui.Watch(func() keyedHeroColors {
		return keyedHeroColors{dark: a.isDark(c), hc: read()}
	}, func(next, prev keyedHeroColors) {
		if next.dark != prev.dark {
			// Theme appearance flipped: snap hero text in 1 frame alongside
			// style.LightDark backgrounds so text never flashes dark-on-dark or
			// light-on-light during a 240ms crossfade.
			live.title.Jump(next.hc.title)
			live.meta.Jump(next.hc.meta)
			live.label.Jump(next.hc.label)
			live.accent.Jump(next.hc.accent)
			live.ink.Jump(next.hc.ink)
			return
		}
		live.title.Set(next.hc.title)
		live.meta.Set(next.hc.meta)
		live.label.Set(next.hc.label)
		live.accent.Set(next.hc.accent)
		live.ink.Set(next.hc.ink)
	})
	return live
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
	samples := [4]style.Color{b.Ground, lightBg, deepBg, bothBg}
	h.title = ReadableOn(pal.Text1, k, samples[:]...)
	// Stat labels and units render hc.meta at 0.8 alpha over the backdrop.
	h.meta = readableWithAlpha(pal.Text2, 0.8, k, samples[:]...)
	h.label = ReadableOn(pal.Text3, k, samples[:]...)
	inkOK := func(ink style.Color) bool {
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
	if deep := pal.Bg.Mix(style.Hex("#05081f"), 0.6); inkOK(deep) {
		h.ink = deep
	} else if !inkOK(h.ink) {
		h.ink = ReadableOn(h.ink, k, h.title)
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
func (a *App) heroCompact() bool {
	c := a.uiCtx()
	compact := a.isCompact()
	short := c.Size().Get().Height < heroShort
	return compact || short
}

// queueSnap holds the current state of a queue filter tab.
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

type queueRowEnter struct {
	at       time.Time
	collapse bool
}

// queueForm holds the Queue screen's per-tab scroll states, slide state, and
// transient transition hints for state swaps and freshly-completed rows.
type queueForm struct {
	lists        map[store.Tab]*ui.ScrollState
	lastState    string
	lastStageTab store.Tab
	stateSwap    bool
	fadeInAt     time.Time
	slide        switchSlide
	prevActive   map[string]bool
	justFinished map[string]queueRowEnter
}

func (a *App) queueListState(tab store.Tab) *ui.ScrollState {
	if a.qf.lists == nil {
		a.qf.lists = map[store.Tab]*ui.ScrollState{}
	}
	st := a.qf.lists[tab]
	if st == nil {
		st = a.scrollState(queueScrollKey(tab))
		a.qf.lists[tab] = st
	}
	return st
}

func queueScrollKey(tab store.Tab) string { return fmt.Sprintf("queue-%d", tab) }

func (a *App) beginQueueSlide(dir int) {
	q := &a.qf
	if q.lastState == "" || q.lastState == "reading" {
		q.slide.reset()
		return
	}
	a.startSwitchSlide(&q.slide, dir, "Queue tab")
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

type queueStageKey struct {
	tab    store.Tab
	state  string
	latest bool
}

type queueHeroKey struct {
	kind    string
	id      string
	compact bool
}

// queueScreen is the main screen: the album downloading now, or else the
// one that finished last, the covers of those before it, then the queue:
// what runs and waits, then amdl's records and the stations' runs, one row
// each, newest activity first.
func (a *App) queueScreen(_ bool) {
	a.ensureSignals()
	c := ui.Current()
	s := a.Store
	a.qf.slide.bind(c)
	winSize := c.Size()
	isCompact := func() bool {
		w := winSize.Get().Width
		target := float32(0)
		if a.sidebarOpen() && a.sig.screen.Get() != ScreenSetup {
			target = sidebarWidth
		}
		return w-target < compactContent
	}

	ui.Show(func() bool {
		_ = a.sig.revConn.Get()
		return s.Conn.Phase == client.Offline
	}, func() {
		a.offlineBanner()
	})

	// Open queue and track tab switches (including clicks on the segmented control).
	ui.Watch(func() [2]int {
		_ = a.sig.revJobStatus.Get()
		loaded := 0
		if s.Loaded {
			loaded = 1
		}
		return [2]int{loaded, a.sig.tab.Get()}
	}, func(v, _ [2]int) {
		if v[0] == 0 {
			return
		}
		a.Tab = v[1]
		tab := store.Tab(v[1])
		s.OpenQueue(tab)
		if a.tabShown != v[1] {
			a.beginQueueSlide(switchDir(a.tabShown, v[1]))
			a.tabShown = v[1]
			s.ShowQueueTab(tab)
		}
	})
	if s.Loaded {
		tab := store.Tab(a.Tab)
		s.OpenQueue(tab)
		if a.tabShown != a.Tab {
			a.tabShown = a.Tab
			s.ShowQueueTab(tab)
		}
	}

	// Track state transitions ("reading" -> non-"reading") for initial load fade-in.
	queueStateFn := func() string {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revQueue.Get()
		_ = a.sig.revConn.Get()
		tab := store.Tab(a.sig.tab.Get())
		if !s.Loaded {
			return ""
		}
		hasLatest := s.Now() == nil && len(s.Finished()) > 0
		return a.queueTabSnapshot(tab, hasLatest).state
	}
	a.qf.lastState = ui.Untrack(queueStateFn)
	ui.Watch(queueStateFn, func(state, prev string) {
		qf := &a.qf
		if (qf.lastState == "reading" || prev == "reading") && state != "reading" && state != "" {
			qf.fadeInAt = c.Now()
		}
		qf.lastState = state
		if state == "reading" {
			qf.slide.reset()
		}
	})

	// Pre-warm the hero-resolution cover for the next queued job so promoting
	// it from Queued to Running shows crisp artwork on frame 0 with no blank
	// placeholder flash.
	var nextCoverRel func()
	var nextCoverURL string
	ui.OnCleanup(func() {
		if nextCoverRel != nil {
			nextCoverRel()
			nextCoverRel = nil
		}
	})
	ui.Watch(func() string {
		_ = a.sig.revJobStatus.Get()
		if q := s.Queued(); len(q) > 0 {
			return q[0].ArtworkURL
		}
		return ""
	}, func(u, _ string) {
		if u == nextCoverURL {
			return
		}
		nextCoverURL = u
		if nextCoverRel != nil {
			nextCoverRel()
			nextCoverRel = nil
		}
		if u != "" {
			_, nextCoverRel = a.holdArt(u, heroCover*2)
		}
	})

	// Loaded waits for the queue's counts and lists as for the feed, so
	// neither pops in after the first frame.
	ui.Show(func() bool {
		_ = a.sig.revJobStatus.Get()
		return !s.Loaded
	}, func() {
		ui.Show(func() bool {
			_ = a.sig.revConn.Get()
			return s.Conn.Phase != client.Offline
		}, func() {
			a.loadingState()
		})
	}, func() {
		readHeroKey := func() queueHeroKey {
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revNowHandoff.Get()
			hc := a.heroCompact()
			if j := a.effectiveNowJob(); j != nil {
				return queueHeroKey{kind: "now", id: j.ID, compact: hc}
			}
			if f := s.Finished(); len(f) > 0 {
				return queueHeroKey{kind: "latest", id: f[0].ID, compact: hc}
			}
			return queueHeroKey{}
		}
		hasShowcase := func() bool {
			return readHeroKey().kind != ""
		}
		hasQueueContent := func() bool {
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revNowHandoff.Get()
			_ = a.sig.revQueue.Get()
			_ = a.sig.revRecords.Get()
			if a.effectiveNowJob() != nil || len(s.Jobs) > 0 {
				return true
			}
			counts := s.QueueClearCounts()
			if counts.Queued > 0 || counts.Running > 0 || counts.Pending > 0 || counts.Done > 0 || counts.Failed > 0 || counts.History > 0 {
				return true
			}
			if len(s.Queue.Adds) > 0 {
				return true
			}
			for _, t := range []store.Tab{store.TabAll, store.TabDone, store.TabFailed} {
				if rows, _ := s.QueueRows(t); len(rows) > 0 {
					return true
				}
				if s.Queue.List(t).Status == store.SearchFailed {
					return true
				}
			}
			return false
		}
		// When the entire queue becomes empty (e.g. after Clear All from Done
		// or Failed), return to TabAll so the centered empty state shows
		// "Nothing downloading" with the New download action instead of a
		// stranded filter capsule.
		ui.Watch(hasQueueContent, func(has, _ bool) {
			if !has && a.sig.tab.Peek() != int(store.TabAll) {
				a.Tab = int(store.TabAll)
				a.tabShown = int(store.TabAll)
				a.sig.tab.Set(int(store.TabAll))
			}
		})
		// Keep queue-header as a non-collapsing wrapper so header-ground-feather
		// stays full-opacity and anchored to queue-stage's exact top edge on
		// every frame — including mid-collapse on Clear All — while the single
		// inner queue-header-body collapses showcase + toolbar together as one
		// unit (zero double-slicing and zero sharp blue-to-ground line).
		ui.Column().Key("queue-header").Children(func() {
			ui.Box().Key("header-ground-feather").Style(
				style.Position(style.Absolute),
				style.Left(0), style.Right(0), style.Bottom(0),
				style.Height(queueGroundFeatherH),
				style.MaxHeight(style.Percent(100)),
				ui.GradientFill(groundRise()),
			).PassThrough(true)

			ui.Show(hasQueueContent, func() {
				hadShowcase := ui.Untrack(hasShowcase)
				ui.Column().Key("queue-header-body").Style(a.revealMotion()).Children(func() {
					// Keep showcase mounted while the whole header exits on
					// Clear All; when only showcase toggles while content
					// remains, it expands/collapses smoothly on its own.
					ui.Show(func() bool {
						if !hasQueueContent() {
							return hadShowcase
						}
						hadShowcase = hasShowcase()
						return hadShowcase
					}, func() {
						lastHero := ui.Untrack(readHeroKey)
						lastHeroJob := ui.Untrack(a.heroJob)
						ui.Column().Key("queue-showcase").Style(a.revealMotion()).Children(func() {
							ui.DynamicOn(func() queueHeroKey {
								hk := readHeroKey()
								if hk.kind != "" {
									lastHero = hk
									lastHeroJob = a.heroJob()
								}
								return lastHero
							}, func(hk queueHeroKey) {
								switch hk.kind {
								case "now":
									j := a.effectiveNowJob()
									if j == nil {
										j = lastHeroJob
									}
									if j != nil {
										a.hero(j, hk.compact)
									}
								case "latest":
									var j *store.Job
									if f := s.Finished(); len(f) > 0 {
										j = f[0]
									}
									if j == nil {
										j = lastHeroJob
									}
									if j != nil {
										a.latestHero(j, hk.compact)
									}
								}
							})

							ui.Show(func() bool {
								return winSize.Get().Height >= wallShort
							}, func() {
								a.recentWall(isCompact, func() bool { return !hasShowcase() })
							})
						})
					})

					top := ui.Row().Key("queue-toolbar").Style(
						style.Padding(14, 18, 10, 18), style.Gap(12), style.Align(style.Center),
					)
					// The list's top, which the album page's lower panel flies from.
					a.flyEdge(top)
					top.Children(func() {
						display(locales.NavQueue(), 22).Style(style.SingleLine(true))
						// Each count keeps the room of two digits, so a count going from 9 to 10
						// moves no tab; reactive labels keep the sliding pill mounted across
						// live count changes.
						roomCount := func(n int) string {
							if n >= 100 {
								return fmt.Sprint(n)
							}
							return "00"
						}
						segmentedRoomFn("tabs", a.sig.tab,
							[]func() string{
								func() string { return locales.QueueTabAll() },
								func() string {
									_ = a.sig.revJobStatus.Get()
									return locales.QueueTabActive(fmt.Sprint(s.QueueCount(store.TabActive)))
								},
								func() string {
									_ = a.sig.revQueue.Get()
									return locales.QueueTabDone(fmt.Sprint(s.QueueCount(store.TabDone)))
								},
								func() string {
									_ = a.sig.revQueue.Get()
									return locales.QueueTabFailed(fmt.Sprint(s.QueueCount(store.TabFailed)))
								},
							},
							[]func() string{
								nil,
								func() string {
									_ = a.sig.revJobStatus.Get()
									return locales.QueueTabActive(roomCount(s.QueueCount(store.TabActive)))
								},
								func() string {
									_ = a.sig.revQueue.Get()
									return locales.QueueTabDone(roomCount(s.QueueCount(store.TabDone)))
								},
								func() string {
									_ = a.sig.revQueue.Get()
									return locales.QueueTabFailed(roomCount(s.QueueCount(store.TabFailed)))
								},
							},
							func(idx int) style.Color {
								if idx == int(store.TabFailed) {
									_ = a.sig.revQueue.Get()
									if s.QueueCount(store.TabFailed) > 0 {
										return adaptiveInk.Bad
									}
								}
								return style.Color{}
							},
						)
						ui.Spacer()
						// As tall as a button whatever it holds, so Done's Download missing
						// moves nothing.
						ui.Row().Style(style.Height(30), style.Gap(10), style.Align(style.Center), style.MinWidth(0), style.Shrink(1)).Children(func() {
							ui.Show(func() bool {
								return store.Tab(a.sig.tab.Get()) == store.TabDone
							}, func() {
								a.missingBar()
							}, func() {
								ui.Show(func() bool {
									_ = a.sig.revJobStatus.Get()
									_ = a.sig.revQueue.Get()
									_ = a.sig.revRecords.Get()
									if isCompact() {
										return false
									}
									tab := store.Tab(a.sig.tab.Get())
									snap := a.queueTabSnapshot(tab, false)
									return len(snap.running)+len(snap.queued) == 0 && len(snap.rows) > 0
								}, func() {
									ui.Text(locales.QueueNewestFirst()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted))
								})
							})
							a.clearMenuButton(isCompact)
						})
					})
				})
			})
		})

		qf := &a.qf
		// Paint opaque Ground on the whole stage (not just queueList) so empty
		// and failed filter tabs under an active hero backdrop never let the
		// 560-DIP backdrop glow pop back out below the Queue bar's opaque bottom.
		stage := ui.Box().Key("queue-stage").Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip), style.Background(adaptiveInk.Ground))
		if a.PageMotion {
			// Same-tab state swaps (e.g. Clear All list -> empty) dissolve the
			// departing layer with blur while tab switches keep switchSlide.
			stage.ChildExit(style.Dynamic(func() style.Attr {
				if qf.stateSwap && !c.Preferences().ReduceMotion {
					return searchExitBlur
				}
				return style.Attr{}
			}))
		}
		stage.Children(func() {
			prevStage := ui.Untrack(func() queueStageKey {
				tab := store.Tab(a.sig.tab.Get())
				hasLatest := a.effectiveNowJob() == nil && len(s.Finished()) > 0
				st := a.queueTabSnapshot(tab, hasLatest).state
				return queueStageKey{tab: tab, state: st, latest: st == "empty" && hasLatest}
			})
			qf.lastStageTab = prevStage.tab
			ui.DynamicOn(func() queueStageKey {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revNowHandoff.Get()
				_ = a.sig.revQueue.Get()
				_ = a.sig.revRecords.Get()
				tab := store.Tab(a.sig.tab.Get())
				hasLatest := a.effectiveNowJob() == nil && len(s.Finished()) > 0
				st := a.queueTabSnapshot(tab, hasLatest).state
				next := queueStageKey{tab: tab, state: st, latest: st == "empty" && hasLatest}
				qf.stateSwap = next.tab == prevStage.tab && next.state != prevStage.state && prevStage.state != "" && prevStage.state != "reading" && next.state != "reading"
				prevStage = next
				qf.lastStageTab = next.tab
				return next
			}, func(sk queueStageKey) {
				attrs := []style.Attr{
					style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
					ui.LiveOpacity(func() float32 {
						sliding, alpha, _ := qf.slide.eval(a.PageMotion)
						if sliding {
							return alpha
						}
						return 1
					}),
					ui.LivePose(func() style.Transform {
						sliding, _, offsetX := qf.slide.eval(a.PageMotion)
						if sliding {
							return style.Transform{X: offsetX}
						}
						return style.Transform{}
					}),
				}
				if a.PageMotion && !ui.Untrack(func() bool { return c.Preferences().ReduceMotion }) {
					if qf.stateSwap {
						// Incoming empty/list layer enters crisp after a short
						// delay while the departing layer blurs out (U-03).
						attrs = append(attrs, a.stageSwitchMotion(stageEnterFade, true))
					} else if !qf.fadeInAt.IsZero() && c.Now().Equal(qf.fadeInAt) {
						attrs = append(attrs, style.Enter(style.Opacity(0)), ui.Animate(&ui.Transition{Animation: groupFade, Opacity: true, Colors: true}))
					} else {
						attrs = append(attrs, a.stageSwitchMotion(stageEnterNone, true))
					}
				}
				shown := ui.Column().Key(fmt.Sprintf("queue-%d-%s", sk.tab, sk.state)).Style(attrs...)
				shown.Children(func() {
					switch sk.state {
					case "failed":
						l := s.Queue.List(sk.tab)
						queueFailed(l.Err, func() {
							a.Store.RetryQueue(sk.tab)
							a.Sync()
						})
					case "empty":
						hasLatest := a.effectiveNowJob() == nil && len(s.Finished()) > 0
						a.emptyQueue(hasLatest)
					case "list":
						a.queueList(sk.tab, isCompact)
					}
				})
			})
		})
	})
}

type queuePart uint8

const (
	partUpNext queuePart = iota
	partAdds
	partEarlier
	partRow
	partMore
)

type queueListItem struct {
	part      queuePart
	key       string
	hasRecord bool
	ref       domain.ResourceRef
	jobID     string
}

// queueList is the queue's list of filter tab: Up next, the failed adds,
// then rows, one each, newest activity first, page after page.
func (a *App) queueList(tab store.Tab, compact func() bool) {
	c := ui.Current()
	s := a.Store
	qf := &a.qf
	key := queueScrollKey(tab)
	st := a.queueListState(tab)

	activeRowKey := func(j *store.Job) string {
		if j == nil {
			return ""
		}
		if j.ResourceID != "" {
			return "rec:" + string(j.ResourceKind) + ":" + j.ResourceID
		}
		return "run:" + j.ID
	}

	items := ui.NewMemoFunc(func() []queueListItem {
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revQueue.Get()
		_ = a.sig.revRecords.Get()
		snap := a.queueTabSnapshot(tab, false)
		l := s.Queue.List(tab)
		upNext := len(snap.running)+len(snap.queued) > 0

		// Track jobs that just left Up next so their newly-mounted completed
		// rows in Earlier expand in lockstep with Up next shrinking (zero
		// 65px down-up yoyo bounce on earlier rows below).
		if tab == store.TabAll {
			curActive := make(map[string]bool, len(snap.running)+len(snap.queued))
			for _, j := range snap.running {
				if rk := activeRowKey(j); rk != "" {
					curActive[rk] = true
				}
			}
			for _, j := range snap.queued {
				if rk := activeRowKey(j); rk != "" {
					curActive[rk] = true
				}
			}
			now := c.Now()
			if qf.prevActive != nil {
				if qf.justFinished == nil {
					qf.justFinished = map[string]queueRowEnter{}
				}
				for rk := range qf.prevActive {
					if !curActive[rk] {
						qf.justFinished[rk] = queueRowEnter{at: now, collapse: upNext}
					}
				}
				for rk, ent := range qf.justFinished {
					if now.Sub(ent.at) > 500*time.Millisecond {
						delete(qf.justFinished, rk)
					}
				}
			}
			qf.prevActive = curActive
		}

		failedMore := snap.more && l.More == store.PageFailed
		capN := len(snap.rows) + 4
		items := make([]queueListItem, 0, capN)
		if upNext {
			items = append(items, queueListItem{part: partUpNext, key: "up-next"})
		}
		if len(snap.adds) > 0 {
			items = append(items, queueListItem{part: partAdds, key: "adds"})
		}
		if upNext && len(snap.rows) > 0 {
			items = append(items, queueListItem{part: partEarlier, key: "earlier"})
		}
		for _, r := range snap.rows {
			if r.Record != nil {
				rk := "rec:" + string(r.Record.Ref.Kind) + ":" + r.Record.Ref.ID
				items = append(items, queueListItem{part: partRow, key: rk, hasRecord: true, ref: r.Record.Ref})
			} else if r.Run != nil {
				rk := "run:" + r.Run.ID
				items = append(items, queueListItem{part: partRow, key: rk, jobID: r.Run.ID})
			}
		}
		if failedMore {
			items = append(items, queueListItem{part: partMore, key: "more"})
		}
		return items
	}, slices.Equal)

	// The list fades under the bar above it (fadeEdges), over the ground,
	// not the backdrop behind the page.
	ui.Box().Key("queue-area-"+key).Style(style.Grow(1), style.MinHeight(0), style.Background(adaptiveInk.Ground)).Children(func() {
		list := ui.List(items, func(it queueListItem) string { return it.key }, func(it queueListItem, lr ui.ListRow) {
			switch it.part {
			case partMore:
				ui.Row().Key("more").Style(style.Height(44), style.Gap(10), style.Justify(style.Center), style.Align(style.Center)).Children(func() {
					ui.Text(locales.SearchCouldNotLoadMore()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Bad))
					button(buttonGhost, locales.ActionTryAgain(), nil).OnClick(func() {
						s.MoreQueue(tab)
						a.Sync()
					})
				})
			case partRow:
				if a.PageMotion {
					if ent, ok := qf.justFinished[it.key]; ok && c.Now().Sub(ent.at) < 150*time.Millisecond {
						delete(qf.justFinished, it.key)
						if !ui.Untrack(func() bool { return c.Preferences().ReduceMotion }) {
							if ent.collapse {
								tr := a.tune.slowedTransition(ui.Transition{Animation: orderMotion, Opacity: true})
								lr.Element().Style(
									style.Enter(style.Of(style.Opacity(0), style.Collapse(true))),
									ui.Animate(&tr),
								)
							} else {
								tr := a.tune.slowedTransition(ui.Transition{Animation: groupFade, Opacity: true})
								lr.Element().Style(
									style.Enter(style.Opacity(0)),
									ui.Animate(&tr),
								)
							}
						}
					}
				}
				a.queueRow(it, compact)
			case partUpNext:
				a.upNext(compact)
			case partAdds:
				a.failedAdds()
			case partEarlier:
				ui.Row().Style(style.Padding(18, 18, 6, 18), style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(locales.QueueEarlier()).Style(style.FontSize(12), style.FontWeight(650), style.TextColor(adaptiveInk.Muted))
					ui.Spacer()
					ui.Show(func() bool { return !compact() }, func() {
						ui.Text(locales.QueueNewestFirst()).Style(style.FontSize(12), style.TextColor(adaptiveInk.Faint))
					})
				})
			}
		}).EstimatedRowHeight(72)
		if a.PageMotion {
			list.MoveAnimation(a.tune.slowed(orderMotion))
		}
		listEl := list.Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0)).Key(key).TrackScroll(st)
		a.bindScrollbar(listEl)
		a.watchScroll(key, st)
		a.fadeEdges(listEl, st)
		a.noteView(listEl)
		a.bindQueueDrop(listEl)
		// The next page is read as the end of the list comes near.
		ui.Effect(func() {
			_ = a.sig.revQueue.Get()
			_, more := s.QueueRows(tab)
			l := s.Queue.List(tab)
			if more && l.More == store.PageIdle && st.MaxY() > 0 && st.MaxY()-st.Y() < loadAhead {
				s.MoreQueue(tab)
			}
		})
	})
}

// queueGroundFeatherH spans the bottom of queue-showcase and the entire Queue
// toolbar so the backdrop glow dissolves into opaque Ground over 160 DIPs with
// zero top shelf or bottom seam.
const queueGroundFeatherH = float32(160)

// smootherstep is Ken Perlin's C2-continuous quintic curve (zero 1st and 2nd
// derivatives at both endpoints) to prevent Mach-band creases on dark grounds.
func smootherstep(t float32) float32 {
	t = max(0, min(t, 1))
	return t * t * t * (t*(t*6-15) + 10)
}

// groundRise is a single C2-continuous ramp from clear to opaque Ground where
// the lit queue header meets the opaque queue stage.
func groundRise() ui.LinearGradient {
	const steps = 16
	stops := make([]ui.GradientStop, 0, steps+1)
	for i := range steps + 1 {
		t := float32(i) / steps
		stops = append(stops, ui.GradientStop{Color: adaptiveInk.Ground.Alpha(smootherstep(t)), At: t})
	}
	return ui.LinearGradient{Angle: 180, Stops: stops}
}

// jobRow is one job of the queue: cover, names, stage bar with counts,
// status pill, and a menu.
func (a *App) jobRow(jobID string, initial *store.Job, compact func() bool, place func(row ui.Element)) {
	s := a.Store
	curJob := func() *store.Job {
		if j := s.Job(jobID); j != nil {
			return j
		}
		if j := s.Queue.FindRun(jobID); j != nil {
			return j
		}
		return initial
	}
	j0 := curJob()
	if j0 == nil {
		return
	}
	if j0.Status == domain.JobCompleted {
		// The feed lists jobs without their tracks, which the quality is
		// read from.
		s.WantTracks(j0)
	}
	ui.Watch(func() bool {
		_ = a.sig.revJobStatus.Get()
		return curJob().Status == domain.JobCompleted
	}, func(done, _ bool) {
		if done {
			s.WantTracks(curJob())
		}
	})
	c := ui.Current()
	row := ui.Row().Key(a.rowKey(jobID)).Style(
		stQueueRow,
		style.Shadow(func() []style.BoxShadow {
			_ = a.sig.revJobStatus.Get()
			j := curJob()
			if j.Status != domain.JobRunning {
				return nil
			}
			accent := AccentFor(jobPalette(j, false), a.rawTokens(c))
			return []style.BoxShadow{{X: 3, Color: accent, Inset: true}}
		}),
	).Focusable().Label(func() string {
		_ = a.sig.revJobStatus.Get()
		return curJob().Name()
	})
	paintRowHoverFn(row, adaptiveInk.Track.Alpha(0.5), func() float32 {
		_ = a.sig.revJobStatus.Get()
		if curJob().Status == domain.JobRunning {
			return 3
		}
		return 0
	})
	if place != nil {
		place(row)
	}
	row.OnClick(func() {
		a.openingFrom("row:" + jobID)
		a.OpenJob(jobID)
	})
	menu := func(m *ui.Menu) { a.jobMenu(m, curJob()) }
	row.ContextMenu(menu)
	row.Children(func() {
		cover := a.rowCover(func() rowCoverState {
			_ = a.jobRev(jobID)
			_ = a.sig.revJobStatus.Get()
			j := curJob()
			return rowCoverState{url: j.ArtworkURL, pal: jobPalette(j, false), color: 1, dim: 0}
		})
		a.flySourceCover(cover, "row:"+jobID, radiusInner, 1, 0, 0, style.Color{})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(func() string {
				_ = a.sig.revJobStatus.Get()
				return curJob().Name()
			}).Style(stRowTitle)
			a.rowSubFn(func() string {
				_ = a.sig.revJobStatus.Get()
				return a.jobSubtitle(curJob())
			}, func() string {
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revServer.Get()
				return a.region(curJob().Storefront)
			})
		})
		ui.Column().Style(style.Width(220), style.Gap(6)).Children(func() {
			widgets.ShowAlbumBar("bar", func() widgets.AlbumBar {
				_ = a.jobRev(jobID)
				_ = a.sig.revJobStatus.Get()
				j := curJob()
				pal := jobPalette(j, false)
				al, resolving := a.jobAlbum(j)
				return widgets.AlbumBar{
					Album:     al,
					Completed: adaptiveInk.OK,
					Skipped:   adaptiveInk.Skip,
					Failed:    adaptiveInk.Bad,
					Cancelled: adaptiveInk.Muted,
					Working:   AccentFor(pal, a.rawTokens(c)),
					Live:      adaptiveInk.Fg.Alpha(0.32),
					Track:     adaptiveInk.Track,
					Resolving: resolving && j.Status == domain.JobRunning,
					Still:     a.scrolling(),
				}
			})
			countText := ui.NewMemo(func() string {
				_ = a.jobRev(jobID)
				_ = a.sig.revJobStatus.Get()
				return a.jobCount(curJob())
			})
			type notePair struct {
				text string
				col  style.Color
			}
			noteMemo := ui.NewMemo(func() notePair {
				_ = a.sig.revJobStatus.Get()
				j := curJob()
				note, col := rowNote(j, a.jobQualityText(j), compact())
				return notePair{text: note, col: col}
			})
			ui.Row().Children(func() {
				monoFn(countText.Get, 11).Style(style.TextColor(adaptiveInk.Muted))
				ui.Spacer()
				metaTextFn(func() string {
					return noteMemo.Get().text
				}, 11).Style(style.TextColor(func() style.Color {
					return noteMemo.Get().col
				}), style.Ellipsis("…"))
			})
		})
		ui.Show(func() bool { return !compact() }, func() {
			// The column keeps its width whatever the state; the pill in it
			// is as wide as its words.
			ui.Row().Style(style.Width(pillColumn), style.Align(style.Center)).Children(func() {
				ui.DynamicOn(func() store.Phase {
					_ = a.sig.revJobStatus.Get()
					return curJob().Phase()
				}, func(_ store.Phase) {
					statusPill(curJob())
				})
			})
		})
		// PopoverMenu would open only for the secondary button.
		moreIconButton("more", menu).Label(a.moreActionsLabel())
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
func rowNote(j *store.Job, quality string, compact bool) (string, style.Color) {
	switch j.Status {
	case domain.JobQueued:
		if !compact {
			return "", adaptiveInk.Muted
		}
		return locales.QueueWaitingForWorker(), adaptiveInk.Muted
	case domain.JobFailed:
		e := store.FriendlyDownloadError(j.Error)
		if e == "" {
			e = locales.QueueFailedCount(j.FailedItems)
		}
		return e, adaptiveInk.Bad
	case domain.JobCancelled:
		return locales.QueueCancelledLower(), adaptiveInk.Muted
	}
	return quality, adaptiveInk.Muted
}

func statusPill(j *store.Job) {
	switch j.Phase() {
	case store.PhaseQueued:
		pill(pillWait, icClock, locales.QueueStatusQueued())
	case store.PhaseResolving:
		pill(pillRun, icSearch, locales.QueueStatusResolving())
	case store.PhaseDownloading:
		pill(pillRun, icDown, locales.QueueStatusDownloading())
	case store.PhaseDecrypting:
		pill(pillRun, icLock, locales.QueueStatusDecrypting())
	case store.PhaseFinishing:
		pill(pillRun, icNote, locales.QueueStatusTagging())
	case store.PhaseDone:
		pill(pillOK, icCheck, locales.QueueStatusDone())
	case store.PhaseFailed:
		pill(pillBad, icCross, locales.QueueStatusFailed())
	case store.PhaseCancelled:
		pill(pillWait, icCross, locales.QueueStatusCancelled())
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
func (a *App) askDelete(j *store.Job) {
	a.deleting, a.deleteOpen = j, true
	a.Sync()
}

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
	a.Sync()
}

// deleteDialog confirms a job's delete, which keeps its files.
func (a *App) deleteDialog() {
	a.ensureSignals()
	ui.Watch(a.sig.deleteOpen.Get, func(open, _ bool) {
		if !open {
			a.deleteOpen = false
			a.deleting = nil
		}
	})
	ui.DialogBase(a.sig.deleteOpen, func(back, panel ui.Element) {
		j := a.deleting
		if j == nil {
			return
		}
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("delete").Style(
			style.Width(440), style.Padding(padCard), style.Gap(12), style.Radius(radiusCard),
			style.Background(adaptiveInk.Raise), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.Text(locales.QueueDeleteTitle(clip(j.Name(), 48))).Style(style.FontSize(15), style.FontWeight(650), style.MaxLines(2), style.Ellipsis("…"))
		ui.Text(locales.QueueDeleteBody()).Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.LineHeight(1.5))
		ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(6, 0, 0, 0)).Children(func() {
			button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				a.deleteOpen = false
				a.deleting = nil
				a.Sync()
			})
			button(buttonPrimary, locales.ActionDelete(), nil).Style(style.Background(adaptiveInk.Bad)).OnClick(func() {
				a.Store.Delete(j.ID)
				a.deleteOpen = false
				a.deleting = nil
				a.Sync()
			})
		})
	})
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
