package ui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// The result grids, in DIPs.
const (
	// tileGap is the room between tiles, and tileMin the narrowest tile
	// before a row holds one fewer; a group that tileSnug more fits on one
	// row takes its tiles down to that width, so no tile sits alone below.
	tileGap  = 16
	tileMin  = 160
	tileSnug = 120
	// songMin is the narrowest song card before a row holds one fewer.
	songMin = 300
	// songHeight is a song card's height around its padTile-inset cover.
	songHeight = 64
)

// tileColumns is how many tiles a row width wide holds, at least three.
func tileColumns(width float32) int { return tileFit(width, tileMin) }

func tileFit(width, min float32) int { return max(3, int((width+tileGap)/(min+tileGap))) }

// tileGridColumns is how many tiles a row of tileGrid holds at width; count > 0
// is a whole group's length, which may fit snug on a single row.
func tileGridColumns(width float32, count int) int {
	n := tileColumns(width)
	if count > n && count <= tileFit(width, tileSnug) {
		n = count
	}
	return n
}

// gridCellWidth returns the largest float32 width for cols cells separated by
// gap whose running float32 sum never exceeds width, matching flex Wrap's
// left-to-right accumulation so float32 rounding never wraps the last cell onto
// a new row.
func gridCellWidth(width, gap float32, cols int) float32 {
	if cols <= 1 {
		return width
	}
	w := (width - float32(cols-1)*gap) / float32(cols)
	fits := func(cell float32) bool {
		sum := cell
		for i := 1; i < cols; i++ {
			sum += gap
			sum += cell
		}
		return sum <= width
	}
	for w > 0 && !fits(w) {
		w = math.Nextafter32(w, 0)
	}
	return w
}

// tileSize is the width of count tiles' tile when a row of them fills
// width; count 0 is a row of any number.
func tileSize(width float32, count int) float32 {
	return gridCellWidth(width, tileGap, tileGridColumns(width, count))
}

// songGap is the room between song cards.
const songGap = 12

// songColumns is how many song cards a row width wide holds.
func songColumns(width float32) int { return max(1, int((width+songGap)/(songMin+songGap))) }

type keyedHitKey struct {
	key      string
	url      string
	skeleton int // >0 for 1-based trailing placeholder slot index
}

func (a *App) keyedHitKeysWithSkeletons(hits []client.SearchHit, skelCount int) []keyedHitKey {
	n := len(hits)
	out := make([]keyedHitKey, n+max(skelCount, 0))
	seen := make(map[string]int, n)
	for i, h := range hits {
		hk := a.hitKey(h)
		if c := seen[hk]; c > 0 {
			out[i] = keyedHitKey{key: fmt.Sprintf("%s#%d", hk, c), url: h.URL}
		} else {
			out[i] = keyedHitKey{key: hk, url: h.URL}
		}
		seen[hk]++
	}
	for i := range max(skelCount, 0) {
		out[n+i] = keyedHitKey{skeleton: n + i + 1}
	}
	return out
}

func (a *App) hitByKey(hits []client.SearchHit, target string) (client.SearchHit, bool) {
	h, _, ok := a.hitIndexByKey(hits, target)
	return h, ok
}

func (a *App) hitIndexByKey(hits []client.SearchHit, target string) (client.SearchHit, int, bool) {
	seen := make(map[string]int, len(hits))
	for i, h := range hits {
		hk := a.hitKey(h)
		k := hk
		if n := seen[hk]; n > 0 {
			k = fmt.Sprintf("%s#%d", hk, n)
		}
		seen[hk]++
		if k == target {
			return h, i, true
		}
	}
	return client.SearchHit{}, -1, false
}

// tileGrid lays hits out as tiles of their covers, rows filling width.
// Only hits that are whole, all there are, take tiles down to fit one row
// (tileSize): a first page that would fit one row grows to the columns'
// size when the next arrives, as its tiles move to their places.
func (a *App) tileGrid(key string, hits func() []client.SearchHit, whole func() bool, skelCount func() int, width func() float32, inArtistLayer bool, stageExiting *ui.Signal[bool]) {
	sizeFn := func() float32 {
		xs := hits()
		count := 0
		if whole() {
			count = len(xs)
		}
		return tileSize(width(), count)
	}
	round := key == "artists"
	ui.Row().Style(
		mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(width()) }),
		mygostyle.Wrap(true), mygostyle.GapX(tileGap), mygostyle.GapY(24),
	).Children(func() {
		ui.For(func() []keyedHitKey {
			nSkel := 0
			if skelCount != nil {
				nSkel = skelCount()
			}
			return a.keyedHitKeysWithSkeletons(hits(), nSkel)
		}, func(it keyedHitKey) string {
			if it.skeleton > 0 {
				return fmt.Sprintf("%s:\x00sk:%d", key, it.skeleton)
			}
			return key + ":" + it.key + "\x00" + it.url
		}, func(it keyedHitKey) {
			if it.skeleton > 0 {
				a.skeletonTileCard(it.skeleton, round, sizeFn, !inArtistLayer, stageExiting)
				return
			}
			if h, idx, ok := a.hitIndexByKey(ui.Untrack(hits), it.key); ok {
				liveHit := func() client.SearchHit {
					if cur, ok := a.hitByKey(hits(), it.key); ok {
						return cur
					}
					return h
				}
				var enterX float32
				if !inArtistLayer && a.overviewGlide.snugGroup == key && a.overviewGlide.snugFromCols > 0 && idx >= a.overviewGlide.snugFromCols {
					if xs := ui.Untrack(hits); ui.Untrack(whole) && len(xs) == tileGridColumns(ui.Untrack(width), len(xs)) {
						enterX = float32(idx) * (a.overviewGlide.snugOldSize - a.overviewGlide.snugNewSize)
					}
				}
				a.hitTile(h, liveHit, key+":"+it.key, sizeFn, inArtistLayer, enterX, stageExiting)
			}
		})
	})
}

