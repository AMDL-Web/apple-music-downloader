package ui

import (
	"math"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/textmorph"
	"amdl/apps/desktop/internal/widgets"
)

// Sleeve coordinates are relative to their center. Size and radius are
// in screen DIPs, even when the underlying artwork is scaled.
type replayArtPose struct{ x, y, size, angle, radius float32 }

func replayFanPose(i, n int, side float32) replayArtPose {
	pose := replayArtPose{size: side, radius: side * .075}
	if i == 0 {
		if n == 2 {
			pose.x = side * .22
		}
		return pose
	}
	dir := float32(-1)
	if i == 2 {
		dir = 1
	}
	pose.x = dir * side * .61
	pose.y = side * .045
	pose.angle = dir * 12
	pose.size = side * .84
	pose.radius *= .84
	if n == 2 {
		pose.x = -side * .34
	}
	return pose
}

func (a *App) replaySleeve(url string, video func() *ui.VideoPlayer, side float32, px int, radius func() float32) ui.Element {
	img := a.peekArtOrPreview(url, px)
	return widgets.ShowCover(func() widgets.Cover {
		var motion *ui.VideoPlayer
		if video != nil && a.Motion != nil && !a.NoMotion {
			motion = video()
		}
		return widgets.Cover{
			Image: img, ArtTemplate: url, ArtPx: px, HoldArt: a.holdArt, ArtKey: artKey, UpdateArtSource: a.updateArtSource,
			Placeholder: s.RGB(54, 49, 62), Size: side, Radius: radius(), Color: 1,
			Border: replayWhite.Alpha(.14), Video: motion, HoldVideo: a.holdMotion,
		}
	})
}

type replayLayout struct {
	w, h, unit float32
	wide       bool
}

func newReplayLayout(sz ui.Size) replayLayout {
	w, h := sz.Width, sz.Height
	return replayLayout{w: w, h: h, unit: max(.56, min(w/1280, h/800, 1.95)), wide: w >= 860 && w > h*1.08}
}

func replayChapterArt(sl *replayHighlightSlide, focus int) []string {
	if sl.Kind == slideMonthlyArtists && len(sl.MonthlyArtists) > 0 {
		return []string{sl.MonthlyArtists[sl.monthIndex(focus)].ArtworkURL}
	}
	switch sl.Kind {
	case slideCover:
		return sl.CoverArtworks
	case slideOutro:
		return sl.OutroArtworks
	case slideTopAlbum, slideTopSong, slideTopListener, slideTopArtist, slideIntro, slideMonthlyArtists:
		if sl.PrimaryArtwork != "" {
			return []string{sl.PrimaryArtwork}
		}
	}
	return nil
}

func replayArtResolution(url string, slides []replayHighlightSlide, wide bool) int {
	for i := range slides {
		if slides[i].PrimaryArtwork == url && !slides[i].FixedColor {
			return 720
		}
	}
	if wide {
		return 512
	}
	return 320
}

func (pose replayArtPose) interpolate(end replayArtPose, t float32) replayArtPose {
	lerp := textmorph.Lerp
	return replayArtPose{x: lerp(pose.x, end.x, t), y: lerp(pose.y, end.y, t), size: lerp(pose.size, end.size, t), angle: lerp(pose.angle, end.angle, t), radius: lerp(pose.radius, end.radius, t)}
}

