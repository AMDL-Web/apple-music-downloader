package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/schedule"

	"amdl/internal/client"
	"amdl/internal/webplayer"
)

type fakePlayerService struct {
	resolveRes webplayer.ResolveResult
	resolveErr error
	streams    []webplayer.StreamOption
	streamsErr error
	lyrics     []lyrics.ResolvedLine
	onRequest  func(context.Context)
	credits    webplayer.SongCredits
	motion     string
	activities []webplayer.ActivityEvent
	revoked    bool
}

func (f *fakePlayerService) Resolve(ctx context.Context, _ webplayer.ResolveRequest) (webplayer.ResolveResult, error) {
	if f.onRequest != nil {
		f.onRequest(ctx)
	}
	return f.resolveRes, f.resolveErr
}

func (f *fakePlayerService) Streams(_ context.Context, _ string) ([]webplayer.StreamOption, error) {
	return f.streams, f.streamsErr
}

func (f *fakePlayerService) Lyrics(ctx context.Context, _, _ string) ([]lyrics.ResolvedLine, error) {
	if f.onRequest != nil {
		f.onRequest(ctx)
	}
	return f.lyrics, nil
}

func TestPlayerPreservesPrefetchBudgetAcrossHTTP(t *testing.T) {
	t.Parallel()
	type budget struct {
		background bool
		retries    int
	}
	got := make(chan budget, 2)
	fake := &fakePlayerService{onRequest: func(ctx context.Context) {
		p, ok := schedule.PriorityFromContext(ctx)
		got <- budget{ok && p == schedule.BackgroundPriority, schedule.EffectiveMaxRetries(ctx, 3)}
	}}
	srv := httptest.NewServer(newServer(t, Deps{Player: fake}).Routes())
	defer srv.Close()
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []budget{{true, 0}, {false, 3}} {
		if _, err := c.ResolvePlayer(t.Context(), client.PlayerResolveRequest{SongID: "12345", Ahead: want.background}); err != nil {
			t.Fatal(err)
		}
		if b := <-got; b != want {
			t.Fatalf("resolve budget = %+v, want %+v", b, want)
		}
		ctx := t.Context()
		if want.background {
			ctx = schedule.WithPrefetch(ctx)
		}
		if _, err := c.PlayerLyrics(ctx, "12345", "ja"); err != nil {
			t.Fatal(err)
		}
		if b := <-got; b != want {
			t.Fatalf("lyrics budget = %+v, want %+v", b, want)
		}
	}
}

func (f *fakePlayerService) SongCredits(_ context.Context, _, _ string) (webplayer.SongCredits, error) {
	return f.credits, nil
}

func (f *fakePlayerService) SongMotion(_ context.Context, _, _ string) (string, error) {
	return f.motion, nil
}

func (f *fakePlayerService) RecordActivity(e webplayer.ActivityEvent) {
	f.activities = append(f.activities, e)
}

func (f *fakePlayerService) RevokeActivity() {
	f.revoked = true
}

func TestPlayerRoutes(t *testing.T) {
	t.Parallel()
	fake := &fakePlayerService{
		resolveRes: webplayer.ResolveResult{
			ContentType: "audio/mp4", Codec: "alac", BitDepth: 24, SampleRate: 96000,
			MediaURL: "https://audio-ssl.itunes.apple.com/test.m4a",
			Keys:     []webplayer.KeyMaterial{{URI: "skd://test", Key: "AAAAAAAAAAAAAAAAAAAAAA==", IV: "AAAAAAAAAAAAAAAAAAAAAA=="}},
		},
		streams: []webplayer.StreamOption{
			{Slot: "hires", Codec: "alac", BitDepth: 24, SampleRate: 96000, Quality: "hires", AudioGroup: "audio-alac-stereo-96000-24"},
			{Slot: "atmos-binaural", Codec: "aac", BitRate: 256000, Quality: "atmos-binaural", AudioGroup: "audio-stereo-256-binaural"},
		},
		lyrics:  []lyrics.ResolvedLine{{Text: "Hello"}},
		credits: webplayer.SongCredits{ArtistID: "11", AlbumID: "22", ArtistName: "A", AlbumName: "B"},
		motion:  "https://example.com/master.m4a",
	}
	routes := newServer(t, Deps{Player: fake}).Routes()

	rec := requestJSON(t, routes, http.MethodPost, "/api/v1/player/resolve", `{"song_id":"12345"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d: %s", rec.Code, rec.Body.String())
	}
	var res webplayer.ResolveResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.MediaURL != "https://audio-ssl.itunes.apple.com/test.m4a" || res.Codec != "alac" {
		t.Fatalf("resolve decode = %+v, err=%v", res, err)
	}

	// Server never relays or serves audio bytes: audio/proxy endpoints are absent.
	for _, removed := range []string{"/api/v1/player/audio/tok123", "/api/v1/player/proxy/tok123"} {
		rec = requestJSON(t, routes, http.MethodGet, removed, "")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("removed endpoint %s status = %d, want 404", removed, rec.Code)
		}
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/songs/12345/streams", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("streams status = %d: %s", rec.Code, rec.Body.String())
	}
	var streamsOut struct {
		Streams []webplayer.StreamOption `json:"streams"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &streamsOut); err != nil || len(streamsOut.Streams) != 2 || streamsOut.Streams[0].Slot != "hires" || streamsOut.Streams[1].Slot != "atmos-binaural" {
		t.Fatalf("streams decode = %+v, err=%v", streamsOut, err)
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/songs/12345/lyrics?lang=ja", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("lyrics status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/songs/12345/credits?storefront=jp", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("credits status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/songs/12345/motion?storefront=jp", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("motion status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/player/activity", `{"kind":"start","song_id":"12345"}`)
	if rec.Code != http.StatusNoContent || len(fake.activities) != 1 || fake.activities[0].Container != nil {
		t.Fatalf("activity post status=%d activities=%+v", rec.Code, fake.activities)
	}

	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/player/activity",
		`{"kind":"start","song_id":"12345","container":{"kind":"playlist","id":"p.1","catalog_id":"pl.2","version":"v1"}}`)
	if rec.Code != http.StatusNoContent || len(fake.activities) != 2 || fake.activities[1].Container == nil {
		t.Fatalf("activity container post status=%d activities=%+v", rec.Code, fake.activities)
	}
	if got := *fake.activities[1].Container; got != (webplayer.ActivityContainer{Kind: "playlist", ID: "p.1", CatalogID: "pl.2", Version: "v1"}) {
		t.Fatalf("activity container = %+v", got)
	}

	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/player/activity",
		`{"kind":"start","song_id":"12345","container":{"kind":""}}`)
	if rec.Code != http.StatusNoContent || len(fake.activities) != 3 || fake.activities[2].Container != nil {
		t.Fatalf("empty container kind status=%d activities=%+v", rec.Code, fake.activities)
	}

	rec = requestJSON(t, routes, http.MethodPost, "/api/v1/player/activity",
		`{"kind":"start","song_id":"12345","container":{"kind":"bogus"}}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid container kind status=%d, want 400", rec.Code)
	}

	rec = requestJSON(t, routes, http.MethodDelete, "/api/v1/player/activity", "")
	if rec.Code != http.StatusNoContent || !fake.revoked {
		t.Fatalf("activity delete status=%d revoked=%v", rec.Code, fake.revoked)
	}
}
