package widgets

import (
	"amdl/apps/desktop/internal/testkit"
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/internal/domain"
	"amdl/internal/progress"
)

var (
	red, green, blue, grey = color.RGBA{255, 0, 0, 255}, color.RGBA{0, 200, 0, 255}, color.RGBA{0, 0, 255, 255}, color.RGBA{128, 128, 128, 255}
)

func toUI(c color.RGBA) style.Color { return style.RGBA(c.R, c.G, c.B, 1) }

// renderBar draws the album bar of items across width points, 10 high, at
// x 10, and returns the color at x in the middle of its height.
func renderBar(t *testing.T, items []domain.JobItem, width float32) func(x float32) color.RGBA {
	t.Helper()
	bar := AlbumBar{Album: progress.AlbumProgress(domain.JobRunning, items), Completed: toUI(green), Skipped: toUI(blue),
		Failed: toUI(red), Cancelled: toUI(red), Working: toUI(red), Live: style.RGBA(0, 0, 0, 0), Track: toUI(grey), Height: 10}
	tt := ui.NewTester(func() {
		ui.Row().Style(style.Padding(0, 10)).Children(func() {
			ui.Box().Style(style.Width(width)).Children(func() { bar.Show("bar") })
		})
	}, width+20, 10)
	tt.SetScale(1)
	tt.Advance(2 * time.Second)
	img := testkit.RenderImage(t, tt)
	return func(x float32) color.RGBA { return img.RGBAAt(int(x), 5) }
}

func same(a, b color.RGBA) bool {
	d := func(x, y uint8) bool { return max(x, y)-min(x, y) < 12 }
	return d(a.R, b.R) && d(a.G, b.G) && d(a.B, b.B)
}

func finishedAt(index int, s domain.ItemStatus, sec int) domain.JobItem {
	return domain.JobItem{Index: index, Status: s, UpdatedAt: time.Date(2026, 10, 30, 10, 0, sec, 0, time.UTC)}
}

func TestAlbumBarLightsCellsInFinishOrder(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	at := renderBar(t, []domain.JobItem{
		{Index: 1, Status: domain.ItemDownloading},
		finishedAt(2, domain.ItemCompleted, 30),
		finishedAt(3, domain.ItemFailed, 10),
		finishedAt(4, domain.ItemCompleted, 20),
		finishedAt(5, domain.ItemSkipped, 40),
	}, 300)
	// Five cells share 300 points and four 2-point gaps.
	cell := float32(302) / 5
	for i, want := range []color.RGBA{red, green, green, blue, grey} {
		if got := at(10 + float32(i)*cell + cell/2); !same(got, want) {
			t.Errorf("cell %d = %v, want %v", i, got, want)
		}
	}
	if got := at(10 + cell - 1); same(got, green) || same(got, red) || same(got, grey) {
		t.Errorf("gap after cell 0 = %v, want the background", got)
	}
}

func TestAlbumBarIsWholeWhenCellsWouldBeTooThin(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	items := []domain.JobItem{
		finishedAt(1, domain.ItemFailed, 1), finishedAt(2, domain.ItemCompleted, 2),
		{Index: 3, Status: domain.ItemQueued}, {Index: 4, Status: domain.ItemQueued}, {Index: 5, Status: domain.ItemQueued},
	}
	// 5 cells in 30 points would be 4.4 points wide.
	at := renderBar(t, items, 30)
	for x, want := range map[float32]color.RGBA{13: red, 15.5: red, 18: green, 21.5: green, 30: grey} {
		if got := at(x); !same(got, want) {
			t.Errorf("x %v = %v, want %v", x, got, want)
		}
	}
}

func TestShowAlbumBarEasesDiscreteProgressJumps(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prog := ui.NewSignal(0.1)
	tt := ui.NewTester(func() {
		ui.Row().Style(style.Padding(0, 10)).Children(func() {
			ui.Box().Style(style.Width(300)).Children(func() {
				ShowAlbumBar("bar", func() AlbumBar {
					v := prog.Get()
					return AlbumBar{
						Album: progress.Album{
							Total: 1, Lit: 1, OnDisk: 1,
							Done: v, Live: v,
							Runs: []progress.Run{{Status: domain.ItemCompleted, Share: 1}},
						},
						Completed: toUI(green),
						Live:      style.RGBA(0, 0, 0, 0),
						Track:     toUI(grey),
						Height:    10,
					}
				})
			})
		})
	}, 320, 10)
	tt.SetScale(1)
	tt.Advance(time.Second)

	countGreen := func() int {
		img := testkit.RenderImage(t, tt)
		n := 0
		for x := 10; x < 310; x++ {
			if same(img.RGBAAt(x, 5), green) {
				n++
			}
		}
		return n
	}

	startW := countGreen()
	prog.Set(0.9)
	tt.Advance(32 * time.Millisecond)
	earlyW := countGreen()
	tt.Advance(100 * time.Millisecond)
	midW := countGreen()
	tt.Advance(1500 * time.Millisecond)
	endW := countGreen()

	if !(startW < earlyW && earlyW < midW && midW < endW) {
		t.Fatalf("expected smooth progressive fill widths start < early < mid < end, got start=%d early=%d mid=%d end=%d", startW, earlyW, midW, endW)
	}
}

