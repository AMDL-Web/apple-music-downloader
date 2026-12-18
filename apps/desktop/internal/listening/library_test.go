//go:build !js

package listening

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/server"
)

func TestLyricsResumeAfterFailedSkip(t *testing.T) {
	t.Parallel()
	var seen []string
	follow, wait := followLyrics(t.Context(), nil, "", lyrics.NewQueue, func(context.Context, string, string) ([]Line, error) {
		return []Line{{Text: "line"}}, nil
	}, func(id string, lines []Line) {
		if len(lines) > 0 {
			seen = append(seen, id)
		}
	})
	for _, st := range []Status{{ID: "1"}, {ID: "1", Playing: true}, {ID: "2", Loading: true}, {ID: "2", Failure: "play"}, {ID: "1"}} {
		follow(st)
		wait()
	}
	if !reflect.DeepEqual(seen, []string{"1", "1"}) {
		t.Fatalf("expected lyrics again after failed skip, got %v", seen)
	}
}

func TestLyricsFollowOnlyAdmittedQueueEntries(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	var seen []string
	follow, wait := followLyrics(t.Context(), map[string]bool{"1": true, "3": true}, "ja", lyrics.NewRemoteQueue, func(_ context.Context, id, lang string) ([]Line, error) {
		reads.Add(1)
		return []Line{{Text: id + lang}}, nil
	}, func(id string, got []Line) { seen = append(seen, id+":"+got[0].Text) })
	follow(Status{ID: "1", PrefetchID: "2"})
	wait()
	if reads.Load() != 1 {
		t.Fatal("unlisted successor reached the library")
	}
	follow(Status{ID: "1", PrefetchID: "3"})
	wait()
	if reads.Load() != 2 || !reflect.DeepEqual(seen, []string{"1:1ja"}) {
		t.Fatalf("premature lyrics: %v", seen)
	}
	follow(Status{ID: "3", Loading: true})
	if !reflect.DeepEqual(seen, []string{"1:1ja", "3:3ja"}) {
		t.Fatalf("warm answer missed selection: %v", seen)
	}
}

func TestBridgeRestrictsRoutesAndQueue(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	p := bridge{
		allowed: map[string]bool{"123": true},
		session: func() (*amsdk.Session, error) {
			calls.Add(1)
			return nil, errors.New("offline")
		},
	}
	base, closeBridge, err := p.listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer closeBridge()
	client := http.Client{Timeout: 3 * time.Second}
	root := base[:strings.LastIndexByte(base, '/')]
	for _, endpoint := range []string{root + "/resolve/123", base + "/token", base + "/accounts", base + "/resolve/456", base + "/audio/123", base + "/audio/456"} {
		res, err := client.Get(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound || calls.Load() != 0 {
			t.Fatal("an unauthorized request reached the session")
		}
	}
	res, err := client.Get(base + "/resolve/123")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusServiceUnavailable || calls.Load() != 1 {
		t.Fatalf("authorized request: %s; session calls: %d", res.Status, calls.Load())
	}
}

func TestBridgeLogsFailureClassOnly(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	b := bridge{log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	b.failure("audio", context.Canceled)
	if log.Len() != 0 {
		t.Fatalf("regular cancellation recorded as a failure: %s", log.String())
	}
	b.failure("resolve", errors.Join(context.DeadlineExceeded, errors.New("private stream URL")))
	if s := log.String(); !strings.Contains(s, "stage=resolve") || !strings.Contains(s, "reason=timeout") || strings.Contains(s, "private") {
		t.Fatalf("unexpected diagnostics: %s", s)
	}
}

func TestPlayerMotionReadStopsWithEmbeddedBackend(t *testing.T) {
	t.Parallel()
	var lib Library
	entered, left := make(chan struct{}), make(chan struct{})
	release := lib.Attach(server.LocalLibrary{SongMotion: func(ctx context.Context, _, _ string) (string, error) {
		close(entered)
		<-ctx.Done()
		close(left)
		return "", ctx.Err()
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan string, 1)
	go func() { result <- lib.SongMotion(ctx, "jp", "123") }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("motion read did not start")
	}
	release()
	select {
	case <-left:
	default:
		t.Fatal("backend released while its catalog was still in use")
	}
	if <-result != "" || ctx.Err() != nil {
		t.Fatal("read outlived the backend")
	}
	if lib.SongMotion(ctx, "jp", "124") != "" {
		t.Fatal("detached library still served motion")
	}
}

func TestSongCreditsRequireExactTrackAndKeepKnownIDs(t *testing.T) {
	t.Parallel()
	var lib Library
	original := Track{ID: "101", Storefront: "jp", Artist: "LiSA", AlbumID: "210"}
	song := ampapi.Song{ID: "102", ArtistName: original.Artist, ArtistURL: "https://music.apple.com/jp/artist/lisa/573943518", AlbumID: "211"}
	detach := lib.Attach(server.LocalLibrary{Song: func(ctx context.Context, sf, id string) (ampapi.Song, error) {
		if sf != original.Storefront || id != original.ID {
			t.Fatalf("lookup was not scoped to the playing song: %q %q", sf, id)
		}
		return song, nil
	}})
	defer detach()
	if got := lib.SongCredits(t.Context(), original); got != original {
		t.Fatalf("different song with the same artist name supplied links: %+v", got)
	}
	song.ID = original.ID
	if got := lib.SongCredits(t.Context(), original); got.ArtistID != "573943518" || got.AlbumID != original.AlbumID {
		t.Fatalf("missing artist or replaced the original album: %+v", got)
	}
	original.AlbumID = ""
	song.ArtistID = "123"
	if got := lib.SongCredits(t.Context(), original); got.ArtistID != song.ArtistID || got.AlbumID != song.AlbumID {
		t.Fatalf("song relationship IDs should take priority: %+v", got)
	}
}

// A partial response's first fragment can end well below net/http's 4 KiB
// buffer. The decoder must receive it while the next fragment is pending.
func TestBridgeFlushesShortAudioBeforeUpstreamContinues(t *testing.T) {
	t.Parallel()
	const part = "first fragment"
	next := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "bytes=1-" {
			t.Error("range not forwarded")
		}
		w.Header().Set("Content-Range", "bytes 1-15/16")
		w.Header().Set("Content-Length", "15")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, part)
		w.(http.Flusher).Flush()
		select {
		case <-next:
			_, _ = io.WriteString(w, "!")
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	p := bridge{session: func() (*amsdk.Session, error) { return nil, errors.New("resolver changed") }}
	p.streams.Store(streamKey{"123", playeripc.Stream{}.Normalized()}, resolvedStream{&playback.Stream{URL: upstream.URL}, upstream.Client()})
	base, stop, err := p.listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/audio/123", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=1-")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no audio while upstream waited: %v", err)
	}
	defer res.Body.Close()
	buf := make([]byte, len(part))
	if _, err = io.ReadFull(res.Body, buf); err != nil || string(buf) != part || res.StatusCode != http.StatusPartialContent || res.Header.Get("Content-Range") != "bytes 1-15/16" {
		t.Fatalf("first fragment %q status %d: %v", buf, res.StatusCode, err)
	}
	close(next)
	if last, err := io.ReadAll(res.Body); err != nil || string(last) != "!" {
		t.Fatalf("last byte %q: %v", last, err)
	}
}