// hitTile is an album's, a playlist's or an artist's tile: the cover large,
// its title and one line of facts under it. An album's cover opens its page
// and a playlist's downloads it, or opens the download a mark names; both
// carry the best quality and one control, which downloads it or says it is
// in the queue or the library (tileControl). An artist's opens its albums.
func (a *App) hitTile(h client.SearchHit, liveHit func() client.SearchHit, key string, size func() float32, inArtistLayer bool, enterX float32, stageExiting *ui.Signal[bool]) {
	hk, from := a.hitKey(h), a.hitFrom(h)
	round := h.Type == "artist"
	radius := float32(radiusCover)
	if round {
		radius = radiusFull
	}
	isSelected := func() bool {
		return a.sig.searchSelIdx.Is(hk) && a.sig.artistActive.Get() == inArtistLayer
	}

	tileAttrs := []mygostyle.Attr{
		mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(size()) }),
		mygostyle.Gap(10),
	}
	if !inArtistLayer {
		tileAttrs = append(tileAttrs, a.hitMotion(enterX, stageExiting))
	}
	tile := ui.Column().Key(key).Style(tileAttrs...)
	tile.Children(func() {
		hover := ui.NewSignal(false)
		art := ui.Box().Key("art").Style(
			mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(size()) }),
			mygostyle.Height(func() mygostyle.Length { return mygostyle.Px(size()) }),
		)
		art.OnHover(func(in bool) { hover.Set(in) })
		art.Children(func() {
			open := ui.ButtonBase().Key("open").Style(
				mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(size()) }),
				mygostyle.Height(func() mygostyle.Length { return mygostyle.Px(size()) }),
				mygostyle.Radius(radius),
				mygostyle.Shadow(mygostyle.BoxShadow{X: 0, Y: 12, Blur: 28, Spread: -14, Color: mygostyle.RGBA(0, 0, 0, 0.5)}),
				mygostyle.Cursor(mygostyle.CursorPointer),
			).Label(h.Name)

			focusRingWhen(open, radius, func() bool {
				if !isSelected() {
					return false
				}
				_ = a.sig.fly.Get()
				return a.keyedRing() && !a.artistFly.moving
			})
			ui.Effect(func() {
				if !isSelected() {
					return
				}
				_ = a.sig.searchReveal.Get()
				_ = a.sig.fly.Get()
				if a.searchReveal && !a.artistFly.moving {
					open.ScrollIntoView(ui.ScrollIntoViewOptions{})
					a.searchReveal = false
				}
			})

			open.OnClick(func() {
				cur := ui.Untrack(liveHit)
				switch cur.Type {
				case "artist":
					a.artistOpenedByKeys = open.FocusVisible()
					a.openArtist(cur, open.Bounds(), int(2*ui.Untrack(size)))
					a.Sync()
				case "album", "playlist":
					a.openingFrom("hit:" + hk)
					a.OpenAlbum(cur)
				default:
					a.openingFrom("hit:" + hk)
					a.openOrDownload(cur)
					a.Sync()
				}
			})

			// The cover flies, not the button: its shadow stays with the
			// screen, which fades it out and back in as the page comes and
			// goes, so the tile has it when the cover lands (flyCover).
			open.Children(func() {
				coverBorder := lightCoverBorder()
				cover := widgets.ShowCover(func() widgets.Cover {
					_ = a.sig.revSearch.Get()
					sz := size()
					return widgets.Cover{
						ArtTemplate: h.ArtworkURL,
						ArtPx:       int(2 * sz),
						HoldArt:     a.holdArt,
						ArtKey:      artKey,
						Placeholder: hitPalette(h).Bg,
						Size:        sz,
						Radius:      radius,
						Color:       1,
						Border:      coverBorder,
					}
				})
				if round {
					a.artistFlySource(cover, from, int(2*ui.Untrack(size)))
				} else {
					a.flySourceCover(cover, from, radius, 1, 0, 0, coverBorder)
				}
			})

			if round {
				return
			}
			ui.DynamicOn(func() string {
				return a.tileHints(liveHit(), size())
			}, func(hints string) {
				if hints == "" {
					return
				}
				hint := qualityHint(hints).Style(
					mygostyle.Position(mygostyle.Absolute),
					mygostyle.Left(8), mygostyle.Bottom(8),
				).PassThrough(true)
				a.flySourceBadge(hint, from, partHint, func() ui.Element { return qualityHint(hints) })
			})
			a.tileControlReactive(h, liveHit, func() bool { return hover.Get() || isSelected() })
		})

		textAttrs := []mygostyle.Attr{mygostyle.Gap(3)}
		if round {
			textAttrs = append(textAttrs, mygostyle.Align(mygostyle.Center))
		}
		ui.Column().Style(textAttrs...).Children(func() {
			ui.Row().Style(
				mygostyle.Gap(6), mygostyle.Align(mygostyle.Center),
				mygostyle.MaxWidth(func() mygostyle.Length { return mygostyle.Px(size()) }),
			).Children(func() {
				tileTitle(hitName(h), 1).Style(mygostyle.Shrink(1))
				if h.ContentRating == "explicit" {
					explicitBadge()
				}
			})
			if sub := a.tileLine(h); sub != "" {
				ui.Text(sub).Style(
					mygostyle.FontSize(12), mygostyle.TextColor(adaptiveInk.Muted),
					mygostyle.SingleLine(true), mygostyle.Ellipsis("…"),
					mygostyle.MaxWidth(func() mygostyle.Length { return mygostyle.Px(size()) }),
				)
			}
		})
	})
}

