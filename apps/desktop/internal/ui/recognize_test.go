package ui

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/recognize"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/playerrpc"
)

func assertNoTesterDiagnostics(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("Untracked diagnostics: %v", u)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Errorf("OwnedWrites diagnostics: %v", w)
	}
	if st := tt.StaticEffects(); len(st) > 0 {
		t.Errorf("StaticEffects diagnostics: %v", st)
	}
}

func TestRecognizeScreenFlowAndMatchResult(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/recognize": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.RecognizeResult{
				Matched:    true,
				Storefront: "jp",
				Match: client.RecognizeMatch{
					Matched:      true,
					ShazamKey:    "660972515",
					Title:        "Idol",
					Artist:       "YOASOBI",
					Album:        "THE BOOK 3",
					ISRC:         "JPP302300157",
					AppleMusicID: "1707581765",
					OffsetSec:    61.9,
				},
				Song: &client.SearchHit{
					ID:          "1707581765",
					Type:        "song",
					Name:        "アイドル",
					ArtistName:  "YOASOBI",
					AlbumName:   "THE BOOK 3",
					AlbumID:     "1707581658",
					DurationMS:  213000,
					AudioTraits: []string{"lossless", "hi-res-lossless"},
					URL:         "https://music.apple.com/jp/album/the-book-3/1707581658?i=1707581765",
				},
			})
		},
	})
	a.PickRecognizeFile = func(done func(name string, data []byte, err string)) {
		done("clip.m4a", []byte("fake-clip-bytes"), "")
	}
	a.DecodeRecognizeAudio = func(_ string, _ []byte, done func(pcm []int16, err string)) {
		pcm := make([]int16, 4*recognize.TargetSampleRate)
		for i := range pcm {
			ts := float64(i) / float64(recognize.TargetSampleRate)
			pcm[i] = int16(18000 * math.Sin(2*math.Pi*880*ts))
		}
		done(pcm, "")
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})

	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatalf("click sidebar Recognize: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenRecognize {
		t.Fatalf("screen = %v, want ScreenRecognize", a.Screen)
	}
	if !tt.HasText(locales.RecognizeDropTitle()) {
		t.Fatalf("expected drop title on empty Recognize screen; texts=%v", tt.Texts())
	}

	if err := tt.Click(locales.RecognizePickFile()); err != nil {
		t.Fatalf("click pick file: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Recognize.Result != nil && tt.HasText("アイドル")
	})

	if !tt.HasText(locales.RecognizeOpenAlbum()) || !tt.HasText(locales.RecognizeHistory()) {
		t.Fatalf("expected matched actions and history; texts=%v", tt.Texts())
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeOpenAlbumCarriesMatchedStorefront(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	albumSF := make(chan string, 1)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/recognize": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.RecognizeResult{
				Matched:    true,
				Storefront: "jp",
				Match: client.RecognizeMatch{
					Matched: true, Title: "Idol", Artist: "YOASOBI",
				},
				Song: &client.SearchHit{
					ID:         "1707581765",
					Type:       "song",
					Name:       "アイドル",
					ArtistName: "YOASOBI",
					AlbumName:  "THE BOOK 3",
					AlbumID:    "1707581658",
					URL:        "https://music.apple.com/jp/song/idol/1707581765",
				},
			})
		},
		"GET /api/v1/albums/1707581658": func(w http.ResponseWriter, r *http.Request) {
			select {
			case albumSF <- r.URL.Query().Get("storefront"):
			default:
			}
			testkit.Reply(w, http.StatusOK, client.Album{
				ID:         "1707581658",
				Storefront: "jp",
				Title:      "THE BOOK 3",
				ArtistName: "YOASOBI",
			})
		},
	})
	a.PickRecognizeFile = func(done func(name string, data []byte, err string)) {
		done("clip.m4a", []byte("fake-clip-bytes"), "")
	}
	a.DecodeRecognizeAudio = func(_ string, _ []byte, done func(pcm []int16, err string)) {
		pcm := make([]int16, 4*recognize.TargetSampleRate)
		for i := range pcm {
			pcm[i] = int16(18000 * math.Sin(2*math.Pi*880*float64(i)/float64(recognize.TargetSampleRate)))
		}
		done(pcm, "")
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})
	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.RecognizePickFile()); err != nil {
		t.Fatal(err)
	}
	run(func() bool {
		tt.Frame()
		return a.Store.Recognize.Result != nil && tt.HasText(locales.RecognizeOpenAlbum())
	})
	if err := tt.Click(locales.RecognizeOpenAlbum()); err != nil {
		t.Fatalf("click OpenAlbum: %v", err)
	}
	run(func() bool {
		tt.Frame()
		return a.Screen == ScreenAlbum && a.Store.Search.Album.Storefront == "jp"
	})
	select {
	case gotSF := <-albumSF:
		if gotSF != "jp" {
			t.Fatalf("album fetch storefront = %q, want jp", gotSF)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for album fetch")
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeMicProgressiveMatchAndAutoStop(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var probes atomic.Int32
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/recognize": func(w http.ResponseWriter, r *http.Request) {
			n := probes.Add(1)
			if n == 1 {
				testkit.Reply(w, http.StatusOK, client.RecognizeResult{Matched: false})
				return
			}
			testkit.Reply(w, http.StatusOK, client.RecognizeResult{
				Matched:    true,
				Storefront: "jp",
				Match: client.RecognizeMatch{
					Matched:      true,
					ShazamKey:    "999",
					Title:        "Gurenge",
					Artist:       "LiSA",
					ISRC:         "JPU901900905",
					AppleMusicID: "1529543135",
					OffsetSec:    48.0,
				},
				Song: &client.SearchHit{
					ID:          "1529543135",
					Type:        "song",
					Name:        "紅蓮華",
					ArtistName:  "LiSA",
					AlbumName:   "LEO-NiNE",
					AlbumID:     "1529543130",
					DurationMS:  237600,
					AudioTraits: []string{"lossless"},
				},
			})
		},
	})

	var (
		pushChunk func(pcm []int16, level float32)
		gotSource AudioCaptureSource
		stopped   atomic.Int32
	)
	a.CanCaptureSystemAudio = func() bool { return true }
	a.StartAudioCapture = func(source AudioCaptureSource, onChunk func(pcm []int16, level float32), _ func(string)) (func(), error) {
		gotSource = source
		pushChunk = onChunk
		return func() { stopped.Add(1) }, nil
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})
	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatalf("open Recognize: %v", err)
	}
	tt.Frame()
	// Switch to System audio source and start listening.
	if err := tt.Click(locales.RecognizeSourceSystem()); err != nil {
		t.Fatalf("select system audio source: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatalf("start listening: %v", err)
	}
	tt.Frame()
	if gotSource != AudioCaptureSystem {
		t.Fatalf("got source %v, want AudioCaptureSystem", gotSource)
	}
	if !a.Store.Recognize.Listening || !tt.HasText(locales.RecognizeListeningSystemTitle()) {
		t.Fatalf("expected system listening state; listening=%v texts=%v", a.Store.Recognize.Listening, tt.Texts())
	}

	tone := make([]int16, 4*recognize.TargetSampleRate)
	for i := range tone {
		ts := float64(i) / float64(recognize.TargetSampleRate)
		tone[i] = int16((0.4*math.Sin(2*math.Pi*440*ts) + 0.3*math.Sin(2*math.Pi*1200*ts)) * 20000)
	}
	pushChunk(tone, 0.72)
	run(func() bool {
		tt.Frame()
		return probes.Load() == 1 && !a.Store.Recognize.ProbeInFlight
	})
	if !a.Store.Recognize.Listening || stopped.Load() != 0 {
		t.Fatalf("capture should stay active after first miss: listening=%v stopped=%d", a.Store.Recognize.Listening, stopped.Load())
	}

	pushChunk(tone, 0.85)
	run(func() bool {
		tt.Frame()
		return a.Store.Recognize.Result != nil && a.Store.Recognize.Result.Matched && tt.HasText("紅蓮華")
	})
	if a.Store.Recognize.Listening {
		t.Fatal("listening should be false after match")
	}
	if stopped.Load() != 1 {
		t.Fatalf("expected capture stop called once on match, got %d", stopped.Load())
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeMicReleasesOnScreenLeave(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, nil)
	var stopped atomic.Int32
	a.StartAudioCapture = func(_ AudioCaptureSource, _ func([]int16, float32), _ func(string)) (func(), error) {
		return func() { stopped.Add(1) }, nil
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})
	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !a.Store.Recognize.Listening {
		t.Fatal("expected listening")
	}
	if err := tt.Click(locales.NavHome()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.Store.Recognize.Listening || stopped.Load() != 1 {
		t.Fatalf("expected capture stopped on navigation away: listening=%v stopped=%d", a.Store.Recognize.Listening, stopped.Load())
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeMicPausesAndResumesPlayer(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefetchCh := make(chan playerrpc.ResolveRequest, 1)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/recognize": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.RecognizeResult{
				Matched:    true,
				Storefront: "jp",
				Match: client.RecognizeMatch{
					Matched: true, Title: "Idol", Artist: "YOASOBI",
				},
				Song: &client.SearchHit{ID: "1707581765", Type: "song", Name: "アイドル", ArtistName: "YOASOBI"},
			})
		},
		"POST " + playerrpc.Path: func(w http.ResponseWriter, r *http.Request) {
			var call struct {
				Method string                   `json:"method"`
				Params playerrpc.ResolveRequest `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&call); err == nil && call.Method == string(playerrpc.Resolve) {
				select {
				case prefetchCh <- call.Params:
				default:
				}
			}
			testkit.Reply(w, http.StatusOK, playerrpc.Reply[playerrpc.ResolveResult]{
				Method: string(playerrpc.Resolve),
				Result: playerrpc.ResolveResult{Codec: "alac"},
			})
		},
	})
	p := NewPlayback()
	p.Available.Set(true)
	var cmds []string
	p.Send = func(cmd string, _ float64) {
		cmds = append(cmds, cmd)
		switch cmd {
		case "pause":
			p.Update(listening.Status{ID: "9001", Playing: false})
		case "resume":
			p.Update(listening.Status{ID: "9001", Playing: true})
		}
	}
	a.Player = p
	p.Begin([]listening.Track{{ID: "9001", Title: "Background Track"}}, listening.Start{})
	p.Update(listening.Status{ID: "9001", Playing: true})

	var pushChunk func([]int16, float32)
	a.StartAudioCapture = func(_ AudioCaptureSource, onChunk func([]int16, float32), _ func(string)) (func(), error) {
		pushChunk = onChunk
		return func() {}, nil
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})
	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	if len(cmds) != 1 || cmds[0] != "pause" || p.Playing() {
		t.Fatalf("expected player paused when mic starts: cmds=%v playing=%v", cmds, p.Playing())
	}

	tone := make([]int16, 4*recognize.TargetSampleRate)
	for i := range tone {
		tone[i] = int16(18000 * math.Sin(2*math.Pi*440*float64(i)/float64(recognize.TargetSampleRate)))
	}
	pushChunk(tone, 0.7)
	run(func() bool {
		tt.Frame()
		return a.Store.Recognize.Result != nil && a.Store.Recognize.Result.Matched
	})
	tt.Frame()

	select {
	case gotPrefetch := <-prefetchCh:
		if gotPrefetch.SongID != "1707581765" || gotPrefetch.Storefront != "jp" || !gotPrefetch.Ahead {
			t.Fatalf("unexpected playback prefetch request: %+v", gotPrefetch)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("expected background playback prefetch Resolve request after match")
	}

	if len(cmds) != 2 || cmds[1] != "resume" || !p.Playing() {
		t.Fatalf("expected player resumed after mic recognition finishes: cmds=%v playing=%v", cmds, p.Playing())
	}

	// Starting mic when player is already paused must not resume it on stop.
	p.Update(listening.Status{ID: "9001", Playing: false})
	cmds = nil
	if err := tt.Click(locales.RecognizeListenAgain()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.RecognizeStop()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(cmds) != 0 {
		t.Fatalf("expected no pause/resume when player was already paused, got %v", cmds)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeAutoPlayContinuesSyncedAfterPrefetch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	releasePrefetch := make(chan struct{})
	prefetchStarted := make(chan playerrpc.ResolveRequest, 1)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"POST /api/v1/recognize": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.RecognizeResult{
				Matched:    true,
				Storefront: "jp",
				Match: client.RecognizeMatch{
					Matched: true, Title: "Idol", Artist: "YOASOBI", OffsetSec: 61.5,
				},
				Song: &client.SearchHit{ID: "1707581765", Type: "song", Name: "アイドル", ArtistName: "YOASOBI", DurationMS: 213000},
			})
		},
		"POST " + playerrpc.Path: func(w http.ResponseWriter, r *http.Request) {
			var call struct {
				Method string                   `json:"method"`
				Params playerrpc.ResolveRequest `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&call); err == nil && call.Method == string(playerrpc.Resolve) {
				select {
				case prefetchStarted <- call.Params:
				default:
				}
			}
			<-releasePrefetch
			testkit.Reply(w, http.StatusOK, playerrpc.Reply[playerrpc.ResolveResult]{
				Method: string(playerrpc.Resolve),
				Result: playerrpc.ResolveResult{Codec: "alac"},
			})
		},
	})

	p := NewPlayback()
	p.Available.Set(true)
	var cmds []string
	var startedTracks []listening.Track
	var startedStart listening.Start
	playCalled := make(chan struct{}, 1)
	p.Send = func(cmd string, _ float64) {
		cmds = append(cmds, cmd)
		switch cmd {
		case "pause":
			p.Update(listening.Status{ID: "9001", Playing: false})
		case "resume":
			p.Update(listening.Status{ID: "9001", Playing: true})
		}
	}
	p.Play = func(q []listening.Track, start listening.Start) {
		startedTracks = q
		startedStart = start
		p.Begin(q, start)
		select {
		case playCalled <- struct{}{}:
		default:
		}
	}
	a.Player = p
	p.Begin([]listening.Track{{ID: "9001", Title: "Previous"}}, listening.Start{})
	p.Update(listening.Status{ID: "9001", Playing: true})

	var pushChunk func([]int16, float32)
	a.StartAudioCapture = func(_ AudioCaptureSource, onChunk func([]int16, float32), _ func(string)) (func(), error) {
		pushChunk = onChunk
		return func() {}, nil
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})
	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// Toggle "Continue playing" on directly from the Recognize screen.
	if a.Settings.RecognizeAutoPlay {
		t.Fatal("RecognizeAutoPlay must default to false")
	}
	if err := tt.Click(locales.RecognizeAutoPlay()); err != nil {
		t.Fatalf("click auto-play toggle: %v", err)
	}
	tt.Frame()
	if !a.Settings.RecognizeAutoPlay {
		t.Fatal("RecognizeAutoPlay was not enabled after clicking toggle")
	}

	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(cmds) != 1 || cmds[0] != "pause" {
		t.Fatalf("expected previous track paused, got cmds=%v", cmds)
	}

	tone := make([]int16, 4*recognize.TargetSampleRate)
	for i := range tone {
		tone[i] = int16(18000 * math.Sin(2*math.Pi*440*float64(i)/float64(recognize.TargetSampleRate)))
	}
	pushChunk(tone, 0.75)

	run(func() bool {
		tt.Frame()
		return a.Store.Recognize.Result != nil && a.Store.Recognize.Result.Matched
	})

	select {
	case req := <-prefetchStarted:
		if req.SongID != "1707581765" || !req.Ahead {
			t.Fatalf("unexpected prefetch request: %+v", req)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for playback prefetch")
	}

	// While prefetch is still in flight, neither the old track resumed nor the
	// new track started prematurely.
	tt.Frame()
	if len(cmds) != 1 {
		t.Fatalf("old track must not resume when auto-play matched, got cmds=%v", cmds)
	}
	select {
	case <-playCalled:
		t.Fatal("synced playback started before prefetch finished")
	default:
	}

	// Release prefetch: synced playback must start immediately at the live anchor.
	close(releasePrefetch)
	run(func() bool {
		tt.Frame()
		select {
		case <-playCalled:
			return true
		default:
			return len(startedTracks) > 0
		}
	})
	if len(startedTracks) != 1 || startedTracks[0].ID != "1707581765" {
		t.Fatalf("started tracks = %+v, want song 1707581765", startedTracks)
	}
	if !startedStart.SyncAnchor.IsLive() {
		t.Fatalf("expected live SyncAnchor, got %+v", startedStart.SyncAnchor)
	}
	if startedStart.SyncAnchor.Offset != 61500*time.Millisecond {
		t.Fatalf("SyncAnchor.Offset = %v, want 61.5s", startedStart.SyncAnchor.Offset)
	}
	if startedStart.Position < 65*time.Second || startedStart.Position > 70*time.Second {
		t.Fatalf("initial live Position = %v, want ~65.5s (61.5s offset + 4s window)", startedStart.Position)
	}
	assertNoTesterDiagnostics(t, tt)
}

