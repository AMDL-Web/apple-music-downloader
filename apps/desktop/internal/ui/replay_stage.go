package ui

import (
	"cmp"
	"math"
	"runtime"
	"slices"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/ui/textmorph"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// Navigation owns the route and audio immediately. The visual layer lives
// only until the same reversible track has returned its artwork to the shelf.
func (a *App) replayHighlightsOverlay() {
	a.ensureSignals()
	c := ui.Current()
	initial := float32(0)
	if a.replay.highlightsOpen {
		initial = 1
	}
	stage := ui.NewAnimated(initial, ui.Animation{Duration: replayOpenDur, Ease: ui.Linear})
	a.replay.stage = stage
	ui.OnCleanup(func() {
		if a.replay.stage == stage {
			a.replay.stage = nil
		}
	})
	ui.Watch(func() bool { a.watchReplayRevs(); return a.replay.highlightsOpen }, func(open, _ bool) {
		target := float32(0)
		if open {
			target = 1
		}
		if open && stage.Peek() == 0 {
			// Read the mounted source before changing its visibility. It may be
			// missing on a direct link, or scrolled outside the visible page.
			a.replay.origin = replayArtPose{}
			if el := a.replay.fanSource; el.Valid() {
				b := el.Bounds()
				if b.W > 0 && b.H > 20 && b.Y >= 0 && b.Y+b.H <= c.Size().Peek().Height {
					a.replay.origin = replayArtPose{x: b.Center().X, y: b.Center().Y, size: b.H - 20}
				}
			}
		}
		if a.replayReduceMotion() {
			stage.Jump(target)
			return
		}
		if target != stage.Target() {
			a.replayAnimateDistance(stage, target, replayOpenDur)
		}
	})
	ui.Show(func() bool {
		a.watchReplayRevs()
		return a.replay.highlightsOpen || stage.Get() > 0
	}, func() {
		// This slot follows the active deck, not unrelated playback/UI revisions.
		a.replay.monthFocus = ui.NewSignal(a.replayBookmarkFor(a.replay.periodID).month)
		a.replay.monthMix = ui.NewAnimated(1, ui.Animation{Duration: replayMonthDur, Ease: ui.Linear})
		a.replay.pull = ui.NewAnimated(0, ui.Animation{Duration: 145 * time.Millisecond, Ease: ui.EaseOut})
		a.replay.slideAnim = ui.NewAnimated(1, ui.Animation{Duration: replaySlideAnimDur, Ease: ui.Linear})
		palette := a.mountReplayPalette()
		a.mountReplayResources()
		a.replayShortcuts()
		ui.OnCleanup(func() {
			a.replay.slideAnim = nil
			a.replay.monthFocus = nil
			a.replay.pull = nil
			a.replay.monthMix = nil
			if a.replay.preview != nil {
				a.replay.preview.Close()
				a.replay.preview = nil
				a.replay.previewSlideURL = ""
			}
			a.replay.deck = replayDeckCache{}
		})
		ui.Overlay(func() {
			root := ui.Box().Key("replay-highlights-stage").Style(replayFill(), s.Align(s.Center), s.Justify(s.Center)).
				OnScroll(func(ev ui.ScrollEvent) bool { a.handleReplayHighlightsScroll(ev, a.replayNow()); return true })
			root.Children(func() {
				ground := s.RGB(11, 10, 24)
				ui.Box().Style(replayFill(), s.Background(ground), ui.LiveOpacity(func() float32 { return textmorph.Smoothstep(0, .69, stage.Get()) })).Children(func() {
					widgets.ShowPrismBackdropWith(func() widgets.PrismBackdrop {
						a.watchReplayRevs()
						pid, year := a.activeReplayBackdropPeriod()
						return widgets.PrismBackdrop{Ground: ground, Colors: replayPrismColors(palette[0].Get(), palette[1].Get(), replayPaletteStops(pid, year, true)), Flat: a.FlatBackdrop}
					})
				})
				// Retain the outer click-to-dismiss affordance. The whole reading
				// area stays inert, so clicks between words won't dismiss the story.
				ui.ButtonBase().Key("replay-highlights-scrim-close").TabStop(false).Label(locales.ActionClose()).
					Style(replayFill()).OnClick(func() { a.closeReplayHighlights(true) })
				ui.Box().Style(s.Position(s.Absolute), s.Top(52), s.Left(52), s.Bottom(60), s.Right(64)).OnClick(func() {})
				// Keep the opaque prism under the blur. Sampling transparent
				// pixels beyond the window must never reveal the previous page.
				content := ui.Box().Style(replayFill())
				if runtime.GOOS != "js" {
					content.Blur(a.replayShareBlur)
				}
				content.Children(func() {
					ui.Box().Style(replayFill(), ui.LivePose(func() s.Transform { return s.Transform{Y: a.replay.pull.Get()} })).Children(func() {
						ui.DynamicOn(c.Size().Get, func(sz ui.Size) {
							layout := newReplayLayout(sz)
							a.replayVisuals(layout)
							ui.For(a.replayVisibleChapters, func(sl *replayHighlightSlide) string { return sl.Key }, func(sl *replayHighlightSlide) {
								page := replayScene{app: a, slide: sl, layout: layout}
								inactive := func() bool {
									_, deck, i := a.activeHighlightSlide()
									return !a.replay.highlightsOpen || len(deck) == 0 || deck[i].Key != sl.Key
								}
								ui.Box().Style(replayFill()).IgnoreInput(inactive).AccessHidden(inactive).Children(page.render)
							})
							ui.Show(func() bool { _, sls, _ := a.activeHighlightSlide(); return len(sls) == 0 }, func() { a.renderReplayHighlightLoading(a.replay.periodID) })
						})
					})
					ui.Box().Style(replayFill(), ui.LiveOpacity(func() float32 { return textmorph.Smoothstep(.36, .86, stage.Get()) })).Children(func() {
						a.replayHighlightsFloatingChrome(c.Size())
						ui.Row().Style(s.Position(s.Absolute), s.Bottom(24), s.Left(28), s.Right(28)).Children(a.replayHighlightsBottomBar)
					})
				})
			})
		})
	})
}

func replayFill() s.Attr {
	return s.Of(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0))
}

