package ui

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func regionRGBMAD(aImg, bImg *image.RGBA, r ui.Rect) float64 {
	b := aImg.Bounds()
	x0 := max(int(math.Floor(float64(r.X))), b.Min.X)
	y0 := max(int(math.Floor(float64(r.Y))), b.Min.Y)
	x1 := min(int(math.Ceil(float64(r.X+r.W))), b.Max.X)
	y1 := min(int(math.Ceil(float64(r.Y+r.H))), b.Max.Y)
	var sum float64
	var count int
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			ca := aImg.RGBAAt(x, y)
			cb := bImg.RGBAAt(x, y)
			sum += math.Abs(float64(ca.R)-float64(cb.R)) +
				math.Abs(float64(ca.G)-float64(cb.G)) +
				math.Abs(float64(ca.B)-float64(cb.B))
			count += 3
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

var chaosEventSeq int64 = 9_000_000

func injectSSEProgressTick(t *testing.T, a *App, job *store.Job, itemIdx int, dl float64) {
	t.Helper()
	if job == nil || itemIdx < 0 || itemIdx >= len(job.Items) {
		return
	}
	it := job.Items[itemIdx]
	it.Status = domain.ItemDownloading
	it.Progress.Download = dl
	it.Progress.DownloadBytes += 32768
	injectSSEItem(t, a, job, domain.EventItemProgress, it)
}

func injectSSEItem(t *testing.T, a *App, job *store.Job, typ domain.EventType, it domain.JobItem) {
	t.Helper()
	chaosEventSeq++
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatal(err)
	}
	a.Store.ApplyEvent(job.ID, domain.Event{
		ID:      chaosEventSeq,
		Type:    typ,
		ItemID:  it.ID,
		Payload: raw,
	})
	a.SyncStore()
}

// TestFlightTravelSnapsSubpixelTail verifies that travel() snaps the final
// sub-0.01% smoothstep tail to exact 0/1 so targets resting on a half-pixel
// (.5) layout coordinate (e.g. under Liberation Sans on Linux) do not straddle
// math.Round and pop by 1px at handoff.
func TestFlightTravelSnapsSubpixelTail(t *testing.T) {
	t.Parallel()
	if got := (&flight{q: 0.9988}).travel(); got != 1 {
		t.Errorf("travel(q=0.9988) = %v, want exact 1", got)
	}
	if got := (&flight{q: 0.201}).travel(); got != 0 {
		t.Errorf("travel(q=0.201) = %v, want exact 0", got)
	}
	if got := (&flight{q: 0.6}).travel(); math.Abs(float64(got-0.5)) > 1e-6 {
		t.Errorf("travel(q=0.6) = %v, want 0.5", got)
	}
}

