package ui

import (
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// wallDrop is how far below their place the recent covers are as they go
// out and come back (wallShown).
const wallDrop = 14

// wallShown is how much the queue's recent covers show under a hero's
// page: coming in, they sink and fade over the first part of the way, as
// the page's parts start to show (inParts) and a little after; going out,
// they rise back into their row over the whole way the page's parts have
// left them, from outParts down, landing as the flight ends.
func (f *flight) wallShown() float32 {
	if f.out {
		return 1 - smoothstep(0, outParts, f.q)
	}
	return 1 - smoothstep(0, inParts+0.15, f.q)
}

// flightCopies builds over the album page the copy of each text of it
// that morphs and shows in its match's lines (flyText): its match built
// again where it is, as wide, then moved and scaled towards the page's
// text, its color turning to the page's; the quality tag's box as it
// morphs (flyTags), from its match's place, size, gilt and color to the
// page's, the one's text fading out in it as the other's fades in; and the
// label as it swaps (flyLabel). Where they have not moved, they are their
// matches, drawn as those are.
func (a *App) flightCopies() {
	a.ensureSignals()
	c := ui.Current()
	f := &a.fly
	ui.Show(func() bool {
		_ = a.sig.fly.Get()
		return f.moving
	}, func() {
		over := ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0)).PassThrough(true)
		origin := func() ui.Rect {
			o := over.LayoutBounds()
			if f.growing() {
				// Where the surface carries the layer in this frame, not where it
				// did in the frame before.
				ridePrev := f.laidRide()
				o.X, o.Y = o.X-ridePrev.X+f.ride.X, o.Y-ridePrev.Y+f.ride.Y
			}
			return o
		}
		gilt := func(hi bool) float32 {
			if hi {
				return 1
			}
			return 0
		}
		over.Children(func() {
			// 1. Quality tag morph (mounted once per flight/pair, animated reactively).
			type tagCopyKey struct {
				active   bool
				fromText string
				toText   string
			}
			ui.DynamicOn(func() tagCopyKey {
				_ = a.sig.fly.Get()
				if !f.moving || f.paired[partTag] != morphs {
					return tagCopyKey{}
				}
				return tagCopyKey{active: true, fromText: f.src[partTag].text, toText: f.tag.text}
			}, func(tk tagCopyKey) {
				if !tk.active {
					return
				}
				tFn := func() float32 {
					_ = a.sig.fly.Get()
					return f.travel()
				}
				expandFn := func() float32 {
					_ = a.sig.fly.Get()
					return f.tagExpand()
				}
				goldAndFg := func() (float32, style.Color) {
					_ = a.sig.fly.Get()
					t := f.travel()
					dark := a.isDark(c)
					src, dst := f.src[partTag], f.tag
					g := lerp(gilt(src.hi), gilt(dst.hi), t)
					fg := mixResolved(src.color, dst.fg, t, dark)
					if fg.A == 0 {
						fg = resolveColor(adaptiveInk.Muted, dark)
					}
					return g, fg
				}
				inkFn := func() style.Color {
					g, fg := goldAndFg()
					return mixResolved(fg, style.Hex("#2a2210"), g, a.isDark(c))
				}
				box := ui.Row().Key("tag-copy").Style(
					style.Height(18), style.Padding(0, 6, 0, 6), style.Radius(radiusInner), style.Align(style.Center), style.NoShrink(true),
					style.Position(style.Absolute),
					style.Left(func() style.Length {
						_ = a.sig.fly.Get()
						o, t := origin(), f.travel()
						return style.Offset(lerp(f.src[partTag].box.X, f.tag.box.X, t) - o.X)
					}),
					style.Top(func() style.Length {
						_ = a.sig.fly.Get()
						o, t := origin(), f.travel()
						return style.Offset(lerp(f.src[partTag].box.Y, f.tag.box.Y, t) - o.Y)
					}),
					style.Width(func() style.Length {
						_ = a.sig.fly.Get()
						return style.Px(lerp(f.src[partTag].box.W, f.tag.box.W, f.tagExpand()))
					}),
					style.Overflow(style.Clip),
					style.Dynamic(func() style.Attr {
						g, fg := goldAndFg()
						var attrs []style.Attr
						if g > 0 {
							attrs = append(attrs, ui.GradientFill(ui.LinearGradient{
								Stops: []ui.GradientStop{
									{Color: style.Hex("#c9b27a").Alpha(g), At: 0},
									{Color: style.Hex("#e9d7a6").Alpha(g), At: 1},
								},
								Angle: 90,
							}))
						}
						if g < 1 {
							attrs = append(attrs, style.BorderWidth(1), style.BorderColor(fg.Alpha(0.3*(1-g))))
						}
						return style.Of(attrs...)
					}),
				)
				box.Children(func() {
					// Clip inside the pill's horizontal padding (leaving 2 DIP
					// of right overhang slack while staying 4 DIP clear of the
					// right border) so arriving tail units never touch the frame.
					ui.Box().Key("words").Style(
						style.Position(style.Absolute), style.Left(6), style.Right(4), style.Top(0), style.Bottom(0),
						style.Overflow(style.Clip),
					).Children(func() { tagMorph(tk.fromText, tk.toText, tFn, expandFn, inkFn) })
				})
			})

			// 1b. Shared trailing pills (ALAC integrity / codec fallback) glide
			// directly from their queue hero box to their album page box.
			for _, part := range []flightPart{partALAC, partFallback} {
				p := part
				type pillCopyKey struct {
					active bool
					text   string
					warn   bool
				}
				ui.DynamicOn(func() pillCopyKey {
					_ = a.sig.fly.Get()
					if !f.moving || f.paired[p] != flies {
						return pillCopyKey{}
					}
					return pillCopyKey{active: true, text: f.pills[p].text, warn: f.pills[p].hi}
				}, func(pk pillCopyKey) {
					if !pk.active {
						return
					}
					fgFn := func() style.Color {
						_ = a.sig.fly.Get()
						dark := a.isDark(c)
						col := mixResolved(f.src[p].color, f.pills[p].fg, f.travel(), dark)
						if col.A == 0 {
							return resolveColor(adaptiveInk.Muted, dark)
						}
						return col
					}
					var el ui.Element
					if pk.warn {
						el = warnTag(pk.text)
					} else {
						el = tagFn(pk.text, false, fgFn)
					}
					el.Key("pill-copy-"+strconv.Itoa(int(p))).Style(
						style.Position(style.Absolute),
						style.Left(func() style.Length {
							_ = a.sig.fly.Get()
							x, _ := f.pillPos(p)
							return style.Offset(x - origin().X)
						}),
						style.Top(func() style.Length {
							_ = a.sig.fly.Get()
							_, y := f.pillPos(p)
							return style.Offset(y - origin().Y)
						}),
					)
				})
			}

			// 2. Cover badges (hint & mark, mounted once per flight).
			a.flyBadges(origin)

			// 3. Recent wall covers under a hero's page (keyed by job ID so each
			// cover mounts once and updates opacity/pose reactively).
			ui.For(func() []string {
				_ = a.sig.fly.Get()
				if !f.moving || len(f.wall) == 0 {
					return nil
				}
				ids := make([]string, len(f.wall))
				for i := range f.wall {
					ids[i] = f.wall[i].id
				}
				return ids
			}, func(id string) string { return id }, func(id string) {
				findWall := func() (flightWall, bool) {
					for i := range f.wall {
						if f.wall[i].id == id {
							return f.wall[i], true
						}
					}
					return flightWall{}, false
				}
				w0 := ui.Untrack(func() flightWall {
					w, _ := findWall()
					return w
				})
				if w0.build == nil {
					return
				}
				ui.Box().Key("wall-"+id).Style(
					style.Position(style.Absolute),
					style.Left(func() style.Length {
						_ = a.sig.fly.Get()
						o := origin()
						if w, ok := findWall(); ok {
							return style.Offset(w.box.X - o.X)
						}
						return style.Offset(w0.box.X - o.X)
					}),
					style.Top(func() style.Length {
						_ = a.sig.fly.Get()
						o := origin()
						if w, ok := findWall(); ok {
							return style.Offset(w.box.Y - o.Y)
						}
						return style.Offset(w0.box.Y - o.Y)
					}),
					style.Width(func() style.Length {
						_ = a.sig.fly.Get()
						if w, ok := findWall(); ok {
							return style.Px(w.box.W)
						}
						return style.Px(w0.box.W)
					}),
					style.Height(func() style.Length {
						_ = a.sig.fly.Get()
						if w, ok := findWall(); ok {
							return style.Px(w.box.H)
						}
						return style.Px(w0.box.H)
					}),
					ui.LiveOpacity(func() float32 {
						_ = a.sig.fly.Get()
						return f.wallShown()
					}),
					ui.LivePose(func() style.Transform {
						_ = a.sig.fly.Get()
						if f.still {
							return style.Transform{}
						}
						return style.Transform{Y: wallDrop * (1 - f.wallShown())}
					}),
				).Children(w0.build)
			})

			// 4. Kicker label swap (mounted once per flight).
			type kickerSwapKey struct {
				active  bool
				srcText string
				dstText string
			}
			ui.DynamicOn(func() kickerSwapKey {
				_ = a.sig.fly.Get()
				if !f.moving || f.paired[partKicker] != swaps {
					return kickerSwapKey{}
				}
				return kickerSwapKey{active: true, srcText: f.src[partKicker].text, dstText: f.label.text}
			}, func(kk kickerSwapKey) {
				if !kk.active {
					return
				}
				placeKicker := func(el ui.Element, useDst bool) {
					el.Style(
						style.Position(style.Absolute),
						style.Left(func() style.Length {
							_ = a.sig.fly.Get()
							o, t := origin(), f.travel()
							return style.Offset(lerp(f.src[partKicker].box.X, f.label.box.X, t) - o.X)
						}),
						style.Top(func() style.Length {
							_ = a.sig.fly.Get()
							o, t := origin(), f.travel()
							return style.Offset(lerp(f.src[partKicker].box.Y, f.label.box.Y, t) - o.Y)
						}),
						style.Width(func() style.Length {
							_ = a.sig.fly.Get()
							if useDst {
								return style.Px(f.label.box.W)
							}
							return style.Px(f.src[partKicker].box.W)
						}),
						style.TextColor(func() style.Color {
							_ = a.sig.fly.Get()
							if useDst {
								return f.label.color
							}
							return f.src[partKicker].color
						}),
						ui.LiveOpacity(func() float32 {
							_ = a.sig.fly.Get()
							t := f.travel()
							if useDst {
								return unit((t - 0.4) / 0.4)
							}
							return 1 - unit((t-0.2)/0.4)
						}),
					)
				}
				placeKicker(label(kk.srcText), false)
				placeKicker(label(kk.dstText), true)
			})

			// 5. Morphing text parts (title, artist, etc.) mounted once per
			// flight and driven via GPU LivePose and reactive TextColor.
			for pIdx := range flightParts {
				part := flightPart(pIdx)
				type textCopyKey struct {
					mode    int // 0=none, 1=words, 2=single
					from    string
					text    string
					words   int
					srcSize float32
					dstSize float32
				}
				ui.DynamicOn(func() textCopyKey {
					_ = a.sig.fly.Get()
					if !f.moving {
						return textCopyKey{}
					}
					if w := f.words[part]; w != nil {
						return textCopyKey{
							mode:    1,
							from:    f.from,
							text:    f.src[part].text,
							words:   len(w.src),
							srcSize: f.src[part].size,
							dstSize: f.texts[part].size,
						}
					}
					if f.paired[part] != morphs || f.src[part].build == nil {
						return textCopyKey{}
					}
					tk := textCopyKey{mode: 2, from: f.from, text: f.src[part].text}
					if part == partArtist {
						tk.srcSize = f.src[part].size
						tk.dstSize = f.texts[part].size
					}
					return tk
				}, func(tk textCopyKey) {
					switch tk.mode {
					case 1:
						w0 := f.words[part]
						src0 := f.src[part]
						dst0 := f.texts[part]
						if w0 == nil {
							return
						}
						drawWords(part, w0, src0, dst0, func() bool { return a.isDark(c) }, func() bool {
							_ = a.sig.fly.Get()
							return f.own[part]
						}, func() (*wordFlight, flightSrc, flightText, ui.Rect, float32) {
							_ = a.sig.fly.Get()
							return f.words[part], f.src[part], f.texts[part], origin(), f.travel()
						})
					case 2:
						src0 := f.src[part]
						if src0.build == nil {
							return
						}
						// A clipped artist cannot use the page element mid-flight:
						// changing its width would reflow the adjacent tags. Keep
						// one copy, but change its native size and anchor together.
						useDst := func() bool {
							_ = a.sig.fly.Get()
							return f.texts[part].resizeArtist && f.travel() >= 0.5
						}
						anchor := func() ui.Rect {
							if useDst() {
								return f.texts[part].box
							}
							return f.src[part].box
						}
						var artistFullSrc, artistFullDst float32
						if part == partArtist && src0.size > 0 {
							artistFullSrc = c.ShapeText(src0.text, style.FontSize(src0.size), 0).Width
							if dst0 := f.texts[part]; dst0.size > 0 {
								artistFullDst = c.ShapeText(src0.text, style.FontSize(dst0.size), 0).Width
							}
						}
						ui.Box().Key(part).Style(
							style.Position(style.Absolute), style.Top(0), style.Left(0),
							ui.LiveOpacity(func() float32 {
								_ = a.sig.fly.Get()
								if f.own[part] {
									return 0
								}
								return 1
							}),
						).Children(func() {
							copyEl := src0.build().Style(
								style.Position(style.Absolute),
								style.Left(func() style.Length {
									return style.Offset(anchor().X - origin().X)
								}),
								style.Top(func() style.Length {
									return style.Offset(anchor().Y - origin().Y)
								}),
								style.Width(func() style.Length {
									_ = a.sig.fly.Get()
									src, dst, t := f.src[part], f.texts[part], f.travel()
									if part != partArtist || dst.box.W <= 0 {
										return style.Px(src.box.W)
									}
									if dst.resizeArtist && dst.advance.valid() {
										// Layout in the active font's coordinates so the
										// visible right edge follows the available room.
										w := lerp(src.box.W, dst.box.W, t) / dst.advance.scale(t, useDst())
										return style.Px(w)
									}
									sc := float32(1)
									if t > 0 && src.size > 0 {
										sc = lerp(1, dst.size/src.size, t)
									}
									return style.Px(artistFlightWidthMeasured(src, dst, t, sc, artistFullSrc, artistFullDst))
								}),
								style.TextColor(func() style.Color {
									_ = a.sig.fly.Get()
									return mixResolved(f.src[part].color, f.texts[part].color, f.travel(), a.isDark(c))
								}),
								ui.LivePose(func() style.Transform {
									_ = a.sig.fly.Get()
									t := f.travel()
									if t <= 0 {
										return style.Transform{}
									}
									return morphTextPose(c, f.src[part], f.texts[part], t, useDst())
								}),
							)
							if part == partArtist {
								copyEl.Style(style.FontSize(func() float32 {
									if useDst() {
										return f.texts[part].size
									}
									return f.src[part].size
								}))
								f.artistCopy = copyEl
								ui.OnCleanup(func() {
									if f.artistCopy == copyEl {
										f.artistCopy = ui.Element{}
									}
								})
							}
						})
					}
				})
			}
		})
	})
}