// tileTitle is a tile's title under its cover, on up to lines lines.
func tileTitle(name string, lines int) ui.Element {
	if lines <= 1 {
		return ui.Text(name).Style(mygostyle.FontSize(13), mygostyle.FontWeight(600), mygostyle.Ellipsis("…"), mygostyle.SingleLine(true))
	}
	return ui.Text(name).Style(mygostyle.FontSize(13), mygostyle.FontWeight(600), mygostyle.Ellipsis("…"), mygostyle.MaxLines(lines))
}

// qualityHint is a tile's glass pill of its best quality.
func qualityHint(s string) ui.Element {
	return ui.Row().Style(mygostyle.Height(22), mygostyle.Padding(0, 8, 0, 8), mygostyle.Radius(radiusInner), mygostyle.Align(mygostyle.Center)).Material(glass.Glass{}).
		Children(func() { hintText(s, adaptiveInk.Fg) })
}

// hintText is what a quality hint says, in ink.
func hintText(s string, ink mygostyle.Color) ui.Element {
	return ui.Text(s).Style(mygostyle.FontSize(11), mygostyle.FontWeight(650), mygostyle.TextColor(ink), mygostyle.SingleLine(true))
}

// tileControlSize is the round control in an album tile's corner.
const tileControlSize = 32

type tileControlKey struct {
	mark store.MarkState
	wait bool
}

// tileControlReactive is an album tile's one control, in its bottom corner: a
// download button that shows while the tile is pointed at or chosen; the
// queue's mark while a download of the album runs, which opens its page;
// the library's check, which turns into a download button while pointed at,
// to fetch the tracks missing from disk (those on disk are skipped).
func (a *App) tileControlReactive(h client.SearchHit, liveHit func() client.SearchHit, shown func() bool) {
	s := a.Store
	hk, from := a.hitKey(h), a.hitFrom(h)

	pointed := ui.NewSignal(false)

	shownOp := ui.AnimateTo(func() float32 {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		mark, _ := s.HitMark(liveHit())
		_, starting := s.Search.Starting[hk]
		if mark != store.MarkNone || shown() || starting {
			return 1
		}
		return 0
	}, ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut})

	checkAnim := ui.AnimateTo(func() float32 {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		mark, _ := s.HitMark(liveHit())
		if mark == store.MarkDone && !pointed.Get() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut})

	partialText := func() string {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		if pointed.Get() {
			return ""
		}
		cur := liveHit()
		r := s.HitRecord(cur)
		if r == nil {
			return ""
		}
		if total := store.MarkTotal(r, cur.TrackCount); total > 0 {
			return fmt.Sprintf("%d/%d", r.TracksDone, total)
		}
		return ""
	}

	ui.DynamicOn(func() tileControlKey {
		_ = a.sig.revSearch.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		mark, _ := s.HitMark(liveHit())
		startedAt, starting := s.Search.Starting[hk]
		return tileControlKey{mark: mark, wait: a.waited(starting, startedAt)}
	}, func(ck tileControlKey) {
		look := markLook{ic: icDown, fg: adaptiveInk.Fg, glass: true}
		switch {
		case ck.wait:
			look.ic = nil
		case ck.mark == store.MarkActive:
			look = markLook{bg: adaptiveInk.Accent, fg: adaptiveInk.AccentInk, ic: icDown}
		case ck.mark == store.MarkPaused:
			look = markLook{bg: adaptiveInk.Raise2, fg: adaptiveInk.Fg, ic: icPause, interactive: true}
		case ck.mark == store.MarkPartial:
			look.interactive = true
		case ck.mark == store.MarkDone:
			look.interactive = true
			look.ok = adaptiveInk.OK
		default:
			look.interactive = true
		}

		attrs := []mygostyle.Attr{
			mygostyle.Height(tileControlSize), mygostyle.MinWidth(tileControlSize),
			mygostyle.Radius(radiusFull), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
			mygostyle.Position(mygostyle.Absolute), mygostyle.Right(8), mygostyle.Bottom(8),
			mygostyle.Cursor(mygostyle.CursorPointer),
			ui.LiveOpacity(shownOp),
		}
		if ck.mark == store.MarkPartial {
			attrs = append(attrs,
				mygostyle.PaddingX(func() float32 {
					if partialText() != "" {
						return 10
					}
					return 0
				}),
				mygostyle.Width(func() mygostyle.Length {
					if partialText() != "" {
						return mygostyle.Auto
					}
					return mygostyle.Px(tileControlSize)
				}),
			)
		} else {
			attrs = append(attrs, mygostyle.Width(tileControlSize))
		}

		b := ui.ButtonBase().Key("control").Style(attrs...).
			Hidden(func() bool { return shownOp.Get() < 0.01 }).
			Label(func() string {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				switch {
				case ck.wait:
					return a.tileActionLabel(tileLabelStarting, h.Name)
				case ck.mark == store.MarkActive:
					return a.tileActionLabel(tileLabelInQueue, h.Name)
				case ck.mark == store.MarkPaused:
					return a.tileActionLabel(tileLabelPaused, h.Name)
				case ck.mark == store.MarkPartial:
					cur := liveHit()
					r := s.HitRecord(cur)
					done, total := 0, cur.TrackCount
					if r != nil {
						done, total = r.TracksDone, store.MarkTotal(r, cur.TrackCount)
					}
					return locales.TilePartialLabel(cur.Name, done, total)
				case ck.mark == store.MarkDone:
					return a.tileActionLabel(tileLabelInLibraryAgain, h.Name)
				default:
					return a.tileActionLabel(tileLabelDownload, h.Name)
				}
			}).
			Tooltip(func() string {
				_ = a.sig.revSearch.Get()
				_ = a.sig.revJobStatus.Get()
				_ = a.sig.revRecords.Get()
				switch ck.mark {
				case store.MarkActive:
					return locales.TileInQueue()
				case store.MarkPaused:
					return locales.TilePaused()
				case store.MarkPartial:
					if pointed.Get() {
						cur := liveHit()
						if r := s.HitRecord(cur); r != nil {
							return locales.TilePartialTip(r.TracksDone, store.MarkTotal(r, cur.TrackCount))
						}
					}
					return ""
				case store.MarkDone:
					if pointed.Get() {
						return locales.ActionDownloadAgain()
					}
					return ""
				default:
					return ""
				}
			})

		b.OnHover(func(in bool) { pointed.Set(in) })
		ui.OnCleanup(func() { pointed.Set(false) })
		look.style(b)

		a.flySourceBadge(b, from, partMark, func() ui.Element {
			snap := look
			snap.op = shownOp.Peek()
			if ck.mark == store.MarkDone {
				snap.check = checkAnim.Peek()
			}
			if ck.mark == store.MarkPartial {
				snap.text = ui.Untrack(partialText)
			}
			return snap.copy()
		})

		b.OnClick(func() {
			if _, starting := s.Search.Starting[hk]; starting {
				return
			}
			cur := ui.Untrack(liveHit)
			mark, _ := s.HitMark(cur)
			switch {
			case mark == store.MarkActive && (cur.Type == "album" || cur.Type == "playlist"):
				a.openingFrom("hit:" + hk)
				a.OpenAlbum(cur)
			case mark == store.MarkActive:
				a.openOrDownload(cur)
				a.Sync()
			default:
				a.download(cur)
				a.Sync()
			}
		})

		b.Children(func() {
			if ck.mark == store.MarkPartial {
				ui.Show(func() bool { return partialText() != "" }, func() {
					ui.Text(partialText).Style(
						mygostyle.Font(MonoFont), mygostyle.FontSize(11), mygostyle.FontWeight(700),
						mygostyle.FontFeatures("tnum"), mygostyle.TextColor(look.fg), mygostyle.SingleLine(true),
					)
				}, func() {
					ui.Icon(look.ic).Style(mygostyle.FontSize(15), mygostyle.TextColor(look.fg))
				})
			} else {
				look.glyph()
			}
			if ck.mark == store.MarkDone {
				ui.Show(func() bool { return checkAnim.Get() > 0.001 }, func() {
					ui.Box().Style(
						mygostyle.Position(mygostyle.Absolute),
						mygostyle.Top(0), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Bottom(0),
						mygostyle.Radius(radiusFull), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
						mygostyle.Background(look.ok),
						mygostyle.Shadow(mygostyle.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: 0, Color: mygostyle.RGBA(0, 0, 0, 0.3)}),
						ui.LiveOpacity(checkAnim),
					).Children(func() {
						ui.Icon(icCheck).Style(mygostyle.FontSize(15), mygostyle.TextColor(mygostyle.RGB(255, 255, 255)))
					})
				})
			}
		})
	})
}