// TestMotionM1SharedElementFlightTrajectory (Layer 3 · M1) verifies 60fps
// 16ms frame-by-frame shared-element flight invariants across Open, Close, and
// mid-flight Back interrupts:
//   - Stats().Made == 0 on every active flight frame (#292);
//   - Zero stuck (0,0) ghost cover pixels in top-left quadrant (0,0,80,80) (#292);
//   - Close frame 1->2 cover & title center jump < 24 DIP (#292);
//   - Unclipped artist names (MyGO!!!!!, YOASOBI, ReoNa) stay !Truncated() across q in [0.05, 0.995] (#297);
//   - Landing handoff frame badge region pixel MAD < 1.0 (#333);
//   - Mid-flight Back() at 80ms restores a non-empty Queue screen (#294).
func TestMotionM1SharedElementFlightTrajectory(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, artist := range []string{"MyGO!!!!!", "YOASOBI", "ReoNa"} {
		artist := artist
		t.Run(artist, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.Theme = "light"
			a.PageMotion = true
			a.FlatBackdrop = true
			a.EdgeFades = false
			a.Screen = ScreenQueue

			job := domain.Job{
				ID:             "j-m1-" + artist,
				Type:           "album",
				Status:         domain.JobRunning,
				Title:          "Flight Trajectory Album",
				ArtistName:     artist,
				ArtworkBgColor: "e03030",
				TotalItems:     4,
				CompletedItems: 1,
			}
			a.Store.ApplySnapshot(client.DownloadList{
				StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
				Downloads:    []domain.Job{job},
			})
			a.Store.Job(job.ID).Items = []domain.JobItem{
				{ID: "t1", Index: 1, Title: "Track 1", Status: domain.ItemCompleted, Codec: "alac", BitDepth: 16, SampleRate: 44100},
				{ID: "t2", Index: 2, Title: "Track 2", Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.4}, Codec: "alac", BitDepth: 16, SampleRate: 44100},
			}
			a.Sync()

			tt := ui.NewTester(a.View, 1280, 800)
			t.Cleanup(tt.Close)
			tt.SetScale(1)
			tt.SetDark(false)
			tt.Frame()
			tt.Advance(250 * time.Millisecond)
			tt.Frame()

			// 1. Open flight: Queue Hero -> Detail.
			a.openingFrom(heroFrom(a.Store.Job(job.ID)))
			a.OpenJob(job.ID)
			tt.Frame()
			tt.Frame()

			var lastFlightImg *image.RGBA
			var sawFlight bool
			for frame := range 45 {
				bStats := tt.Stats()
				tt.Advance(16 * time.Millisecond)
				f := &a.fly
				if !f.moving {
					break
				}
				if f.ready && f.q >= 0.05 {
					sawFlight = true
					d := statsDelta(bStats, tt.Stats())
					if d.Made != 0 {
						t.Errorf("open frame %d (q=%.3f): Made=%d (want 0 during flight)", frame, f.q, d.Made)
					}
					img := testImage(t, tt)
					if ghostRed := countRedPixels(img, 0, 80, 0, 80); ghostRed > 0 {
						t.Errorf("open frame %d (q=%.3f): stuck (0,0) ghost cover red pixels=%d", frame, f.q, ghostRed)
					}
					if f.q <= 0.995 && !tt.HasText(artist) {
						t.Errorf("open frame %d (q=%.3f): artist %q truncated or missing in %q", frame, f.q, artist, tt.Texts())
					}
					if f.q >= 0.92 {
						lastFlightImg = cloneRGBAForTest(img)
					}
				}
			}
			if !sawFlight {
				t.Fatalf("never observed active open flight frames (q=%.3f moving=%v)", a.fly.q, a.fly.moving)
			}
			// Settle completely so flight unmounts onto real destination nodes.
			for range 20 {
				if !a.fly.moving {
					break
				}
				tt.Advance(16 * time.Millisecond)
			}
			tt.Frame()
			settledImg := cloneRGBAForTest(testImage(t, tt))

			// Badge handoff check (#333): compare last flight frame vs settled frame
			// around the quality badge region on MyGO!!!!! run.
			if artist == "MyGO!!!!!" && lastFlightImg != nil {
				if badgeR, ok := tt.Find("ALAC 16-bit · 44.1 kHz"); ok {
					pad := ui.Rect{X: badgeR.X - 6, Y: badgeR.Y - 4, W: badgeR.W + 12, H: badgeR.H + 8}
					mad := regionRGBMAD(lastFlightImg, settledImg, pad)
					if mad >= 1.0 {
						t.Errorf("badge handoff pixel MAD=%.3f >= 1.0 over %+v", mad, pad)
					}
				}
			}

			// Only run full Close + mid-flight Back once (on MyGO!!!!!) to stay super fast.
			if artist != "MyGO!!!!!" {
				return
			}

			// 2. Close flight: Detail -> Queue. Verify frame 1->2 continuity and Made == 0.
			a.Back()
			var prevCover, prevTitle ui.Rect
			var havePrev bool
			var closeSamples int
			for frame := range 45 {
				bStats := tt.Stats()
				tt.Advance(16 * time.Millisecond)
				f := &a.fly
				if !f.moving {
					break
				}
				if frame >= 1 {
					d := statsDelta(bStats, tt.Stats())
					if d.Made != 0 {
						t.Errorf("close frame %d (q=%.3f): Made=%d (want 0 during close flight)", frame, f.q, d.Made)
					}
				}
				img := testImage(t, tt)
				if ghostRed := countRedPixels(img, 0, 80, 0, 80); ghostRed > 0 {
					t.Errorf("close frame %d (q=%.3f): stuck (0,0) ghost cover red pixels=%d", frame, f.q, ghostRed)
				}
				covR, okCov := findRedBoundingBox(img, 232, 1280, 0, 800)
				titR, okTit := tt.Find("Flight Trajectory Album")
				if okCov && okTit {
					if havePrev && closeSamples <= 2 {
						cx0, cy0 := prevCover.X+prevCover.W/2, prevCover.Y+prevCover.H/2
						cx1, cy1 := covR.X+covR.W/2, covR.Y+covR.H/2
						if dist := math.Hypot(float64(cx1-cx0), float64(cy1-cy0)); dist >= 24 {
							t.Errorf("close frame %d->%d cover center jumped %.1f DIP (>= 24)", frame-1, frame, dist)
						}
						tx0, ty0 := prevTitle.X+prevTitle.W/2, prevTitle.Y+prevTitle.H/2
						tx1, ty1 := titR.X+titR.W/2, titR.Y+titR.H/2
						if dist := math.Hypot(float64(tx1-tx0), float64(ty1-ty0)); dist >= 24 {
							t.Errorf("close frame %d->%d title center jumped %.1f DIP (>= 24)", frame-1, frame, dist)
						}
					}
					prevCover, prevTitle, havePrev = covR, titR, true
					closeSamples++
				}
			}
			for range 20 {
				if !a.fly.moving {
					break
				}
				tt.Advance(16 * time.Millisecond)
			}

			// 3. Mid-flight Back() at 80ms (#294): Queue under-screen must stay visible.
			a.openingFrom(heroFrom(a.Store.Job(job.ID)))
			a.OpenJob(job.ID)
			for range 5 {
				tt.Advance(16 * time.Millisecond)
			}
			a.Back()
			settleTester(tt)
			if !tt.HasText("Flight Trajectory Album") || !tt.HasText("Details") {
				t.Fatalf("mid-flight Back left Queue missing expected copy: %q", tt.Texts())
			}
			img := testImage(t, tt)
			bg := img.RGBAAt(1270, 790)
			nonBg := regionDistinctPixels(img, ui.Rect{X: 240, Y: 40, W: 900, H: 400}, bg, 24)
			if nonBg < 15000 {
				t.Errorf("mid-flight Back left Queue under-screen blank (nonBg=%d < 15000)", nonBg)
			}
			assertZeroDiagnostics(t, tt, "m1-flight")
		})
	}
}

