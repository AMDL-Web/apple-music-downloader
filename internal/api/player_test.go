package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
	"github.com/SyngUp/amcore-hiro-go/schedule"

	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/logging"
	"amdl/internal/playerrpc"
	"amdl/internal/webplayer"
)

type fakePlayerService struct {
	resolveReq      playerrpc.ResolveRequest
	resolveRes      playerrpc.ResolveResult
	resolveErr      error
	resolveVideoReq playerrpc.VideoResolveRequest
	resolveVideoRes playerrpc.VideoResolveResult
	resolveVideoErr error
	streamsReq      playerrpc.SongRequest
	streams         []stereo.Stream
	streamsErr      error
	lyricsReq       playerrpc.LyricsRequest
	lyrics          []lyrics.ResolvedLine
	onRequest       func(context.Context)
	credits         playerrpc.SongCredits
	motion          string
	activities      []playerrpc.ActivityEvent
	revoked         bool
}

func TestPlayerRESTEndpointsRetired(t *testing.T) {
	t.Parallel()
	routes := newServer(t, Deps{Player: &fakePlayerService{}}).Routes()
	for _, old := range []struct{ method, path string }{
		{"POST", "resolve"}, {"POST", "video/resolve"}, {"POST", "activity"}, {"DELETE", "activity"},
		{"GET", "songs/123/streams"}, {"GET", "songs/123/lyrics"},
		{"GET", "songs/123/credits"}, {"GET", "songs/123/motion"},
		{"GET", "audio/tok123"}, {"GET", "proxy/tok123"},
	} {
		path := "/api/v1/player/" + old.path
		rec := requestJSON(t, routes, old.method, path, `{}`)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", old.method, path, rec.Code)
		}
	}
}

func (f *fakePlayerService) Resolve(ctx context.Context, req playerrpc.ResolveRequest) (playerrpc.ResolveResult, error) {
	f.resolveReq = req
	if f.onRequest != nil {
		f.onRequest(ctx)
	}
	return f.resolveRes, f.resolveErr
}

func (f *fakePlayerService) ResolveVideo(ctx context.Context, req playerrpc.VideoResolveRequest) (playerrpc.VideoResolveResult, error) {
	f.resolveVideoReq = req
	if f.onRequest != nil {
		f.onRequest(ctx)
	}
	return f.resolveVideoRes, f.resolveVideoErr
}

func (f *fakePlayerService) Streams(_ context.Context, req playerrpc.SongRequest) ([]stereo.Stream, error) {
	f.streamsReq = req
	return f.streams, f.streamsErr
}

func (f *fakePlayerService) Lyrics(ctx context.Context, req playerrpc.LyricsRequest) ([]lyrics.ResolvedLine, error) {
	f.lyricsReq = req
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
		if _, err := c.Player().Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "12345", Ahead: want.background}); err != nil {
			t.Fatal(err)
		}
		if b := <-got; b != want {
			t.Fatalf("resolve budget = %+v, want %+v", b, want)
		}
		ctx := t.Context()
		if want.background {
			ctx = schedule.WithPrefetch(ctx)
		}
		if _, err := c.Player().Lyrics(ctx, playerrpc.LyricsRequest{SongID: "12345", Language: "ja"}); err != nil {
			t.Fatal(err)
		}
		if b := <-got; b != want {
			t.Fatalf("lyrics budget = %+v, want %+v", b, want)
		}
	}
}

func (f *fakePlayerService) SongCredits(_ context.Context, _, _ string) (playerrpc.SongCredits, error) {
	return f.credits, nil
}

func (f *fakePlayerService) SongMotion(_ context.Context, _, _ string) (string, error) {
	return f.motion, nil
}

func (f *fakePlayerService) RecordActivity(_ context.Context, e playerrpc.ActivityEvent) error {
	f.activities = append(f.activities, e)
	return nil
}

func (f *fakePlayerService) RevokeActivity(context.Context) error {
	f.revoked = true
	return nil
}

