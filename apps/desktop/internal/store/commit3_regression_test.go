package store

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestReasonAndClassifyErrorMapHTTPAndWasmFetchAndEngineErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		err      error
		wantKind ErrorKind
		wantMsg  string
	}{
		{
			name:     "rate-limit-429",
			err:      &client.APIError{Status: http.StatusTooManyRequests, Code: "rate_limited", Message: "HTTP 429 Too Many Requests"},
			wantKind: ErrKindRateLimit,
			wantMsg:  locales.ErrRateLimited(),
		},
		{
			name:     "proxy-502",
			err:      &client.APIError{Status: http.StatusBadGateway, Message: "HTTP 502 Bad Gateway"},
			wantKind: ErrKindUnreachable,
			wantMsg:  locales.ErrServerUnreachable(),
		},
		{
			name:     "server-500",
			err:      &client.APIError{Status: http.StatusInternalServerError, Message: "HTTP 500 Internal Server Error"},
			wantKind: ErrKindServer,
			wantMsg:  locales.ErrServerError(),
		},
		{
			name:     "catalog-404-storefront",
			err:      &client.APIError{Status: http.StatusNotFound, Code: "catalog_not_found", Message: "Apple Music has no album abc in storefront jp (404)"},
			wantKind: ErrKindNotFound,
			wantMsg:  locales.DownloadErrNotFound("JP"),
		},
		{
			name:     "catalog-404-generic",
			err:      &client.APIError{Status: http.StatusNotFound, Code: "catalog_not_found", Message: "not found"},
			wantKind: ErrKindNotFound,
			wantMsg:  locales.ErrCatalogNotFound(),
		},
		{
			name:     "engine-not-ready",
			err:      &client.APIError{Status: http.StatusServiceUnavailable, Message: "the Apple Music engine is not ready"},
			wantKind: ErrKindAccount,
			wantMsg:  locales.DownloadErrNoAccount(),
		},
		{
			name:     "wasm-fetch-failed",
			err:      errors.New(`Get "http://127.0.0.1:18570/api/v1/library/apple": net/http: fetch() failed: TypeError: Failed to fetch`),
			wantKind: ErrKindUnreachable,
			wantMsg:  locales.ErrServerUnreachable(),
		},
		{
			name:     "timeout",
			err:      context.DeadlineExceeded,
			wantKind: ErrKindTimeout,
			wantMsg:  locales.StoreBackendTimeout(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ClassifyError(tc.err); got != tc.wantKind {
				t.Fatalf("ClassifyError(%v) = %v, want %v", tc.err, got, tc.wantKind)
			}
			if got := Reason(tc.err); got != tc.wantMsg {
				t.Fatalf("Reason(%v) = %q, want %q", tc.err, got, tc.wantMsg)
			}
		})
	}
}

func TestFindLinksStopsBeforeCJKPunctuationAndClearCancelsLookup(t *testing.T) {
	t.Parallel()

	got := FindLinks("这首歌太棒了 https://music.apple.com/jp/album/example/123456，太好听了！还有 (https://music.apple.com/us/album/foo_(deluxe)/789012)。")
	want := []string{
		"https://music.apple.com/jp/album/example/123456",
		"https://music.apple.com/us/album/foo_(deluxe)/789012",
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("FindLinks = %#v, want %#v", got, want)
	}

	// Verify clearing SetOmniText cancels in-flight lookup context.
	started := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-done:
			}
		case r.URL.Path == "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"downloads":[],"counts":{}}`))
		case r.URL.Path == "/api/v1/lookup":
			// Drain request body so net/http's background reader detects client
			// TCP close on HTTP/1.1 immediately when lookupCtx is canceled.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				select {
				case canceled <- struct{}{}:
				default:
				}
			case <-done:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	s.SetOmniText("https://music.apple.com/jp/album/example/123456")
	settle(func() bool { return len(s.Omni.Links) == 1 && s.Omni.Links[0].lookingUp })
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup request never reached server")
	}
	s.SetOmniText("")
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("clearing omni text did not cancel in-flight lookup")
	}
	settle(func() bool { return len(s.Omni.Links) == 0 })
}

