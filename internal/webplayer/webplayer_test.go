package webplayer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/activity"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
	"github.com/SyngUp/amcore-hiro-go/schedule"
	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"

	"amdl/internal/config"
	"amdl/internal/media"
	"amdl/internal/playerrpc"
	"amdl/internal/wrapper"
	"amdl/internal/wrapper/wrappertest"
)

func TestResolveRequiresOnlinePlaybackAccount(t *testing.T) {
	t.Parallel()
	svc := New(Config{})
	defer svc.Close()

	if _, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "invalid/id"}); !errors.Is(err, ErrInvalidSongID) {
		t.Fatalf("invalid song id err = %v, want ErrInvalidSongID", err)
	}
	_, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123456"})
	var re *ResolveError
	if !errors.As(err, &re) || re.Category != "account" || re.Status != http.StatusForbidden {
		t.Fatalf("no-account Resolve err = %v, want 403 account ResolveError", err)
	}
}

func TestOnlineQualityErrorMapping(t *testing.T) {
	t.Parallel()
	err := classifyOnlineError(hls.CodecNotFoundError{Codec: hls.CodecALAC})
	if Category(err) != "quality" || StatusCode(err) != http.StatusNotAcceptable || !errors.Is(err, hls.ErrCodecNotFound) {
		t.Fatalf("missing rendition = %v, want 406 quality with original cause", err)
	}
	timeoutErr := classifyOnlineError(context.DeadlineExceeded)
	if Category(timeoutErr) != "timeout" || StatusCode(timeoutErr) != http.StatusGatewayTimeout || !errors.Is(timeoutErr, context.DeadlineExceeded) {
		t.Fatalf("deadline = %v, want 504 timeout preserving DeadlineExceeded", timeoutErr)
	}
	for _, tc := range []struct {
		name     string
		err      error
		category string
		status   int
	}{
		{"signIn", amcore.ErrSessionExpired, "account", http.StatusForbidden},
		{"setup", amcore.ErrSubscriptionInactive, "account", http.StatusForbidden},
		{"unavailable", amcore.ErrRegionalUnavailable, "quality", http.StatusNotAcceptable},
		{"rateLimited", ampapi.RequestError{StatusCode: http.StatusTooManyRequests}, "rateLimited", http.StatusTooManyRequests},
		{"network", io.ErrUnexpectedEOF, "network", http.StatusServiceUnavailable},
	} {
		got := classifyOnlineError(tc.err)
		if Category(got) != tc.category || StatusCode(got) != tc.status {
			t.Errorf("%s: classifyOnlineError = (%q, %d), want (%q, %d)", tc.name, Category(got), StatusCode(got), tc.category, tc.status)
		}
	}
}

