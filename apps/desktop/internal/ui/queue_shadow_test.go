package ui

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/themes"
)

func queueWallShadowFixture(t *testing.T, preset string) (*App, *ui.Tester, string, string) {
	t.Helper()
	a, _ := newTestApp(remoteSettings())
	a.Theme = "light"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenQueue
	a.Tab = int(store.TabAll)
	if preset != "" {
		a.Store.SetActiveTheme(themes.Selection{ThemeID: preset})
	}

	now := time.Now()
	tHero := now.Add(-1 * time.Minute)
	tWall := now.Add(-2 * time.Minute)
	heroJob := domain.Job{
		ID: "j-hero", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-hero",
		Title: "Completeness", ArtistName: "Ave Mujica", Storefront: "jp",
		ArtworkBgColor: "d8dce4", TotalItems: 7, CompletedItems: 7,
		CreatedAt: tHero, UpdatedAt: tHero, FinishedAt: &tHero,
	}
	wallJob := domain.Job{
		ID: "j-wall", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-wall",
		Title: "だって僕は", ArtistName: "星街すいせい", Storefront: "jp",
		ArtworkBgColor: "283868", TotalItems: 1, CompletedItems: 1,
		CreatedAt: tWall, UpdatedAt: tWall, FinishedAt: &tWall,
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 2, Total: 2},
		Downloads:    []domain.Job{heroJob, wallJob},
	})
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(false)
	t.Cleanup(tt.Close)
	for range 8 {
		tt.Advance(16 * time.Millisecond)
	}
	return a, tt, heroJob.ID, wallJob.ID
}

// The edge visible around a pale thumbnail should also be present when the
// cover starts moving, and should vanish along with other edges in the dark.
func TestQueueThumbnailEdgesMatchFlight(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _, id := queueWallShadowFixture(t, "")
	ref := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-wall"}
	a.Store.SeedQueue([]store.Record{{Ref: ref, Name: "B-side", ResolvedAt: true, ActivityAt: time.Now()}})
	a.Sync()
	tt.SetScale(2)
	tt.Advance(time.Second)
	sc := tt.Scene()
	for _, key := range []string{"wall:" + id, a.recordFrom(ref)} {
		var source *flightSourceReg
		for _, reg := range a.fly.sources {
			if reg.from == key && reg.part == partCover {
				source = reg
				break
			}
		}
		if source == nil {
			t.Fatalf("%s thumbnail not mounted", key)
		}
		r := source.el.Bounds()
		var alpha uint8
		for _, op := range sc.Ops {
			b := op.Transform.Bounds(op.Rect)
			if op.Border[0] == sc.Scale && b.Contains(r.Center().X*sc.Scale, r.Center().Y*sc.Scale) &&
				abs32(b.W-r.W*sc.Scale) <= 1 && abs32(b.H-r.H*sc.Scale) <= 1 {
				alpha = op.BorderColor.A
			}
		}
		if alpha == 0 || alpha != lightThemeRef.Resolve(source.border).A || darkThemeRef.Resolve(source.border).A != 0 {
			t.Errorf("%s at %v: visible edge alpha %d, flight edge light/dark %d/%d", key, r, alpha,
				lightThemeRef.Resolve(source.border).A, darkThemeRef.Resolve(source.border).A)
		}
	}
}