// tileCorner is the round control in a tile's bottom corner, over its
// cover.
func tileCorner() ui.Element {
	return ui.ButtonBase().Key("control").Style(
		mygostyle.Width(tileControlSize), mygostyle.Height(tileControlSize),
		mygostyle.Radius(radiusFull), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
		mygostyle.Position(mygostyle.Absolute), mygostyle.Right(8), mygostyle.Bottom(8),
	)
}

// markLook is how a tile's control looks: on glass, interactive while it
// is a button, or on bg with a shadow; its glyph, ic or a wait's ellipsis,
// in fg; and how opaque it is.
type markLook struct {
	bg                 mygostyle.Color
	glass, interactive bool
	ic                 *ui.SVG
	text               string
	fg                 mygostyle.Color
	op                 float32
	// check is how much an album in the library shows its check over the
	// button, on ok.
	check float32
	ok    mygostyle.Color
}

// show styles b as m looks and sets how opaque it is: shown, at once, or
// hidden where it waits for the pointer (wait).
func (m *markLook) show(b ui.Element, shown, wait bool) {
	m.style(b)
	m.op = 1
	if wait && !shown {
		m.op = 0
	}
	b.Style(ui.LiveOpacity(m.op)).Hidden(m.op < 0.01)
}

// fill draws m's glyph and check in b.
func (m markLook) fill(b ui.Element) {
	b.Children(func() {
		m.glyph()
		m.doneCheck()
	})
}

func (m markLook) style(el ui.Element) {
	if m.glass {
		el.Material(glass.Glass{Interactive: m.interactive})
		return
	}
	el.Style(
		mygostyle.Background(m.bg),
		mygostyle.Shadow(mygostyle.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: 0, Color: mygostyle.RGBA(0, 0, 0, 0.3)}),
	)
}

func (m markLook) glyph() {
	if m.text != "" {
		mono(m.text, 11).Style(mygostyle.FontWeight(700), mygostyle.TextColor(m.fg), mygostyle.SingleLine(true))
		return
	}
	if m.ic == nil {
		ui.Text("…").Style(mygostyle.FontSize(13), mygostyle.FontWeight(700), mygostyle.TextColor(m.fg))
		return
	}
	ui.Icon(m.ic).Style(mygostyle.FontSize(15), mygostyle.TextColor(m.fg))
}

// doneCheck is the check of an album in the library, as much as it shows,
// over the control.
func (m markLook) doneCheck() {
	if m.check <= 0.001 {
		return
	}
	ui.Box().Style(
		mygostyle.Position(mygostyle.Absolute),
		mygostyle.Top(0), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Bottom(0),
		mygostyle.Radius(radiusFull), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
		mygostyle.Background(m.ok),
		mygostyle.Shadow(mygostyle.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: 0, Color: mygostyle.RGBA(0, 0, 0, 0.3)}),
		mygostyle.Opacity(m.check),
	).Children(func() {
		ui.Icon(icCheck).Style(mygostyle.FontSize(15), mygostyle.TextColor(mygostyle.RGB(255, 255, 255)))
	})
}