func (l replayLayout) position(sl *replayHighlightSlide, url string, focus int) (replayArtPose, bool) {
	if sl == nil || url == "" {
		return replayArtPose{}, false
	}
	arts := replayChapterArt(sl, focus)
	i := slices.Index(arts, url)
	if i < 0 {
		return replayArtPose{}, false
	}
	w, h, u := l.w, l.h, l.unit
	p := replayArtPose{x: w * .5, y: h * .5}
	switch sl.Kind {
	case slideCover:
		side := min(w*.206, h*.45)
		center := ui.Point{X: w * .687, Y: h * .5}
		if !l.wide {
			side = min(w*.35, h*.28)
			center = ui.Point{X: w * .48, Y: h * .36}
		}
		p = replayFanPose(i, len(arts), side)
		p.x += center.X
		p.y += center.Y
	case slideIntro:
		p.x = w * .48
		p.size = 116 * u
		p.y = h * .255
		p.radius = p.size * .5
	case slideTopArtist, slideTopAlbum, slideTopSong, slideTopListener:
		p.size = min(w*.394, h*.688)
		p.x = w * .287
		if sl.Kind == slideTopListener || sl.Kind == slideTopSong {
			p.x = w * .69
		}
		if !l.wide {
			p.size = min(w*.6, h*.377)
			p.x = w * .47
			p.y = h * .306
		}
		p.radius = p.size * .066
		switch sl.Kind {
		case slideTopArtist:
			p.radius = p.size * .5
		case slideTopListener:
			p.radius = p.size * .135
			p.angle = 6
		case slideTopAlbum:
			p.size *= .94
			p.angle = 4
		case slideTopSong:
			p.size *= .90
			p.angle = -7
		}
	case slideMonthlyArtists:
		p = l.monthPortrait()
	case slideOutro:
		side := min(w*.20, h*.31)
		if !l.wide {
			side = min(w*.31, h*.255)
		}
		p.y = h * .355
		p.x = w * .479
		mid := (float32(len(arts)) - 1) * .5
		off := float32(i) - mid
		p.angle = off * 10
		p.x += off * side * .72
		p.y += float32(math.Abs(float64(off))) * side * .079
		p.size = side * (1 - float32(math.Abs(float64(off)))*.085)
		p.radius = p.size * .07
	}
	return p, true
}

func (l replayLayout) monthPortrait() replayArtPose {
	p := replayArtPose{x: l.w * .286, y: l.h * .391, size: 268 * l.unit}
	if !l.wide {
		p.x = l.w * .47
		p.y = l.h * .23
		p.size = min(l.w*.29, l.h*.25)
	}
	p.radius = p.size / 2
	return p
}

type replayArtFrame struct {
	replayArtPose
	alpha float32
}