// TestQueueWallFlightKeepsHeroBackdropShadow ensures that opening and closing a
// Queue recentWall cover under a wallpaper theme (non-grow flight) keeps
// Queue's resting Hero cover shadow smoothly tied to the Queue layer's opacity
// instead of vanishing on frame 0 and snapping back on the final return frame.
func TestQueueWallFlightKeepsHeroBackdropShadow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, _, wallID := queueWallShadowFixture(t, "album-glass")
	host := a.fly.main

	rest := a.heroCoverBackdropShadows(host, false)
	if rest[0].Color.A == 0 || rest[0].Blur <= 0 {
		t.Fatalf("expected active resting Queue hero shadow, got %+v", rest[0])
	}
	restAlpha := rest[0].Color.A
	restBlur := rest[0].Blur
	restOffsetY := rest[0].OffsetY

	// Open the recentWall cover: Queue hero cover stays visible underneath as
	// Queue fades out, so its shadow must NOT drop to zero on the first frame.
	a.openingFrom("wall:" + wallID)
	a.OpenJob(wallID)
	a.Sync()
	tt.Advance(16 * time.Millisecond)

	if a.fly.grow {
		t.Fatalf("expected non-grow flight on album-glass wallpaper theme")
	}
	open0 := a.heroCoverBackdropShadows(host, false)
	if open0[0].Color.A < uint8(float32(restAlpha)*0.7) {
		t.Fatalf("Queue hero shadow dropped abruptly on open frame 0: restA=%d open0A=%d", restAlpha, open0[0].Color.A)
	}
	if math.Abs(float64(open0[0].Blur-restBlur)) > 0.01 || math.Abs(float64(open0[0].OffsetY-restOffsetY)) > 0.01 {
		t.Fatalf("Queue hero shadow geometry shifted while fading: blur %.2f->%.2f offsetY %.2f->%.2f", restBlur, open0[0].Blur, restOffsetY, open0[0].OffsetY)
	}

	// Settle on Album Detail: Queue hero shadow must be completely gone (no ghost).
	for range 60 {
		tt.Advance(16 * time.Millisecond)
		if !a.fly.moving {
			break
		}
	}
	if a.fly.moving || a.Screen != ScreenAlbum {
		t.Fatalf("open flight did not settle: screen=%v moving=%v", a.Screen, a.fly.moving)
	}
	settledAlbum := a.heroCoverBackdropShadows(host, false)
	if settledAlbum[0].Color.A == 0 || settledAlbum[1].Color.A != 0 {
		t.Fatalf("expected single settled Album shadow, got %+v", settledAlbum)
	}

	// Return to Queue: track Queue hero shadow across the return flight and
	// verify it reaches full resting alpha BEFORE f.moving ends (zero pop on
	// the final landing frame).
	a.Back()
	a.Sync()
	var prevMovingAlpha uint8
	sawBothShadows := false
	for range 70 {
		tt.Advance(16 * time.Millisecond)
		pair := a.heroCoverBackdropShadows(host, false)
		if a.fly.moving {
			prevMovingAlpha = pair[0].Color.A
			if pair[0].Color.A > 0 && pair[1].Color.A > 0 {
				sawBothShadows = true
			}
			continue
		}
		// Final frame right after f.moving flips false: alpha must match the
		// last moving frame with zero pop.
		if int(math.Abs(float64(pair[0].Color.A)-float64(prevMovingAlpha))) > 2 {
			t.Fatalf("Queue hero shadow popped on return landing: lastMovingA=%d settledA=%d (restA=%d)", prevMovingAlpha, pair[0].Color.A, restAlpha)
		}
		if pair[0].Color.A != restAlpha {
			t.Fatalf("settled Queue hero shadow alpha = %d, want %d", pair[0].Color.A, restAlpha)
		}
		break
	}
	if a.fly.moving || a.Screen != ScreenQueue {
		t.Fatalf("return flight did not settle: screen=%v moving=%v", a.Screen, a.fly.moving)
	}
	if !sawBothShadows {
		t.Fatalf("expected dual backdrop shadows during Queue wall return crossfade")
	}
}

// TestQueueHeroFlightDoesNotDoubleDrawHeroShadow ensures that when Queue's own
// Hero cover flies to Album Detail, the resting Queue hero shadow yields to the
// flying cover once Queue's hero cover is hidden, preventing a doubled shadow.
func TestQueueHeroFlightDoesNotDoubleDrawHeroShadow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, heroID, _ := queueWallShadowFixture(t, "album-glass")
	host := a.fly.main

	a.openingFrom("hero:" + heroID)
	a.OpenJob(heroID)
	a.Sync()

	sawFlyingSingle := false
	for range 60 {
		tt.Advance(16 * time.Millisecond)
		if !a.fly.moving {
			break
		}
		if a.fly.ready && a.fly.paired[partCover] == flies {
			pair := a.heroCoverBackdropShadows(host, false)
			if pair[0].Color.A != 0 {
				t.Fatalf("Queue hero shadow double-drawn during hero flight: slot0=%+v slot1=%+v", pair[0], pair[1])
			}
			if pair[1].Color.A == 0 {
				t.Fatalf("flying hero cover shadow missing during hero flight: slot1=%+v", pair[1])
			}
			sawFlyingSingle = true
		}
	}
	if !sawFlyingSingle {
		t.Fatalf("never observed paired hero flight frames")
	}
}

// TestReduceMotionCrossfadesHeroShadowsInPlace verifies that under Reduce
// Motion, Album Detail's cover shadow fades smoothly with the cover instead of
// popping to full alpha on frame 0 while Queue's hero shadow fades out.
func TestReduceMotionCrossfadesHeroShadowsInPlace(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, heroID, _ := queueWallShadowFixture(t, "album-glass")
	tt.SetReduceMotion(true)
	tt.Advance(16 * time.Millisecond)
	host := a.fly.main

	a.openingFrom("hero:" + heroID)
	a.OpenJob(heroID)
	a.Sync()
	tt.Advance(16 * time.Millisecond)

	pair := a.heroCoverBackdropShadows(host, false)
	if pair[1].Color.A != 0 {
		t.Fatalf("Reduce Motion Album shadow popped before partsFrom: slot1=%+v (q=%.3f)", pair[1], a.fly.q)
	}
	if pair[0].Color.A == 0 {
		t.Fatalf("Reduce Motion Queue hero shadow vanished on frame 0: slot0=%+v (q=%.3f)", pair[0], a.fly.q)
	}
}