// copy builds the control again as it looks, for the flight to carry.
func (m markLook) copy() ui.Element {
	attrs := []mygostyle.Attr{
		mygostyle.Height(tileControlSize), mygostyle.MinWidth(tileControlSize),
		mygostyle.Radius(radiusFull), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
		mygostyle.Opacity(m.op),
	}
	if m.text != "" {
		attrs = append(attrs, mygostyle.PaddingX(9))
	} else {
		attrs = append(attrs, mygostyle.Width(tileControlSize))
	}
	el := ui.Box().Style(attrs...)
	// When the opaque done-check overlay completely covers the control, skip
	// the underlying glass pill and download arrow so fading the flying badge
	// never bleeds the hidden arrow through the green check.
	if m.check < 0.999 {
		m.style(el)
	}
	el.Children(func() {
		if m.check < 0.999 {
			m.glyph()
		}
		m.doneCheck()
	})
	return el
}

// songGrid lays songs out as cards, rows filling width.
func (a *App) songGrid(hits func() []client.SearchHit, skelCount func() int, width func() float32, inArtistLayer bool, stageExiting *ui.Signal[bool]) {
	cw := func() float32 {
		w := width()
		return gridCellWidth(w, songGap, songColumns(w))
	}
	ui.Row().Style(
		mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(width()) }),
		mygostyle.Wrap(true), mygostyle.Gap(songGap),
	).Children(func() {
		ui.For(func() []keyedHitKey {
			nSkel := 0
			if skelCount != nil {
				nSkel = skelCount()
			}
			return a.keyedHitKeysWithSkeletons(hits(), nSkel)
		}, func(it keyedHitKey) string {
			if it.skeleton > 0 {
				return fmt.Sprintf("songs:\x00sk:%d", it.skeleton)
			}
			return "songs:" + it.key + "\x00" + it.url
		}, func(it keyedHitKey) {
			if it.skeleton > 0 {
				a.skeletonSongCard(it.skeleton, cw, !inArtistLayer, stageExiting)
				return
			}
			if h, ok := a.hitByKey(ui.Untrack(hits), it.key); ok {
				liveHit := func() client.SearchHit {
					if cur, ok := a.hitByKey(hits(), it.key); ok {
						return cur
					}
					return h
				}
				a.songCard(h, liveHit, "songs:"+it.key, cw, inArtistLayer, stageExiting)
			}
		})
	})
}

