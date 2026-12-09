package widgets

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Cover is an album cover. It colors in as its album downloads: Color 0
// shows it in grayscale, 1 in full color.
type Cover struct {
	Image ui.ImageSource
	// Placeholder fills the box until the image arrives: the album's
	// background color, or a neutral one.
	Placeholder s.Color
	Size        float32
	Radius      float32
	Color       float32
	// Dim darkens a grayscale cover, as a queued or failed job's.
	Dim float32
	// Jump shows Color at once rather than easing to it, for a caller that
	// moves it every frame, as the album page's flight does.
	Jump bool
	// Shadow is how much of a hero cover's large soft shadow it drops: 0
	// none, 1 all of it.
	Shadow float32
	// Border, when set (alpha > 0), draws a 1 DIP hairline outline over the
	// cover's rounded corners without shrinking the inner artwork box.
	Border s.Color
	// Video, when set, plays over the still: the motion cover, which fades
	// in once its first frame is there, and out, still playing, once Video
	// is unset. The still stays underneath as its poster.
	Video *ui.VideoPlayer
	// HoldVideo, when set, is called when a VideoPlayer is mounted in the
	// cover and returns a release callback run on unmount (keeping active
	// motion covers alive past idleClose in retained mode).
	HoldVideo func(*ui.VideoPlayer) func()
	// Place, when set, makes the cover a slot of Size in its layout, in
	// which its picture shows where Place puts it, as a flight does the
	// album page's cover (face).
	Place func(slot ui.Element) Placement
}

// Placement is where a placed cover's picture shows (Cover's Place): X and
// Y DIPs from its slot's top left corner, at Scale of the slot's size and
// with corners of Radius, drawn by Effect when that is set. The picture is
// laid out there rather than moved and scaled, which would make it a
// transformed drawing (face).
type Placement struct {
	X, Y, Scale, Radius float32
	Effect              ui.ElementEffect
}

// coverSwap is how long the motion cover takes to fade in (or out) over the
// static still underneath: a clean opacity-only transition without blur or scale.
const coverSwap = 450 * time.Millisecond

// Show builds the cover.
func (cv Cover) Show() ui.Element {
	return ShowCover(func() Cover { return cv })
}

// ShowCover builds a reactive Cover whose state follows read.
func ShowCover(read func() Cover) ui.Element {
	cv0 := ui.Untrack(read)
	if cv0.Place == nil {
		return showCoverFace(read, func() (float32, float32) {
			cv := read()
			return cv.Size, cv.Radius
		})
	}
	slot := ui.Box().Style(
		s.Width(func() s.Length { return s.Px(read().Size) }),
		s.Height(func() s.Length { return s.Px(read().Size) }),
	)
	slot.Children(func() {
		place := func() Placement {
			cv := read()
			if cv.Place == nil {
				return Placement{Scale: 1, Radius: cv.Radius}
			}
			return cv.Place(slot)
		}
		face := showCoverFace(read, func() (float32, float32) {
			cv := read()
			p := place()
			return cv.Size * p.Scale, p.Radius
		}).Style(
			s.Position(s.Absolute),
			s.Left(func() s.Length { return s.Offset(place().X) }),
			s.Top(func() s.Length { return s.Offset(place().Y) }),
		)
		ui.Effect(func() {
			p := place()
			face.Effect(p.Effect)
		})
	})
	return slot
}

// showCoverFace builds the cover's picture, sized and rounded by dims.
// It takes no clip it does not need: a clip around a transformed drawing, or
// under a transform, is a mask MyGo's GPU renderer rasterizes on the CPU and
// uploads again in every frame that changes it, which at a window's size costs
// more than all the rest of a frame. Its stills round their own corners, as its
// ground does; only a video, which draws square, takes the clip.
type coverState struct {
	videoTarget float32
	player      *ui.VideoPlayer
	color       float32
	jump        bool
	active      bool
}