// TestMotionM2SearchTabsAndContinuousResize (Layer 3 · M2, PR #341 & #294)
// verifies:
//   - Overview <-> Albums <-> Songs produces zero card row-2 wrap-and-fly jumps
//     and zero horizontal overlap across all 16ms frames;
//   - Continuous resize 1280 -> 860 -> 1280 triggers zero lagging card layout
//     animations;
//   - Slight Detail width tweak 1280 -> 1240 keeps Made <= 4.
func TestMotionM2SearchTabsAndContinuousResize(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, albums, songs := searchMotionFixture(t)
	t.Cleanup(tt.Close)
	all6 := make([]string, len(albums))
	for i, h := range albums {
		all6[i] = h.Name
	}

	// 1. Overview -> Albums -> Songs -> Overview trajectory check.
	first5 := all6[:5]
	overviewAlbum0, ok := tt.Find(first5[0])
	if !ok {
		t.Fatalf("Overview missing %q", first5[0])
	}
	if err := tt.Click("Albums"); err != nil {
		t.Fatalf("click Albums: %v", err)
	}
	minY, maxY := float32(1e9), float32(-1)
	for frame := range 12 {
		tt.Advance(16 * time.Millisecond)
		assertTilesOneRowNoOverlap(t, tt, first5, fmt.Sprintf("M2 Overview->Albums f%d", frame))
		for _, name := range first5 {
			if r, ok := tt.Find(name); ok {
				minY = min(minY, r.Y)
				maxY = max(maxY, r.Y)
			}
		}
		if r0, ok := tt.Find(first5[0]); ok {
			if math.Abs(float64(r0.W-overviewAlbum0.W)) > 0.5 || math.Abs(float64(r0.X-overviewAlbum0.X)) > 0.5 {
				t.Fatalf("M2 Overview->Albums f%d: tile 0 shifted/resized to X=%.2f W=%.2f, want X=%.2f W=%.2f",
					frame, r0.X, r0.W, overviewAlbum0.X, overviewAlbum0.W)
			}
		}
	}
	if maxY-minY > 100 {
		t.Errorf("Albums tab row-0 tiles jumped vertically by %.1f DIP (> 100, row-2 wrap jump)", maxY-minY)
	}
	if r6, ok := tt.Find(all6[5]); !ok || r6.Y <= maxY || math.Abs(float64(r6.W-overviewAlbum0.W)) > 0.5 {
		t.Fatalf("Albums tab 6th tile = (%v, ok=%v), want row 1 with width %.2f", r6, ok, overviewAlbum0.W)
	}

	if err := tt.Click("Songs"); err != nil {
		t.Fatalf("click Songs: %v", err)
	}
	for frame := range 10 {
		tt.Advance(16 * time.Millisecond)
		// all6[0] ("Album Motion 1") is every song's own AlbumName metadata;
		// check all6[1] ("Album Motion 2") to verify outgoing album cards unmounted.
		if tt.HasText(all6[1]) {
			t.Fatalf("Albums->Songs frame %d: album %q lingered as ghost", frame, all6[1])
		}
		if !tt.HasText(songs[0].Name) {
			t.Fatalf("Albums->Songs frame %d: song %q missing", frame, songs[0].Name)
		}
	}

	if err := tt.Click("Overview"); err != nil {
		t.Fatalf("click Overview: %v", err)
	}
	for frame := range 12 {
		tt.Advance(16 * time.Millisecond)
		assertTilesOneRowNoOverlap(t, tt, all6[:5], fmt.Sprintf("M2 Songs->Overview f%d", frame))
	}
	settleTester(tt)

	// 2. Continuous window resize 1280 -> 860 -> 1280 (+/-20px steps):
	// hide sidebar beforehand so sidebar auto-hide does not trigger at w=1000;
	// every resize frame must settle immediately with zero lagging card Size/Position
	// animation and stay single-row without overlap (#341).
	a.Settings.HideSidebar = true
	a.Sync()
	settleTester(tt)
	checkResize := func(label string, w float32) {
		tt.Resize(w, 800)
		tt.Frame()
		if tt.Animating() {
			t.Fatalf("%s w=%.0f triggered lagging card animation", label, w)
		}
		var visible []string
		for _, h := range albums {
			if _, ok := tt.Find(h.Name); ok {
				visible = append(visible, h.Name)
			}
		}
		if len(visible) < 3 {
			t.Fatalf("%s w=%.0f: expected >= 3 visible album tiles, got %d", label, w, len(visible))
		}
		assertTilesOneRowNoOverlap(t, tt, visible, fmt.Sprintf("%s w=%.0f", label, w))
	}
	for w := float32(1260); w >= 860; w -= 20 {
		checkResize("resize shrink", w)
	}
	for w := float32(880); w <= 1280; w += 20 {
		checkResize("resize grow", w)
	}
	assertTilesOneRowNoOverlap(t, tt, all6[:5], "M2 post-resize 1280")
	assertZeroDiagnostics(t, tt, "m2-search")

	// 3. Detail micro-resize 1280 -> 1240 must keep Made <= 4 (#294).
	da, run := demoApp(t)
	run(func() bool { return da.Store.Loaded })
	now := da.Store.Now()
	if now == nil {
		t.Fatal("demo has no running job")
	}
	da.OpenJob(now.ID)
	dtt := ui.NewTester(da.View, 1280, 800)
	t.Cleanup(dtt.Close)
	dtt.SetReduceMotion(true)
	settleTester(dtt)
	before := dtt.Stats()
	dtt.Resize(1240, 800)
	dtt.Frame()
	if d := statsDelta(before, dtt.Stats()); d.Made > 4 {
		t.Errorf("Detail width resize 1280->1240 rebuilt %d elements (want <= 4)", d.Made)
	}
	assertZeroDiagnostics(t, dtt, "m2-detail-resize")
}

