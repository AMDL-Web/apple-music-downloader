//go:build !js

package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestRecentWallFitsWhileSidebarSlides(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, size := range [][2]float32{{1048, 800}, {1280, 800}, {1440, 900}} {
		w, h := size[0], size[1]
		t.Run(fmt.Sprint(w), func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.Screen = ScreenQueue
			a.PageMotion = true
			var jobs []domain.Job
			for i := range 24 {
				jobs = append(jobs, domain.Job{ID: fmt.Sprint(i), Type: "album", Title: fmt.Sprintf("Wall album %d", i), Status: domain.JobCompleted, TotalItems: 1, CompletedItems: 1})
			}
			a.Store.ApplySnapshot(client.DownloadList{Downloads: jobs})
			tt := ui.NewTester(a.View, w, h)
			defer tt.Close()
			tt.Advance(500 * time.Millisecond)
			previous := map[string]float32{}
			count := func(closing bool) int {
				t.Helper()
				n := 0
				for _, j := range jobs {
					if b, ok := tt.Find(j.Title); ok && b.H == wallTile {
						n++
						if x, known := previous[j.ID]; known && ((closing && b.X > x+.01) || (!closing && b.X < x-.01)) {
							t.Errorf("cover %s reversed direction at %g: %g to %g", j.ID, w, x, b.X)
						}
						previous[j.ID] = b.X
						if b.X+b.W > w-28+.5 {
							t.Fatalf("tile %s at %v extends beyond wall (main width %g)", j.ID, b, a.sig.mainSize.Peek().Width)
						}
					}
				}
				return n
			}
			before := count(true)
			if before == 0 {
				t.Fatal("no recent covers")
			}
			a.ToggleSidebar()
			for range 15 {
				tt.Frame()
				count(true)
			}
			if n := count(true); n <= before {
				t.Errorf("wall failed to grow: %d -> %d", before, n)
			}
			a.ToggleSidebar()
			for range 15 {
				tt.Frame()
				count(false)
			}
			if n := count(false); n != before {
				t.Errorf("wall failed to shrink: %d -> %d", before, n)
			}
		})
	}
}

func TestRecentWallSpacingWhenLastCoverFits(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	// One more finished album than fits beside the open sidebar.
	for _, tc := range []struct {
		w, h float32
		done int
	}{{1048, 800, 11}, {1280, 800, 14}, {1440, 900, 16}} {
		t.Run(fmt.Sprint(tc.w), func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.Screen, a.PageMotion = ScreenQueue, true
			jobs := []domain.Job{{ID: "active", Type: "album", Title: "Current", Status: domain.JobRunning}}
			for i := range tc.done {
				jobs = append(jobs, domain.Job{ID: fmt.Sprint(i), Type: "album", Title: fmt.Sprintf("Cover %d", i), Status: domain.JobCompleted})
			}
			a.Store.ApplySnapshot(client.DownloadList{Downloads: jobs, StatusCounts: domain.JobStatusCounts{
				Running: 1, Completed: tc.done, Total: len(jobs),
			}})
			a.Sync()
			tt := ui.NewTester(a.View, tc.w, tc.h)
			defer tt.Close()
			tt.Advance(500 * time.Millisecond)
			first, ok := tt.Find(jobs[1].Title)
			if !ok || first.H != wallTile {
				t.Fatalf("missing first cover: %v", first)
			}
			hero := a.queueHeroCoverEl.Bounds()
			if gap := first.Y - hero.Y - hero.H; gap != 26 {
				t.Fatalf("hero to wall gap = %g, want 24 DIP hero padding plus 2 DIP wall inset", gap)
			}
			// The last cover must cross the fit boundary. A stationary wall
			// would also satisfy the vertical position check on its own.
			checkCount := func(want int) {
				t.Helper()
				visible := 0
				for _, job := range jobs[1:] {
					if r, ok := tt.Find(job.Title); ok && r.H == wallTile && r.X >= 0 && r.X+r.W <= tc.w {
						visible++
					}
				}
				if visible != want {
					t.Fatalf("visible covers = %d, want %d of %d", visible, want, tc.done)
				}
			}
			checkCount(tc.done - 1)
			for _, want := range []int{tc.done, tc.done - 1} {
				a.ToggleSidebar()
				for frame := range 20 {
					tt.Frame()
					b, ok := tt.Find(jobs[1].Title)
					if !ok || b.Y != first.Y {
						t.Fatalf("frame %d: cover moved vertically, first %v, now %v", frame, first, b)
					}
				}
				checkCount(want)
			}
		})
	}
}