// flyBadges draws the badges of the cover the page flew from, its quality
// hint and its mark, each at its corner of the flying cover and as large as
// it was, fading out as the cover leaves it and, going out, in with the
// screen under it, whose own badges take over where these are when the
// flight ends.
func (a *App) flyBadges(origin func() ui.Rect) {
	f := &a.fly
	for _, p := range []flightPart{partHint, partMark} {
		part := p
		ui.Show(func() bool {
			_ = a.sig.fly.Get()
			return f.moving && f.src[partCover].ok && f.cover.W > 0 && f.src[partCover].box.W > 0 && f.src[part].ok && f.src[part].build != nil
		}, func() {
			build := f.src[part].build
			if build == nil {
				return
			}
			box := ui.Box().Key(part+flightParts).Style(
				style.Position(style.Absolute),
				style.Left(func() style.Length {
					_ = a.sig.fly.Get()
					from, src, t := f.src[partCover].box, f.src[part], f.lead()
					atX := lerp(from.X, f.cover.X, t)
					atW := lerp(from.W, f.cover.W, t)
					x := atX + src.box.X - from.X
					if src.box.X+src.box.W/2 > from.X+from.W/2 {
						x = atX + atW - (from.X + from.W - src.box.X)
					}
					return style.Offset(x - origin().X)
				}),
				style.Top(func() style.Length {
					_ = a.sig.fly.Get()
					from, src, t := f.src[partCover].box, f.src[part], f.lead()
					atY := lerp(from.Y, f.cover.Y, t)
					atH := lerp(from.H, f.cover.H, t)
					y := atY + atH - (from.Y + from.H - src.box.Y)
					return style.Offset(y - origin().Y)
				}),
				ui.LiveOpacity(func() float32 {
					_ = a.sig.fly.Get()
					t := f.lead()
					switch {
					case f.growing():
						return 1 - smoothstep(0.02, 0.3, t)
					case f.out:
						return f.underShown()
					default:
						return 1 - unit(t/0.35)
					}
				}),
			)
			// Do not wrap flying cover badges in Element.Blur: grow transitions
			// never blur flying parts, and Element.Blur renders its subtree into
			// an isolated transparent-black offscreen canvas that starves
			// glass.Glass{} badges (qualityHint / glass tile controls) of the
			// cover pixels behind them, causing a dark-gray flash during flight.
			box.Children(func() { build() })
		})
	}
}