func (a *App) replayAnimateDistance(x *ui.Animated, to float32, duration time.Duration) {
	d := math.Abs(float64(x.Peek() - to))
	if d == 0 || a.replayReduceMotion() {
		x.Jump(to)
		return
	}
	x.Animate(to, a.tune.slowed(ui.Animation{Duration: max(time.Millisecond, time.Duration(float64(duration)*d)), Ease: ui.Linear}))
}

// A turn is parameterized from 0 to 1. Reversing swaps the endpoints and
// complements progress, preserving all poses and staggered opacities.
func (a *App) startReplayTurn(cur, next, dir int) {
	r := &a.replay
	if r.monthMix != nil && r.monthMix.Peek() < 1 {
		r.monthMix.Jump(1)
	}
	t := float32(0)
	if x := r.slideAnim; x != nil {
		if x.Peek() < 1 && r.slideDir != 0 {
			switch {
			case next == r.slideFrom:
				t = 1 - x.Peek()
			case x.Peek() < .5:
				cur = r.slideFrom
				t = x.Peek()
			default:
				t = 1 - x.Peek()
			}
		}
		x.Jump(t)
		a.replayAnimateDistance(x, 1, replaySlideAnimDur)
	}
	r.slideFrom, r.slideDir = cur, dir
}

func (a *App) replayVisibleChapters() []*replayHighlightSlide {
	_, slides, idx := a.activeHighlightSlide()
	if len(slides) == 0 {
		return nil
	}
	if prev := a.replay.slideFrom; a.replaySlideTransitionActive() && prev >= 0 && prev < len(slides) && prev != idx {
		return []*replayHighlightSlide{&slides[prev], &slides[idx]}
	}
	return []*replayHighlightSlide{&slides[idx]}
}

