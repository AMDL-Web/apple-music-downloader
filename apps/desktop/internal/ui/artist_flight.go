package ui

import (
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// artistFlightKey is q's key on the search stage.
type artistFlightKey struct{}

// artistFlight moves an artist's circular avatar between its search tile and
// the inline artist view header while the two views crossfade inside home's
// search stage.
type artistFlight struct {
	artistID string
	from     string
	term     string
	focus    string
	hit      client.SearchHit
	leaving  store.ArtistPages

	q             float32
	moving, still bool
	out, instant  bool
	ready         bool
	matched       bool

	fadeFrom, fadeTo float32
	fadeAt           time.Time

	stage         ui.Rect
	pick          ui.Rect
	src, srcWas   ui.Rect
	dst, dstWas   ui.Rect
	srcOK, srcOKW bool
	dstOK, dstOKW bool
	srcPx         int
}

func (f *artistFlight) reset() {
	*f = artistFlight{}
}

func (f *artistFlight) snap() {
	if !f.moving && f.q == 0 {
		return
	}
	f.leaving = store.ArtistPages{}
	f.moving = false
	f.out = false
	f.ready = false
	f.matched = false
	f.srcOK, f.srcOKW = false, false
	f.dstOK, f.dstOKW = false, false
	f.pick = ui.Rect{}
	if f.artistID == "" {
		f.q = 0
		f.from = ""
		f.srcPx = 0
	} else {
		f.q = 1
	}
	f.instant = true
}

func (f *artistFlight) active() bool {
	return f.ready && f.moving && !f.still && f.srcOK && f.dstOK
}

func (f *artistFlight) activeWas() bool {
	return f.ready && f.moving && !f.still && f.srcOKW && f.dstOKW
}

func (f *artistFlight) showResults(inArtist bool) bool {
	return !inArtist || f.moving
}

func (f *artistFlight) showArtist(inArtist bool) bool {
	return inArtist || f.moving
}

func (f *artistFlight) resultsOpacity() float32 {
	if !f.moving {
		return 1
	}
	if f.still {
		return 1 - f.q
	}
	if f.out {
		return 1 - smoothstep(outLand, 0.55, f.q)
	}
	return 1 - smoothstep(0, 0.45, f.q)
}

func (f *artistFlight) artistOpacity() float32 {
	if !f.moving {
		return 1
	}
	if f.still {
		return f.q
	}
	if f.out {
		return smoothstep(0.5, 0.95, f.q)
	}
	return smoothstep(0.47, 0.88, f.q)
}

func (f *artistFlight) artistRise() float32 {
	if !f.moving || f.still {
		return 0
	}
	if f.out {
		return flightRise * (1 - smoothstep(0.5, 1, f.q))
	}
	return flightRise * (1 - smoothstep(0.47, 1, f.q))
}

func (f *artistFlight) stageBounds(stage ui.Element) {
	if r := stage.LayoutBounds(); r.W > 0 {
		f.stage = r
	}
}

func (f *artistFlight) onStage(box ui.Rect) bool {
	if box.W <= 0 || box.H <= 0 {
		return false
	}
	if f.stage.W <= 0 || f.stage.H <= 0 {
		return true
	}
	return box.Y+box.H > f.stage.Y && box.Y < f.stage.Y+f.stage.H
}

func (a *App) openArtist(h client.SearchHit, pick ui.Rect, srcPx int) {
	s := a.Store
	q := &s.Search
	a.searchSel, a.searchReveal, a.searchKeyed = "", false, false
	a.backKeyed, a.focusArtistBack = false, false
	if st := a.scrolls["home-artist"]; st != nil {
		st.Y = 0
	}
	f := &a.artistFly
	if !a.PageMotion {
		f.reset()
		s.OpenArtistHit(h)
		return
	}
	f.artistID = h.ID
	f.from = a.hitFrom(h)
	f.term = q.Term
	f.focus = q.Focus
	f.hit = h
	f.leaving = store.ArtistPages{}
	if pick.W > 0 {
		f.pick = pick
	}
	if srcPx > 0 {
		f.srcPx = srcPx
	}
	f.out = false
	if f.q <= 0 {
		f.ready = false
		f.matched = false
		f.srcOK, f.dstOK = false, false
	} else {
		f.ready = f.dstOK || f.dstOKW
	}
	s.OpenArtistHit(h)
}

func (a *App) closeArtist(keyed bool) {
	s := a.Store
	ar := s.Search.Artist
	a.backKeyed, a.focusArtistBack = false, false
	if s.Search.Term != "" {
		a.searchSel = store.HitKey(ar.Artist)
		a.searchReveal, a.searchKeyed = true, keyed
		if keyed {
			a.requestGridFocus()
		}
	} else {
		a.searchSel, a.searchReveal, a.searchKeyed = "", false, false
	}
	f := &a.artistFly
	if !a.PageMotion || ar.ID == "" || s.Search.Term == "" {
		f.reset()
		s.OpenArtist("")
		return
	}
	f.leaving = ar
	f.hit = ar.Artist
	f.artistID = ar.ID
	f.from = a.hitFrom(ar.Artist)
	f.term = s.Search.Term
	f.focus = s.Search.Focus
	if f.q >= 1 {
		f.ready = false
		f.matched = false
		f.srcOK = false
	} else {
		f.ready = f.srcOK || f.srcOKW
	}
	s.OpenArtist("")
}

func (a *App) reopenArtist() {
	f := &a.artistFly
	if f.hit.ID == "" {
		return
	}
	a.openArtist(f.hit, f.pick, f.srcPx)
}

func (a *App) artistFlightQ(c *ui.Context, stage ui.Element) {
	s := a.Store
	q := &s.Search
	f := &a.artistFly
	f.stageBounds(stage)
	f.still = c.Preferences().ReduceMotion
	inArtist := q.Artist.ID != ""

	if inArtist && f.artistID != q.Artist.ID {
		f.artistID = q.Artist.ID
		f.hit = q.Artist.Artist
		f.from = a.hitFrom(q.Artist.Artist)
		f.term = q.Term
		f.focus = q.Focus
		f.leaving = store.ArtistPages{}
		if !a.PageMotion {
			f.instant = true
		}
	}
	if (f.moving || f.q > 0) && (q.Term != f.term || q.Focus != f.focus) {
		f.reset()
		stage.Jump(artistFlightKey{}, 0)
		return
	}

	f.srcWas, f.srcOKW = f.src, f.srcOK
	f.dstWas, f.dstOKW = f.dst, f.dstOK
	f.src, f.srcOK = ui.Rect{}, false
	f.dst, f.dstOK = ui.Rect{}, false

	if !a.PageMotion || f.instant {
		target := float32(0)
		if inArtist {
			target = 1
		}
		f.instant = false
		stage.Jump(artistFlightKey{}, target)
		f.q, f.fadeFrom, f.fadeTo = target, target, target
		f.moving = false
		f.out = false
		f.ready = inArtist
		f.matched = false
		if !inArtist {
			f.leaving = store.ArtistPages{}
			f.artistID = ""
			f.from = ""
			f.srcPx = 0
			f.pick = ui.Rect{}
		}
		return
	}

	f.ready = f.ready || f.matched || f.still
	f.matched = false

	target := float32(0)
	if inArtist && f.ready || !inArtist && !f.ready && f.q > 0 {
		target = 1
	}
	f.out = !inArtist && f.ready && !f.still

	now := c.Now()
	if f.still {
		cur := f.fadeTo
		if k := float32(now.Sub(f.fadeAt)) / float32(flightFade); k < 1 {
			cur = f.fadeFrom + (f.fadeTo-f.fadeFrom)*k
		}
		if target != f.fadeTo {
			f.fadeFrom, f.fadeTo, f.fadeAt = cur, target, now
		}
		if cur != target {
			c.AnimationFrame()
		}
		stage.Jump(artistFlightKey{}, target)
		f.q = cur
	} else {
		aim, spring := target, flightSpring
		if f.out && f.q > 0 {
			aim, spring = -flightPast, flightBack
		}
		f.q = stage.AnimateTo(artistFlightKey{}, aim, a.tune.slowed(spring))
		f.fadeFrom, f.fadeTo = target, target
		if f.out && f.q <= 0 {
			stage.Jump(artistFlightKey{}, 0)
			f.q = 0
		}
	}

	needLayout := !f.ready && (inArtist || f.q > 0)
	f.moving = f.q != target || (f.q > 0 && f.q < 1) || needLayout
	if needLayout {
		c.AnimationFrame()
	}
	if !f.moving && f.q == 0 && !inArtist {
		f.leaving = store.ArtistPages{}
		f.artistID = ""
		f.from = ""
		f.srcPx = 0
		f.pick = ui.Rect{}
		f.ready = false
	}
}

func (a *App) styleArtistResults(el ui.Element) {
	f := &a.artistFly
	if !f.moving {
		return
	}
	el.Disabled(true).DimDisabled(false)
	if !f.ready && a.Store.Search.Artist.ID == "" {
		if el.LayoutBounds().W > 0 {
			f.matched = true
		}
		el.Invisible()
		return
	}
	op := f.resultsOpacity()
	if op <= 0 {
		el.Invisible()
		return
	}
	if op < 1 {
		el.Opacity(op)
		if !f.still && !f.out {
			el.Blur(flightBlur * (1 - op))
		}
	}
}

func (a *App) styleArtistView(el ui.Element) {
	f := &a.artistFly
	if !f.moving {
		return
	}
	el.Disabled(true).DimDisabled(false)
	if !f.ready && a.Store.Search.Artist.ID != "" {
		el.Invisible()
		return
	}
	op := f.artistOpacity()
	if op <= 0 {
		el.Invisible()
		return
	}
	if op < 1 {
		el.Opacity(op)
		if !f.still {
			el.Blur(flightBlur * (1 - op))
		}
	}
	if dy := f.artistRise(); dy != 0 {
		el.Translate(0, dy)
	}
}

func (a *App) artistFlySource(el ui.Element, from string, srcPx int) {
	f := &a.artistFly
	if !f.moving || f.still || from == "" || from != f.from {
		return
	}
	box := el.Bounds()
	if f.onStage(box) {
		f.src, f.srcOK = box, true
		if srcPx > 0 {
			f.srcPx = srcPx
		}
	}
	if f.activeWas() {
		el.Invisible()
	}
}

func (a *App) artistFlyDest(el ui.Element) {
	f := &a.artistFly
	if !f.moving {
		return
	}
	inArtist := a.Store.Search.Artist.ID != ""
	if !inArtist && f.ready {
		// On reverse flight after frame 0, freeze the header avatar slot measured
		// at rest (q=1) so artistView's exit translation does not drift it.
		f.dst, f.dstOK = f.dstWas, f.dstOKW
	} else {
		dst := el.LayoutBounds()
		vis := el.Bounds()
		if vis.W <= 0 && inArtist && !f.ready {
			vis = dst
		}
		if dst.W > 0 && dst.H > 0 {
			if inArtist {
				if f.onStage(vis) {
					f.dst, f.dstOK = dst, true
				}
				f.matched = true
			} else if f.onStage(vis) {
				f.dst, f.dstOK = vis, true
			}
		}
	}
	if f.active() {
		el.Invisible()
	}
}

func (a *App) artistAvatarImage(h client.SearchHit) ui.ImageSource {
	img := a.Art.Get(h.ArtworkURL, 192)
	if img == nil && a.artistFly.srcPx > 0 {
		img = a.Art.Get(h.ArtworkURL, a.artistFly.srcPx)
	}
	return img
}

func (a *App) artistFlyOverlay(c *ui.Context, stage ui.Element) {
	f := &a.artistFly
	if !f.moving {
		return
	}
	if f.active() {
		over := ui.Box(c.Key("artist-fly")).Absolute().Top(0).Left(0).Right(0).Bottom(0).PassThrough()
		o := f.stage
		if o.W <= 0 {
			o = over.LayoutBounds()
		}
		t := unit(f.q)
		cur := ui.Rect{
			X: lerp(f.src.X, f.dst.X, t),
			Y: lerp(f.src.Y, f.dst.Y, t),
			W: lerp(f.src.W, f.dst.W, t),
			H: lerp(f.src.H, f.dst.H, t),
		}
		h := f.hit
		if a.Store.Search.Artist.ID != "" && a.Store.Search.Artist.Artist.ID != "" {
			h = a.Store.Search.Artist.Artist
		} else if f.leaving.ID != "" && f.leaving.Artist.ID != "" {
			h = f.leaving.Artist
		}
		over.Children(func() {
			widgets.Cover{
				Image:       a.artistAvatarImage(h),
				Placeholder: hitPalette(h).Bg,
				Size:        f.dst.W,
				Radius:      radiusFull,
				Color:       1,
				Place: func(ui.Element) widgets.Placement {
					return widgets.Placement{
						X:      cur.X - f.dst.X,
						Y:      cur.Y - f.dst.Y,
						Scale:  cur.W / f.dst.W,
						Radius: radiusFull,
					}
				},
			}.Show(c).Absolute().Left(f.dst.X - o.X).Top(f.dst.Y - o.Y)
		})
	}
	// Keep the pointer off both layers while the artist flight moves; clicking
	// the leaving tile's slot while flying back reopens the artist.
	guard := ui.Box(c.Key("artist-flight-guard")).Absolute().Top(0).Left(0).Right(0).Bottom(0)
	if f.out && f.srcOK {
		o := f.stage
		if o.W <= 0 {
			o = guard.LayoutBounds()
		}
		guard.Children(func() {
			again := ui.ButtonBase(c.Key("reopen-artist")).Absolute().
				Left(f.src.X-o.X).Top(f.src.Y-o.Y).Size(f.src.W, f.src.H).
				Label(locales.ActionOpenAgain()).Cursor(ui.CursorPointer)
			if again.Clicked() {
				a.reopenArtist()
			}
		})
	}
}