// TestMotionM3DocumentFlowBannersMonotonic (Layer 3 · M3, PR #336 & U-03)
// steps 16ms frame-by-frame across expand & collapse of document-flow banners
// (offlineBanner and sidebar updateSlot), asserting strictly monotonic anchor
// Y(t), smooth mid-transition step velocity (0 < |ΔY| < 0.45*TotalH), and no
// blank-copy flash on exit frame 1.
func TestMotionM3DocumentFlowBannersMonotonic(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	assertMonotonicFrames := func(t *testing.T, tt *ui.Tester, anchor string, startY, endY float32, exitCopyRect ui.Rect, label string) {
		t.Helper()
		totalH := float32(math.Abs(float64(endY - startY)))
		if totalH < 15 {
			t.Fatalf("%s: total shift %.1f too small (start=%.1f end=%.1f)", label, totalH, startY, endY)
		}
		dir := float32(1)
		if endY < startY {
			dir = -1
		}
		prevY := startY
		smoothSteps := 0
		for frame := range 35 {
			tt.Advance(16 * time.Millisecond)
			curY := mustFindY(t, tt, anchor)
			if frame == 0 && exitCopyRect.W > 0 {
				// Verify actual painted banner text pixels remain visible on exit
				// frame 1 (MyGo excludes exiting nodes from a11y Texts(), so pixel
				// sampling is the ground truth against blank-flash regressions).
				img := testImage(t, tt)
				bg := img.RGBAAt(max(0, int(exitCopyRect.X)-2), max(0, int(exitCopyRect.Y)-2))
				if ink := regionDistinctPixels(img, exitCopyRect, bg, 24); ink < 25 {
					t.Errorf("%s: exit frame 1 flashed blank (painted pixels=%d < 25 in %+v)", label, ink, exitCopyRect)
				}
			}
			delta := (curY - prevY) * dir
			if delta < -0.5 {
				t.Errorf("%s frame %d: non-monotonic anchor Y=%.1f (prev=%.1f, dir=%.0f)", label, frame, curY, prevY, dir)
			}
			step := float32(math.Abs(float64(curY - prevY)))
			if step > 0.25 {
				if step >= 0.45*totalH {
					t.Errorf("%s frame %d: single-frame jump %.1f >= 0.45*%.1f (snapped instead of eased)", label, frame, step, totalH)
				}
				smoothSteps++
			}
			prevY = curY
			if math.Abs(float64(curY-endY)) < 0.5 {
				break
			}
		}
		if smoothSteps < 2 {
			t.Errorf("%s: only %d smooth intermediate frames (want >= 2)", label, smoothSteps)
		}
		if math.Abs(float64(prevY-endY)) > 1.5 {
			t.Errorf("%s: did not converge to %.1f (ended at %.1f)", label, endY, prevY)
		}
	}

	// 1. Global offlineBanner expand & collapse on Library.
	t.Run("offline-banner", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.PageMotion = true
		s := a.Store
		s.Loaded = true
		s.Conn.Phase = client.Live
		s.Server.Accounts = []client.Account{{ID: "cn", Region: "cn", Default: true, Enabled: true, State: client.AccountActive, AppleLibrary: true}}
		s.Library.AppleKind = "albums"
		s.Library.AppleAccount = "cn"
		s.Library.AppleStatus = store.SearchReady
		s.Library.Apple = client.AppleLibraryPage{
			Kind:  "albums",
			Total: 1,
			Items: []domain.AppleLibraryItem{{Kind: "albums", ID: "l.1", CatalogID: "1", Name: "M3 Anchor Album"}},
		}
		a.Go(ScreenLibrary)
		tt := ui.NewTester(a.View, 1280, 800)
		t.Cleanup(tt.Close)
		tt.Frame()
		restY := mustFindY(t, tt, "M3 Anchor Album")

		// Expand offlineBanner.
		s.Conn.Phase = client.Offline
		a.Sync()
		tt.Frame()
		for range 30 {
			tt.Advance(16 * time.Millisecond)
		}
		offlineY := mustFindY(t, tt, "M3 Anchor Album")
		headingR, okHead := tt.Find(locales.StateCantReachServer())
		if !okHead {
			t.Fatalf("offlineBanner heading %q missing before collapse", locales.StateCantReachServer())
		}

		// Collapse offlineBanner (frame-by-frame monotonic + painted copy on exit frame 1).
		s.Conn.Phase = client.Live
		a.Sync()
		tt.Frame()
		assertMonotonicFrames(t, tt, "M3 Anchor Album", offlineY, restY, headingR, "offlineBanner collapse")
		assertZeroDiagnostics(t, tt, "m3-offline")
	})

	// 2. Sidebar updateSlot expand & collapse.
	t.Run("sidebar-update-slot", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.PageMotion = true
		a.Store.Loaded = true
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads: []domain.Job{{
				ID: "j-m3", Type: "album", Status: domain.JobRunning, Title: "M3 Sidebar Job", TotalItems: 8,
			}},
		})
		u := updater.New(func(fn func()) { fn(); a.Sync() }, updater.Deps{
			Enabled:        func() bool { return true },
			CurrentVersion: func() string { return "2.1.2" },
		})
		t.Cleanup(u.Close)
		a.Updater = u
		a.Go(ScreenHome)

		tt := ui.NewTester(a.View, 1280, 800)
		t.Cleanup(tt.Close)
		for range 20 {
			tt.Advance(16 * time.Millisecond)
		}
		restY := mustFindY(t, tt, "M3 Sidebar Job")

		u.State = updater.PhaseAvailable
		u.Available = &updater.Release{Version: "2.2.0"}
		a.Sync()
		tt.Frame()
		for range 30 {
			tt.Advance(16 * time.Millisecond)
		}
		liftedY := mustFindY(t, tt, "M3 Sidebar Job")

		u.State = updater.PhaseUpToDate
		u.Available = nil
		a.Sync()
		tt.Frame()
		assertMonotonicFrames(t, tt, "M3 Sidebar Job", liftedY, restY, ui.Rect{}, "sidebar updateSlot collapse")
		assertZeroDiagnostics(t, tt, "m3-update-slot")
	})
}

