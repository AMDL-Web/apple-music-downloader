package widgets

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// redVideo is a video of one red frame, again and again.
type redVideo struct{}

func (redVideo) Next() (ui.VideoFrame, error) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := range 4 {
		img.Set(i%2, i/2, color.RGBA{255, 0, 0, 255})
	}
	return ui.VideoFrame{Image: img}, nil
}

func (redVideo) Rewind() error { return nil }

// A motion cover that goes, as the pointer leaves a recent cover, fades
// out over its still as it fades in, rather than leaving at once.
func TestTheMotionCoverFadesOut(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p, err := ui.NewVideoPlayer(redVideo{})
	if err != nil {
		t.Fatal(err)
	}
	video := ui.NewSignal(p)
	tt := ui.NewTester(func() {
		ShowCover(func() Cover {
			return Cover{Placeholder: style.Hex("#0000ff"), Size: 40, Video: video.Get()}
		})
	}, 40, 40)
	redness := func() uint8 { img := tt.Image(); return img.Pix[img.PixOffset(20, 20)] }
	tt.Advance(time.Second)
	if r := redness(); r < 250 {
		t.Fatalf("the playing cover shows red %d, not its video", r)
	}
	video.Set(nil)
	tt.Frame()
	if r := redness(); r < 200 {
		t.Errorf("the frame the video went in, the cover shows red %d: it left at once", r)
	}
	tt.Advance(time.Second)
	if r := redness(); r > 5 {
		t.Errorf("a second after the video went, the cover still shows red %d", r)
	}
}

// halves is a still, black on its left half and white on its right.
func halves() ui.ImageSource {
	img := image.NewRGBA(image.Rect(0, 0, 200, 200))
	for y := range 200 {
		for x := range 200 {
			v := uint8(0)
			if x >= 100 {
				v = 255
			}
			img.Set(x, y, color.RGBA{v, v, v, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	src, err := ui.DecodeImage(buf.Bytes())
	if err != nil {
		panic(err)
	}
	return src
}

// The motion cover fades in cleanly over the static still: mid-fade the still
// underneath remains sharp (no blur or scale), its edges stay covered, and the
// transition completes over coverSwap.
func TestTheMotionCoverFadesInCleanlyOverTheStill(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p, err := ui.NewVideoPlayer(redVideo{})
	if err != nil {
		t.Fatal(err)
	}
	video := ui.NewSignal[*ui.VideoPlayer](nil)
	still := halves()
	tt := ui.NewTester(func() {
		ShowCover(func() Cover {
			return Cover{Image: still, Placeholder: style.Hex("#0000ff"), Size: 200, Color: 1, Video: video.Get()}
		})
	}, 200, 200)
	tt.Advance(time.Second)
	px := func(x, y int) color.RGBA {
		img := tt.Image()
		s := img.Bounds().Dx() / 200
		return img.RGBAAt(x*s, y*s)
	}
	sharp := int(px(100, 100).G) - int(px(99, 100).G)
	video.Set(p)
	tt.Frame()
	tt.Advance(coverSwap / 2)
	// Over the white half, the red video leaves green as the still shows.
	left := int(px(150, 100).G)
	if left < 40 || left > 215 {
		t.Fatalf("mid-fade the still shows green %d of 255 through the video: not half way", left)
	}
	if soft, sharpNow := int(px(100, 100).G)-int(px(99, 100).G), sharp*left/255; soft < sharpNow*95/100 {
		t.Errorf("mid-fade the still's edge steps by %d from one DIP to the next, softer than unblurred (%d): it should not blur or scale", soft, sharpNow)
	}
	for _, at := range [][2]int{{1, 1}, {198, 1}, {1, 198}, {198, 198}, {100, 1}} {
		if b := px(at[0], at[1]).B; b > 40 && px(at[0], at[1]).R < 200 {
			t.Errorf("mid-fade the cover's edge at %v shows the placeholder's blue %d", at, b)
		}
	}
	tt.Advance(coverSwap/2 + 50*time.Millisecond)
	if g := px(150, 100).G; g > 5 {
		t.Errorf("after coverSwap, the still still shows green %d through the video", g)
	}
}

// failingRedVideo delivers one red frame and then reports a decode error.
type failingRedVideo struct{ n int }

func (f *failingRedVideo) Next() (ui.VideoFrame, error) {
	if f.n > 0 {
		return ui.VideoFrame{}, errors.New("decode failed")
	}
	f.n++
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for i := range 4 {
		img.Set(i%2, i/2, color.RGBA{255, 0, 0, 255})
	}
	return ui.VideoFrame{Image: img, Duration: time.Millisecond}, nil
}

func (f *failingRedVideo) Rewind() error { return nil }

// When a video player hits an asynchronous decode error, Cover fades back to
// its still placeholder rather than freezing on a broken player.
func TestCoverFadesBackToStillOnVideoError(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	p, err := ui.NewVideoPlayer(&failingRedVideo{})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	tt := ui.NewTester(func() {
		Cover{Placeholder: style.Hex("#0000ff"), Size: 40, Video: p}.Show()
	}, 40, 40)
	redness := func() uint8 { img := tt.Image(); return img.Pix[img.PixOffset(20, 20)] }
	deadline := time.Now().Add(5 * time.Second)
	for p.Err() == nil && time.Now().Before(deadline) {
		tt.Advance(5 * time.Millisecond)
		time.Sleep(time.Millisecond)
	}
	if p.Err() == nil {
		t.Fatal("video player never reported its decode error")
	}
	tt.Advance(time.Second)
	if r := redness(); r > 5 {
		t.Errorf("after video error, cover still shows red %d instead of falling back to still", r)
	}
}

// ShowCover's Place callback must allow negative X and Y offsets so flying
// covers can pull up and left from their resting layout slot.
func TestShowCoverPlaceAllowsNegativeOffsets(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	dx := ui.NewSignal[float32](-32)
	dy := ui.NewSignal[float32](-78)
	tt := ui.NewTester(func() {
		ui.Box().Style(style.Width(240), style.Height(240), style.Background(style.RGB(255, 255, 255))).Children(func() {
			ui.Box().Style(style.Position(style.Absolute), style.Left(60), style.Top(100)).Children(func() {
				ShowCover(func() Cover {
					return Cover{
						Placeholder: style.RGB(220, 40, 40),
						Size:        100,
						Color:       1,
						Place: func(ui.Element) Placement {
							return Placement{X: dx.Get(), Y: dy.Get(), Scale: 0.7, Radius: 8}
						},
					}
				})
			})
		})
	}, 240, 240)
	tt.SetScale(1)
	tt.Frame()

	img := tt.Image()
	// Placed at (60-32, 100-78) = (28, 22), size 70x70 -> inside (40, 35) must be red.
	if c := img.RGBAAt(40, 35); c.R < 180 || c.G > 80 {
		t.Fatalf("expected red cover at negative-offset target (40,35), got %v", c)
	}
	// Slot's unplaced lower-right corner (145, 185) must stay white background.
	if c := img.RGBAAt(145, 185); c.R < 230 || c.G < 230 || c.B < 230 {
		t.Fatalf("expected white background at unplaced slot corner (145,185), got %v", c)
	}
}
