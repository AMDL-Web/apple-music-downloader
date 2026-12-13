package ui

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// panelWindow stands for the tray panel's window: FitPanel resizes it, as
// the flyout's SetContentSize does, once the frame asking for it ends.
type panelWindow struct {
	*fakeActions
	tt   *ui.Tester
	fits []float32
	// shown is the window's height now.
	shown int
}

func (w *panelWindow) FitPanel(h float32) { w.fits = append(w.fits, h) }

// height is the window's height: the last fit, or the one it opened at.
func (w *panelWindow) height(open float32) float32 {
	if len(w.fits) == 0 {
		return open
	}
	return w.fits[len(w.fits)-1]
}

// resize gives the window the height the panel last asked for. A window
// resized draws a frame; one left as it is draws none.
func (w *panelWindow) resize() {
	if h := int(w.height(460) + 0.999); h != w.shown {
		w.shown = h
		w.tt.Resize(PanelWidth, float32(h))
	}
}

// panelBusy is a download under way, with two more queued: the panel's
// tallest ordinary state, with chips, the "downloading now" card and two
// small rows.
func panelBusy(s *store.Store, now time.Time) {
	started := now.Add(-2 * time.Minute)
	running := &store.Job{Job: domain.Job{ID: "run", Type: "album", Status: domain.JobRunning, Title: "Midnight Archive", ArtistName: "The Long Signal",
		TotalItems: 12, CompletedItems: 4, CreatedAt: started, StartedAt: &started}}
	q1 := &store.Job{Job: domain.Job{ID: "q1", Type: "album", Status: domain.JobQueued, Title: "Second Album", ArtistName: "Someone", TotalItems: 9, CreatedAt: now}}
	q2 := &store.Job{Job: domain.Job{ID: "q2", Type: "album", Status: domain.JobQueued, Title: "Third Album", ArtistName: "Someone Else", TotalItems: 7, CreatedAt: now}}
	s.Loaded = true
	s.Jobs = []*store.Job{running, q1, q2}
	s.InvalidateJobs()
}

// panelIdle is what panelBusy turns into once every download finished.
func panelIdle(s *store.Store, now time.Time) {
	s.Loaded = true
	if len(s.Jobs) == 0 {
		panelBusy(s, now)
	}
	for _, j := range s.Jobs {
		done := now
		j.Status, j.FinishedAt, j.CompletedItems = domain.JobCompleted, &done, j.TotalItems
	}
	s.InvalidateJobs()
}

// settledPanelHeight is the height a panel newly opened on a state fits
// itself to.
func settledPanelHeight(t *testing.T, seed func(*store.Store, time.Time), now time.Time) float32 {
	t.Helper()
	a, act := newTestApp(remoteSettings())
	seed(a.Store, now)
	w := &panelWindow{fakeActions: act, shown: 460}
	a.Act = w
	w.tt = ui.NewTester(a.Panel, PanelWidth, 460)
	for i := 0; i < 5; i++ {
		w.resize()
		w.tt.Advance(5 * time.Millisecond)
	}
	if len(w.fits) == 0 {
		t.Fatal("the panel never fitted its window")
	}
	return w.height(460)
}

// The panel's window follows its content as the store changes, without
// waiting for another frame to come by: the store's change is the only
// frame the window gets (App.post invalidates it), and the next one the
// panel asks for itself is ten seconds away (store.ServerEvery).
func TestPanelFitsItsContentAsTheStoreChanges(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	busy := settledPanelHeight(t, panelBusy, now)
	idle := settledPanelHeight(t, panelIdle, now)
	if busy <= idle {
		t.Fatalf("busy panel %v is not taller than the idle one %v", busy, idle)
	}

	for _, tc := range []struct {
		name       string
		from, to   func(*store.Store, time.Time)
		want, open float32
	}{
		{"downloads finish", panelBusy, panelIdle, idle, busy},
		{"a download starts", panelIdle, panelBusy, busy, idle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, act := newTestApp(remoteSettings())
			tc.from(a.Store, now)
			w := &panelWindow{fakeActions: act, shown: 460}
			a.Act = w
			w.tt = ui.NewTester(a.Panel, PanelWidth, 460)
			for i := 0; i < 5; i++ {
				w.resize()
				w.tt.Advance(5 * time.Millisecond)
			}
			if got := w.height(460); got != tc.open {
				t.Fatalf("opened at %v, want %v", got, tc.open)
			}
			tc.to(a.Store, now)
			a.Sync()
			// App.post's Sync, and the frames that one asks for
			// at once: no timer runs.
			w.tt.Frame()
			if got := w.height(460); got != tc.want {
				t.Errorf("after the change the window is %v high, its content %v", got, tc.want)
			}
			// Settled, the panel asks for no more frames or fitting.
			w.resize()
			if w.tt.FrameRequested() {
				t.Error("the settled panel still asks for frames")
			}
			fits := len(w.fits)
			w.tt.Advance(time.Second)
			if len(w.fits) != fits {
				t.Errorf("the settled panel fitted its window again: %v", w.fits[fits:])
			}
		})
	}
}

