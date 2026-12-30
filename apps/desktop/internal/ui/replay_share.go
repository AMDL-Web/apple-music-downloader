package ui

import (
	"runtime"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

const (
	replayShareGap           = 12
	replayShareActionsHeight = 56
	replayShareMotion        = 220 * time.Millisecond
)

// Keep Apple's 1080 × 1920 image intact. Measure once in 9 × 16 units,
// so the poster, skeleton and controls share both edges at every size.
func (a *App) replayPosterWidth(c *ui.Context) float32 {
	size, in := c.Size().Get(), a.dialogInsets(c)
	w := size.Width - in.Left - in.Right
	h := size.Height - in.Top - in.Bottom - replayShareGap - replayShareActionsHeight
	return 9 * float32(max(1, int(min(w/9, h/16, 48))))
}

func (a *App) replayShareBlur() float64 {
	if v := a.replay.shareBlur; v != nil {
		if r := float64(v.Get()) * 9; r > .1 {
			return r
		}
	}
	return 0
}

// The poster and its action bar are the only surfaces. DialogBase owns
// focus, outside clicks and Escape, including when opened inside the reel.
func (a *App) replayShareDialog() {
	a.ensureSignals()
	c := ui.Current()
	anim := ui.Animation{Duration: replayShareMotion, Ease: uikit.RevealEase}
	if runtime.GOOS != "js" {
		a.replay.shareBlur = ui.NewAnimated(0, anim)
	}
	ui.Watch(a.sig.replayShareOpen.Get, func(open, _ bool) {
		if !open {
			// Escape and outside clicks dismiss the MyGo layer directly.
			// Also release the reel gesture lock and ignore late responses.
			a.closeReplayShare()
		}
		if v := a.replay.shareBlur; v != nil {
			target := float32(0)
			if open && !c.Preferences().ReduceTransparency {
				target = 1
			}
			if a.replayReduceMotion() {
				v.Jump(target)
			} else {
				v.Animate(target, a.tune.slowed(anim))
			}
		}
	})
	a.dialogLayer(a.sig.replayShareOpen, func(back, panel ui.Element) {
		width := ui.NewMemo(func() float32 { return a.replayPosterWidth(c) })
		// Composite only the scrim, not the glass controls above it. That
		// preserves the prism's dither and lets the bar sample the live backdrop.
		back.Style(s.Background(s.Transparent))
		replayShareTint(back, s.RGBA(0, 0, 0, .53))
		gone := s.Of(s.Opacity(0), s.Scale(.97))
		panel.Key("replay-share").Label(locales.ReplayExportCard()).Style(
			s.Width(func() s.Length { return s.Px(width.Get()) }), s.Gap(replayShareGap),
			a.presenceMotion(s.Of(s.Enter(gone), s.Exit(gone)), &ui.Transition{Animation: anim, Opacity: true, Pose: true}),
		)
		panel.Children(func() {
			poster := ui.Box().Key("replay-share-poster").Style(s.Width(s.Fill), s.Height(func() s.Length { return s.Px(width.Get() * 16 / 9) }))
			a.noteReplayLayoutEl("replay-share-poster", poster)
			poster.Children(func() {
				widgets.ShowSoftShadowStatic(widgets.SoftShadow{OffsetY: 12, Blur: 38, Radius: radiusCover, Color: s.RGBA(0, 0, 0, .36)})
				ui.Box().Style(replayFill(), s.Background(adaptiveInk.Dialog), s.Radius(radiusCover), s.Overflow(s.Clip)).Children(func() { a.replaySharePoster(width) })
			})
			a.replayShareActions(width.Get)
		})
	})
}

// Mix against the live surface in float and dither once, just like the
// wallpaper toolbar. Fixed-point alpha would quantize the dark gradient.
func replayShareTint(el ui.Element, tint s.Color) {
	values := uikit.WallpaperGlassFill.NewValues()
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		values.Color(uikit.WgfTint, p.Theme().Resolve(tint))
		uikit.WallpaperGlassFill.Draw(p, r, shader.Options{Values: values})
	})
}