func TestRecognizeMicImmediateFailureResumesAsyncPausedPlayerAndStopsBeforeResume(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, nil)

	p := NewPlayback()
	p.Available.Set(true)
	var events []string
	// Real player commands are asynchronous: "pause" does not flip p.playing
	// to false before StartAudioCapture returns or rejects on the next tick.
	p.Send = func(cmd string, _ float64) {
		events = append(events, "player:"+cmd)
	}
	a.Player = p
	p.Begin([]listening.Track{{ID: "9001", Title: "VEIL"}}, listening.Start{})
	p.Update(listening.Status{ID: "9001", Playing: true})

	var triggerErr func(string)
	a.StartAudioCapture = func(_ AudioCaptureSource, _ func([]int16, float32), onError func(string)) (func(), error) {
		triggerErr = onError
		return func() { events = append(events, "capture:stop") }, nil
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	run(func() bool {
		tt.Frame()
		return a.Store.Loaded && tt.HasText(locales.NavRecognize())
	})
	if err := tt.Click(locales.NavRecognize()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// Async error arrives before the player's paused status update lands.
	triggerErr("InvalidStateError: AudioSession category is not compatible")
	tt.Frame()

	wantErrEvents := []string{"player:pause", "capture:stop", "player:resume"}
	if strings.Join(events, ",") != strings.Join(wantErrEvents, ",") {
		t.Fatalf("events on immediate async error = %v, want %v", events, wantErrEvents)
	}

	// Manual stop must also release capture before resuming playback so browser
	// AudioSession switches back from play-and-record to playback first.
	events = nil
	p.Update(listening.Status{ID: "9001", Playing: true})
	if err := tt.Click(locales.RecognizeListen()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	p.Update(listening.Status{ID: "9001", Playing: false})
	if err := tt.Click(locales.RecognizeStop()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	wantStopEvents := []string{"player:pause", "capture:stop", "player:resume"}
	if strings.Join(events, ",") != strings.Join(wantStopEvents, ",") {
		t.Fatalf("events on manual stop = %v, want %v", events, wantStopEvents)
	}
	assertNoTesterDiagnostics(t, tt)
}
