package ui

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

func TestADroppedLinkDownloadsAsAHitDoes(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	// The feed's first snapshot replaces the list (store.Store.ApplySnapshot),
	// so a job started before it lands could drop out of it for a moment.
	run(func() bool { return a.Store.Loaded })
	// An album the demo has no download of.
	link := "https://music.apple.com/us/album/salt-static/920004"
	a.dropLinks(time.Now(), transfer.TextData("Listen: "+link+" — so good"))
	if a.dropping != link {
		t.Fatalf("the drop looks up %q", a.dropping)
	}
	// With nothing to ask, it starts at once, as a search hit would: the
	// notice is the backend's acceptance (store.Store.SubmitHit).
	run(func() bool { return strings.HasPrefix(a.Store.Notice.Text, "Downloading") })
	if a.dropping != "" || a.asking != nil || a.Store.Notice.Error {
		t.Errorf("after the drop: looking up %q, sheet %v, notice %+v", a.dropping, a.asking, a.Store.Notice)
	}
	// Dropped again while it downloads, it opens that download, as its
	// search hit does.
	a.dropLinks(time.Now(), transfer.TextData(link))
	run(func() bool { return a.Screen == ScreenAlbum && a.Store.Detail() != nil })
}

func TestDroppedLinksGoToTheField(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := demoApp(t)
	a.Go(ScreenQueue)
	one, two := "https://music.apple.com/us/album/a/1700000001", "https://music.apple.com/us/album/b/1700000002"
	links, err := transfer.URLData(one)
	if err != nil {
		t.Fatal(err)
	}
	a.dropLinks(time.Now(), transfer.New(append(links.Items(), transfer.TextData(two+"\n"+one).Items()...)...))
	if a.Screen != ScreenHome || len(a.Store.Omni.Links) != 2 || a.Store.Omni.Links[0].URL != one || a.Store.Omni.Links[1].URL != two {
		t.Errorf("screen %v, field links %v", a.Screen, a.Store.Omni.Links)
	}
}

func TestADropWithoutAnAppleMusicLinkIsIgnored(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := demoApp(t)
	a.Go(ScreenQueue)
	files, err := transfer.FileData(filepath.Join(os.TempDir(), "cover.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []transfer.Data{transfer.TextData("just some words"), transfer.TextData("https://example.com/album/1"), files} {
		a.dropLinks(time.Now(), d)
	}
	if a.dropping != "" || a.Screen != ScreenQueue || a.Store.Notice.Text != "" || len(a.Store.Omni.Links) != 0 {
		t.Errorf("a drop without links did something: looking up %q, screen %v, notice %q", a.dropping, a.Screen, a.Store.Notice.Text)
	}
}

func TestALookupIsTheHitItNames(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	h := lookupHit("https://music.apple.com/us/album/x/1?i=2", client.Lookup{Type: "song", ID: "1", TrackID: "2", Title: "Song"}, nil)
	if h.Type != "song" || h.ID != "2" || h.URL != "https://music.apple.com/us/album/x/1?i=2" {
		t.Errorf("hit %+v", h)
	}
}

func TestDroppedStandaloneISRCOpensHomeSearch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := demoApp(t)
	a.Go(ScreenQueue)
	a.dropLinks(time.Now(), transfer.TextData("  isrc:us-um7-17-03861 "))
	if a.Screen != ScreenHome || a.dropping != "" {
		t.Fatalf("after standalone ISRC drop: screen=%v dropping=%q", a.Screen, a.dropping)
	}
	if len(a.Store.Omni.Links) != 0 || a.Store.Omni.Query() != "isrc:USUM71703861" {
		t.Fatalf("after standalone ISRC drop: links=%d query=%q", len(a.Store.Omni.Links), a.Store.Omni.Query())
	}

	// Dropping two ISRCs enters batch link mode.
	a.dropLinks(time.Now(), transfer.TextData("isrc:USUM71703861\nisrc:TWK970300503"))
	if len(a.Store.Omni.Links) != 2 || a.Store.Omni.Query() != "" {
		t.Fatalf("after multi-ISRC drop: links=%d query=%q", len(a.Store.Omni.Links), a.Store.Omni.Query())
	}
}