func (a *App) replaySharePoster(width ui.Reader[float32]) {
	// Keep the same image and loading layers while the request resolves.
	// A retry only replaces the hold and its subscription.
	src := ui.NewSignal[ui.ImageSource](nil)
	ui.Watch(func() string {
		_ = a.sig.revReplayUI.Get()
		return a.replay.shareURL
	}, func(url, _ string) {
		if url == "" || a.Art == nil {
			src.Set(nil)
			return
		}
		// Only precompute mip levels for the initial display. Resizing
		// redraws this same full-resolution hold at the live scale.
		fit := int(width.Peek() * ui.Current().Scale().Peek())
		img, release := a.Art.HoldPoster(url, fit)
		if release != nil {
			ui.OnCleanup(release)
		}
		if img != nil {
			ui.Watch(img.Get, func(v, _ ui.ImageSource) { src.Set(v) })
		}
	})
	message := func() string {
		_ = a.sig.revReplayUI.Get()
		return a.replay.shareErr
	}
	ui.Show(func() bool { return src.Get() == nil && message() == "" }, func() {
		ui.Box().Style(replayFill(), s.Background(adaptiveInk.Track), uikit.SkeletonPulse()).Label(locales.ReplayExporting())
	})
	ui.Show(func() bool { return src.Get() != nil }, func() {
		el := ui.Box().Style(replayFill(), a.fadeMotion(uikit.FadeEnter))
		ui.Watch(src.Get, func(_, _ ui.ImageSource) { el.Repaint() })
		el.Draw(func(p *ui.Painter, r ui.Rect) {
			image := src.Peek()
			if b, ok := image.(*ui.Bitmap); ok && runtime.GOOS != "js" && p.Scale() > 1 {
				if w, h := b.Size(); w*16 == h*9 {
					replayPosterPreview.Draw(p, r, shader.Options{Images: [4]*ui.Bitmap{b}})
					return
				}
			}
			p.Image(image, r, ui.Contain)
		})
	})
	ui.Show(func() bool { return message() != "" }, func() {
		ui.Column().Style(replayFill(), s.Align(s.Center), s.Justify(s.Center), s.Padding(padCard), s.Gap(16), a.fadePresence()).Children(func() {
			ui.Text(message).Tooltip(message).Style(s.FontSize(13), s.TextColor(adaptiveInk.Fg), s.TextAlign(s.Center), s.MaxLines(5), s.Ellipsis("…"))
			button(buttonPlain, locales.ActionRetry(), nil).OnClick(func() {
				a.requestReplayShare(a.replay.sharePeriodID, a.replay.shareAssetKind)
			})
		})
	})
}

