package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/internal/webplayer"
)

type fakePlayerService struct {
	resolveRes  webplayer.ResolveResult
	resolveErr  error
	lyrics      []lyrics.ResolvedLine
	credits     webplayer.SongCredits
	motion      string
	activities  []webplayer.ActivityEvent
	revoked     bool
	audioServed string
	proxyServed string
}

func (f *fakePlayerService) Resolve(_ context.Context, _ webplayer.ResolveRequest) (webplayer.ResolveResult, error) {
	return f.resolveRes, f.resolveErr
}

func (f *fakePlayerService) ServeAudio(w http.ResponseWriter, _ *http.Request, token string) {
	f.audioServed = token
	w.Header().Set("Content-Type", "audio/flac")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("fLaC"))
}

func (f *fakePlayerService) ServeProxy(w http.ResponseWriter, _ *http.Request, token string) {
	f.proxyServed = token
	w.Header().Set("Content-Type", "audio/mp4")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ftyp"))
}

func (f *fakePlayerService) Lyrics(_ context.Context, _, _ string) ([]lyrics.ResolvedLine, error) {
	return f.lyrics, nil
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
			Mode: "direct", Token: "tok123", ProxyURL: "/api/v1/player/proxy/tok123",
			ContentType: "audio/mp4", Local: false, Codec: "alac", BitDepth: 24, SampleRate: 96000,
			MediaURL: "https://audio-ssl.itunes.apple.com/test.m4a",
			Keys:     []webplayer.KeyMaterial{{URI: "skd://test", Key: "AAAAAAAAAAAAAAAAAAAAAA==", IV: "AAAAAAAAAAAAAAAAAAAAAA=="}},
		},
		lyrics:  []lyrics.ResolvedLine{{Text: "Hello"}},
		credits: webplayer.SongCredits{ArtistID: "11", AlbumID: "22", ArtistName: "A", AlbumName: "B"},
		motion:  "https://example.com/master.m4a",
	}
	routes := newServer(t, Deps{Player: fake}).Routes()

	rec := requestJSON(t, routes, http.MethodPost, "/api/v1/player/resolve", `{"song_id":"12345","prefer_remote":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d: %s", rec.Code, rec.Body.String())
	}
	var res webplayer.ResolveResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Token != "tok123" || res.Mode != "direct" {
		t.Fatalf("resolve decode = %+v, err=%v", res, err)
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/audio/tok123", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "fLaC" || fake.audioServed != "tok123" {
		t.Fatalf("audio status=%d body=%q served=%q", rec.Code, rec.Body.String(), fake.audioServed)
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/proxy/tok123", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "ftyp" || fake.proxyServed != "tok123" {
		t.Fatalf("proxy status=%d body=%q served=%q", rec.Code, rec.Body.String(), fake.proxyServed)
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
