package listening

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"

	"amdl/internal/client"
	"amdl/internal/mvstream"
	"amdl/internal/playerrpc"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestClassifyVideoErrorShared(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"wrapped-video-error", &VideoError{Category: "account", Err: errors.New("expired")}, "account"},
		{"unauthorized", &client.APIError{Status: http.StatusUnauthorized}, "account"},
		{"forbidden", &client.APIError{Status: http.StatusForbidden}, "account"},
		{"not-acceptable", &client.APIError{Status: http.StatusNotAcceptable}, "quality"},
		{"rate-limited", &client.APIError{Status: http.StatusTooManyRequests}, "rateLimited"},
		{"service-unavailable", &client.APIError{Status: http.StatusServiceUnavailable}, "network"},
		{"generic", errors.New("boom"), "play"},
	}
	for _, tc := range cases {
		if got := ClassifyVideoError(tc.err); got != tc.want {
			t.Errorf("%s: ClassifyVideoError() = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMapVideoResultDecodesClassicKeysAndErrors(t *testing.T) {
	t.Parallel()
	res := mvstream.Result{
		Protocol:   "classic",
		Quality:    "1080p",
		StreamID:   "classic:1080p",
		DurationMS: 120_000,
		MediaURL:   "https://cdn.example/mv.m4v",
		FileSize:   4096,
		Keys: []playerrpc.VideoClassicKey{
			{Track: "video", Key: "ERERERERERERERERERERER==", IV: "IiIiIiIiIiIiIiIiIiIiIg=="},
		},
	}
	rv, err := MapVideoResult(res, nil, nil)
	if err != nil {
		t.Fatalf("MapVideoResult valid: %v", err)
	}
	if rv.Protocol != "classic" || rv.Duration != 120_000_000_000 || len(rv.Keys["video"].Key) != 16 {
		t.Fatalf("unexpected mapped video: %+v", rv)
	}

	res.Keys[0].Key = "!!!not-base64!!!"
	_, err = MapVideoResult(res, nil, nil)
	if got := ClassifyVideoError(err); got != "play" {
		t.Fatalf("invalid key error category = %q, want play", got)
	}
}

func TestVideoStreamChoicesWithCapsRemoteDiscovery(t *testing.T) {
	t.Parallel()
	var gotReq playerrpc.VideoResolveRequest
	c, err := client.NewWith("https://example.test", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var call playerrpc.Request[playerrpc.VideoResolveRequest]
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			t.Errorf("decode rpc: %v", err)
		}
		gotReq = call.Params
		body, _ := json.Marshal(playerrpc.Reply[playerrpc.VideoResolveResult]{
			Method: string(playerrpc.ResolveVideo),
			Result: playerrpc.VideoResolveResult{
				Protocol:  "hls",
				Available: []string{"1080p", "720p"},
				Streams: []playerrpc.VideoStreamOption{
					{ID: "hls:1080-avc", Protocol: "hls", Quality: "1080p", VideoCodec: "avc1.640028"},
					{ID: "classic:1080", Protocol: "classic", Quality: "1080p", VideoCodec: "avc1"},
				},
				AudioTracks: []playerrpc.VideoAudioOption{
					{GroupID: "audio-atmos", Label: "Dolby Atmos", Spec: "768 kbps"},
					{GroupID: "audio-aac", Label: "AAC", Spec: "256 kbps"},
				},
			},
		})
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(body)),
		}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	lib := &Library{}
	detach := lib.AttachRemote(c)
	defer detach()

	caps := VideoCapabilities{Enhanced: true, AVCOnly: true, AACOnly: false}
	tiers, streams, audioTracks, err := lib.VideoStreamChoicesWithCaps(
		t.Context(),
		Track{ID: "1800447875", Account: "acc1", Storefront: "jp", IsVideo: true},
		ResolvedVideo{Protocol: "hls", Quality: "1080p"},
		caps,
	)
	if err != nil {
		t.Fatalf("VideoStreamChoicesWithCaps: %v", err)
	}
	if !gotReq.DiscoverOnly || !gotReq.Enhanced || !gotReq.AVCOnly || gotReq.AACOnly || gotReq.Account != "acc1" || gotReq.Storefront != "jp" {
		t.Fatalf("unexpected discover request: %+v", gotReq)
	}
	if !slices.Equal(tiers, []string{"1080p", "720p"}) || len(streams) != 2 || len(audioTracks) != 2 {
		t.Fatalf("unexpected choices: tiers=%v streams=%d audio=%d", tiers, len(streams), len(audioTracks))
	}
}