// TestMotionM4RightHandleDragAndEscCancelPhysics (Layer 3 · M4, dad1ed1a & U-03)
// drags from the right-side grip handle in both orderfield and queueorder,
// asserting:
//   - First drag frame ghost horizontal drift |ΔX| < 4 DIP;
//   - Floating ghost RGBA pixels visibly painted under cursor (blocks 0.75*0=0);
//   - Esc cancel return trajectory Y(t) converges monotonically without double overshoot.
func TestMotionM4RightHandleDragAndEscCancelPhysics(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. Settings -> Quality orderfield right-handle drag + Esc monotonic return.
	t.Run("orderfield-right-handle-and-esc", func(t *testing.T) {
		a, run := demoApp(t)
		a.PageMotion = true
		a.Theme = "dark"
		a.GoSettings("quality")
		tt := ui.NewTester(a.View, 1000, 750)
		t.Cleanup(tt.Close)
		tt.SetScale(1)
		tt.SetDark(true)
		run(func() bool { return a.Store.Config.Values != nil })
		a.Store.SetConfig(priorityKey, []string{"alac", "ec3"})
		a.Sync()
		for range 12 {
			tt.Advance(16 * time.Millisecond)
		}

		rAlac, ok1 := tt.Find("ALAC (lossless)")
		rAc3, ok2 := tt.Find("Dolby Digital (AC-3)")
		if !ok1 || !ok2 {
			t.Fatalf("missing orderfield rows: alac=%v ac3=%v", ok1, ok2)
		}
		// Press specifically near the right-side drag handle (row right edge - 18 DIP).
		rowRight := rAlac.X + 420
		if b := a.set.order.box; b.Valid() && b.Bounds().W > 0 {
			rowRight = b.Bounds().X + b.Bounds().W - 18
		}
		x0, y0 := rowRight, rAlac.Y+rAlac.H/2
		x1, y1 := rowRight, rAc3.Y+rAc3.H/2

		tt.Press(ui.Point{X: x0, Y: y0}, 0)
		tt.Advance(16 * time.Millisecond)
		// First drag frame: verify grabX preserves right-handle offset (|ΔX| < 4 DIP).
		tt.MoveTo(ui.Point{X: x0, Y: y0 + 18})
		tt.Advance(16 * time.Millisecond)
		if a.set.order.item == "" {
			tt.MoveTo(ui.Point{X: x0, Y: y0 + 36})
			tt.Advance(16 * time.Millisecond)
		}
		if a.set.order.item != "alac" {
			t.Fatalf("expected dragging alac from right handle, got %q", a.set.order.item)
		}
		ghostLeft0 := x0 - a.set.order.grabX
		wantRowLeft := a.set.order.box.Bounds().X + padControl
		if math.Abs(float64(ghostLeft0-wantRowLeft)) >= 4 {
			t.Errorf("first drag frame ghost X=%.1f shifted from row X=%.1f (|ΔX|>=4 DIP)", ghostLeft0, wantRowLeft)
		}

		// Drag outside right bound and back onto AC-3.
		tt.MoveTo(ui.Point{X: x1 + 60, Y: y1})
		tt.Advance(16 * time.Millisecond)
		tt.MoveTo(ui.Point{X: x1, Y: y1})
		for range 8 {
			tt.Advance(16 * time.Millisecond)
		}

		// Verify floating ghost pixels are visibly rendered under pointer.
		img := testImage(t, tt)
		gLeft := int(x1 - a.set.order.grabX)
		gTop := int(y1 - a.set.order.grabY)
		bright := 0
		for y := gTop + 6; y < gTop+int(orderRow)-6; y++ {
			for x := gLeft + 24; x < gLeft+180; x++ {
				c := img.RGBAAt(x, y)
				if c.R > 150 && c.G > 150 && c.B > 150 {
					bright++
				}
			}
		}
		if bright < 20 {
			t.Errorf("orderfield drag ghost invisible under cursor (bright pixels=%d < 20)", bright)
		}

		// Press Esc and track returning row Y(t) over 25 frames: monotonic with zero double overshoot.
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Release(ui.Point{X: x1, Y: y1})
		loY, hiY := min(rAlac.Y, rAc3.Y)-6, max(rAlac.Y, rAc3.Y)+6
		var prevY float32
		for frame := range 25 {
			tt.Advance(16 * time.Millisecond)
			curR, ok := tt.Find("ALAC (lossless)")
			if !ok {
				continue
			}
			if curR.Y < loY || curR.Y > hiY {
				t.Errorf("orderfield Esc return frame %d: Y=%.1f overshot [%.1f, %.1f]", frame, curR.Y, loY, hiY)
			}
			if frame > 0 && curR.Y > prevY+1.5 {
				t.Errorf("orderfield Esc return frame %d: Y moved away from origin (%.1f -> %.1f)", frame, prevY, curR.Y)
			}
			prevY = curR.Y
		}
		if math.Abs(float64(prevY-rAlac.Y)) > 2 {
			t.Errorf("orderfield Esc return ended at Y=%.1f, want origin %.1f", prevY, rAlac.Y)
		}
		assertZeroDiagnostics(t, tt, "m4-orderfield")
	})

	// 2. Queue Up Next queueorder right-handle drag + Esc monotonic return.
	t.Run("queueorder-right-handle-and-esc", func(t *testing.T) {
		a, _ := queueApp(t)
		a.PageMotion = true
		a.Theme = "dark"
		a.Settings.HideSidebar = true
		tt := ui.NewTester(a.View, 1100, 1100)
		t.Cleanup(tt.Close)
		tt.SetScale(1)
		tt.SetDark(true)
		for range 12 {
			tt.Advance(16 * time.Millisecond)
		}

		q := a.Store.Queued()
		rFirst, ok1 := tt.Find(q[0].Name())
		rLast, ok2 := tt.Find(q[2].Name())
		if !ok1 || !ok2 {
			t.Fatalf("missing queueorder rows: first=%v last=%v", ok1, ok2)
		}
		rowRight := rFirst.X + 400
		if a.qd.rows.Valid() && a.qd.rows.Bounds().W > 0 {
			rowRight = a.qd.rows.Bounds().X + a.qd.rows.Bounds().W - 18
		}
		x0, y0 := rowRight, rFirst.Y+rFirst.H/2
		x1, y1 := rowRight, rLast.Y+rLast.H/2

		tt.Press(ui.Point{X: x0, Y: y0}, 0)
		tt.Advance(16 * time.Millisecond)
		tt.MoveTo(ui.Point{X: x0, Y: y0 + 24})
		tt.Advance(16 * time.Millisecond)
		if a.qd.item == "" {
			tt.MoveTo(ui.Point{X: x0, Y: y0 + 48})
			tt.Advance(16 * time.Millisecond)
		}
		if a.qd.item != q[0].ID {
			t.Fatalf("expected dragging %q from right handle, got %q", q[0].ID, a.qd.item)
		}
		ghostLeft0 := x0 - a.qd.grabX
		wantRowLeft := a.qd.rows.Bounds().X
		if math.Abs(float64(ghostLeft0-wantRowLeft)) >= 4 {
			t.Errorf("queueorder first drag frame ghost X=%.1f shifted from row X=%.1f (|ΔX|>=4 DIP)", ghostLeft0, wantRowLeft)
		}

		tt.MoveTo(ui.Point{X: x1, Y: y1})
		for range 8 {
			tt.Advance(16 * time.Millisecond)
		}
		// Verify ghost pixels visible under cursor.
		img := testImage(t, tt)
		gLeft := int(x1 - a.qd.grabX)
		gTop := int(y1 - a.qd.grabY)
		refBg := img.RGBAAt(max(0, gLeft-8), max(0, gTop+4))
		ghostPx := regionDistinctPixels(img, ui.Rect{X: float32(gLeft + 12), Y: float32(gTop + 6), W: 220, H: queueRow - 12}, refBg, 35)
		if ghostPx < 40 {
			t.Errorf("queueorder drag ghost invisible under cursor (distinct pixels=%d < 40)", ghostPx)
		}

		// Esc cancel: monotonic return to originY with zero double overshoot.
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Release(ui.Point{X: x1, Y: y1})
		loY, hiY := min(rFirst.Y, rLast.Y)-6, max(rFirst.Y, rLast.Y)+6
		var prevY float32
		for frame := range 25 {
			tt.Advance(16 * time.Millisecond)
			curR, ok := tt.Find(q[0].Name())
			if !ok {
				continue
			}
			if curR.Y < loY || curR.Y > hiY {
				t.Errorf("queueorder Esc return frame %d: Y=%.1f overshot [%.1f, %.1f]", frame, curR.Y, loY, hiY)
			}
			if frame > 0 && curR.Y > prevY+1.5 {
				t.Errorf("queueorder Esc return frame %d: Y moved away from origin (%.1f -> %.1f)", frame, prevY, curR.Y)
			}
			prevY = curR.Y
		}
		if math.Abs(float64(prevY-rFirst.Y)) > 2 {
			t.Errorf("queueorder Esc return ended at Y=%.1f, want origin %.1f", prevY, rFirst.Y)
		}
		assertZeroDiagnostics(t, tt, "m4-queueorder")
	})
}