func TestServer502TracksFailedDomainsAndRecoversAutomatically(t *testing.T) {
	t.Parallel()
	var outage atomic.Bool
	outage.Store(true)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/api/v1/downloads" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"downloads":[],"counts":{}}`))
			return
		}
		if outage.Load() {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":{"code":"bad_gateway","message":"HTTP 502 Bad Gateway"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/health":
			_ = json.NewEncoder(w).Encode(client.Health{Status: "ok"})
		case "/api/v1/system":
			_ = json.NewEncoder(w).Encode(client.SystemInfo{Version: "2.8.0"})
		case "/api/v1/wrapper/status":
			_ = json.NewEncoder(w).Encode(client.WrapperStatus{Ready: true, LoggedIn: true})
		case "/api/v1/accounts":
			_ = json.NewEncoder(w).Encode(client.AccountList{Accounts: []client.Account{{ID: "a1", Enabled: true, State: client.AccountActive}}})
		case "/api/v1/stats":
			_ = json.NewEncoder(w).Encode(client.Stats{Days: StatsDays})
		case "/api/v1/library-sync":
			_ = json.NewEncoder(w).Encode(client.LibrarySync{Enabled: true, IntervalMinutes: 30})
		case "/api/v1/hooks":
			_ = json.NewEncoder(w).Encode(client.Hooks{Enabled: true})
		case "/api/v1/logs":
			_ = json.NewEncoder(w).Encode(map[string]any{"logs": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	s.SetClock(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	settle(func() bool { return s.Conn.Phase == client.Live })

	s.WatchServer()
	settle(func() bool { return !s.Server.Read.IsZero() && !s.Server.reading })
	if s.Server.Health != nil || s.Server.StatsErr == "" || s.Server.SyncErr == "" || !s.Server.HasFailedDomains() {
		t.Fatalf("502 outage should record failed domains and errors: Health=%v StatsErr=%q SyncErr=%q Failed=%v",
			s.Server.Health, s.Server.StatsErr, s.Server.SyncErr, s.Server.FailedDomains)
	}

	// Recover backend while SSE remains Live; next WatchServer tick recovers all failed domains.
	outage.Store(false)
	mu.Lock()
	now = now.Add(ServerEvery + time.Second)
	mu.Unlock()
	s.WatchServer()
	settle(func() bool {
		return s.Server.Health != nil && s.Server.Stats != nil && s.Server.Sync != nil && !s.Server.HasFailedDomains()
	})
}

func TestArtistRapidShelfSwitchPreservesDisplayIncludeAndCachesEarlierShelf(t *testing.T) {
	t.Parallel()
	gateAlbums := make(chan struct{})
	var albumsCanceled atomic.Bool
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/api/v1/downloads" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"downloads":[],"counts":{}}`))
			return
		}
		if r.URL.Path != "/api/v1/artists/art-1/albums" {
			http.NotFound(w, r)
			return
		}
		inc := r.URL.Query().Get("include")
		if inc == domain.ArtistIncludeAlbums {
			select {
			case <-gateAlbums:
			case <-r.Context().Done():
				albumsCanceled.Store(true)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(client.ArtistAlbums{
			Artist:  client.SearchHit{Type: "artist", ID: "art-1", Name: "Artist One"},
			Include: inc,
			Sections: []client.ArtistSection{
				{ID: domain.ArtistIncludeAll, Count: 10},
				{ID: domain.ArtistIncludeAlbums, Count: 4},
				{ID: domain.ArtistIncludeSingles, Count: 6},
			},
			Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "alb-" + inc, Name: "Release " + inc}}},
		})
	}))

	s.OpenArtist("art-1")
	settle(func() bool {
		return s.Search.Artist.Status == SearchReady && s.Search.Artist.LoadedInclude == domain.ArtistIncludeAll
	})

	// Switch to Albums (blocked on gateAlbums): DisplayInclude stays on "all" while Switching.
	s.SelectArtistInclude(domain.ArtistIncludeAlbums)
	if !s.Search.Artist.Switching || s.Search.Artist.DisplayInclude() != domain.ArtistIncludeAll {
		t.Fatalf("while switching: Switching=%v DisplayInclude=%q, want true / %q", s.Search.Artist.Switching, s.Search.Artist.DisplayInclude(), domain.ArtistIncludeAll)
	}

	// Rapidly switch to Singles before Albums finishes: Albums request must NOT be canceled.
	s.SelectArtistInclude(domain.ArtistIncludeSingles)
	settle(func() bool {
		return !s.Search.Artist.Switching && s.Search.Artist.LoadedInclude == domain.ArtistIncludeSingles
	})
	if albumsCanceled.Load() {
		t.Fatal("rapid shelf switch on same artist should not cancel in-flight shelf fetch")
	}
	close(gateAlbums)
	s.SelectArtistInclude(domain.ArtistIncludeAlbums)
	settle(func() bool {
		return !s.Search.Artist.Switching && s.Search.Artist.LoadedInclude == domain.ArtistIncludeAlbums
	})
}

func TestClassifyRecognizeErrorLocalizesAudioServiceAndClears(t *testing.T) {
	t.Parallel()
	kind, text := ClassifyRecognizeError("connect pulseaudio: dial unix /run/user/1000/pulse/native: connection refused")
	if kind != "audio_service" || text != locales.RecognizeErrAudioService() || strings.Contains(strings.ToLower(text), "connection refused") {
		t.Fatalf("ClassifyRecognizeError = (%q, %q), want (audio_service, %q)", kind, text, locales.RecognizeErrAudioService())
	}
	s := New(func(fn func()) { fn() }, nil)
	seq := s.BeginRecognizeListen("system")
	s.FailRecognizeCapture(seq, "pa_context_connect: connection refused")
	if s.Recognize.ErrKind != "audio_service" || s.Recognize.RecognizeErrorText() != locales.RecognizeErrAudioService() {
		t.Fatalf("FailRecognizeCapture stored (%q, %q)", s.Recognize.ErrKind, s.Recognize.RecognizeErrorText())
	}
	s.ClearRecognizeError()
	if s.Recognize.Err != "" || s.Recognize.ErrKind != "" {
		t.Fatalf("ClearRecognizeError left (%q, %q)", s.Recognize.ErrKind, s.Recognize.Err)
	}
}
