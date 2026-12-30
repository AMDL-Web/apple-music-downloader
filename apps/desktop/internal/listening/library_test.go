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

	"github.com/SyngUp/amcore-hiro-go/amhelper"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp/stream"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback"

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

func TestBoundSessionRestrictsQueueAndRefresh(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	offline := errors.New("offline")
	s := &boundSession{ctx: ctx, allowed: map[string]bool{"123": true}, resolve: func(_ context.Context, req playback.Request, refresh bool) (*playback.Stream, error) {
		if (calls.Add(1) == 2) != refresh {
			t.Error("invalidation escaped its rendition or was lost")
		}
		return nil, offline
	}}
	if _, err := s.Resolve(ctx, playback.Request{ID: "456"}); err == nil || calls.Load() != 0 {
		t.Fatal("unlisted song reached session")
	}
	req := playback.Request{ID: "123", Quality: "high"}
	s.Invalidate(req)
	for _, r := range []playback.Request{{ID: "123", Quality: "hires"}, req, req} {
		if _, err := s.Resolve(ctx, r); !errors.Is(err, offline) {
			t.Fatal(err)
		}
	}
	cancel()
	if _, err := s.Resolve(t.Context(), req); err == nil || calls.Load() != 3 || s.Ready() {
		t.Fatal("detached session still usable")
	}
}

func TestSessionLogsFailureClassOnly(t *testing.T) {
	t.Parallel()
	var log strings.Builder
	b := boundSession{log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))}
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
	if got := lib.SongCredits(t.Context(), original); !got.Equal(original) {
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
func TestBoundStreamPreservesRangeAndShortAudio(t *testing.T) {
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
	st := bindStream(&playback.Stream{URL: upstream.URL}, upstream.Client())
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	res, err := st.Open(ctx, http.Header{"Range": {"bytes=1-"}})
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

type stubIndexedReadCloser struct {
	io.ReadCloser
	index *stream.Index
}

func (b *stubIndexedReadCloser) PlaybackIndex() *stream.Index { return b.index }

type stubRoundTripFunc func(*http.Request) (*http.Response, error)

func (f stubRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type stubSDKHost struct{ rt http.RoundTripper }

func (h stubSDKHost) Base() string                                      { return "http://" + amhelper.InProcessHost + "/test" }
func (h stubSDKHost) WrapTransport(http.RoundTripper) http.RoundTripper { return h.rt }
func (h stubSDKHost) Close() error                                      { return nil }

func TestBoundStreamPreservesSessionPlaybackIndex(t *testing.T) {
	t.Parallel()
	want := &stream.Index{}
	sess, err := amsdk.NewSession(amsdk.SessionConfig{
		Playback: playback.Config{
			MediaUserToken: func(context.Context, bool) (string, error) { return "test", nil },
		},
		Start: func(amhelper.Config) (amsdk.Host, error) {
			return stubSDKHost{rt: stubRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       &stubIndexedReadCloser{ReadCloser: io.NopCloser(strings.NewReader("ok")), index: want},
					Request:    r,
				}, nil
			})}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	st := bindStream(&playback.Stream{URL: sess.BaseURL() + "/song/1.m4a"}, sess.HTTPClient())
	res, err := st.Open(t.Context(), http.Header{})
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	indexed, ok := res.Body.(interface{ PlaybackIndex() *stream.Index })
	if !ok || indexed.PlaybackIndex() != want {
		t.Fatalf("bindStream lost session PlaybackIndex: ok=%v", ok)
	}
}