func showCoverFace(read func() Cover, dims func() (size, radius float32)) ui.Element {
	videoAlive := func(p *ui.VideoPlayer) bool {
		return p != nil && p.Playing() && p.Err() == nil
	}
	cv0 := ui.Untrack(read)
	active0 := ui.Untrack(func() bool { return videoAlive(cv0.Video) })
	ready0 := active0 && ui.Untrack(func() bool { return cv0.Video.Ready() })
	initVideo := float32(0)
	if ready0 {
		initVideo = 1
	}
	var initPlayer *ui.VideoPlayer
	if active0 {
		initPlayer = cv0.Video
	}
	initColor := min(max(cv0.Color, 0), 1)

	videoAnim := ui.NewAnimated(initVideo, ui.Animation{Duration: coverSwap, Ease: ui.EaseInOut, NonMotion: true})
	colorAnim := ui.NewAnimated(initColor, ui.Smooth)
	shownPlayer := ui.NewSignal(initPlayer)

	ui.Watch(func() coverState {
		cv := read()
		active := videoAlive(cv.Video)
		var st coverState
		if active && cv.Video.Ready() {
			st.videoTarget = 1
		}
		if active {
			st.player = cv.Video
		}
		st.color = min(max(cv.Color, 0), 1)
		st.jump = cv.Jump
		st.active = active
		return st
	}, func(next, _ coverState) {
		videoAnim.Set(next.videoTarget)
		if next.active {
			shownPlayer.Set(next.player)
		} else {
			prev := shownPlayer.Peek()
			if prev != nil && (!prev.Playing() || ui.Untrack(func() error { return prev.Err() }) != nil) {
				videoAnim.Jump(0)
				shownPlayer.Set(nil)
			} else if videoAnim.Peek() < 0.001 {
				shownPlayer.Set(nil)
			}
		}
		if next.jump {
			colorAnim.Jump(next.color)
		} else {
			colorAnim.Set(next.color)
		}
	})

	ui.Watch(func() bool {
		cv := read()
		active := videoAlive(cv.Video)
		return !active && videoAnim.Get() < 0.001
	}, func(clear, _ bool) {
		if clear {
			shownPlayer.Set(nil)
		}
	})

	clipped := func() bool {
		return shownPlayer.Get() != nil && videoAnim.Get() > 0.001
	}
	roundRadius := func() float32 {
		if clipped() {
			return 0
		}
		_, r := dims()
		return r
	}

	box := ui.Box().Style(
		s.Width(func() s.Length { sz, _ := dims(); return s.Px(sz) }),
		s.Height(func() s.Length { sz, _ := dims(); return s.Px(sz) }),
		s.Radius(func() float32 { _, r := dims(); return r }),
		s.Background(func() s.Color {
			if c := read().Placeholder; c.A > 0 {
				return c
			}
			return s.Transparent
		}),
		s.Overflow(func() s.OverflowMode {
			if clipped() {
				return s.Clip
			}
			return s.Visible
		}),
		s.Shadow(func() []s.BoxShadow {
			cv := read()
			sz, _ := dims()
			ring := float32(1)
			if cv.Size > 0 {
				ring = sz / cv.Size
			}
			inset := s.BoxShadow{Spread: ring, Color: s.RGBA(255, 255, 255, 0.06), Inset: true}
			if k := min(max(cv.Shadow, 0), 1); k > 0 {
				return []s.BoxShadow{
					{Y: k * sz / 8, Blur: k * sz / 3, Color: s.RGBA(0, 0, 0, 0.45*k)},
					inset,
				}
			}
			return []s.BoxShadow{inset}
		}),
	)

	box.Children(func() {
		ui.Show(func() bool {
			return read().Image != nil && colorAnim.Get() < 0.999
		}, func() {
			ui.Image(func() ui.ImageSource { return read().Image }).Fit(ui.Cover).Grayscale(true).Style(
				s.Width(s.Fill), s.Height(s.Fill), s.Radius(roundRadius),
				s.Position(s.Absolute), s.Top(0), s.Left(0),
				ui.LiveOpacity(func() float32 {
					dim := read().Dim
					if dim <= 0 {
						return 1
					}
					return 1 - dim*(1-colorAnim.Get())
				}),
			)
		})
		ui.Show(func() bool {
			return read().Image != nil && colorAnim.Get() > 0.001
		}, func() {
			ui.Image(func() ui.ImageSource { return read().Image }).Fit(ui.Cover).Style(
				s.Width(s.Fill), s.Height(s.Fill), s.Radius(roundRadius),
				s.Position(s.Absolute), s.Top(0), s.Left(0),
				ui.LiveOpacity(colorAnim),
			)
		})
		ui.DynamicOn(shownPlayer.Get, func(p *ui.VideoPlayer) {
			if p == nil {
				return
			}
			if hold := ui.Untrack(read).HoldVideo; hold != nil {
				if release := hold(p); release != nil {
					ui.OnCleanup(release)
				}
			}
			ui.Video(p).Fit(ui.Cover).Style(
				s.Width(s.Fill), s.Height(s.Fill),
				s.Position(s.Absolute), s.Top(0), s.Left(0),
				ui.LiveOpacity(videoAnim),
			)
		})
		ui.Show(func() bool {
			b := read().Border
			return b.IsSet() && b.A > 0
		}, func() {
			ui.Box().Style(
				s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0),
				s.Radius(func() float32 { _, r := dims(); return r }),
				s.BorderWidth(1),
				s.BorderColor(func() s.Color { return read().Border }),
			).PassThrough(true)
		})
	})
	return box
}
