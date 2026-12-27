package ui

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
)

func batchCaption(b store.Batch) string {
	switch {
	case b.Mixed && b.Queued > 0:
		return locales.SidebarJobsQueued(b.Total(), b.Queued)
	case b.Mixed:
		return locales.SidebarJobsDone(b.Total(), b.Completed)
	case b.Queued > 0:
		return locales.SidebarAlbumsQueued(b.Total(), b.Queued)
	default:
		return locales.SidebarAlbumsDone(b.Total(), b.Completed)
	}
}

func (a *App) batchCard(read func() store.Batch, live func() bool) {
	// Track-only ticks should touch just the percentage and bar, not
	// rebind the cover stack or the slot's open/close animation.
	var last float64
	progress := ui.NewMemo(func() float64 {
		if live() {
			_ = a.sig.revJobs.Get()
			last = math.Round(a.Store.BatchProgress()*500) / 500
		}
		return last // Don't flash 0% as the empty queue slides out.
	})
	pct := ui.NewMemo(func() int {
		return min(99, int(math.Round(progress.Get()*100)))
	})
	card := nowButton()
	card.OnClick(func() {
		a.Tab = int(store.TabActive)
		a.Go(ScreenQueue)
	})
	card.Children(func() {
		a.batchCovers(read)
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Text(func() string {
					b := read()
					if b.Running == 0 {
						return locales.QueueStatusQueued()
					}
					if b.Mixed {
						return locales.SidebarJobsRunning(b.Running)
					}
					return locales.SidebarAlbumsRunning(b.Running)
				}).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"), style.FontSize(12), style.FontWeight(600), style.FontFeatures("tnum"))
				ui.Text(func() string {
					return fmt.Sprintf("%d%%", pct.Get())
				}).Style(style.NoShrink(true), style.FontSize(12), style.FontWeight(600), style.FontFeatures("tnum"))
			})
			ui.Text(func() string { return batchCaption(read()) }).Style(
				style.FontSize(10.5), style.FontWeight(500), style.FontFeatures("tnum"), style.SingleLine(true),
				style.Ellipsis("…"), style.TextColor(adaptiveInk.Muted), style.Margin(0, 0, 4, 0),
			)
			fill := ui.AnimateTo(func() float32 { return float32(progress.Get()) }, ui.Animation{Duration: 220 * time.Millisecond, Ease: ui.EaseOut})
			ui.Box().Style(style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.Track)).Children(func() {
				ui.Box().Style(style.Width(func() style.Length { return style.Percent(fill.Get() * 100) }),
					style.Height(3), style.Radius(radiusFull), style.Background(adaptiveInk.OK))
			})
		})
	})
}

func (a *App) batchCovers(read func() store.Batch) {
	ui.Box().Style(style.Width(40), style.Height(40), style.NoShrink(true)).Children(func() {
		for i := 2; i >= 0; i-- {
			ui.DynamicOn(func() *store.Job { return read().Covers[i] }, func(j *store.Job) {
				if j == nil {
					return
				}
				offset := float32(i * 4)
				ui.Box().Style(style.Position(style.Absolute), style.Top(offset), style.Right(offset)).Children(func() {
					widgets.ShowCover(func() widgets.Cover {
						_ = a.sig.revJobStatus.Get()
						cur := a.Store.Job(j.ID)
						if cur == nil {
							cur = j
						}
						return widgets.Cover{
							Image:           a.Art.Preview(cur.ArtworkURL),
							ArtTemplate:     cur.ArtworkURL,
							ArtPx:           80,
							HoldArt:         a.holdArt,
							ArtKey:          artKey,
							UpdateArtSource: a.updateArtSource,
							EntityKey:       "job:" + j.ID,
							Placeholder:     jobPalette(cur, false).Bg,
							Border:          adaptiveInk.SidebarBg,
							Size:            32,
							Radius:          radiusInner,
							Color:           1,
						}
					})
				})
			})
		}
	})
}
