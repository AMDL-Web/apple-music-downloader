package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func assertWithinWindow(t *testing.T, r ui.Rect, label string, winW, winH float32) {
	t.Helper()
	if r.W <= 0 || r.H <= 0 {
		t.Errorf("%q collapsed to empty rect %+v", label, r)
		return
	}
	if r.X < -0.5 || r.Y < -0.5 || r.X+r.W > winW+0.5 || r.Y+r.H > winH+0.5 {
		t.Errorf("%q rect %+v overflows %.0fx%.0f window", label, r, winW, winH)
	}
}

func assertMinGap(t *testing.T, name string, gap, want float32) {
	t.Helper()
	if gap < want-0.5 {
		t.Errorf("%s: gap %.2f DIP, want >= %.2f (short %.2f)", name, gap, want, want-gap)
	}
}

func assertNoHorizontalOverlap(t *testing.T, a, b ui.Rect, labelA, labelB string) {
	t.Helper()
	// Only enforce horizontal separation when vertical bands overlap.
	if a.Y+a.H <= b.Y+0.5 || b.Y+b.H <= a.Y+0.5 {
		return
	}
	if a.X+a.W > b.X+1 {
		t.Errorf("%q → %q: horizontal overlap %.2f DIP, want <= 1 (right %.2f, left %.2f)", labelA, labelB, a.X+a.W-b.X, a.X+a.W, b.X)
	}
}

// visibleTarget is for actions expected to be fully exposed in this state.
// A partially scrolled item can have nonempty Bounds even when clipped.
func visibleTarget(t *testing.T, tt *ui.Tester, role ui.AccessRole, name string) ui.Rect {
	t.Helper()
	n, ok := tt.AccessByRole(role, name)
	r, full := n.Bounds, n.UnclippedBounds
	if !ok || n.Offscreen || n.Disabled || r.Empty() || full.Empty() || full.W-r.W > 0.5 || full.H-r.H > 0.5 {
		t.Fatalf("%q: want fully visible enabled target, found=%v disabled=%v visible=%v full=%v DIP", name, ok, n.Disabled, r, full)
	}
	return full
}

// Measure the painted border enclosing a control in window DIPs. The glass
// can extend beyond its hit target or include a border outside its padding.
func enclosingGlassBorder(t *testing.T, tt *ui.Tester, width float32, name string, target ui.Rect) ui.Rect {
	t.Helper()
	scene := tt.Scene()
	scale := float32(scene.Width) / width
	var capsule ui.Rect
	for _, op := range scene.Ops {
		if op.Border[0] == 0 {
			continue
		}
		r := op.Transform.Bounds(op.Rect)
		box := ui.Rect{X: r.X / scale, Y: r.Y / scale, W: r.W / scale, H: r.H / scale}
		if !box.Contains(target.Center()) || box.H <= target.H {
			continue
		}
		if !capsule.Empty() {
			t.Fatalf("%s: ambiguous borders %v and %v around %v DIP", name, capsule, box, target)
		}
		capsule = box
	}
	if capsule.Empty() {
		t.Fatalf("%s: missing glass border around %v DIP", name, target)
	}
	return capsule
}

// Allow half a window DIP for layout snapping.
const centerTolerance = .5

func assertCenterY(t *testing.T, name string, r ui.Rect, axis float32) {
	t.Helper()
	if delta := r.Center().Y - axis; r.Empty() || abs32(delta) > centerTolerance {
		t.Errorf("%s: center Y %.2f DIP, want %.2f (delta %+.2f, tolerance %.2f, rect %v)", name, r.Center().Y, axis, delta, centerTolerance, r)
	}
}

func assertCenterX(t *testing.T, name string, r ui.Rect, axis float32) {
	t.Helper()
	if delta := r.Center().X - axis; r.Empty() || abs32(delta) > centerTolerance {
		t.Errorf("%s: center X %.2f DIP, want %.2f (delta %+.2f, tolerance %.2f, rect %v)", name, r.Center().X, axis, delta, centerTolerance, r)
	}
}

// Only compare targets that must keep exactly the same hit box across states.
func assertStableBounds(t *testing.T, name string, before, after ui.Rect) {
	t.Helper()
	if before.Empty() || before != after {
		t.Errorf("%s: bounds %v DIP, want %v (delta x %+.2f y %+.2f w %+.2f h %+.2f)", name, after, before, after.X-before.X, after.Y-before.Y, after.W-before.W, after.H-before.H)
	}
}