// songCard is a song: its cover, title, artist and album, and its mark or
// download button.
func (a *App) songCard(h client.SearchHit, liveHit func() client.SearchHit, key string, width func() float32, inArtistLayer bool, stageExiting *ui.Signal[bool]) {
	s := a.Store
	hk := a.hitKey(h)
	isSelected := func() bool {
		return a.sig.searchSelIdx.Is(hk) && a.sig.artistActive.Get() == inArtistLayer
	}

	cardAttrs := []mygostyle.Attr{
		stSongCardBase,
		mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(width()) }),
	}
	if !inArtistLayer {
		cardAttrs = append(cardAttrs, a.hitMotion(0, stageExiting))
	}
	card := ui.Row().Key(key).Style(cardAttrs...)
	focusRingWhen(card, radiusTile, func() bool {
		if !isSelected() {
			return false
		}
		_ = a.sig.fly.Get()
		return a.keyedRing()
	})
	ui.Effect(func() {
		if !isSelected() {
			return
		}
		_ = a.sig.searchReveal.Get()
		if a.searchReveal {
			card.ScrollIntoView(ui.ScrollIntoViewOptions{})
			a.searchReveal = false
		}
	})

	card.Children(func() {
		openBtn := ui.ButtonBase().Key("open").Style(
			mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0),
			mygostyle.Gap(12), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Start),
			mygostyle.Cursor(mygostyle.CursorPointer),
		).Label(a.tileActionLabel(tileLabelOpen, h.Name))
		openBtn.OnClick(func() {
			cur := ui.Untrack(liveHit)
			mark, job := s.HitMark(cur)
			a.openingFrom("song:" + hk)
			a.openSongCard(cur, mark, job)
			a.Sync()
		})
		openBtn.Children(func() {
			coverBorder := lightCoverBorder()
			cover := widgets.Cover{
				ArtTemplate: h.ArtworkURL,
				ArtPx:       96,
				HoldArt:     a.holdArt,
				ArtKey:      artKey,
				Placeholder: hitPalette(h).Bg,
				Size:        songHeight - 2*padTile,
				Radius:      radiusControl,
				Color:       1,
				Border:      coverBorder,
			}.Show()
			a.flySourceCover(cover, "song:"+hk, radiusControl, 1, 0, 0, coverBorder)
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.Gap(3)).Children(func() {
				ui.Row().Style(mygostyle.Gap(6), mygostyle.Align(mygostyle.Center)).Children(func() {
					ui.Text(h.Name).Style(mygostyle.FontSize(13), mygostyle.FontWeight(600), mygostyle.Ellipsis("…"), mygostyle.SingleLine(true), mygostyle.Shrink(1))
					if h.ContentRating == "explicit" {
						explicitBadge()
					}
				})
				ui.Text(a.songLine(h)).Style(mygostyle.FontSize(12), mygostyle.TextColor(adaptiveInk.Muted), mygostyle.Ellipsis("…"), mygostyle.SingleLine(true))
			})
		})

		songState := func() (mark store.MarkState, job string, wait, startingOn bool) {
			_ = a.sig.revSearch.Get()
			_ = a.sig.revJobStatus.Get()
			_ = a.sig.revRecords.Get()
			mark, job = s.HitMark(liveHit())
			startedAt, startingOn := s.Search.Starting[hk]
			wait = a.waited(startingOn, startedAt)
			return mark, job, wait, startingOn
		}

		act := ui.ButtonBase().Key("action").Style(
			mygostyle.Width(32), mygostyle.Height(32),
			mygostyle.Radius(radiusFull), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
			mygostyle.NoShrink(true), mygostyle.Cursor(mygostyle.CursorPointer),
			mygostyle.Background(func() mygostyle.Color {
				mark, _, wait, _ := songState()
				switch {
				case mark == store.MarkDone:
					return adaptiveInk.OK
				case mark == store.MarkActive:
					return adaptiveInk.Accent
				case wait:
					return adaptiveInk.Raise2
				default:
					return adaptiveInk.Raise2
				}
			}),
			mygostyle.When(func() bool {
				mark, _, wait, _ := songState()
				return mark != store.MarkDone && mark != store.MarkActive && !wait
			}, mygostyle.Hover(mygostyle.Background(adaptiveInk.Track))),
			ui.Animate(&ui.Transition{Animation: orderMotion, Colors: true}),
		).Label(func() string {
			mark, _, wait, _ := songState()
			switch {
			case mark == store.MarkDone:
				return locales.TileInLibraryOpenLabel()
			case mark == store.MarkPaused:
				return a.tileActionLabel(tileLabelPaused, h.Name)
			case mark == store.MarkActive:
				return locales.TileInQueueOpenLabel()
			case wait:
				return locales.LinkStarting()
			default:
				return a.tileActionLabel(tileLabelDownload, h.Name)
			}
		}).Tooltip(func() string {
			mark, _, wait, _ := songState()
			switch {
			case mark == store.MarkDone:
				return locales.TileInLibrary()
			case mark == store.MarkPaused:
				return locales.TilePausedClickResumeTip()
			case mark == store.MarkActive:
				return locales.TileInQueue()
			case wait:
				return locales.LinkStarting()
			default:
				return locales.ActionDownload()
			}
		})
		act.OnClick(func() {
			cur := ui.Untrack(liveHit)
			mark, job := s.HitMark(cur)
			_, startingOn := s.Search.Starting[hk]
			switch {
			case mark == store.MarkDone:
				a.openingFrom("song:" + hk)
				a.openSongPlace(cur, job)
			case mark == store.MarkPaused:
				a.download(cur)
				a.Sync()
			case mark == store.MarkActive:
				a.openingFrom("song:" + hk)
				a.OpenJob(job)
			default:
				if !startingOn {
					a.download(cur)
					a.Sync()
				}
			}
		})
		act.Children(func() {
			ui.Show(func() bool {
				mark, _, wait, _ := songState()
				return mark != store.MarkDone && mark != store.MarkPaused && mark != store.MarkActive && wait
			}, func() {
				ui.Text("…").Style(mygostyle.FontSize(13), mygostyle.FontWeight(700), mygostyle.TextColor(adaptiveInk.Muted))
			}, func() {
				ui.Icon(func() *ui.SVG {
					mark, _, _, _ := songState()
					switch mark {
					case store.MarkDone:
						return icCheck
					case store.MarkPaused:
						return icPause
					default:
						return icDown
					}
				}).Style(
					mygostyle.FontSize(15),
					mygostyle.TextColor(func() mygostyle.Color {
						mark, _, _, _ := songState()
						switch mark {
						case store.MarkDone:
							return mygostyle.RGB(255, 255, 255)
						case store.MarkActive:
							return adaptiveInk.AccentInk
						default:
							return adaptiveInk.Fg
						}
					}),
				)
			})
		})
	})
}

func explicitBadge() ui.Element {
	return ui.Box().Style(
		mygostyle.Width(15), mygostyle.Height(15),
		mygostyle.Radius(radiusInner), mygostyle.Background(adaptiveInk.Faint.Alpha(0.35)),
		mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center),
	).Children(func() {
		ui.Text("E").Style(mygostyle.FontSize(9.5), mygostyle.FontWeight(700), mygostyle.TextColor(adaptiveInk.Fg))
	})
}

// tileFacts is a tile's line of facts: an album's artist and year, an
// artist's genre.
func tileFacts(h client.SearchHit) []string {
	var out []string
	if h.Type == "artist" {
		if h.Genre != "" {
			out = append(out, h.Genre)
		}
		return out
	}
	if h.ArtistName != "" {
		out = append(out, h.ArtistName)
	}
	if h.Type == "album" {
		if label := releaseKindBadge(h); label != "" {
			out = append(out, label)
		}
	}
	if len(h.ReleaseDate) >= 4 {
		out = append(out, h.ReleaseDate[:4])
	}
	return out
}

// releaseKindBadge returns a concise release-type tag for an album tile.
// When the backend provided the native Apple Music shelf (ReleaseKind), it
// takes precedence over title-suffix heuristics so Live albums, Compilations,
// Appears On and un-hyphenated EPs (e.g. "ninelie EP") are labeled accurately.
func releaseKindBadge(h client.SearchHit) string {
	switch h.ReleaseKind {
	case domain.ArtistIncludeAlbums:
		return ""
	case domain.ArtistIncludeSingles:
		if kind, _ := store.AlbumKind(h.Name); kind == "EP" {
			return locales.KindEP()
		}
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(h.Name)), " ep") {
			return locales.KindEP()
		}
		return locales.KindSingle()
	case domain.ArtistIncludeLive:
		return locales.KindLive()
	case domain.ArtistIncludeCompilations:
		return locales.KindCompilation()
	case domain.ArtistIncludeAppearsOn:
		// Appears On only renders inside its dedicated shelf and already carries
		// the primary artist name, so repeating "Appears On" truncates the year.
		return ""
	}
	if kind, _ := store.AlbumKind(h.Name); kind != "Album" {
		return locales.MediaKind(kind)
	}
	return ""
}