// artistFlightWidth returns the unscaled layout width of the morphing
// single-line artist copy at progress t and scale s so its visual width glides
// smoothly between src.box.W and dst.box.W without colliding with sibling tags
// or introducing a spurious ellipsis on an untruncated artist.
func artistFlightWidth(src flightSrc, dst flightText, t, s float32) float32 {
	if src.size <= 0 || s <= 0 {
		return src.box.W
	}
	fullSrc := ui.ShapeText(src.text, style.FontSize(src.size), 0).Width
	var fullDst float32
	if dst.size > 0 {
		fullDst = ui.ShapeText(src.text, style.FontSize(dst.size), 0).Width
	}
	return artistFlightWidthMeasured(src, dst, t, s, fullSrc, fullDst)
}

func artistFlightWidthMeasured(src flightSrc, dst flightText, t, s, fullSrc, fullDst float32) float32 {
	if src.size <= 0 || s <= 0 {
		return src.box.W
	}
	if fullDst <= 0 && dst.size > 0 {
		fullDst = fullSrc * (dst.size / src.size)
	}
	srcTrunc := fullSrc > src.box.W+0.5
	if src.truncKnown {
		srcTrunc = src.truncated
	}
	dstTrunc := fullDst > dst.box.W+0.5
	if dst.truncKnown {
		dstTrunc = dst.truncated
	}
	untruncSrc := max(src.box.W, fullSrc) + 1
	if !srcTrunc && !dstTrunc {
		return untruncSrc
	}
	startVis := src.box.W
	if !srcTrunc {
		startVis = untruncSrc
	}
	endVis := dst.box.W
	if !dstTrunc {
		endVis = max(endVis, untruncSrc*(dst.size/src.size))
	}
	return lerp(startVis, endVis, t) / s
}

// sameText reports whether a text of the page and its match say the same,
// or one begins with the other, as a title with its " - Single" does.
func sameText(a, b string) bool {
	return a != "" && b != "" && (strings.HasPrefix(a, b) || strings.HasPrefix(b, a))
}