// TestCJKAndBrightCoverLayoutInvariants exercises production backdrop rendering
// (FlatBackdrop=false) with a long multi-CV CJK artist credit and a pure-white
// cover across Latin and CJK locales at both standard and narrow viewports.
// Catches layout overflow, sibling overlap, and CJK tag font-metric truncation.
func TestCJKAndBrightCoverLayoutInvariants(t *testing.T) {
	// Not t.Parallel(): setTestLocale mutates process-wide locale state via t.Setenv.

	const (
		cjkTitle  = "星街すいせい・常闇トワ 1st Live Album (Complete Edition)"
		cjkArtist = "星街すいせい、常闇トワ、湊あくあ、宝鐘マリン、白上フブキ、兎田ぺこら、不知火フレア、尾丸ポルカ"
	)

	for _, tc := range []struct {
		locale string
		winW   float32
		winH   float32
	}{
		{locale: "en", winW: 1280, winH: 800},
		{locale: "zh-Hans", winW: 1280, winH: 800},
		{locale: "ja", winW: 960, winH: 720},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			setTestLocale(t, tc.locale)

			var wantTagW float32
			measureTT := stillTester(func() {
				wantTagW = uikit.TagTextWidth("ALAC 24/96")
			}, 400, 80)
			measureTT.SetLocale(tc.locale)
			measureTT.Frame()

			a, _ := newTestApp(remoteSettings())
			a.FlatBackdrop = false
			a.PageMotion = true
			a.Theme = "light"
			a.Screen = ScreenQueue

			job := domain.Job{
				ID:                "j-cjk-bright",
				Type:              "album",
				Status:            domain.JobCompleted,
				Title:             cjkTitle,
				ArtistName:        cjkArtist,
				ArtworkBgColor:    "ffffff",
				ArtworkTextColor1: "121214",
				ArtworkTextColor2: "3a3a3c",
				ArtworkTextColor3: "636366",
				ArtworkTextColor4: "8e8e93",
				TotalItems:        12,
				CompletedItems:    12,
			}
			a.Store.ApplySnapshot(client.DownloadList{
				StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
				Downloads:    []domain.Job{job},
			})
			a.Store.Job(job.ID).Items = []domain.JobItem{
				{ID: "i1", Index: 1, Status: domain.ItemCompleted, Codec: "alac", BitDepth: 24, SampleRate: 96000},
			}

			// 1. Queue Hero with bright cover + long CJK artist.
			tt := ui.NewTester(a.View, tc.winW, tc.winH)
			t.Cleanup(func() { tt.SetLocale("") })
			tt.SetLocale(tc.locale)
			tt.Frame()
			tt.Advance(40 * 1e6)
			tt.Frame()

			artistR, okArtist := tt.Find(cjkArtist)
			tagR, okTag := tt.Find("ALAC 24/96")
			if !okArtist || !okTag {
				t.Fatalf("queue hero missing elements: artist=%v tag=%v in %q", okArtist, okTag, tt.Texts())
			}
			assertWithinWindow(t, artistR, "queue hero artist", tc.winW, tc.winH)
			assertWithinWindow(t, tagR, "queue hero quality tag", tc.winW, tc.winH)
			if tagR.W < wantTagW-1.5 {
				t.Errorf("locale %s: quality tag width %.1f < shaped width %.1f (possible CJK font mismatch)", tc.locale, tagR.W, wantTagW)
			}
			assertNoHorizontalOverlap(t, artistR, tagR, "queue hero artist", "queue hero quality tag")

			// 2. Album Page opened from that job: artist must stay clamped within window bounds.
			a.OpenJob(job.ID)
			a.Store.Search.Album.Status = store.SearchReady
			a.Store.Search.Album.Album = client.Album{
				ID:                "1999888777",
				Storefront:        "jp",
				Title:             cjkTitle,
				ArtistName:        cjkArtist,
				ArtistID:          "1700000099",
				ArtworkBgColor:    "ffffff",
				ArtworkTextColor1: "121214",
				ArtworkTextColor2: "3a3a3c",
				AudioTraits:       []string{"lossless", "hi-res-lossless"},
				TrackCount:        2,
				DiscCount:         1,
				Tracks: []client.AlbumTrack{
					{ID: "t1", DiscNumber: 1, TrackNumber: 1, Name: "一曲目 — Long Track Title", DurationMS: 241_000},
					{ID: "t2", DiscNumber: 1, TrackNumber: 2, Name: "二曲目 — Second Track", DurationMS: 198_000},
				},
			}
			tt.Frame()
			tt.Advance(500 * 1e6)
			tt.Frame()

			pageArtistR, okPageArtist := tt.Find(cjkArtist)
			if !okPageArtist {
				t.Fatalf("album page missing artist in %q", tt.Texts())
			}
			assertWithinWindow(t, pageArtistR, "album page artist", tc.winW, tc.winH)
		})
	}
}