// hitName is what a hit is called: an album's title without its kind's
// suffix (store.AlbumKind), as everywhere else.
func hitName(h client.SearchHit) string {
	if h.Type == "album" {
		_, name := store.AlbumKind(h.Name)
		return name
	}
	return h.Name
}

// hitFacts is a song card's line of facts: its artist, album and length.
func hitFacts(h client.SearchHit) []string {
	var out []string
	_, album := store.AlbumKind(h.AlbumName)
	for _, v := range []string{h.ArtistName, album} {
		if v != "" {
			out = append(out, v)
		}
	}
	if h.DurationMS > 0 {
		out = append(out, format.Duration(time.Duration(h.DurationMS)*time.Millisecond))
	}
	return out
}

// qualityHints names what a hit's audio traits promise, best lossless
// first, then Atmos, as the web console does.
func qualityHints(traits []string) []string {
	has := map[string]bool{}
	for _, t := range traits {
		has[t] = true
	}
	var out []string
	switch {
	case has["hi-res-lossless"]:
		out = append(out, "Hi-Res Lossless")
	case has["lossless"]:
		out = append(out, "Lossless")
	}
	if has["atmos"] {
		out = append(out, "Dolby Atmos")
	}
	return out
}

func localizeQualityHint(h string) string {
	switch h {
	case "Hi-Res Lossless":
		return locales.QualityHiResLossless()
	case "Lossless":
		return locales.QualityLossless()
	case "Dolby Atmos":
		return locales.QualityDolbyAtmos()
	default:
		return h
	}
}

// shortHints is the chip on a tile's cover: the best quality in short, and
// Atmos beside it on a tile wide enough.
func shortHints(traits []string, size float32) string {
	hints := qualityHints(traits)
	if len(hints) > 1 && size < 180 {
		hints = hints[:1]
	}
	for i, h := range hints {
		switch h {
		case "Hi-Res Lossless":
			hints[i] = locales.QualityHiRes()
		case "Lossless":
			hints[i] = locales.QualityLossless()
		case "Dolby Atmos":
			hints[i] = locales.QualityAtmos()
		}
	}
	return strings.Join(hints, " · ")
}

func hitPalette(h client.SearchHit) Palette {
	return ParsePalette(h.ArtworkBgColor, h.ArtworkTextColor1, h.ArtworkTextColor2, h.ArtworkTextColor3, h.ArtworkTextColor4)
}

// skeletonGroups stand for the first answer of a term while it loads: the
// overview's albums and songs at the sizes and counts they will take.
func skeletonGroups(width float32) {
	ui.Column().Style(mygostyle.Gap(32)).Children(func() {
		ui.Column().Key("albums").Style(mygostyle.Gap(14)).Children(func() {
			skeleton(72, 14).Style(mygostyle.Margin(8, 0))
			skeletonTiles(width, 0)
		})
		ui.Column().Key("songs").Style(mygostyle.Gap(14)).Children(func() {
			skeleton(64, 14).Style(mygostyle.Margin(8, 0))
			cols := songColumns(width)
			cw := (width - songGap*float32(cols-1)) / float32(cols)
			ui.Row().Style(mygostyle.Width(width), mygostyle.Wrap(true), mygostyle.Gap(songGap)).Children(func() {
				for i := range overviewCount("songs", width) {
					ui.Row().Key(i).Style(
						mygostyle.Width(cw), mygostyle.Height(songHeight), mygostyle.Padding(padTile),
						mygostyle.Gap(12), mygostyle.Radius(radiusTile), mygostyle.Align(mygostyle.Center),
						mygostyle.Background(adaptiveInk.Raise), mygostyle.BorderWidth(1), mygostyle.BorderColor(adaptiveInk.Line),
					).Children(func() {
						skeleton(songHeight-2*padTile, songHeight-2*padTile).Style(mygostyle.Radius(radiusControl))
						ui.Column().Style(mygostyle.Grow(1), mygostyle.Gap(8)).Children(func() {
							skeleton(float32(110+(i*37)%60), 10)
							skeleton(float32(150+(i*53)%70), 8)
						})
					})
				}
			})
		})
	})
}

// skeletonTiles is a row of tiles while they load; n 0 fills the row.
func skeletonTiles(width float32, n int) {
	size := tileSize(width, 0)
	if fit := tileColumns(width); n == 0 || n > fit {
		n = fit
	}
	ui.Row().Style(mygostyle.Gap(tileGap)).Children(func() {
		for i := range n {
			ui.Column().Key(i).Style(mygostyle.Width(size), mygostyle.Gap(10)).Children(func() {
				skeleton(size, size).Style(mygostyle.Radius(radiusCover))
				skeleton(size*0.7, 10)
				skeleton(size*0.45, 8)
			})
		}
	})
}

// skeletonMoreRows is how many placeholder rows a focused search subtab shows
// while its next page loads.
func skeletonMoreRows(g string) int {
	if g == "songs" {
		return 4
	}
	return 2
}

// skeletonMoreHeight estimates the vertical height of skeletonMoreGrid at width
// so auto-pagination triggers at the same real-content threshold.
func skeletonMoreHeight(g string, width float32) float32 {
	rows := float32(skeletonMoreRows(g))
	if g == "songs" {
		return rows*songHeight + (rows-1)*songGap
	}
	sz := tileSize(width, 0)
	return rows*(sz+48) + (rows-1)*24 + 10
}