func TestPanelPasteLinkPastesClipboardAndShowsWindowAfterStateChange(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const (
		link1 = "https://music.apple.com/us/album/igor/1463409338"
		link2 = "https://music.apple.com/us/song/earfquake/1463409339"
	)

	t.Run("button click pastes link before ShowWindow and skips refit on closing pass", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		a.Screen = ScreenQueue
		act.clipboard = link1
		w := &panelWindow{fakeActions: act, shown: 460}
		var screenOnShow Screen
		var textOnShow string
		var focusOnShow bool
		act.onShow = func() {
			screenOnShow = a.Screen
			textOnShow = a.Store.Omni.Text
			focusOnShow = a.focusField
		}
		a.Act = w
		w.tt = ui.NewTester(a.Panel, PanelWidth, 460)
		for i := 0; i < 3; i++ {
			w.resize()
			w.tt.Advance(5 * time.Millisecond)
		}
		fitsBefore := len(w.fits)

		if err := w.tt.Click(locales.PanelPasteLink(shortcutLabel)); err != nil {
			t.Fatalf("click Paste link: %v (texts: %q)", err, w.tt.Texts())
		}
		if act.shown != 1 {
			t.Fatalf("ShowWindow calls = %d, want 1", act.shown)
		}
		if screenOnShow != ScreenHome || textOnShow != link1 || !focusOnShow {
			t.Fatalf("state on ShowWindow: screen=%v text=%q focusField=%v", screenOnShow, textOnShow, focusOnShow)
		}
		if len(w.fits) != fitsBefore {
			t.Errorf("closing frame refitted panel: fits=%d->%d", fitsBefore, len(w.fits))
		}
		if len(a.Store.Omni.Links) != 1 || a.Store.Omni.Links[0].URL != link1 {
			t.Fatalf("Omni.Links = %+v, want [%s]", a.Store.Omni.Links, link1)
		}

		// Main window picks up the pasted link and focuses home's field on its next frame.
		main := ui.NewTester(a.View, 1280, 800)
		if a.Screen != ScreenHome || !main.Focused(fieldLabel) {
			t.Errorf("main window after paste: screen=%v focused=%v", a.Screen, main.Focused(fieldLabel))
		}
	})

	t.Run("Cmd+L and Cmd+V shortcuts in panel paste and deduplicate existing links", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			key  ui.Key
		}{
			{"Cmd+L", ui.KeyL},
			{"Cmd+V", ui.KeyV},
		} {
			t.Run(tc.name, func(t *testing.T) {
				a, act := newTestApp(remoteSettings())
				a.Screen = ScreenSettings
				a.Store.SetOmniText(link1)
				act.clipboard = link1 + "\n" + link2
				tt := ui.NewTester(a.Panel, PanelWidth, 460)
				tt.Key(ui.Cmd, tc.key)
				tt.Frame()
				if act.shown != 1 {
					t.Fatalf("ShowWindow calls = %d, want 1", act.shown)
				}
				if a.Screen != ScreenHome {
					t.Errorf("screen = %v, want ScreenHome", a.Screen)
				}
				if got := a.Store.Omni.Text; got != link1+"\n"+link2 {
					t.Errorf("Omni.Text = %q, want %q", got, link1+"\n"+link2)
				}
			})
		}
	})

	t.Run("standalone ISRC on clipboard enters home search", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		a.Screen = ScreenQueue
		act.clipboard = "  isrc:USUM71703861 \n"
		tt := ui.NewTester(a.Panel, PanelWidth, 460)
		tt.Key(ui.Cmd, ui.KeyL)
		tt.Frame()
		if act.shown != 1 || a.Screen != ScreenHome {
			t.Fatalf("shown=%d screen=%v", act.shown, a.Screen)
		}
		if got := a.Store.Omni.Text; got != "isrc:USUM71703861" {
			t.Errorf("Omni.Text = %q, want canonical ISRC", got)
		}
	})

	t.Run("unrelated clipboard text is not pasted into search", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		a.Screen = ScreenQueue
		a.Store.SetOmniText("existing draft")
		act.clipboard = "super-secret-password-123"
		tt := ui.NewTester(a.Panel, PanelWidth, 460)
		if err := tt.Click(locales.PanelPasteLink(shortcutLabel)); err != nil {
			t.Fatalf("click Paste link: %v", err)
		}
		if act.shown != 1 || a.Screen != ScreenHome || !a.focusField {
			t.Fatalf("shown=%d screen=%v focusField=%v", act.shown, a.Screen, a.focusField)
		}
		if got := a.Store.Omni.Text; got != "existing draft" {
			t.Errorf("Omni.Text = %q, want existing draft untouched", got)
		}
	})

	t.Run("clicking downloading now card opens job before ShowWindow", func(t *testing.T) {
		a, act := newTestApp(remoteSettings())
		panelBusy(a.Store, time.Now())
		var screenOnShow Screen
		act.onShow = func() {
			screenOnShow = a.Screen
			a.PanelClosed()
		}
		tt := ui.NewTester(a.Panel, PanelWidth, 460)
		if err := tt.Click(locales.SidebarDownloadingNow()); err != nil {
			t.Fatalf("click downloading now card: %v", err)
		}
		if act.shown != 1 || screenOnShow != ScreenAlbum {
			t.Fatalf("shown=%d screenOnShow=%v, want 1 and ScreenAlbum", act.shown, screenOnShow)
		}
	})
}