// A chapter's strength increases towards its own endpoint in either
// direction. Body text never crossfades through another legible title.
func (a *App) replayPhase(sl *replayHighlightSlide) (strength, dir float32) {
	_, slides, i := a.activeHighlightSlide()
	if len(slides) == 0 {
		return 0, 0
	}
	phase := a.replay.slideAnim.Get()
	dir = float32(a.replay.slideDir)
	if sl.Key != slides[i].Key {
		return 1 - phase, -dir
	}
	return phase, dir
}

func (a *App) replayShortcuts() {
	ui.Shortcut(0, ui.KeyEscape, func() {
		if a.replay.shareOpen {
			a.closeReplayShare()
			return
		}
		if a.replay.highlightsOpen {
			a.closeReplayHighlights(true)
		}
	})
	for _, key := range []ui.Key{ui.KeyDown, ui.KeyPageDown, ui.KeySpace, ui.KeyRight} {
		ui.Shortcut(0, key, func() { a.stepReplayHighlightSlide(1) })
	}
	for _, key := range []ui.Key{ui.KeyUp, ui.KeyPageUp, ui.KeyLeft} {
		ui.Shortcut(0, key, func() { a.stepReplayHighlightSlide(-1) })
	}
	ui.Shortcut(0, ui.KeyM, func() {
		if !a.replay.shareOpen {
			a.toggleReplayHighlightsMute()
		}
	})
}

// One subscription per pair handles chapter changes, late metadata and
// artwork sampling. Prefetching another chapter never retargets the backdrop.
func (a *App) mountReplayPalette() [2]*ui.AnimatedColor {
	current := func() [2]s.Color {
		p, slides, idx := a.activeHighlightSlide()
		if len(slides) == 0 {
			return [2]s.Color{s.RGB(242, 41, 65), s.RGB(116, 28, 58)}
		}
		return a.replayInks(p, slides[idx])
	}
	col := ui.Untrack(current)
	anim := a.tune.slowed(ui.Animation{Duration: replayColorAnimDur, Ease: uikit.RevealEase})
	ink := [2]*ui.AnimatedColor{ui.NewAnimatedColor(col[0], anim), ui.NewAnimatedColor(col[1], anim)}
	ui.Watch(current, func(next, prev [2]s.Color) {
		for i, c := range next {
			if c == prev[i] {
				continue
			}
			if a.replayReduceMotion() {
				ink[i].Jump(c)
			} else {
				ink[i].Animate(c, anim)
			}
		}
	})
	return ink
}

type replayArtHoldReq struct {
	url string
	px  int
}

// Hold the actual draw buckets. Prefetch order follows distance from the
// restored chapter, not the order of the annual API response.
func collectReplayHighlightArtHolds(slides []replayHighlightSlide, activeIdx int, wide bool) []replayArtHoldReq {
	var out []replayArtHoldReq
	type asset struct {
		key    string
		bucket int
	}
	seen := map[asset]bool{}
	add := func(url string, px int) {
		k, b := artwork.ViewKey(url, px)
		if k == "" || seen[asset{k, b}] {
			return
		}
		seen[asset{k, b}] = true
		out = append(out, replayArtHoldReq{url, px})
	}
	activeIdx = max(0, min(activeIdx, len(slides)-1))
	for distance := 0; distance < len(slides); distance++ {
		for _, idx := range []int{activeIdx + distance, activeIdx - distance} {
			if idx < 0 || idx >= len(slides) {
				continue
			}
			sl := &slides[idx]
			if !sl.FixedColor {
				add(sl.PrimaryArtwork, 256)
			}
			for _, url := range replayChapterArt(sl, 0) {
				add(url, replayArtResolution(url, slides, wide))
			}
			for _, m := range sl.MonthlyArtists {
				add(m.ArtworkURL, 128)
			}
			for _, row := range sl.OtherListeners {
				add(row.ArtworkURL, 128)
			}
			for _, m := range sl.Milestones {
				add(replayBadgeURL(m), 384)
			}
			if distance == 0 {
				break
			}
		}
	}
	return out
}

