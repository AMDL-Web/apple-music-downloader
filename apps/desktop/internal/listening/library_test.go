//go:build !js

package listening

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/server"
)

func TestLyricsResumeAfterFailedSkip(t *testing.T) {
	t.Parallel()
	var seen []string
	queue := NewLyricQueue(t.Context(), func(context.Context, string, string) ([]Line, error) {
		return []Line{{Text: "line"}}, nil
	})
	follow := followLyrics(queue, nil, "", func(id string, lines []Line) {
		if len(lines) > 0 {
			seen = append(seen, id)
		}
	})
	for _, st := range []Status{{ID: "1"}, {ID: "1", Playing: true}, {ID: "2", Loading: true}, {ID: "2", Failure: "play"}, {ID: "1"}} {
		follow(st)
		queue.Wait()
	}
	if !reflect.DeepEqual(seen, []string{"1", "1"}) {
		t.Fatalf("expected lyrics again after failed skip, got %v", seen)
	}
}

func TestLyricLookaheadFollowsDisplayOrder(t *testing.T) {
	t.Parallel()
	var reads [3]atomic.Int32
	queue := NewLyricQueue(t.Context(), func(_ context.Context, id, _ string) ([]Line, error) {
		reads[id[0]-'1'].Add(1)
		return []Line{{Text: id}}, nil
	})
	var seen []string
	follow := followLyrics(queue, []string{"1", "2", "3"}, "ja", func(id string, got []Line) {
		seen = append(seen, id+":"+got[0].Text)
	})
	follow(Status{ID: "1", Order: []int{0, 2, 1}})
	follow(Status{ID: "1", Playing: true})
	queue.Wait()
	counts := func() [3]int32 { return [3]int32{reads[0].Load(), reads[1].Load(), reads[2].Load()} }
	if counts() != [3]int32{1, 0, 1} || !reflect.DeepEqual(seen, []string{"1:1"}) {
		t.Fatalf("wrong prediction or early publication: %v %v", counts(), seen)
	}
	follow(Status{ID: "3", Index: 1, Loading: true})
	if !reflect.DeepEqual(seen, []string{"1:1", "3:3"}) {
		t.Fatalf("warm lyrics missing at selection: %v", seen)
	}
	follow(Status{ID: "3", Index: 1, Repeat: playeripc.RepeatOne})
	queue.Wait()
	if counts() != [3]int32{1, 0, 1} {
		t.Fatalf("repeat-one fetched another song: %v", counts())
	}
	follow(Status{ID: "2", Index: 2})
	queue.Wait()
	if counts() != [3]int32{1, 1, 1} {
		t.Fatalf("read past the end: %v", counts())
	}
	follow(Status{ID: "2", Index: 2, Repeat: playeripc.RepeatAll})
	queue.Wait()
	if counts() != [3]int32{2, 1, 1} {
		t.Fatalf("repeat-all did not wrap: %v", counts())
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

func TestLocalSidecarBeforeCatalog(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "album.01")
	paths := []string{name + ".m4a"}
	catalog := func(context.Context, string) (string, error) { return "[00:00.50]online", nil }
	if err := os.WriteFile(name+".lrc", []byte("[ar:artist]\n[00:02.00][00:01.25]<00:01.25>local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readLyrics(t.Context(), "123", paths, "", catalog); !reflect.DeepEqual(got, []Line{{At: 1250 * time.Millisecond, Text: "local"}, {At: 2 * time.Second, Text: "local"}}) {
		t.Fatalf("local sidecar: %v", got)
	}
	if err := os.Remove(name + ".lrc"); err != nil {
		t.Fatal(err)
	}
	if got := readLyrics(t.Context(), "123", paths, "", catalog); !reflect.DeepEqual(got, []Line{{At: 500 * time.Millisecond, Text: "online"}}) {
		t.Fatalf("catalog fallback: %v", got)
	}
}

func TestEnhancedSidecarKeepsOnlyRealWordTimes(t *testing.T) {
	t.Parallel()
	lines := parseLyrics("[00:01.00]<00:01.00>星<00:01.27>空<00:02.10>\n[00:03.00]夜\n[00:04.00]<00:04.00>空<00:04.25>港", "")
	if len(lines) != 3 || !lines[0].Sung || len(lines[0].Words) != 2 || lines[0].Words[1].Start != 1270*time.Millisecond || lines[0].End != 2100*time.Millisecond || lines[1].Sung || lines[2].Sung {
		t.Fatalf("sidecar timing: %+v", lines)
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

func TestPlainCatalogLyricsRemainReadableWithoutTiming(t *testing.T) {
	t.Parallel()
	catalog := func(context.Context, string) (string, error) {
		return "\ufeff First line \r\n\r\n  Second line\n", nil
	}
	got := readLyrics(t.Context(), "123", nil, "", catalog)
	if !reflect.DeepEqual(got, []Line{{Text: "First line"}, {Text: "Second line"}}) {
		t.Fatalf("plain catalog lyrics: %+v", got)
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