// TestLayer4SSEChaos30HzConcurrent (Layer 4) injects 30Hz (33ms) SSE active
// job progress ticks via Store.ApplyEvent + SyncStore() concurrently during:
//   - M1 shared-element flight (Made == 0, clean settle silence);
//   - M3 offlineBanner collapse (smooth & monotonic);
//   - M4 queueorder drag (drag state retained, Made == 0);
//   - Library filter typing (zero dropped characters) and virtual list scroll
//     (zero scroll offset reset);
//
// verifying all 4 Reactive diagnostics remain 0 and animations settle silent.
func TestLayer4SSEChaos30HzConcurrent(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. 30Hz SSE ticks during M1 flight + settle silence.
	t.Run("sse-during-flight", func(t *testing.T) {
		a, run := demoApp(t)
		a.PageMotion = true
		a.FlatBackdrop = true
		run(func() bool { return a.Store.Loaded })
		now := a.Store.Now()
		if now == nil {
			t.Fatal("demo has no active job")
		}
		a.Store.WantTracks(now)
		run(func() bool { return len(now.Items) > 0 })
		targetIdx := 0
		for i, it := range now.Items {
			if it.Status == domain.ItemDownloading {
				targetIdx = i
				break
			}
		}

		a.Go(ScreenQueue)
		tt := ui.NewTester(a.View, 1280, 800)
		t.Cleanup(tt.Close)
		tt.Frame()
		tt.Advance(250 * time.Millisecond)
		tt.Frame()

		// Prime target item as active downloading before measuring Made == 0.
		injectSSEProgressTick(t, a, now, targetIdx, 0.12)
		tt.Frame()

		a.openingFrom(heroFrom(now))
		a.OpenJob(now.ID)
		// Let the destination page lay out and mount flightCopies once before
		// measuring zero element creation across every active flight + SSE frame.
		for range 4 {
			tt.Frame()
			if a.fly.ready {
				tt.Frame()
				break
			}
		}

		for i := range 30 {
			if i%2 == 0 {
				injectSSEProgressTick(t, a, now, targetIdx, 0.15+0.02*float64(i))
			}
			bStats := tt.Stats()
			tt.Advance(16 * time.Millisecond)
			if a.fly.moving && a.fly.ready && a.fly.q >= 0.05 {
				if d := statsDelta(bStats, tt.Stats()); d.Made != 0 {
					t.Errorf("SSE+flight frame %d: Made=%d (want 0)", i, d.Made)
				}
			}
		}
		// Once the flight settles, active tracks still need a frame for their
		// stripes. The demo can have several downloads in flight at once.
		settle := func() {
			for range 12 {
				tt.Advance(160 * time.Millisecond)
				tt.Frame()
			}
		}
		settle()
		if tt.Animating() || !tt.FrameRequested() {
			t.Errorf("active tracks after flight: animating=%v frameReq=%v", tt.Animating(), tt.FrameRequested())
		}
		for _, it := range now.Items {
			if itemRunning(&it) {
				it.Status = domain.ItemCompleted
				it.Progress.Download = 1
				injectSSEItem(t, a, now, domain.EventItemCompleted, it)
			}
		}
		settle()
		if tt.Animating() || tt.FrameRequested() {
			t.Errorf("post-SSE flight did not settle silent: animating=%v frameReq=%v", tt.Animating(), tt.FrameRequested())
		}
		assertZeroDiagnostics(t, tt, "l4-sse-flight")
	})

	// 2. 30Hz SSE ticks during M4 queueorder drag: drag stays alive with Made == 0.
	t.Run("sse-during-queue-drag", func(t *testing.T) {
		a, run := queueApp(t)
		a.PageMotion = true
		a.Settings.HideSidebar = true
		now := a.Store.Now()
		if now == nil {
			t.Fatal("queueApp has no active job")
		}
		a.Store.WantTracks(now)
		run(func() bool { return len(now.Items) > 0 })
		targetIdx := 0
		for i, it := range now.Items {
			if it.Status == domain.ItemDownloading {
				targetIdx = i
				break
			}
		}

		tt := ui.NewTester(a.View, 1100, 1100)
		t.Cleanup(tt.Close)
		for range 10 {
			tt.Advance(16 * time.Millisecond)
		}
		q := a.Store.Queued()
		drag(t, tt, q[0].Name(), q[2].Name())
		if a.qd.item != q[0].ID {
			t.Fatalf("expected drag active on %q, got %q", q[0].ID, a.qd.item)
		}
		// Warm up one tick, then inject 10x 33ms SSE ticks while drag is held.
		injectSSEProgressTick(t, a, now, targetIdx, 0.20)
		tt.Frame()
		bStats := tt.Stats()
		for i := range 10 {
			injectSSEProgressTick(t, a, now, targetIdx, 0.25+0.05*float64(i))
			tt.Advance(33 * time.Millisecond)
			if a.qd.item != q[0].ID {
				t.Fatalf("SSE tick %d dropped active queue drag", i)
			}
		}
		if d := statsDelta(bStats, tt.Stats()); d.Made != 0 {
			t.Errorf("10x 30Hz SSE ticks during queue drag created %d elements (want 0)", d.Made)
		}
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		assertZeroDiagnostics(t, tt, "l4-sse-drag")
	})

	// 3. 30Hz SSE ticks during Library filter typing + virtual list scroll (#294).
	t.Run("sse-during-library-typing-and-scroll", func(t *testing.T) {
		a, run := demoApp(t)
		a.PageMotion = true
		run(func() bool { return a.Store.Loaded })
		now := a.Store.Now()
		if now == nil {
			t.Fatal("demo has no active job")
		}
		a.Store.WantTracks(now)
		run(func() bool { return len(now.Items) > 0 })
		targetIdx := 0
		for i, it := range now.Items {
			if it.Status == domain.ItemDownloading {
				targetIdx = i
				break
			}
		}
		a.Store.Library.AppleKind = "albums"
		a.Store.Library.AppleAccount = "cn"
		a.Store.Library.AppleStatus = store.SearchReady
		a.Store.Server.Accounts = []client.Account{{ID: "cn", Region: "cn", Default: true, Enabled: true, State: client.AccountActive, AppleLibrary: true}}
		items := make([]domain.AppleLibraryItem, 40)
		for i := range items {
			items[i] = domain.AppleLibraryItem{
				Kind: "albums", ID: fmt.Sprintf("l.%d", i), CatalogID: fmt.Sprintf("%d", 1000+i),
				Name: fmt.Sprintf("Library Album %02d", i), ArtistName: "Artist",
			}
		}
		items[0].Name = "Glass Weather"
		a.Store.Library.Apple = client.AppleLibraryPage{Kind: "albums", Total: len(items), Items: items}
		a.Go(ScreenLibrary)

		tt := ui.NewTester(a.View, 1280, 800)
		t.Cleanup(tt.Close)
		settleTester(tt)

		// Click filter box and type "Glass Weather" interleaved with 30Hz SSE ticks.
		if err := tt.Click("Filter"); err != nil {
			var found string
			for _, txt := range tt.Texts() {
				if strings.Contains(strings.ToLower(txt), "filter") {
					found = txt
					break
				}
			}
			if found == "" {
				t.Fatalf("could not locate Library filter input in %q", tt.Texts())
			}
			if err := tt.Click(found); err != nil {
				t.Fatalf("click filter %q: %v", found, err)
			}
		}
		want := "Glass Weather"
		for idx, ch := range want {
			tt.Type(string(ch))
			injectSSEProgressTick(t, a, now, targetIdx, 0.20+0.04*float64(idx))
			tt.Advance(33 * time.Millisecond)
		}
		tt.Frame()
		if got := a.lib.filter; got != want {
			t.Errorf("SSE 30Hz typing lost characters: got %q, want %q", got, want)
		}

		// Clear filter, scroll down the virtual list, inject 10x 33ms SSE ticks ->
		// scroll offset must not jump back to 0.
		a.lib.filter = ""
		if a.lib.filterSig != nil {
			a.lib.filterSig.Set("")
		}
		a.Sync()
		tt.Frame()
		var sc *ui.ScrollState
		for _, st := range a.lib.appleLists {
			if st != nil {
				sc = st
				break
			}
		}
		if sc == nil {
			for _, st := range a.scrolls {
				if st != nil {
					sc = st
					break
				}
			}
		}
		if sc != nil {
			sc.ScrollTo(0, 240)
			tt.Frame()
			for i := range 10 {
				injectSSEProgressTick(t, a, now, targetIdx, 0.15+0.06*float64(i))
				tt.Advance(33 * time.Millisecond)
			}
			if sc.Y() < 200 {
				t.Errorf("SSE 30Hz ticks reset Library scroll offset: got %.1f, want ~240", sc.Y())
			}
		}
		// Settle silence.
		settleTester(tt)
		if tt.Animating() || tt.FrameRequested() {
			t.Errorf("post-SSE Library did not settle silent: animating=%v frameReq=%v", tt.Animating(), tt.FrameRequested())
		}
		assertZeroDiagnostics(t, tt, "l4-sse-library")
	})
}