func TestAlbumBarSolidCellFastPathMatchesClippedFill(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	bar := AlbumBar{
		Album: progress.Album{
			Total: 8, Ticks: 8, Lit: 5, OnDisk: 4,
			Done: 0.56, // splits cell 4 mid-cell
			Live: 0.78, // splits cell 6 mid-cell
			Runs: []progress.Run{
				{Status: domain.ItemCompleted, Share: 0.25},
				{Status: domain.ItemFailed, Share: 0.125},
				{Status: domain.ItemSkipped, Share: 0.25},
			},
		},
		Completed: toUI(green),
		Skipped:   toUI(blue),
		Failed:    toUI(red),
		Cancelled: style.RGBA(180, 180, 180, 0.5), // translucent fallback check
		Working:   toUI(red),
		Live:      style.RGBA(255, 255, 255, 0.32),
		Track:     toUI(grey),
		Height:    10,
	}
	// Render bar with fast path vs reference clipped-per-cell rendering.
	// Height 10 DIP (20 px at 2x) keeps the same 2.5 DIP (5 px) corner radius
	// while leaving straight-edge interior scanlines well past Apple's
	// continuous-corner extent (1.528665 * 5 ≈ 7.64 px) on macOS.
	render := func(useFast bool) ([]uint8, int, int) {
		tt := ui.NewTester(func() {
			ui.Box().Style(style.Width(220), style.Height(10)).Draw(func(p *ui.Painter, r ui.Rect) {
				d := newAlbumDraw()
				d.b, d.h, d.live, d.done = bar, 10, float32(bar.Album.Live), float32(bar.Album.Done)
				if useFast {
					d.draw(p, r)
					return
				}
				radius := min(d.h/2, 2.5)
				d.p, d.r, d.span = p, r, r.W+albumCellGap
				cell := d.span / float32(bar.Album.Ticks)
				for i := range bar.Album.Ticks {
					d.cell = ui.Rect{X: r.X + float32(i)*cell, Y: r.Y, W: cell - albumCellGap, H: d.h}
					p.Clip(d.cell, radius, d.fillFn)
				}
				d.p = nil
			})
		}, 220, 10)
		defer tt.Close()
		tt.SetScale(2)
		tt.Frame()
		img := testkit.RenderImage(t, tt)
		return append([]uint8(nil), img.Pix...), img.Bounds().Dx(), img.Bounds().Dy()
	}
	got, w, h := render(true)
	want, _, _ := render(false)
	if len(got) != len(want) {
		t.Fatalf("len mismatch: got %d want %d", len(got), len(want))
	}
	// Interior scanlines (past both circular 5 px and macOS continuous ~7.64 px
	// corner AA arcs) must match pixel-for-pixel across solid runs, boundary
	// splits, live fill, and empty track.
	for y := 8; y < h-8; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * 4
			for c := range 4 {
				diff := int(got[off+c]) - int(want[off+c])
				if diff < -2 || diff > 2 {
					t.Fatalf("interior pixel (%d,%d) ch %d mismatch: got %d want %d", x, y, c, got[off+c], want[off+c])
				}
			}
		}
	}
	// Verify solidCellColor classifies uniform cells vs mid-cell boundaries accurately.
	d := newAlbumDraw()
	d.b, d.h, d.live, d.done, d.span = bar, 10, float32(bar.Album.Live), float32(bar.Album.Done), 222
	cell := d.span / 8
	liveEnd := d.span * d.live
	doneEnd := d.span * d.done
	wantSolid := []bool{true, true, true, true, false, false, false, true}
	tt := ui.NewTester(func() {
		ui.Box().Style(style.Width(220), style.Height(10)).Draw(func(p *ui.Painter, r ui.Rect) {
			th := p.Theme()
			for i, expect := range wantSolid {
				c0 := float32(i) * cell
				c1 := c0 + cell - albumCellGap
				_, ok := d.solidCellColor(th, 0, c0, c1, liveEnd, doneEnd)
				if ok != expect {
					t.Errorf("cell %d solid=%v, want %v", i, ok, expect)
				}
			}
		})
	}, 220, 8)
	defer tt.Close()
	tt.Frame()
}
