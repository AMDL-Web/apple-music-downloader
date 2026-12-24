package ui

import (
	"math"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/recognize"
)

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