func (a *App) replayShareActions(width func() float32) {
	// Match the single-line home field. The end caps, button wells and
	// shadow share the same centers, including on the compact icon row.
	const (
		barRadius = replayShareActionsHeight / 2
		wellSize  = replayShareActionsHeight - 2*padField
	)
	c := ui.Current()
	bar := ui.Box().Key("replay-share-actions").Style(s.Width(s.Fill), s.Height(replayShareActionsHeight))
	a.noteReplayLayoutEl("replay-share-actions", bar)
	bar.Children(func() {
		widgets.ShowSoftShadowStatic(widgets.SoftShadow{OffsetY: 8, Blur: 24, Radius: barRadius, Color: s.RGBA(0, 0, 0, .22)})
		// Only the bar samples the backdrop. Keep all input elements alive
		// when appearance, transparency preferences or the theme change.
		ui.DynamicOn(func() bool {
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			return a.wallpaperCards() && !c.Preferences().ReduceTransparency
		}, func(translucent bool) {
			bg := ui.Box().PassThrough(true).Style(replayFill(), s.Radius(barRadius))
			if translucent && runtime.GOOS != "js" {
				bg.Style(s.Overflow(s.Clip)).Material(glass.Glass{}).Children(func() {
					// The reel is dark even when the toolbar uses light ink tokens.
					tint := s.LightDark(s.RGBA(255, 255, 255, .42), s.RGBA(225, 225, 235, .044))
					values := replayActionSheen.NewValues()
					color := replayActionSheen.Uniform("Tint")
					ui.Box().Style(replayFill()).Draw(func(p *ui.Painter, r ui.Rect) {
						values.Color(color, p.Theme().Resolve(tint))
						replayActionSheen.Draw(p, r, shader.Options{Values: values})
					})
				})
			} else if translucent {
				bg.Style(s.Background(adaptiveInk.Raise2), s.BorderWidth(1), s.BorderColor(adaptiveInk.Line2))
			} else {
				bg.Style(s.Background(adaptiveInk.Dialog))
			}
		})
		ui.Row().Style(replayFill(), s.Padding(padField), s.Gap(6), s.Align(s.Center)).Children(func() {
			off := func() bool {
				_ = a.sig.revReplayUI.Get()
				return a.Act == nil || a.replay.shareURL == ""
			}
			copied := ui.NewSignal(false)
			var cancel func()
			ui.OnCleanup(func() {
				if cancel != nil {
					cancel()
				}
			})
			ui.DynamicOn(func() bool { return width() < 252 }, func(compact bool) {
				label := locales.ReplayShare()
				if compact {
					label = ""
				}
				uikit.Button(uikit.ButtonPill, label, icUpload).Key("replay-share-open").Label(locales.ReplayShare()).Tooltip(locales.ReplayShare()).
					Style(s.Grow(1), s.Height(s.Fill), s.Padding(0, 10), s.Radius(wellSize/2)).Disabled(off).OnClick(func() {
					if !off() {
						a.Act.OpenURL(a.replay.shareURL)
					}
				})
				ui.DynamicOn(copied.Get, func(done bool) {
					text, ic := locales.ActionCopyLink(), icLink
					if done {
						text, ic = locales.ActionCopied(), icCheck
					}
					visible := text
					if compact {
						visible = ""
					}
					uikit.ButtonRooms(buttonPlain, visible, ic, false, locales.ActionCopyLink(), locales.ActionCopied()).Key("replay-share-copy").Label(text).Tooltip(text).
						Style(s.Grow(1), s.Height(s.Fill), s.Padding(0, 6), s.Radius(wellSize/2), s.BorderWidth(0), s.Background(s.Transparent), s.Hover(s.Background(adaptiveInk.Wash))).Disabled(off).OnClick(func() {
						if off() {
							return
						}
						a.Act.CopyText(a.replay.shareURL)
						copied.Set(true)
						if cancel != nil {
							cancel()
						}
						cancel = c.After(2*time.Second, func() { copied.Set(false) })
					})
				})
			})
			button(buttonPlain, "", icCross).Key("replay-share-close-x").Label(locales.ActionClose()).Tooltip(locales.ActionClose()).
				Style(s.Width(wellSize), s.Height(s.Fill), s.Radius(wellSize/2), s.BorderWidth(0), s.Padding(0), s.Background(adaptiveInk.Wash), s.Hover(s.Background(adaptiveInk.Track))).
				OnClick(a.closeReplayShare)
		})
	})
}

var replayPosterPreview, replayActionSheen *shader.Shader

func init() {
	if runtime.GOOS == "js" {
		return
	}
	// Interpolate slow ramps in the 8-bit PNG at Retina scale. Any
	// high-contrast neighbour (a letter, logo or cover edge) cancels the
	// filter. The link and original image are never modified.
	replayPosterPreview = widgets.MustCompileBackdrop(`package main

func Fragment(dst vec4, pos vec2) vec4 {
	size := image0Size()
	uv := clamp(pos / rectSize() * size, vec2(0.5), size - vec2(0.5))
	c := image0Sample(uv)
	x := vec2(8.0, 0)
	y := vec2(0, 8.0)
	a := image0Sample(uv - x)
	b := image0Sample(uv + x)
	d := image0Sample(uv - y)
	e := image0Sample(uv + y)
	span := max(max(abs(a-c), abs(b-c)), max(abs(d-c), abs(e-c)))
	change := max(max(span.r, span.g), max(span.b, span.a))
	weight := 1.0 - smoothstep(3.0/255.0, 7.0/255.0, change)
	return finishBackdrop(mix(c, (a+b+c+d+e)*0.2, weight), dst.xy)
}
`)

	// Let the top left of the glass catch a little more of the light.
	// Transpose dst.yx when compositing over backdropAt(pos) so this pass does
	// not share the underlying backdrop's IGN phase.
	replayActionSheen = widgets.MustCompileBackdrop(`package main

var Tint vec4
func Fragment(dst vec4, pos vec2) vec4 {
	alpha := Tint.a + (0.5 - dot(pos / rectSize(), vec2(0.28, 0.72))) * 0.068
	bg := backdropAt(pos)
	return finishBackdrop(vec4(Tint.rgb * alpha, alpha) + bg * (1 - alpha), dst.yx)
}
`)
}