// Opening the tray panel only queries GET /api/v1/system for disk space
// (instead of fanning out across all 8-9 Settings endpoints), and refreshes at
// SystemDriftEvery (30s) rather than ServerEvery (10s).
func TestPanelOnlyQueriesSystemEndpoint(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var mu sync.Mutex
	hits := map[string]int{}
	record := func(path string, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			hits[path]++
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, body)
		}
	}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/system":         record("/api/v1/system", client.SystemInfo{Version: "2.5.3", Storage: []client.Storage{{Name: "downloads_dir", FreeBytes: 500_000_000_000, TotalBytes: 1_000_000_000_000}}}),
		"GET /api/v1/health":         record("/api/v1/health", client.Health{Status: "ok"}),
		"GET /api/v1/accounts":       record("/api/v1/accounts", client.AccountList{}),
		"GET /api/v1/wrapper/status": record("/api/v1/wrapper/status", client.WrapperStatus{Ready: true}),
		"GET /api/v1/stats":          record("/api/v1/stats", client.Stats{Days: store.StatsDays}),
		"GET /api/v1/library-sync":   record("/api/v1/library-sync", client.LibrarySync{}),
		"GET /api/v1/hooks":          record("/api/v1/hooks", client.Hooks{}),
		"GET /api/v1/logs":           record("/api/v1/logs", map[string]any{"logs": []any{}}),
	})
	now := time.Now()
	a.Store.SetClock(func() time.Time { return now })
	tt := ui.NewTester(a.Panel, PanelWidth, 460)
	run(func() bool {
		tt.Frame()
		return a.Store.Server.System != nil
	})
	mu.Lock()
	sys1 := hits["/api/v1/system"]
	otherHits := hits["/api/v1/health"] + hits["/api/v1/accounts"] + hits["/api/v1/wrapper/status"] + hits["/api/v1/stats"] + hits["/api/v1/library-sync"] + hits["/api/v1/hooks"] + hits["/api/v1/logs"]
	mu.Unlock()
	if sys1 != 1 || otherHits != 0 {
		t.Fatalf("panel initial calls: system=%d other=%d, want 1 and 0", sys1, otherHits)
	}
	// Advancing ServerEvery (10s) must not poll again; SystemDriftEvery (30s) does.
	now = now.Add(store.ServerEvery)
	tt.Advance(store.ServerEvery)
	mu.Lock()
	sysAt10s := hits["/api/v1/system"]
	mu.Unlock()
	if sysAt10s != 1 {
		t.Fatalf("panel polled at 10s: system=%d, want 1", sysAt10s)
	}
	now = now.Add(store.SystemDriftEvery)
	tt.Advance(store.SystemDriftEvery)
	run(func() bool {
		tt.Frame()
		mu.Lock()
		defer mu.Unlock()
		return hits["/api/v1/system"] == 2
	})
}