func TestWebplayerHistoryForwardsContainer(t *testing.T) {
	t.Parallel()
	var (
		mu     sync.Mutex
		events []map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode activity body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		events = append(events, body.Data...)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tok := func(context.Context) (string, error) { return "test", nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := activity.NewWithContext(ctx, activity.Config{
		Endpoint:       srv.URL,
		MediaUserToken: tok,
		DeveloperToken: tok,
		Storefront:     func(context.Context) (string, error) { return "jp", nil },
	})
	ch := make(chan playerrpc.ActivityEvent, 4)
	ch <- playerrpc.ActivityEvent{
		Kind: "start", SongID: "1858184301", DurationMS: 200000,
		Container: &playerrpc.ActivityContainer{Kind: "album", ID: "1858184006"},
	}
	ch <- playerrpc.ActivityEvent{Kind: "end", SongID: "1858184301", PositionMS: 60000, DurationMS: 200000, Reason: activity.EndNaturalEnd}
	ch <- playerrpc.ActivityEvent{
		Kind: "start", SongID: "1878677327", DurationMS: 180000,
		Container: &playerrpc.ActivityContainer{Kind: "playlist", ID: "p.2", CatalogID: "pl.3", Version: "v1"},
	}
	close(ch)
	activity.Forward(r, ch, historyEvent)

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 3 {
		t.Fatalf("posted %d events, want 3", len(events))
	}
	if int(events[0]["container-type"].(float64)) != activity.ContainerAlbum ||
		!reflect.DeepEqual(events[0]["container-ids"], map[string]any{"album-adam-id": "1858184006"}) ||
		events[0]["feature-name"] != activity.AlbumFeature {
		t.Fatalf("album start payload = %+v", events[0])
	}
	if int(events[1]["container-type"].(float64)) != activity.ContainerAlbum ||
		!reflect.DeepEqual(events[1]["container-ids"], map[string]any{"album-adam-id": "1858184006"}) {
		t.Fatalf("album end payload = %+v", events[1])
	}
	wantPL := map[string]any{"global-playlist-id": "pl.3", "universal-library-id": "p.2", "playlist-version-hash": "v1"}
	if int(events[2]["container-type"].(float64)) != activity.ContainerPlaylist ||
		!reflect.DeepEqual(events[2]["container-ids"], wantPL) ||
		events[2]["feature-name"] != activity.DefaultFeature {
		t.Fatalf("library playlist payload = %+v", events[2])
	}
}

func TestStreamRequestForwardsAtmosEC3(t *testing.T) {
	t.Parallel()
	req := streamRequest(playerrpc.ResolveRequest{
		Level: "high", Atmos: "ec3", Policy: "strict", Slot: stereo.AtmosEC3,
	})
	if req.Atmos != playback.AtmosEC3 || req.Slot != stereo.AtmosEC3 || req.Mode != playback.Strict || req.Level != "high" {
		t.Fatalf("streamRequest = %+v", req)
	}
	if def := streamRequest(playerrpc.ResolveRequest{}); def.Mode != playback.PreferQuality {
		t.Fatalf("default policy = %q, want %q", def.Mode, playback.PreferQuality)
	}
}

func TestSelectAccountMatchesStorefrontAndAccount(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "cn-main", "cn@example.test", "143465-1,31", "10001", "")
	wrappertest.SeedAccount(t, dir, "jp-main", "jp@example.test", "143462-1,31", "10002", "")
	pool, err := wrapper.Open(dir, wrapper.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetAccountOrder([]string{"cn-main", "jp-main"})

	svc := New(Config{Pool: pool})
	defer svc.Close()

	def, defSF, err := svc.selectAccount(t.Context(), "", "")
	if err != nil || def == nil || def.binding.Scope().AccountID != "cn-main" || defSF != "cn" {
		t.Fatalf("default owner = %+v sf=%q, err=%v", def, defSF, err)
	}
	jp, jpSF, err := svc.selectAccount(t.Context(), "", "jp")
	if err != nil || jp == nil || jp.binding.Scope().AccountID != "jp-main" || jpSF != "jp" {
		t.Fatalf("jp storefront owner = %+v sf=%q, err=%v", jp, jpSF, err)
	}
	if def.ctx.Err() != nil {
		t.Fatal("selecting jp owner should not revoke an already-bound cn owner")
	}
	if again, againSF, err := svc.selectAccount(t.Context(), "jp-main", "jp"); err != nil || again != jp || againSF != "jp" {
		t.Fatalf("reusing jp owner = %+v sf=%q, err=%v", again, againSF, err)
	}
	// Disabling JP revokes only the JP owner; CN stays valid.
	pool.SetSchedulingExcluded([]string{"jp-main"})
	if jp.ctx.Err() == nil {
		t.Fatal("disabled jp owner remained active")
	}
	if def.ctx.Err() != nil {
		t.Fatal("disabling jp revoked unrelated cn owner")
	}
	// With JP disabled, a JP request falls back to CN rather than returning the disabled JP account.
	fallback, fallbackSF, err := svc.selectAccount(t.Context(), "", "jp")
	if err != nil || fallback != def || fallbackSF != "cn" {
		t.Fatalf("disabled jp fallback = %+v sf=%q, err=%v", fallback, fallbackSF, err)
	}
}

func TestRemoteWrapperResolveStreamsLyricsAndRevocation(t *testing.T) {
	t.Parallel()
	aesKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	aesIV := base64.RawStdEncoding.EncodeToString([]byte("fedcba9876543210"))

	var cdnURL string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(`#EXTM3U
#EXT-X-VERSION:7
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-44100-16",NAME="Stereo",DEFAULT=YES,AUTOSELECT=YES,URI="` + cdnURL + `/media.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=900000,CODECS="alac",AUDIO="audio-alac-stereo-44100-16"
` + cdnURL + `/media.m3u8
`))
		case "/media.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			_, _ = w.Write([]byte(`#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:4
#EXT-X-MAP:URI="` + cdnURL + `/track.m4a",BYTERANGE="128@0"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://itunes.apple.com/P000000000/s1/e1",KEYFORMAT="com.apple.streamingkeydelivery"
#EXTINF:4.0,
#EXT-X-BYTERANGE:1024@128
` + cdnURL + `/track.m4a
#EXT-X-ENDLIST
`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdn.Close()
	cdnURL = cdn.URL

	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/m3u8":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": cdnURL + "/master.m3u8"},
			})
		case "/key":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"arch": "aes128cbc", "key": aesKey, "iv": aesIV},
			})
		case "/lyrics":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"lyrics": `<tt xmlns="http://www.w3.org/ns/ttml"><body><div><p begin="0.000s" end="2.000s">Hello remote</p></div></body></tt>`},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer rw.Close()

	pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: rw.URL},
	})
	if err != nil {
		t.Fatalf("wrapper.Open: %v", err)
	}
	defer pool.Close()

	svc := New(Config{Pool: pool})
	defer svc.Close()

	res, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123456", Storefront: "jp", Level: "lossless"})
	if err != nil {
		t.Fatalf("Resolve via remote wrapper failed: %v", err)
	}
	if res.Codec != "alac" || res.MediaURL != cdnURL+"/track.m4a" || len(res.Keys) != 1 {
		t.Fatalf("unexpected ResolveResult: %+v", res)
	}

	streams, err := svc.Streams(t.Context(), playerrpc.SongRequest{SongID: "123456", Storefront: "jp"})
	if err != nil || len(streams) == 0 {
		t.Fatalf("Streams via remote wrapper = %+v, err=%v", streams, err)
	}

	lines, err := svc.Lyrics(t.Context(), playerrpc.LyricsRequest{SongID: "123456", Storefront: "jp"})
	if err != nil || len(lines) != 1 || lines[0].Text != "Hello remote" {
		t.Fatalf("Lyrics via remote wrapper = %+v, err=%v", lines, err)
	}

	if err := svc.RecordActivity(t.Context(), playerrpc.ActivityEvent{Kind: "start", SongID: "123456", Storefront: "jp"}); err != nil {
		t.Fatalf("RecordActivity with remote wrapper should be a no-op, got %v", err)
	}

	if err := pool.ConfigureRemote(config.WrapperConfig{Enabled: false, Address: rw.URL}); err != nil {
		t.Fatalf("ConfigureRemote disable: %v", err)
	}
	_, err = svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123456", Storefront: "jp"})
	var re *ResolveError
	if !errors.As(err, &re) || re.Category != "account" || re.Status != http.StatusForbidden {
		t.Fatalf("Resolve after remote disable = %v, want 403 account", err)
	}
}

func TestHybridSelectAccountRoutesCoveredStorefrontToRemote(t *testing.T) {
	t.Parallel()
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{"ready": true, "regions": []string{"jp"}},
		})
	}))
	defer rw.Close()

	dir := t.TempDir()
	wrappertest.SeedAccount(t, dir, "cn-main", "cn@example.test", "143465-1,31", "10001", "")
	pool, err := wrapper.Open(dir, wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: rw.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	svc := New(Config{Pool: pool})
	defer svc.Close()

	cnOwner, cnSF, err := svc.selectAccount(t.Context(), "", "cn")
	if err != nil || cnOwner == nil || cnOwner.binding.IsRemote() || cnOwner.binding.Scope().AccountID != "cn-main" || cnSF != "cn" {
		t.Fatalf("cn owner = %+v sf=%q, err=%v", cnOwner, cnSF, err)
	}
	jpOwner, jpSF, err := svc.selectAccount(t.Context(), "", "jp")
	if err != nil || jpOwner == nil || !jpOwner.binding.IsRemote() || jpSF != "jp" {
		t.Fatalf("jp owner = %+v sf=%q, err=%v", jpOwner, jpSF, err)
	}
	if cnOwner.ctx.Err() != nil {
		t.Fatal("selecting remote jp owner revoked local cn owner")
	}
}

func TestRemoteDefaultStorefrontDoesNotInheritPriorExplicitRequest(t *testing.T) {
	t.Parallel()
	rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0, "msg": "SUCCESS",
			"data": map[string]any{"ready": true, "regions": []string{"us", "jp"}},
		})
	}))
	defer rw.Close()

	pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: rw.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Status(t.Context()); err != nil {
		t.Fatal(err)
	}

	svc := New(Config{Pool: pool})
	defer svc.Close()

	jpOwner, jpSF, err := svc.selectAccount(t.Context(), "", "jp")
	if err != nil || jpOwner == nil || jpSF != "jp" {
		t.Fatalf("jp owner = %+v sf=%q, err=%v", jpOwner, jpSF, err)
	}
	defOwner, defSF, err := svc.selectAccount(t.Context(), "", "")
	if err != nil || defOwner != jpOwner || defSF != "us" {
		t.Fatalf("default owner = %+v (same=%v) sf=%q, want reused remote owner with sf=us, err=%v", defOwner, defOwner == jpOwner, defSF, err)
	}
}

func TestNewOwnerHTTPClientEnforcesRedirectParity(t *testing.T) {
	t.Parallel()

	makeReq := func(raw string) *http.Request {
		req, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", raw, err)
		}
		return req
	}

	for _, tc := range []struct {
		name string
		fn   func() *cdnhttp.EdgeTransport
	}{
		{
			name: "with_edge_transport",
			fn: func() *cdnhttp.EdgeTransport {
				return cdnhttp.NewEdgeTransport(cdnhttp.EdgeTransportOptions{})
			},
		},
		{
			name: "nil_edge_fallback",
			fn:   func() *cdnhttp.EdgeTransport { return nil },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			svc := New(Config{NewPlaybackTransport: tc.fn})
			defer svc.Close()

			edge, hc := svc.newOwnerHTTPClient()
			if edge != nil {
				defer edge.CloseIdleConnections()
			}
			if hc == nil || hc.CheckRedirect == nil {
				t.Fatalf("newOwnerHTTPClient returned %+v without CheckRedirect", hc)
			}

			appleNext := makeReq("https://aod-ssl.itunes.apple.com/master.m3u8")
			appleNext.Header.Set("Authorization", "Bearer secret")
			appleNext.Header.Set("Media-User-Token", "secret-mut")
			if err := hc.CheckRedirect(appleNext, []*http.Request{makeReq("https://aod.itunes.apple.com/master.m3u8")}); err != nil {
				t.Fatalf("valid Apple CDN redirect rejected: %v", err)
			}
			if appleNext.Header.Get("Authorization") != "" || appleNext.Header.Get("Media-User-Token") != "" {
				t.Fatalf("sensitive headers survived redirect: %+v", appleNext.Header)
			}

			for _, bad := range []string{
				"http://127.0.0.1:18080/api/v1/config",
				"http://169.254.169.254/latest/meta-data/",
				"file:///etc/passwd",
				"http://aod.itunes.apple.com/master.m3u8",
				"https://evil.example/master.m3u8",
			} {
				err := hc.CheckRedirect(makeReq(bad), []*http.Request{makeReq("https://aod.itunes.apple.com/master.m3u8")})
				if !errors.Is(err, media.ErrUnsafeMediaURL) {
					t.Errorf("redirect to %q err = %v, want media.ErrUnsafeMediaURL", bad, err)
				}
			}
		})
	}
}

type countingKeyProvider struct {
	mu    sync.Mutex
	calls []string
	fn    func(ctx context.Context, songID, keyURI string) (*fairplay.Key, error)
}

func (p *countingKeyProvider) Key(ctx context.Context, songID, keyURI string) (*fairplay.Key, error) {
	p.mu.Lock()
	p.calls = append(p.calls, songID)
	p.mu.Unlock()
	return p.fn(ctx, songID, keyURI)
}

func TestFetchSingleKeyPrefetchFallbackContract(t *testing.T) {
	t.Parallel()
	goodKey, err := fairplay.NewKey([]byte("0123456789abcdef"), []byte("fedcba9876543210"))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("prefetch context skips songID fallback on PrefetchAdamID failure", func(t *testing.T) {
		t.Parallel()
		stub := &countingKeyProvider{
			fn: func(_ context.Context, songID, _ string) (*fairplay.Key, error) {
				if songID == amcore.PrefetchAdamID {
					return nil, errors.New("prefetch key miss")
				}
				return goodKey, nil
			},
		}
		if _, err := fetchSingleKey(schedule.WithPrefetch(t.Context()), stub, "987654", hls.PrefetchKey); err == nil {
			t.Fatal("expected prefetch key failure")
		}
		if want := []string{amcore.PrefetchAdamID}; !reflect.DeepEqual(stub.calls, want) {
			t.Fatalf("Key calls under WithPrefetch = %v, want %v", stub.calls, want)
		}
	})

	t.Run("upstream cooldown skips songID fallback even in foreground", func(t *testing.T) {
		t.Parallel()
		stub := &countingKeyProvider{
			fn: func(_ context.Context, songID, _ string) (*fairplay.Key, error) {
				if songID == amcore.PrefetchAdamID {
					return nil, ampapi.RequestError{StatusCode: http.StatusTooManyRequests, RetryAfter: 5 * time.Second}
				}
				return goodKey, nil
			},
		}
		if _, err := fetchSingleKey(t.Context(), stub, "987654", hls.PrefetchKey); err == nil {
			t.Fatal("expected cooldown error")
		}
		if want := []string{amcore.PrefetchAdamID}; !reflect.DeepEqual(stub.calls, want) {
			t.Fatalf("Key calls on cooldown = %v, want %v", stub.calls, want)
		}
	})

	t.Run("foreground request falls back to songID on PrefetchAdamID failure", func(t *testing.T) {
		t.Parallel()
		stub := &countingKeyProvider{
			fn: func(_ context.Context, songID, _ string) (*fairplay.Key, error) {
				if songID == amcore.PrefetchAdamID {
					return nil, errors.New("prefetch key miss")
				}
				return goodKey, nil
			},
		}
		got, err := fetchSingleKey(t.Context(), stub, "987654", hls.PrefetchKey)
		if err != nil || got != goodKey {
			t.Fatalf("foreground fallback = (%v, %v), want goodKey", got, err)
		}
		if want := []string{amcore.PrefetchAdamID, "987654"}; !reflect.DeepEqual(stub.calls, want) {
			t.Fatalf("Key calls in foreground = %v, want %v", stub.calls, want)
		}
	})

	t.Run("Resolve Ahead true avoids second key call on PrefetchKey failure", func(t *testing.T) {
		t.Parallel()
		aesKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
		aesIV := base64.RawStdEncoding.EncodeToString([]byte("fedcba9876543210"))

		var cdnURL string
		cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/master.m3u8":
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				_, _ = w.Write([]byte(`#EXTM3U
#EXT-X-VERSION:7
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-44100-16",NAME="Stereo",DEFAULT=YES,AUTOSELECT=YES,URI="` + cdnURL + `/media.m3u8"
#EXT-X-STREAM-INF:BANDWIDTH=900000,CODECS="alac",AUDIO="audio-alac-stereo-44100-16"
` + cdnURL + `/media.m3u8
`))
			case "/media.m3u8":
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				_, _ = w.Write([]byte(`#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:4
#EXT-X-MAP:URI="` + cdnURL + `/track.m4a",BYTERANGE="128@0"
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="` + hls.PrefetchKey + `",KEYFORMAT="com.apple.streamingkeydelivery"
#EXTINF:4.0,
#EXT-X-BYTERANGE:1024@128
` + cdnURL + `/track.m4a
#EXT-X-ENDLIST
`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer cdn.Close()
		cdnURL = cdn.URL

		var (
			mu       sync.Mutex
			keyCalls int
		)
		rw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/m3u8":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "msg": "SUCCESS",
					"data": map[string]any{"m3u8": cdnURL + "/master.m3u8"},
				})
			case "/key":
				mu.Lock()
				keyCalls++
				call := keyCalls
				mu.Unlock()
				// First /key attempt of each Resolve fails non-retryably; a foreground
				// fallback invokes /key a second time and succeeds.
				if call == 1 {
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 400, "msg": "prefetch unavailable"})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "msg": "SUCCESS",
					"data": map[string]any{"arch": "aes128cbc", "key": aesKey, "iv": aesIV},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer rw.Close()

		pool, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
			KeyCacheDir: t.TempDir(),
			Wrapper:     config.WrapperConfig{Enabled: true, Address: rw.URL},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		svc := New(Config{Pool: pool})
		defer svc.Close()

		// Speculative Ahead resolve must not burn a second /key call on PrefetchAdamID failure.
		if _, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123456", Storefront: "jp", Level: "lossless", Ahead: true}); err == nil {
			t.Fatal("expected Ahead Resolve to fail when PrefetchAdamID fails")
		}
		mu.Lock()
		aheadCalls := keyCalls
		keyCalls = 0
		mu.Unlock()
		if aheadCalls != 1 {
			t.Fatalf("Ahead Resolve /key calls = %d, want 1", aheadCalls)
		}

		// Foreground resolve falls back after the first PrefetchKey failure and succeeds on call 2.
		res, err := svc.Resolve(t.Context(), playerrpc.ResolveRequest{SongID: "123456", Storefront: "jp", Level: "lossless", Ahead: false})
		if err != nil || len(res.Keys) != 1 {
			t.Fatalf("foreground Resolve = (%+v, %v), want 1 key", res, err)
		}
		mu.Lock()
		fgCalls := keyCalls
		mu.Unlock()
		if fgCalls != 2 {
			t.Fatalf("foreground Resolve /key calls = %d, want 2", fgCalls)
		}
	})

	t.Run("wrapper 429 without Retry-After skips songID fallback", func(t *testing.T) {
		t.Parallel()
		stub := &countingKeyProvider{
			fn: func(_ context.Context, _, _ string) (*fairplay.Key, error) {
				return nil, &amwrapper.ReplyError{Endpoint: "/key", HTTPStatus: http.StatusTooManyRequests, Msg: "rate limited"}
			},
		}
		if _, err := fetchSingleKey(t.Context(), stub, "song-429", hls.PrefetchKey); err == nil {
			t.Fatal("expected 429 error")
		}
		if want := []string{amcore.PrefetchAdamID}; !reflect.DeepEqual(stub.calls, want) {
			t.Fatalf("429 without Retry-After calls = %v, want %v (no songID fallback)", stub.calls, want)
		}
	})
}