func TestDroppedLinkLookupErrorClearsDropStateAndShowsToast(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"lookup_failed","message":"catalog lookup failed"}}`))
		},
	})
	run(func() bool { return a.Store.Loaded })

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	now := func() time.Time { return a.uiCtx().Now() }
	a.Store.SetClock(now)
	defer a.Store.SetClock(time.Now)

	link := "https://music.apple.com/us/album/broken-link/990001"
	a.dropLinks(now(), transfer.TextData(link))
	a.Sync()
	<-started

	tt.Advance(statusDelay + 10*time.Millisecond)
	if !tt.HasText(locales.ToastLookingUpLink()) {
		t.Fatalf("expected loading toast while lookup is in flight, texts=%q", tt.Texts())
	}

	close(release)
	run(func() bool {
		return a.Store.Notice.Error && strings.Contains(a.Store.Notice.Text, "catalog lookup failed")
	})
	// Do not call a.Sync(): production Store callbacks only run SyncStore().
	tt.Frame()

	if a.dropping != "" || !a.dropSince.IsZero() {
		t.Fatalf("expected drop state cleared after lookup error: dropping=%q dropSince=%v", a.dropping, a.dropSince)
	}
	if a.sig.dropping.Peek() != "" || a.sig.dropSinceNano.Peek() != 0 {
		t.Fatalf("expected drop signals cleared after lookup error: sig.dropping=%q sig.dropSinceNano=%d", a.sig.dropping.Peek(), a.sig.dropSinceNano.Peek())
	}
	if tt.HasText(locales.ToastLookingUpLink()) {
		t.Fatalf("loading toast stayed visible after lookup error: texts=%q", tt.Texts())
	}
	if !tt.HasText(a.Store.Notice.Text) {
		t.Fatalf("error notice %q not shown in global toast: texts=%q", a.Store.Notice.Text, tt.Texts())
	}

	// Subsequent non-drop notices appear normally after the failed drop.
	tt.Advance(5 * time.Second)
	a.Store.RuleNotice("saved rule", false)
	a.SyncStore()
	tt.Frame()
	if !tt.HasText("saved rule") || tt.HasText(locales.ToastLookingUpLink()) {
		t.Fatalf("expected subsequent non-drop notice to appear normally, texts=%q", tt.Texts())
	}
}

func TestDroppedLinkWhileDisconnectedDoesNotStickLoadingToast(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	now := func() time.Time { return a.uiCtx().Now() }
	a.Store.SetClock(now)
	defer a.Store.SetClock(time.Now)

	a.Store.Close()
	a.SyncStore()
	tt.Frame()

	link := "https://music.apple.com/us/album/offline-link/990002"
	a.dropLinks(now(), transfer.TextData(link))
	a.Sync()

	tt.Advance(statusDelay + 10*time.Millisecond)
	if a.dropping != "" || !a.dropSince.IsZero() {
		t.Fatalf("expected disconnected drop not to leave dropping set: dropping=%q dropSince=%v", a.dropping, a.dropSince)
	}
	if a.sig.dropping.Peek() != "" || a.sig.dropSinceNano.Peek() != 0 {
		t.Fatalf("expected disconnected drop signals cleared: sig.dropping=%q sig.dropSinceNano=%d", a.sig.dropping.Peek(), a.sig.dropSinceNano.Peek())
	}
	if tt.HasText(locales.ToastLookingUpLink()) {
		t.Fatalf("disconnected drop showed stuck loading toast: texts=%q", tt.Texts())
	}

	// Future notices still work normally.
	a.Store.RuleNotice("reconnected", false)
	a.SyncStore()
	tt.Frame()
	if !tt.HasText("reconnected") {
		t.Fatalf("expected notice after disconnected drop, texts=%q", tt.Texts())
	}
}

func TestReconnectAndCloseDuringInFlightDropClearsDropState(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name  string
		reset func(t *testing.T, a *App)
	}{
		{
			name: "reconnect",
			reset: func(t *testing.T, a *App) {
				_, c2 := testkit.Demo(t, time.Now)
				a.Store.Connect(c2)
			},
		},
		{
			name: "close",
			reset: func(_ *testing.T, a *App) {
				a.Store.Close()
			},
		},
	} {
		started := make(chan struct{}, 1)
		canceled := make(chan struct{}, 1)
		a, run := demoOver(t, map[string]http.HandlerFunc{
			"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
				select {
				case started <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				select {
				case canceled <- struct{}{}:
				default:
				}
			},
		})
		run(func() bool { return a.Store.Loaded })

		tt := stillTester(a.View, 1280, 800)
		closeTester := func() {
			a.Store.SetClock(time.Now)
			tt.Close()
		}
		now := func() time.Time { return a.uiCtx().Now() }
		a.Store.SetClock(now)

		link := "https://music.apple.com/us/album/inflight-" + tc.name + "/990003"
		a.dropLinks(now(), transfer.TextData(link))
		a.Sync()
		<-started

		tt.Advance(statusDelay + 10*time.Millisecond)
		if !tt.HasText(locales.ToastLookingUpLink()) {
			closeTester()
			t.Fatalf("%s: expected loading toast while lookup is in flight", tc.name)
		}

		tc.reset(t, a)
		<-canceled
		a.SyncStore()
		tt.Frame()

		if a.dropping != "" || !a.dropSince.IsZero() {
			closeTester()
			t.Fatalf("%s: expected drop state cleared on store reset: dropping=%q dropSince=%v", tc.name, a.dropping, a.dropSince)
		}
		if a.sig.dropping.Peek() != "" || a.sig.dropSinceNano.Peek() != 0 {
			closeTester()
			t.Fatalf("%s: expected drop signals cleared on store reset: sig.dropping=%q sig.dropSinceNano=%d", tc.name, a.sig.dropping.Peek(), a.sig.dropSinceNano.Peek())
		}
		if tt.HasText(locales.ToastLookingUpLink()) {
			closeTester()
			t.Fatalf("%s: loading toast stayed visible after store reset: texts=%q", tc.name, tt.Texts())
		}

		a.Store.RuleNotice("after "+tc.name, false)
		a.SyncStore()
		tt.Frame()
		if !tt.HasText("after " + tc.name) {
			closeTester()
			t.Fatalf("%s: expected subsequent notice after reset, texts=%q", tc.name, tt.Texts())
		}
		closeTester()
	}
}

func TestRapidConsecutiveDropsIgnoreStaleCompletion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	type reqGate struct {
		started chan struct{}
		release chan bool // true = error, false = ok
	}
	gates := make([]reqGate, 4)
	for i := range gates {
		gates[i] = reqGate{
			started: make(chan struct{}, 1),
			release: make(chan bool, 1),
		}
	}
	var mu sync.Mutex
	reqIdx := 0

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				URL string `json:"url"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			idx := reqIdx
			reqIdx++
			mu.Unlock()
			g := gates[idx]
			g.started <- struct{}{}
			select {
			case fail := <-g.release:
				w.Header().Set("Content-Type", "application/json")
				if fail {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"code":"lookup_failed","message":"stale lookup failed"}}`))
					return
				}
				_ = json.NewEncoder(w).Encode(client.Lookup{
					Type:  "album",
					ID:    "920004",
					Title: "Salt Static",
				})
			case <-r.Context().Done():
			}
		},
	})
	run(func() bool { return a.Store.Loaded })

	link1 := "https://music.apple.com/us/album/first-drop/920001"
	link2 := "https://music.apple.com/us/album/second-drop/920004"

	// Case 1: rapid consecutive drops of different links.
	a.dropLinks(time.Now(), transfer.TextData(link1))
	<-gates[0].started
	a.dropLinks(time.Now(), transfer.TextData(link2))
	<-gates[1].started

	// Stale first request fails while second is still in flight.
	gates[0].release <- true
	run(func() bool {
		return a.Store.Notice.Error && strings.Contains(a.Store.Notice.Text, "stale lookup failed")
	})
	if a.dropping != link2 {
		t.Fatalf("stale first drop cleared active drop: got dropping=%q, want %q", a.dropping, link2)
	}

	// Latest request completes and clears drop state.
	gates[1].release <- true
	run(func() bool { return a.dropping == "" })
	if a.sig.dropping != nil && a.sig.dropping.Peek() != "" {
		t.Fatalf("expected sig.dropping cleared after latest drop completed, got %q", a.sig.dropping.Peek())
	}

	// Case 2: rapid consecutive drops of the exact same link.
	a.dropLinks(time.Now(), transfer.TextData(link1))
	<-gates[2].started
	a.dropLinks(time.Now(), transfer.TextData(link1))
	<-gates[3].started

	// Stale third request finishes with error; monotonic counter must ignore it
	// even though the URL string matches link1.
	gates[2].release <- true
	run(func() bool { return a.Store.Notice.Error })
	if a.dropping != link1 {
		t.Fatalf("stale same-URL drop cleared active drop: got dropping=%q, want %q", a.dropping, link1)
	}

	// Latest fourth request completes and clears drop state.
	gates[3].release <- true
	run(func() bool { return a.dropping == "" })
	if a.sig.dropping != nil && a.sig.dropping.Peek() != "" {
		t.Fatalf("expected sig.dropping cleared after latest same-URL drop completed, got %q", a.sig.dropping.Peek())
	}
}

func TestToastErrorNoticeNotHiddenByStaleDropState(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	now := func() time.Time { return a.uiCtx().Now() }
	a.Store.SetClock(now)
	defer a.Store.SetClock(time.Now)

	a.dropping = "https://music.apple.com/us/album/stale/990009"
	a.dropSince = now().Add(-time.Second)
	a.Store.RuleNotice("lookup boom", true)
	a.Sync()
	tt.Frame()

	if !tt.HasText("lookup boom") {
		t.Fatalf("expected active error notice in global toast, texts=%q", tt.Texts())
	}
	if tt.HasText(locales.ToastLookingUpLink()) {
		t.Fatalf("stale drop state hid active error notice, texts=%q", tt.Texts())
	}
}
