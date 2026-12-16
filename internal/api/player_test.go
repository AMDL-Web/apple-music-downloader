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
	cache       webplayer.CacheStatus
	activities  []webplayer.ActivityEvent
	revoked     bool
	audioServed string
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

func (f *fakePlayerService) CacheStatus() (webplayer.CacheStatus, error) {
	return f.cache, nil
}

func (f *fakePlayerService) SetCacheLimit(limit int64) (webplayer.CacheStatus, error) {
	f.cache.LimitBytes = limit
	return f.cache, nil
}

func (f *fakePlayerService) ClearCache() (webplayer.CacheStatus, error) {
	f.cache.Bytes = 0
	return f.cache, nil
}

func TestPlayerRoutes(t *testing.T) {
	t.Parallel()
	fake := &fakePlayerService{
		resolveRes: webplayer.ResolveResult{
			Token: "tok123", StreamURL: "/api/v1/player/audio/tok123",
			ContentType: "audio/flac", Local: true, Complete: true,
			Codec: "flac", BitDepth: 24, SampleRate: 96000,
		},
		lyrics:  []lyrics.ResolvedLine{{Text: "Hello"}},
		credits: webplayer.SongCredits{ArtistID: "11", AlbumID: "22", ArtistName: "A", AlbumName: "B"},
		motion:  "https://example.com/master.m3u8",
		cache:   webplayer.CacheStatus{Bytes: 4096, LimitBytes: 512 << 20},
	}
	routes := newServer(t, Deps{Player: fake}).Routes()

	rec := requestJSON(t, routes, http.MethodPost, "/api/v1/player/resolve", `{"song_id":"12345"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d: %s", rec.Code, rec.Body.String())
	}
	var res webplayer.ResolveResult
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Token != "tok123" {
		t.Fatalf("resolve decode = %+v, err=%v", res, err)
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/audio/tok123", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "fLaC" || fake.audioServed != "tok123" {
		t.Fatalf("audio status=%d body=%q served=%q", rec.Code, rec.Body.String(), fake.audioServed)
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
	if rec.Code != http.StatusNoContent || len(fake.activities) != 1 {
		t.Fatalf("activity post status=%d count=%d", rec.Code, len(fake.activities))
	}

	rec = requestJSON(t, routes, http.MethodDelete, "/api/v1/player/activity", "")
	if rec.Code != http.StatusNoContent || !fake.revoked {
		t.Fatalf("activity delete status=%d revoked=%v", rec.Code, fake.revoked)
	}

	rec = requestJSON(t, routes, http.MethodGet, "/api/v1/player/cache", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cache get status=%d", rec.Code)
	}
	rec = requestJSON(t, routes, http.MethodPut, "/api/v1/player/cache", `{"limit_bytes":1048576}`)
	if rec.Code != http.StatusOK || fake.cache.LimitBytes != 1048576 {
		t.Fatalf("cache put status=%d limit=%d", rec.Code, fake.cache.LimitBytes)
	}
	rec = requestJSON(t, routes, http.MethodDelete, "/api/v1/player/cache", "")
	if rec.Code != http.StatusOK || fake.cache.Bytes != 0 {
		t.Fatalf("cache delete status=%d bytes=%d", rec.Code, fake.cache.Bytes)
	}
}
