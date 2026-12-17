//go:build !js

package listening

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/playback"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
)

func TestRemoteBridgeResolvesDirectOnly(t *testing.T) {
	t.Parallel()
	var (
		directHits atomic.Int32
		proxyHits  atomic.Int32
	)

	// Mock Apple CDN serving a minimal fMP4 init box (loudness probe hits direct CDN).
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		directHits.Add(1)
		w.Header().Set("Content-Type", "audio/mp4")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("ftypisom"))
	}))
	defer cdn.Close()

	// Mock remote amdl serve stateless control plane.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/player/resolve":
			var req client.PlayerResolveRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode resolve req: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(client.PlayerResolveResponse{
				ContentType: "audio/mp4",
				Codec:       "alac",
				BitDepth:    24,
				SampleRate:  96000,
				DurationMS:  252000,
				Quality:     "hires",
				MediaURL:    cdn.URL + "/track.m4a",
				InitRange:   &client.PlayerByteRange{Offset: 0, Length: 8},
			})
		default:
			proxyHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	rb := &remoteBridge{
		allowed:    map[string]bool{"1542953977": true},
		client:     c,
		directHTTP: cdn.Client(),
	}
	base, stop, err := rb.listen(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	resp, err := http.Get(base + "/resolve/1542953977?level=hires")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("resolve status = %d: %s", resp.StatusCode, string(body))
	}
	var st playback.Stream
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	if st.Type != "m4a" || st.Codec != "alac" || st.SampleRate != 96000 || st.BitDepth != 24 || st.Quality != "hires" {
		t.Fatalf("unexpected playback.Stream: %+v", st)
	}
	if directHits.Load() == 0 {
		t.Fatal("expected loudness probe to hit Apple CDN directly")
	}
	if proxyHits.Load() != 0 {
		t.Fatalf("expected 0 extra server hits, got %d", proxyHits.Load())
	}
}

func TestRemoteActivityForwardsContainerInOrderAndDrainsOnExit(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		posted []client.PlayerActivityEvent
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/player/activity":
			if r.Method == http.MethodPost {
				var ev client.PlayerActivityEvent
				if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
					t.Errorf("decode activity: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				posted = append(posted, ev)
				mu.Unlock()
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var l Library
	detach := l.AttachRemote(c)
	defer detach()
	l.SetListeningHistory(true)

	l.mu.Lock()
	rb := l.remote
	l.mu.Unlock()

	// Orphan seek before any start is ignored.
	l.recordRemoteActivity(rb, playeripc.Activity{Kind: "seek", ID: "123", From: time.Second, Position: 5 * time.Second})
	l.recordRemoteActivity(rb, playeripc.Activity{
		Kind: "start", ID: "123", Duration: time.Minute,
		Origin: Origin{Kind: OriginAlbum, ID: "1858184006"},
	})
	l.recordRemoteActivity(rb, playeripc.Activity{
		Kind: "seek", ID: "123", From: time.Second, Position: 5 * time.Second, Duration: time.Minute,
		Origin: Origin{Kind: OriginAlbum, ID: "1858184006"},
	})
	playerDone := make(chan struct{})
	go func() {
		defer close(playerDone)
		l.recordRemoteActivity(rb, playeripc.Activity{
			Kind: "end", ID: "123", Position: 10 * time.Second, Duration: time.Minute, Reason: activity.EndExited,
		})
	}()
	l.FinishHistory(t.Context(), playerDone)

	mu.Lock()
	defer mu.Unlock()
	if len(posted) != 3 {
		t.Fatalf("posted %d events, want 3: %+v", len(posted), posted)
	}
	if posted[0].Kind != "start" || posted[1].Kind != "seek" || posted[2].Kind != "end" {
		t.Fatalf("unexpected remote activity order: %+v", posted)
	}
	wantC := client.PlayerActivityContainer{Kind: "album", ID: "1858184006"}
	if posted[0].Container == nil || *posted[0].Container != wantC {
		t.Fatalf("start container = %+v, want %+v", posted[0].Container, wantC)
	}
	if posted[1].Container != nil || posted[2].Container != nil {
		t.Fatalf("non-start events should omit container: %+v", posted)
	}
}