func (a *App) skeletonTileCard(slot int, round bool, sizeFn func() float32, withMotion bool, stageExiting *ui.Signal[bool]) {
	radius := float32(radiusCover)
	if round {
		radius = radiusFull
	}
	titleFrac := float32(0.58 + float64((slot*17)%22)/100.0)
	subFrac := float32(0.38 + float64((slot*23)%18)/100.0)
	tileAttrs := []mygostyle.Attr{
		mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(sizeFn()) }),
		mygostyle.Gap(10),
	}
	if round {
		tileAttrs = append(tileAttrs, mygostyle.Align(mygostyle.Center))
	}
	if withMotion {
		tileAttrs = append(tileAttrs, a.skeletonMotion(stageExiting))
	}
	ui.Column().Key(slot).Style(tileAttrs...).Children(func() {
		skeleton(1, 1).Style(
			mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(sizeFn()) }),
			mygostyle.Height(func() mygostyle.Length { return mygostyle.Px(sizeFn()) }),
			mygostyle.Radius(radius),
		)
		skeleton(1, 10).Style(
			mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(sizeFn() * titleFrac) }),
		)
		if !round {
			skeleton(1, 8).Style(
				mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(sizeFn() * subFrac) }),
			)
		}
	})
}

func (a *App) skeletonSongCard(slot int, cwFn func() float32, withMotion bool, stageExiting *ui.Signal[bool]) {
	cardAttrs := []mygostyle.Attr{
		mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(cwFn()) }),
		mygostyle.Height(songHeight), mygostyle.Padding(padTile),
		mygostyle.Gap(12), mygostyle.Radius(radiusTile), mygostyle.Align(mygostyle.Center),
		mygostyle.Background(adaptiveInk.Raise), mygostyle.BorderWidth(1), mygostyle.BorderColor(adaptiveInk.Line),
	}
	if withMotion {
		cardAttrs = append(cardAttrs, a.skeletonMotion(stageExiting))
	}
	ui.Row().Key(slot).Style(cardAttrs...).Children(func() {
		skeleton(songHeight-2*padTile, songHeight-2*padTile).Style(mygostyle.Radius(radiusControl))
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Gap(8)).Children(func() {
			skeleton(float32(110+(slot*37)%60), 10)
			skeleton(float32(150+(slot*53)%70), 8)
		})
	})
}

// skeletonMoreGrid renders shimmering placeholders matching group g's real
// grid geometry when a focused subtab has no loaded hits yet.
func skeletonMoreGrid(g string, width func() float32) {
	rows := skeletonMoreRows(g)
	if g == "songs" {
		colsFn := func() int { return songColumns(width()) }
		cwFn := func() float32 {
			w := width()
			return gridCellWidth(w, songGap, songColumns(w))
		}
		ui.DynamicOn(colsFn, func(cols int) {
			count := rows * cols
			ui.Row().Key("sk-songs").Style(
				mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(width()) }),
				mygostyle.Wrap(true), mygostyle.Gap(songGap),
			).Children(func() {
				var dummy App
				for i := range count {
					dummy.skeletonSongCard(i+1, cwFn, false, nil)
				}
			})
		})
		return
	}

	round := g == "artists"
	colsFn := func() int { return tileColumns(width()) }
	sizeFn := func() float32 { return tileSize(width(), 0) }
	ui.DynamicOn(colsFn, func(cols int) {
		count := rows * cols
		ui.Row().Key("sk-tiles").Style(
			mygostyle.Width(func() mygostyle.Length { return mygostyle.Px(width()) }),
			mygostyle.Wrap(true), mygostyle.GapX(tileGap), mygostyle.GapY(24),
		).Children(func() {
			var dummy App
			for i := range count {
				dummy.skeletonTileCard(i+1, round, sizeFn, false, nil)
			}
		})
	})
}

// openSongCard opens a clicked song card's active job, downloaded place, or
// parent album page when its URL carries an album id, else downloads it.
func (a *App) openSongCard(h client.SearchHit, mark store.MarkState, job string) {
	switch mark {
	case store.MarkActive:
		if job != "" {
			a.OpenJob(job)
			return
		}
	case store.MarkDone:
		a.openSongPlace(h, job)
		return
	}
	if u, err := applemusic.ParseWithAlbumTrackMode(h.URL, "album"); err == nil && u.Type == applemusic.TypeAlbum && u.ID != "" {
		a.OpenAlbum(client.SearchHit{
			Type: "album", ID: u.ID, Name: firstNonEmptyStr(h.AlbumName, h.Name), ArtistName: h.ArtistName, ArtistID: h.ArtistID,
			ArtworkURL: h.ArtworkURL, ArtworkBgColor: h.ArtworkBgColor, ArtworkTextColor1: h.ArtworkTextColor1,
			ArtworkTextColor2: h.ArtworkTextColor2, ArtworkTextColor3: h.ArtworkTextColor3, ArtworkTextColor4: h.ArtworkTextColor4,
		})
		return
	}
	a.download(h)
}

// openSongPlace opens what a song in the library opens: the run this app
// finished for it, else its album's page.
func (a *App) openSongPlace(h client.SearchHit, job string) {
	if job != "" {
		a.OpenJob(job)
		return
	}
	if r := a.Store.HitRecord(h); r != nil && r.Kind == domain.ResourceAlbum {
		a.OpenAlbum(client.SearchHit{Type: "album", ID: r.ID, Name: h.AlbumName, ArtistName: h.ArtistName, ArtistID: h.ArtistID, ArtworkURL: h.ArtworkURL,
			ArtworkBgColor: h.ArtworkBgColor, ArtworkTextColor1: h.ArtworkTextColor1, ArtworkTextColor2: h.ArtworkTextColor2,
			ArtworkTextColor3: h.ArtworkTextColor3, ArtworkTextColor4: h.ArtworkTextColor4, Resource: r})
	}
}
