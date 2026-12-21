package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestQueueReturnFollowsVisibleDownload(t *testing.T) {
	t.Parallel()
	done := func(id, album string, minutes int) domain.Job {
		at := time.Unix(1700000000, 0).Add(time.Duration(minutes) * time.Minute)
		return domain.Job{
			ID: id, Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: album,
			Title: "Album " + album, ArtistName: "Band", TotalItems: 1, CompletedItems: 1,
			Status: domain.JobCompleted, CreatedAt: at, UpdatedAt: at, FinishedAt: &at,
		}
	}
	running := func(j domain.Job) domain.Job {
		j.Status, j.FinishedAt, j.CompletedItems = domain.JobRunning, nil, 0
		return j
	}
	first, old, next := done("a", "101", 2), done("b", "102", 1), done("c", "103", 4)
	again := done("b2", "102", 3)
	for _, tc := range []struct {
		name, from, want string
		before, after    []domain.Job
	}{
		{"redownload", "wall:b", "hero:b2", []domain.Job{first, old}, []domain.Job{again, first, old}},
		{"old cover still visible", "wall:b", "hero:b2", []domain.Job{first, old}, []domain.Job{running(again), first, old}},
		{"another run owns hero", "wall:b", "wall:b2", []domain.Job{first, old}, []domain.Job{running(next), again, first, old}},
		{"hero displaced", "hero:a", "wall:a", []domain.Job{first, old}, []domain.Job{next, first, old}},
		{"hero redownload", "hero:b", "hero:b2", []domain.Job{old}, []domain.Job{again, first, old}},
		{"wall reordered", "wall:b", "wall:b", []domain.Job{first, old}, []domain.Job{next, first, old}},
		{"finished row", "row:c", "hero:c", []domain.Job{running(next), first}, []domain.Job{next, first}},
		{"finished sidebar", "now:c", "hero:c", []domain.Job{running(next), first}, []domain.Job{next, first}},
		{"sidebar hidden", "now:c", "hero:c", []domain.Job{running(next), first}, []domain.Job{running(next), first}},
		{"sidebar unchanged", "now:c", "now:c", []domain.Job{running(next), first}, []domain.Job{running(next), first}},
		{"still downloading", "row:c", "row:c", []domain.Job{running(next), first}, []domain.Job{running(next), first}},
		{"wall hidden", "wall:b", "", []domain.Job{first, old}, []domain.Job{first, old}},
		{"visible record", "wall:b", "row:album:102", []domain.Job{first, old}, []domain.Job{first, old}},
		{"removed", "wall:b", "", []domain.Job{first, old}, []domain.Job{first}},
		{"removed during close", "wall:b", "wall:b", []domain.Job{first, old}, []domain.Job{first, old}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			a, _ := newTestApp(remoteSettings())
			a.Screen, a.PageMotion = ScreenQueue, true
			apply := func(jobs []domain.Job) {
				counts := domain.JobStatusCounts{Total: len(jobs)}
				for _, j := range jobs {
					if j.Status == domain.JobRunning {
						counts.Running++
					} else {
						counts.Completed++
					}
				}
				a.Store.ApplySnapshot(client.DownloadList{Downloads: jobs, StatusCounts: counts})
				a.Sync()
			}
			apply(tc.before)
			tt := ui.NewTester(a.View, 1280, 900)
			defer tt.Close()
			advance := func(n int) {
				for range n {
					tt.Advance(16 * time.Millisecond)
				}
			}
			advance(20)
			_, id, _ := strings.Cut(tc.from, ":")
			a.openingFrom(tc.from)
			a.OpenJob(id)
			advance(60)
			f := &a.fly
			if f.q != 1 || f.pick.W == 0 {
				t.Fatalf("missing opening flight from %s: q=%v pick=%v", tc.from, f.q, f.pick)
			}
			apply(tc.after)
			if tc.name == "visible record" {
				rec := store.Record{Ref: domain.ResourceRef{Kind: old.ResourceKind, ID: old.ResourceID}, Name: old.Title}
				rec.State = domain.RecordComplete
				a.Store.SeedQueue([]store.Record{rec})
				a.Sync()
			}
			if tc.name == "wall hidden" || tc.name == "visible record" {
				tt.Resize(900, 560)
			} else if tc.name == "sidebar hidden" {
				tt.Resize(840, 800)
			}
			advance(30)
			a.Back()
			tt.Frame()
			frames := 0
			var removedAt ui.Rect
			for range 60 {
				advance(1)
				if !f.moving {
					break
				}
				if f.q >= 1 {
					continue
				}
				frames++
				if removedAt.W > 0 {
					if f.growRect != removedAt || f.from != "" {
						t.Fatalf("continued toward a removed tile: %v -> %v (%s)", removedAt, f.growRect, f.from)
					}
					continue
				}
				if f.from != tc.want || f.grow != growsFrom(tc.want) || (f.paired[partCover] == flies) != (tc.want != "") {
					t.Fatalf("q=%.3f: returning to %q grow=%v pairing=%v, want %q", f.q, f.from, f.grow, f.paired[partCover], tc.want)
				}
				if strings.HasPrefix(tc.want, "hero:") && (f.paired[partTitle] != morphs || len(f.wall) == 0) {
					t.Fatalf("q=%.3f: no hero handoff: title=%v wall=%d", f.q, f.paired[partTitle], len(f.wall))
				}
				if tc.name == "removed during close" && frames == 2 {
					removedAt = f.growRect
					apply([]domain.Job{first})
				}
			}
			if frames == 0 || f.q != 0 || a.Store.DetailID != "" {
				t.Fatalf("close did not finish: frames=%d q=%v detail=%q", frames, f.q, a.Store.DetailID)
			}
		})
	}
}