// Exercise the actual typed client against the registered mux under a reverse
// proxy prefix. Check outgoing calls as well as replies against OpenAPI.
func TestPlayerRPC(t *testing.T) {
	t.Parallel()
	fake := &fakePlayerService{
		resolveRes: playerrpc.ResolveResult{
			Codec: "alac", BitDepth: 24, SampleRate: 96000, BitRate: 1720000,
			InitRange: &playerrpc.ByteRange{Length: 120},
			Segments:  []playerrpc.Segment{{Offset: 120, DurationMS: 2000}},
		},
		resolveVideoRes: playerrpc.VideoResolveResult{
			Protocol:  "hls",
			Quality:   "1080p",
			Codec:     "avc1.640028",
			Available: []string{"1080p", "720p"},
			HLS: &playerrpc.VideoPlan{
				Bandwidth: 8000000,
				Video: playerrpc.VideoTrack{
					Codec:    "avc1.640028",
					Init:     playerrpc.VideoPiece{URL: "https://example.com/v-init.mp4"},
					Segments: []playerrpc.VideoPiece{{URL: "https://example.com/v0.m4s", Duration: 4}},
				},
				Audio: playerrpc.VideoTrack{
					Codec:    "mp4a.40.2",
					Init:     playerrpc.VideoPiece{URL: "https://example.com/a-init.mp4"},
					Segments: []playerrpc.VideoPiece{{URL: "https://example.com/a0.m4s", Duration: 4}},
				},
			},
		},
		streams: []stereo.Stream{{Slot: "hires", Codec: "alac", BitDepth: 24, SampleRate: 96000}},
		lyrics:  []lyrics.ResolvedLine{{Text: "Hello", Sung: true}},
		credits: playerrpc.SongCredits{ArtistID: "11", AlbumID: "22"},
		motion:  "https://example.com/master.m3u8",
	}
	routes := contract.Middleware(t, newServer(t, Deps{Player: fake}).Routes())
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if err := contract.ValidateSchema("PlayerCall", body); err != nil {
			t.Error(err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		routes.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(http.StripPrefix("/nas", handler))
	defer srv.Close()
	c, err := client.NewAtBase(srv.URL + "/nas")
	if err != nil {
		t.Fatal(err)
	}
	p := c.Player()
	ctx := t.Context()
	if res, err := p.Resolve(ctx, playerrpc.ResolveRequest{SongID: "123", Account: "jp-acct", Storefront: "JP", Slot: "hires", Refresh: true}); err != nil ||
		res.BitRate != 1720000 || len(res.Segments) != 1 || res.InitRange == nil || res.InitRange.Length != res.Segments[0].Offset {
		t.Fatalf("resolve response lost rendition or range metadata: %v", err)
	}
	if fake.resolveReq.Account != "jp-acct" || fake.resolveReq.Storefront != "jp" {
		t.Fatalf("resolve target = %+v, want account=jp-acct storefront=jp", fake.resolveReq)
	}
	if vres, err := p.ResolveVideo(ctx, playerrpc.VideoResolveRequest{VideoID: "456", Account: "jp-acct", Storefront: "JP", Quality: "1080p", Enhanced: true}); err != nil ||
		vres.Protocol != "hls" || vres.Quality != "1080p" || vres.HLS == nil || len(vres.HLS.Video.Segments) != 1 {
		t.Fatalf("resolveVideo response = %+v, err=%v", vres, err)
	}
	if fake.resolveVideoReq.Account != "jp-acct" || fake.resolveVideoReq.Storefront != "jp" || !fake.resolveVideoReq.Enhanced {
		t.Fatalf("resolveVideo target = %+v, want account=jp-acct storefront=jp enhanced=true", fake.resolveVideoReq)
	}
	if streams, err := p.Streams(ctx, playerrpc.SongRequest{SongID: "123", Account: "jp-acct", Storefront: "JP"}); err != nil || !slices.Equal(streams, fake.streams) {
		t.Fatalf("streams = %+v, err=%v", streams, err)
	}
	if fake.streamsReq.Account != "jp-acct" || fake.streamsReq.Storefront != "jp" {
		t.Fatalf("streams target = %+v, want account=jp-acct storefront=jp", fake.streamsReq)
	}
	if lines, err := p.Lyrics(ctx, playerrpc.LyricsRequest{SongID: "123", Account: "jp-acct", Storefront: "JP", Language: "ja"}); err != nil || len(lines) != 1 || !lines[0].Sung || lines[0].Text != "Hello" {
		t.Fatalf("lyrics = %+v, err=%v", lines, err)
	}
	if fake.lyricsReq.Account != "jp-acct" || fake.lyricsReq.Storefront != "jp" {
		t.Fatalf("lyrics target = %+v, want account=jp-acct storefront=jp", fake.lyricsReq)
	}
	if cr, err := p.SongCredits(ctx, "JP", "123"); err != nil || !reflect.DeepEqual(cr, fake.credits) {
		t.Fatalf("credits = %+v, err=%v", cr, err)
	}
	if motion, err := p.SongMotion(ctx, "jp", "123"); err != nil || motion != fake.motion {
		t.Fatalf("motion = %q, err=%v", motion, err)
	}
	if err := p.RecordActivity(ctx, playerrpc.ActivityEvent{Kind: "start", SongID: "123", Account: "jp-acct", Storefront: "JP"}); err != nil {
		t.Fatal(err)
	}
	if err := p.RevokeActivity(ctx); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	if len(fake.activities) != 1 || fake.activities[0].Container != nil || fake.activities[0].Account != "jp-acct" || fake.activities[0].Storefront != "jp" || !fake.revoked {
		t.Fatalf("activity = %+v, revoke = %v", fake.activities, fake.revoked)
	}
}

func TestPlayerRPCValidation(t *testing.T) {
	t.Parallel()
	fake := &fakePlayerService{}
	routes := newServer(t, Deps{Player: fake}).Routes()
	for _, bad := range []string{
		`{"method":"other","params":{}}`,
		`{"method":"revokeActivity"}`,
		`{"method":"revokeActivity","params":null}`,
		`{"method":"revokeActivity","params":{"song_id":"123"}}`,
		`{"method":"revokeActivity","params":{},"unknown":true}`,
		`{"method":"revokeActivity","params":{}} {}`,
		`{"method":"resolve","params":{"song_id":"123","storefront":"wrong"}}`,
		`{"method":"resolveVideo","params":{"video_id":"abc"}}`,
		`{"method":"resolveVideo","params":{"video_id":"123","storefront":"wrong"}}`,
		`{"method":"streams","params":{"song_id":"123","lang":"ja"}}`,
		`{"method":"streams","params":{"song_id":"123","storefront":"wrong"}}`,
		`{"method":"lyrics","params":{"song_id":"abc"}}`,
		`{"method":"lyrics","params":{"song_id":"123","storefront":"wrong"}}`,
		`{"method":"credits","params":{"song_id":"123","storefront":"wrong"}}`,
		`{"method":"recordActivity","params":{"kind":"other","song_id":"123"}}`,
		`{"method":"recordActivity","params":{"kind":"start","song_id":"123","storefront":"wrong"}}`,
		`{"method":"recordActivity","params":{"kind":"start","song_id":"123","container":{"kind":"bogus"}}}`,
	} {
		if rec := requestJSON(t, routes, http.MethodPost, playerrpc.Path, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s returned %d, want 400", bad, rec.Code)
		}
	}
	if len(fake.activities) != 0 || fake.revoked {
		t.Fatal("invalid call reached the activity sink")
	}
	for _, container := range []string{`{"kind":" playlist ","id":" p.1 ","catalog_id":"pl.2","version":"v1"}`, `{"kind":""}`} {
		body := `{"method":"recordActivity","params":{"kind":"start","song_id":"123","container":` + container + `}}`
		if rec := requestJSON(t, routes, http.MethodPost, playerrpc.Path, body); rec.Code != http.StatusOK {
			t.Fatal(rec.Body.String())
		}
	}
	want := playerrpc.ActivityContainer{Kind: "playlist", ID: "p.1", CatalogID: "pl.2", Version: "v1"}
	if len(fake.activities) != 2 || fake.activities[0].Container == nil || *fake.activities[0].Container != want || fake.activities[1].Container != nil {
		t.Fatalf("container normalization: %+v", fake.activities)
	}
}

func TestPlayerRPCErrorCategory(t *testing.T) {
	t.Parallel()
	upstream := &webplayer.ResolveError{Category: "rateLimited", Status: http.StatusTooManyRequests, Err: errors.New("private upstream details")}
	fake := &fakePlayerService{streamsErr: upstream, resolveErr: upstream}
	srv := newHTTPServer(t, newServer(t, Deps{Player: fake}).Routes())
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, resolveErr := c.Player().Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123"})
	_, streamsErr := c.Player().Streams(t.Context(), playerrpc.SongRequest{SongID: "123"})
	for _, err := range []error{resolveErr, streamsErr} {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 429 || apiErr.Code != string(CodeUpstreamRateLimited) ||
			apiErr.Message != "rateLimited" || string(apiErr.Details) != `{"category":"rateLimited"}` {
			t.Fatalf("incorrect or unredacted RPC error: %+v", apiErr)
		}
	}
}

func TestPlayerRPCDiagnosticLogs(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Logging.Level = "info"
	cfg.Logging.Console = false
	sys, err := logging.NewWithOptions(cfg.Logging, logging.Options{FlightCapacity: 64, ErrorCapacity: 16})
	if err != nil {
		t.Fatal(err)
	}
	defer sys.Close()

	fake := &fakePlayerService{
		resolveRes: playerrpc.ResolveResult{
			Codec: "alac", BitDepth: 24, SampleRate: 96000, BitRate: 3150000,
			Quality: "hires", RequestedQuality: "atmos-ec3", FallbackReason: "unavailable",
			MediaURL: "https://aod.itunes.apple.com/secret/track.m4a?token=supersecret",
			Segments: []playerrpc.Segment{{Offset: 1024, Length: 4096, DurationMS: 14976}},
		},
		streamsErr: &webplayer.ResolveError{
			Category: "network",
			Status:   http.StatusBadGateway,
			Err:      errors.New("Get https://aod.itunes.apple.com/m3u8?auth=secret123: context deadline exceeded"),
		},
	}
	routes := newServer(t, Deps{Config: config.NewStore(cfg), Logger: sys.Logger, Logging: sys, Player: fake}).Routes()

	if rec := requestJSON(t, routes, http.MethodPost, playerrpc.Path, `{"method":"resolve","params":{"song_id":"6817668876"}}`); rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := requestJSON(t, routes, http.MethodPost, playerrpc.Path, `{"method":"streams","params":{"song_id":"6817668876"}}`); rec.Code != http.StatusBadGateway {
		t.Fatalf("streams status = %d: %s", rec.Code, rec.Body.String())
	}

	entries := sys.Flight.Snapshot(logging.Filter{})
	var sawOK, sawFail bool
	for _, e := range entries {
		clean := logging.SanitizeEntry(e, "")
		line := logging.FormatTextLine(clean)
		for _, secret := range []string{"6817668876", "supersecret", "secret123"} {
			if strings.Contains(line, secret) {
				t.Fatalf("leaked %q in flight log: %s", secret, line)
			}
		}
		if e.Message == "player rpc" {
			sawOK = true
			for _, want := range []string{"rpc_method=resolve", "quality=hires", "codec=alac", "sample_rate=96000", "bit_depth=24", "segments=1"} {
				if !strings.Contains(line, want) {
					t.Errorf("missing %q in %s", want, line)
				}
			}
		}
		if e.Message == "player rpc failed" {
			sawFail = true
			for _, want := range []string{"rpc_method=streams", "status=502", "category=network"} {
				if !strings.Contains(line, want) {
					t.Errorf("missing %q in %s", want, line)
				}
			}
		}
	}
	if !sawOK || !sawFail {
		t.Fatalf("expected both player rpc and player rpc failed entries (sawOK=%v sawFail=%v)", sawOK, sawFail)
	}
}