func TestLinkPreviewAccessAndDesktopSpacing(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	s := a.Store
	const url = "https://music.apple.com/jp/album/example/123"
	s.SetOmniText(url)
	l := s.Omni.Links[0]
	l.State = store.LinkReady
	l.Lookup = client.Lookup{Type: "album", ID: "123", Title: "Example", ArtistName: "Artist", Storefront: "jp", TrackCount: 12}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	for _, w := range []float32{1280, 390, 1048, 1440} {
		tt.Resize(w, 800)
		reason := fmt.Sprintf("Rejected %g", w)
		s.Omni.Result = &domain.BatchSubmitResponse{Results: []domain.SubmitResult{{URL: url, Error: &domain.SubmitError{Message: reason}}}}
		a.Sync()
		mobileSettleFrames(tt, 4)
		title, facts := linkText(l)
		var spoken []string
		for _, el := range tt.AccessAll() {
			if !el.Offscreen {
				spoken = append(spoken, el.Name, el.Description)
			}
		}
		all := strings.Join(spoken, " ")
		if !strings.Contains(all, facts) || !strings.Contains(all, reason) {
			t.Errorf("%g: inaccessible facts or refusal in %q", w, all)
		}
		open, ok := tt.AccessByRole(ui.RoleButton, locales.LinkOpen(title))
		if !ok || open.Offscreen {
			t.Fatal("no open action")
		}
		text, ok := tt.Find(facts)
		if w > 390 && (!ok || open.Bounds.W != 64 || text.X-open.Bounds.X-open.Bounds.W != 12) {
			t.Errorf("%g: cover %v, facts %v", w, open.Bounds, text)
		}
		if w == 390 && !strings.Contains(open.Description, locales.LinkRefused()) {
			t.Errorf("status missing from accessible label %q", open.Description)
		}
		if w == 390 && open.Bounds.W < 200 {
			t.Errorf("phone card lost its tap target: %v", open.Bounds)
		}
	}
}

func TestTouchPreferenceUpdatesMountedActions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Player = NewPlayback()
	a.Player.Available.Set(true)
	a.ensureSignals()
	item := func() domain.AppleLibraryItem { return domain.AppleLibraryItem{CatalogID: "123", Name: "Track"} }
	tt := stillTester(func() {
		a.sig.ctx = ui.Current()
		ui.Column().Style(style.Width(580), style.Gap(10)).Children(func() {
			ui.Box().Group().Style(style.Width(44), style.Height(44)).Children(func() { a.appleSongPlay(item) })
			ui.Box().Group().Style(style.Width(90), style.Height(90)).Children(func() { a.appleTilePlay("albums", item) })
			ui.Box().Group().Style(style.Width(140), style.Height(80)).Children(func() { a.videoPosterPlayButton("123", false, func() {}) })
			a.ruleRow(ui.NewStore(ruleSnap{ID: "first", Name: "First", Total: 2}))
		})
	}, 1280, 800)
	defer tt.Close()
	tt.MoveTo(ui.Point{X: 900, Y: 400})
	tt.Advance(300 * time.Millisecond)
	rest := captureFrameForPixelCheck(t, tt)
	for _, touch := range []bool{true, false} {
		tt.SetPreferences(ui.Preferences{NoHover: touch, ReduceMotion: true})
		tt.Advance(300 * time.Millisecond)
		want := float32(26)
		if touch {
			want = 32
		}
		move, ok := tt.AccessByRole(ui.RoleButton, locales.RuleMoveDown("First"))
		if !ok || move.Bounds.W != want || move.Bounds.H != want {
			t.Errorf("touch %t: move button %v", touch, move.Bounds)
		}
		t.Run(fmt.Sprintf("touch-%t-pixels", touch), func(t *testing.T) {
			now := testImage(t, tt)
			for _, r := range []ui.Rect{{W: 44, H: 44}, {Y: 54, W: 90, H: 90}, {Y: 154, W: 140, H: 80}} {
				if (regionDiffPixels(t, rest, now, r) > 0) != touch {
					t.Errorf("touch %t: play visibility stale in %v", touch, r)
				}
			}
		})
	}
}