// Only one retained bitmap per URL. If the artist was already visible, the
// very same surface travels to its next place and changes corner radius.
// A static slot plus a fractional pose avoids rounding layout edges twice.
func (a *App) replayVisuals(l replayLayout) {
	r := &a.replay
	visible := func() []string {
		var urls []string
		add := func(u string) {
			if u != "" && !slices.Contains(urls, u) {
				urls = append(urls, u)
			}
		}
		fan := func(arts []string) {
			if len(arts) == 0 {
				return
			}
			for _, url := range arts[1:] {
				add(url)
			}
			add(arts[0])
		}
		// On resume or early dismissal, restore even sleeves which are not
		// part of the current chapter before the dashboard takes over.
		if r.origin.size > 0 && r.stage.Get() < 1 {
			_, slides, _ := a.activeHighlightSlide()
			if len(slides) > 0 {
				fan(slides[0].CoverArtworks)
			}
		}
		for _, sl := range a.replayVisibleChapters() {
			if sl.Kind == slideCover {
				fan(sl.CoverArtworks)
				continue
			}
			if sl.Kind == slideMonthlyArtists && r.monthMix.Get() < 1 {
				for _, u := range replayChapterArt(sl, r.monthFrom) {
					add(u)
				}
			}
			for _, url := range replayChapterArt(sl, r.monthFocus.Get()) {
				add(url)
			}
		}
		return urls
	}
	// Stable keys and order across parent repaints keep decoded artwork and
	// video players alive during a chapter handoff.
	ui.For(visible, func(url string) string { return url }, func(url string) {
		_, slides, _ := a.activeHighlightSlide()
		px := replayArtResolution(url, slides, l.w >= 860)
		const slot = float32(512)
		frame := ui.NewMemo(func() replayArtFrame {
			_, chapters, idx := a.activeHighlightSlide()
			if idx >= len(chapters) {
				return replayArtFrame{}
			}
			live := &chapters[idx]
			t := r.slideAnim.Get()
			focus := r.monthFocus.Get()
			dest, entering := l.position(live, url, focus)
			var from replayArtPose
			var leaving bool
			if t < 1 && r.slideFrom >= 0 && r.slideFrom < len(chapters) {
				from, leaving = l.position(&chapters[r.slideFrom], url, focus)
			}
			// The selected portrait keeps its real key during the next turn.
			// Keep both photos only while the focus itself is changing.
			if live.Kind == slideMonthlyArtists && r.monthMix.Get() < 1 && t == 1 {
				old, was := l.position(live, url, r.monthFrom)
				q := textmorph.Smoothstep(0, 1, r.monthMix.Get())
				if was && !entering {
					return replayArtFrame{old, 1 - q}
				}
				if entering && !was {
					return replayArtFrame{dest, q}
				}
			}
			pose, alpha := dest, float32(1)
			switch {
			case entering && leaving:
				pose = from.interpolate(dest, textmorph.Smoothstep(.215, .785, t))
			case entering:
				delay := float32(0)
				if live.Kind == slideOutro {
					delay = .04 * float32(slices.Index(live.OutroArtworks, url))
				}
				alpha = textmorph.Smoothstep(.36+delay, .81+delay, t)
				pose.size *= .865 + .135*alpha
				pose.y += float32(r.slideDir) * 53 * l.unit * (1 - alpha)
			case leaving:
				delay := float32(0)
				if prev := chapters[r.slideFrom]; prev.Kind == slideOutro {
					delay = .04 * float32(slices.Index(prev.OutroArtworks, url))
				}
				alpha = textmorph.Smoothstep(.36+delay, .81+delay, 1-t)
				pose = from
				pose.size *= .865 + .135*alpha
				pose.y -= float32(r.slideDir) * 53 * l.unit * (1 - alpha)
			default:
				alpha = 0
			}
			if reveal := r.stage.Get(); reveal < 1 {
				source := r.origin
				if len(chapters) > 0 && source.size > 0 {
					if i := slices.Index(chapters[0].CoverArtworks, url); i >= 0 {
						fan := replayFanPose(i, len(chapters[0].CoverArtworks), source.size)
						fan.x += source.x
						fan.y += source.y
						if !entering && !leaving {
							return replayArtFrame{fan, 1 - textmorph.Smoothstep(.17, .63, reveal)}
						}
						alpha = textmorph.Lerp(1, alpha, textmorph.Smoothstep(.1, .56, reveal))
						pose = fan.interpolate(pose, textmorph.Smoothstep(0, 1, reveal))
						return replayArtFrame{pose, alpha}
					}
				}
				alpha *= textmorph.Smoothstep(.39, .90, reveal)
				pose.size *= .78 + .22*textmorph.Smoothstep(0, 1, reveal)
			}
			return replayArtFrame{pose, alpha}
		})
		el := ui.Box().Key(url).PassThrough(true).Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Width(slot), s.Height(slot),
			ui.LivePose(func() s.Transform {
				p := frame.Get()
				return s.Transform{X: p.x - slot*.5, Y: p.y - slot*.5, Scale: max(.001, p.size/slot), Rotate: p.angle}
			}), ui.LiveOpacity(func() float32 { return frame.Get().alpha }))
		el.Children(func() {
			a.replaySleeve(url, func() *ui.VideoPlayer {
				_, sls, i := a.activeHighlightSlide()
				if len(sls) > 0 && a.replay.highlightsOpen && sls[i].PrimaryArtwork == url && sls[i].MotionVideoURL != "" {
					return a.motionPlayer(sls[i].MotionVideoURL)
				}
				return nil
			}, slot, px, func() float32 { p := frame.Get(); return p.radius * slot / max(1, p.size) })
		})
	})
}