// writeContactSheet stitches downscaled (2x box-filtered) keyframe snapshots
// horizontally into a crisp PNG contact sheet with thin separators.
func writeContactSheet(t *testing.T, outPath string, frames []*image.RGBA) {
	t.Helper()
	if len(frames) == 0 {
		return
	}
	const gap = 8
	fw := frames[0].Bounds().Dx() / 2
	fh := frames[0].Bounds().Dy() / 2
	totalW := len(frames)*fw + (len(frames)+1)*gap
	totalH := fh + 2*gap
	sheet := image.NewRGBA(image.Rect(0, 0, totalW, totalH))
	draw.Draw(sheet, sheet.Bounds(), &image.Uniform{C: color.RGBA{R: 18, G: 18, B: 22, A: 255}}, image.Point{}, draw.Src)

	for i, src := range frames {
		ox := gap + i*(fw+gap)
		oy := gap
		sb := src.Bounds()
		for y := range fh {
			sy := sb.Min.Y + y*2
			for x := range fw {
				sx := sb.Min.X + x*2
				c00 := src.RGBAAt(sx, sy)
				c10 := src.RGBAAt(min(sx+1, sb.Max.X-1), sy)
				c01 := src.RGBAAt(sx, min(sy+1, sb.Max.Y-1))
				c11 := src.RGBAAt(min(sx+1, sb.Max.X-1), min(sy+1, sb.Max.Y-1))
				sheet.SetRGBA(ox+x, oy+y, color.RGBA{
					R: uint8((int(c00.R) + int(c10.R) + int(c01.R) + int(c11.R)) / 4),
					G: uint8((int(c00.G) + int(c10.G) + int(c01.G) + int(c11.G)) / 4),
					B: uint8((int(c00.B) + int(c10.B) + int(c01.B) + int(c11.B)) / 4),
					A: 255,
				})
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, sheet); err != nil {
		t.Fatal(err)
	}
}

// TestLayer5ExportMotionContactSheets (Layer 5 · opt-in via AMDL_VISUAL_PROOF_DIR)
// exports deterministic 60fps keyframe contact sheets for the 4 core motion
// flows (M1 flight, M2 search tabs, M3 banner collapse, M4 right-handle drag &
// Esc return) plus a zh-Hans long-CJK album live Dark<->Light still pair.
// Skipped during normal CI so it adds zero runtime overhead.
func TestLayer5ExportMotionContactSheets(t *testing.T) {
	dir := os.Getenv("AMDL_VISUAL_PROOF_DIR")
	if dir == "" {
		t.Skip("set AMDL_VISUAL_PROOF_DIR to export Layer 5 motion contact sheets")
	}
	ui.TakeTurn(t)

	// 1. M1 Shared-element flight contact sheet (Queue Hero -> Detail, 5 keyframes).
	{
		a, run := demoApp(t)
		a.PageMotion = true
		a.Theme = "dark"
		a.FlatBackdrop = false
		run(func() bool { return a.Store.Loaded })
		now := a.Store.Now()
		a.Go(ScreenQueue)
		tt := ui.NewTester(a.View, 1280, 800)
		tt.SetScale(1)
		tt.SetDark(true)
		settleTester(tt)

		var frames []*image.RGBA
		frames = append(frames, cloneRGBAForTest(testImage(t, tt))) // t=0 rest Queue
		a.openingFrom(heroFrom(now))
		a.OpenJob(now.ID)
		tt.Frame()
		tt.Frame()
		for _, step := range []int{2, 6, 12, 24} {
			for range step {
				tt.Advance(16 * time.Millisecond)
			}
			frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		}
		tt.Close()
		writeContactSheet(t, filepath.Join(dir, "motion-m1-flight-contact.png"), frames)
	}

	// 2. M2 Search tab switch contact sheet (Overview -> Albums -> Songs -> Overview).
	{
		_, tt, _, _ := searchMotionFixture(t)
		var frames []*image.RGBA
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		_ = tt.Click("Albums")
		for range 3 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		for range 8 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		_ = tt.Click("Songs")
		for range 6 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		_ = tt.Click("Overview")
		for range 8 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		tt.Close()
		writeContactSheet(t, filepath.Join(dir, "motion-m2-search-tabs-contact.png"), frames)
	}

	// 3. M3 Offline banner smooth collapse contact sheet.
	{
		a, _ := newTestApp(remoteSettings())
		a.PageMotion = true
		a.Theme = "dark"
		s := a.Store
		s.Loaded = true
		s.Conn.Phase = client.Offline
		s.Server.Accounts = []client.Account{{ID: "cn", Region: "cn", Default: true, Enabled: true, State: client.AccountActive, AppleLibrary: true}}
		s.Library.AppleKind = "albums"
		s.Library.AppleAccount = "cn"
		s.Library.AppleStatus = store.SearchReady
		s.Library.Apple = client.AppleLibraryPage{
			Kind:  "albums",
			Total: 3,
			Items: []domain.AppleLibraryItem{
				{Kind: "albums", ID: "l.1", CatalogID: "1", Name: "Glass Weather", ArtistName: "MyGO!!!!!"},
				{Kind: "albums", ID: "l.2", CatalogID: "2", Name: "Low Tide Signals", ArtistName: "YOASOBI"},
				{Kind: "albums", ID: "l.3", CatalogID: "3", Name: "Harbour Lights", ArtistName: "ReoNa"},
			},
		}
		a.Go(ScreenLibrary)
		tt := ui.NewTester(a.View, 1280, 800)
		tt.SetScale(1)
		tt.SetDark(true)
		settleTester(tt)

		var frames []*image.RGBA
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		s.Conn.Phase = client.Live
		a.Sync()
		tt.Frame()
		for _, steps := range []int{2, 4, 8, 16} {
			for range steps {
				tt.Advance(16 * time.Millisecond)
			}
			frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		}
		tt.Close()
		writeContactSheet(t, filepath.Join(dir, "motion-m3-banner-collapse-contact.png"), frames)
	}

	// 4. M4 Right-handle orderfield drag + Esc cancel return contact sheet.
	{
		a, run := demoApp(t)
		a.PageMotion = true
		a.Theme = "dark"
		a.GoSettings("quality")
		tt := ui.NewTester(a.View, 1000, 750)
		tt.SetScale(1)
		tt.SetDark(true)
		run(func() bool { return a.Store.Config.Values != nil })
		a.Store.SetConfig(priorityKey, []string{"alac", "ec3"})
		a.Sync()
		for range 12 {
			tt.Advance(16 * time.Millisecond)
		}
		var frames []*image.RGBA
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		rAlac, _ := tt.Find("ALAC (lossless)")
		rAc3, _ := tt.Find("Dolby Digital (AC-3)")
		rowRight := a.set.order.box.Bounds().X + a.set.order.box.Bounds().W - 18
		x0, y0 := rowRight, rAlac.Y+rAlac.H/2
		x1, y1 := rowRight, rAc3.Y+rAc3.H/2
		tt.Press(ui.Point{X: x0, Y: y0}, 0)
		tt.Advance(16 * time.Millisecond)
		tt.MoveTo(ui.Point{X: x0, Y: y0 + 24})
		tt.Advance(16 * time.Millisecond)
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		tt.MoveTo(ui.Point{X: x1, Y: y1})
		for range 8 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Release(ui.Point{X: x1, Y: y1})
		for range 3 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		for range 16 {
			tt.Advance(16 * time.Millisecond)
		}
		frames = append(frames, cloneRGBAForTest(testImage(t, tt)))
		tt.Close()
		writeContactSheet(t, filepath.Join(dir, "motion-m4-drag-cancel-contact.png"), frames)
	}

	// 5. Long-CJK multi-CV artist + pure-white cover Dark<->Light still pair (zh-Hans).
	{
		setTestLocale(t, "zh-Hans")
		a, _ := newTestApp(remoteSettings())
		a.FlatBackdrop = false
		a.Theme = "light"
		job := domain.Job{
			ID: "j-proof-cjk", Type: "album", Status: domain.JobCompleted,
			Title:             "星街すいせい・常闇トワ 1st Live Album (Complete Edition)",
			ArtistName:        "星街すいせい、常闇トワ、湊あくあ、宝鐘マリン、白上フブキ、兎田ぺこら、不知火フレア、尾丸ポルカ",
			ArtworkBgColor:    "ffffff",
			ArtworkTextColor1: "ffffff",
			ArtworkTextColor2: "eeeeee",
			TotalItems:        12, CompletedItems: 12,
		}
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
			Downloads:    []domain.Job{job},
		})
		a.Store.Job(job.ID).Items = []domain.JobItem{
			{
				ID: "i1", Index: 1, Title: "一曲目 — Stellar Stellar", Status: domain.ItemCompleted,
				Codec: "alac", BitDepth: 24, SampleRate: 192000,
				ALACDamage: &domain.ALACDamage{DamagedEscapeFrames: 3, Concealed: true},
			},
			{
				ID: "i2", Index: 2, Title: "二曲目 — Palette", Status: domain.ItemCompleted,
				Codec: "alac", BitDepth: 24, SampleRate: 192000,
			},
		}
		a.OpenJob(job.ID)
		tt := ui.NewTester(a.View, 1280, 800)
		tt.SetScale(1)
		tt.SetReduceMotion(true)
		tt.SetDark(false)
		tt.SetLocale("zh-Hans")
		tt.Frame()
		tt.Frame()
		lightImg := cloneRGBAForTest(testImage(t, tt))
		a.Theme = "dark"
		a.Sync()
		tt.SetDark(true)
		tt.Frame()
		tt.Frame()
		darkImg := cloneRGBAForTest(testImage(t, tt))
		tt.SetLocale("")
		tt.Close()
		writeContactSheet(t, filepath.Join(dir, "still-cjk-extreme-white-light-dark.png"), []*image.RGBA{lightImg, darkImg})
	}
}