func replayBadgeURL(m client.ReplayMilestone) string {
	return cmp.Or(strings.TrimSpace(m.ArtworkDarkURL), strings.TrimSpace(m.ArtworkLightURL))
}

func (a *App) mountReplayResources() {
	if a.Player != nil && a.Player.PlayingSignal != nil {
		ui.Watch(a.Player.PlayingSignal.Get, func(playing, prev bool) {
			if playing && !prev && a.replay.highlightsOpen {
				a.silenceReplayPreviewForMainPlayer()
			}
		})
	}
	type dataKey struct {
		p      *client.ReplayPeriod
		months *client.ReplayMonthsAbridged
	}
	data := func() dataKey {
		a.watchReplayRevs()
		p, ab := a.replayPeriodData(a.replay.periodID)
		return dataKey{p, ab}
	}
	ui.Watch(data, func(k, prev dataKey) {
		if !a.replay.highlightsOpen || k.p == nil {
			return
		}
		_, slides := a.replayDeck(a.replay.periodID)
		if len(slides) == 0 {
			return
		}
		idx := max(0, min(a.replay.highlightsSlide, len(slides)-1))
		// A late monthly report can insert a chapter before the one on screen.
		if pos := slices.IndexFunc(slides, func(sl replayHighlightSlide) bool { return sl.Kind == a.replay.chapter }); pos >= 0 {
			idx = pos
		}
		a.replay.chapter = slides[idx].Kind
		if idx != a.replay.highlightsSlide {
			a.replay.highlightsSlide = idx
			a.replay.slideFrom = idx
			a.replay.slideAnim.Jump(1)
			a.bumpReplayUI()
		}
		a.syncReplayHighlightSlideAudio(slides, idx, true)
	})
	sampling := map[string]bool{}
	prefetch := ui.NewMemo(func() dataKey { return data() })
	ui.For(func() []replayArtHoldReq {
		k := prefetch.Get()
		if k.p == nil || a.Art == nil {
			return nil
		}
		_, slides := a.replayDeck(k.p.ID)
		return collectReplayHighlightArtHolds(slides, a.replay.highlightsSlide, a.winWidth() >= 860)
	}, func(req replayArtHoldReq) replayArtHoldReq { return req }, func(req replayArtHoldReq) {
		sig, release := a.holdArt(req.url, req.px)
		if release == nil || sig == nil {
			return
		}
		ui.OnCleanup(release)
		if req.px == 256 || req.px >= 512 {
			ui.Watch(func() bool { return sig.Get() != nil }, func(ready, _ bool) {
				if ready {
					a.trySampleReplayArtworkColor(req.url, sampling)
				}
			})
		}
	})
}

func (a *App) peekArtOrPreview(url string, px int) ui.ImageSource {
	if a.Art == nil || url == "" {
		return nil
	}
	if img := a.Art.Peek(url, px); img != nil {
		return img
	}
	return a.Art.Preview(url)
}

type replayScene struct {
	app    *App
	slide  *replayHighlightSlide
	layout replayLayout
}

// One native blur per bounded text group. On WebAssembly the phase gap
// alone separates departing and arriving copy, as in artist flights.
func (scene replayScene) beat(delay float32, body func()) {
	stage := scene.app.replay.stage
	t := func() float32 {
		strength, _ := scene.app.replayPhase(scene.slide)
		return min(textmorph.Smoothstep(.49+delay, .84+delay, strength), textmorph.Smoothstep(.51+delay, .86+delay, stage.Get()))
	}
	group := ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), ui.LiveOpacity(t),
		ui.LivePose(func() s.Transform {
			_, dir := scene.app.replayPhase(scene.slide)
			if stage.Get() < 1 {
				dir = 1
			}
			return s.Transform{Y: dir * (1 - t()) * scene.layout.unit * 26}
		}))
	if runtime.GOOS != "js" {
		group.Blur(func() float64 { return flightBlurRadius(t()) })
	}
	group.Children(body)
}