// At the moving seam, the Queue toolbar used to peek out over the tracks,
// disappear behind the rising panel and reappear after a blank frame.
func TestQueueReturnRevealsToolbarOnce(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen, a.PageMotion, a.Theme = ScreenQueue, true, "dark"
	seedLongArtistJob(a, domain.JobCompleted, true)
	a.Store.SeedQueue(nil)
	a.Sync()
	tt := ui.NewTester(a.View, 1256, 752)
	defer tt.Close()
	tt.SetDark(true)
	tt.Advance(time.Second)
	tab, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatal("missing queue tabs")
	}
	a.openingFrom(heroFrom(a.Store.Job("j-oshi")))
	a.OpenJob("j-oshi")
	a.Sync()
	tt.Advance(time.Second)
	a.Back()
	a.Sync()
	last := 0
	frames := 0
	for range 32 {
		tt.Frame()
		if !a.fly.moving || a.fly.q > .72 || a.fly.q < .15 {
			continue
		}
		frames++
		img := testImage(t, tt)
		// The selected tab brightens as it comes into view. Allow a few
		// levels of noise from the backdrop and antialiasing.
		light := 0
		for y := int(tab.Y); y < int(tab.Y+tab.H); y++ {
			for x := int(tab.X); x < int(tab.X+tab.W); x++ {
				light += int(img.RGBAAt(x, y).G)
			}
		}
		light /= max(1, int(tab.W*tab.H))
		// Below the tabs, at least one list must still have visible ink.
		ink := 0
		for y := int(tab.Y + tab.H); y < int(tab.Y+tab.H)+142; y++ {
			for x := int(tab.X) - 60; x < img.Bounds().Dx()*4/5; x++ {
				if img.RGBAAt(x, y).G > 65 {
					ink++
				}
			}
		}
		if light+4 < last {
			t.Errorf("toolbar faded back out at q %.3f (%d -> %d)", a.fly.q, last, light)
		}
		if ink == 0 {
			t.Errorf("blank list at q %.3f", a.fly.q)
		}
		last = light
	}
	if frames == 0 {
		t.Fatal("did not cross the two panels")
	}
}

// Regression test: returning from a single-job hero detail (no recentWall row
// separating the hero cover from queue-toolbar) must not let ScreenAlbum's
// flying cover shadow darken the active All tab pill and flash bright on the
// final unmount frame.
func TestQueueSingleHeroReturnDoesNotFlashActiveTabOnLanding(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen, a.PageMotion, a.Theme = ScreenQueue, true, "dark"
	seedLongArtistJob(a, domain.JobCompleted, true)
	a.Store.SeedQueue(nil)
	a.Sync()
	tt := ui.NewTester(a.View, 1256, 752)
	defer tt.Close()
	tt.SetDark(true)
	tt.Advance(time.Second)

	tab, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatal("missing queue tabs")
	}
	pillTopLuma := func() float64 {
		img := testImage(t, tt)
		// Sample the upper portion of the bright active "All" pill directly
		// beneath the hero cover where its drop shadow used to darken it.
		x0, x1 := int(tab.X)+4, max(int(tab.X)+5, int(tab.X+tab.W)-4)
		y0, y1 := int(tab.Y)+1, max(int(tab.Y)+2, int(tab.Y)+6)
		sum, n := 0.0, 0
		for y := y0; y < y1; y++ {
			for x := x0; x < x1; x++ {
				px := img.RGBAAt(x, y)
				sum += 0.2126*float64(px.R) + 0.7152*float64(px.G) + 0.0722*float64(px.B)
				n++
			}
		}
		return sum / float64(max(1, n))
	}

	rest := pillTopLuma()
	if rest < 140 {
		t.Fatalf("expected bright active All pill at rest, got luma %.1f", rest)
	}
	a.openingFrom(heroFrom(a.Store.Job("j-oshi")))
	a.OpenJob("j-oshi")
	a.Sync()
	tt.Advance(time.Second)
	a.Back()
	a.Sync()

	checkedTail := false
	for range 60 {
		tt.Frame()
		if !a.fly.moving {
			break
		}
		if a.fly.q > 0 && a.fly.q < 0.20 {
			checkedTail = true
			got := pillTopLuma()
			if rest-got > 4 {
				t.Fatalf("landing frame at q=%.3f darkened active All pill: luma %.1f vs rest %.1f (drop %.1f)", a.fly.q, got, rest, rest-got)
			}
		}
	}
	if !checkedTail {
		t.Fatal("never sampled landing frames (0 < q < 0.20)")
	}
	if a.fly.moving {
		t.Fatal("return flight did not settle")
	}
	landed := pillTopLuma()
	if rest-landed > 2 || landed-rest > 2 {
		t.Fatalf("settled All pill luma %.1f differs from initial rest %.1f", landed, rest)
	}
}
