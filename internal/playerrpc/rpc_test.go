package playerrpc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/lyrics"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
	"github.com/SyngUp/amcore-hiro-go/schedule"
)

// wireTransport marshals each request into JSON and unmarshals the handler's
// raw JSON reply into reply, exercising the exact JSON wire contract used by
// the HTTP RPC endpoint.
func wireTransport(handler func(ctx context.Context, method string, params json.RawMessage) ([]byte, error)) Client {
	return func(ctx context.Context, request, reply any) error {
		reqBytes, err := json.Marshal(request)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		var env struct {
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(reqBytes, &env); err != nil {
			return fmt.Errorf("unmarshal request envelope: %w", err)
		}
		respBytes, err := handler(ctx, env.Method, env.Params)
		if err != nil {
			return err
		}
		return json.Unmarshal(respBytes, reply)
	}
}

func TestClientMethodsWireContract(t *testing.T) {
	t.Parallel()

	t.Run("resolve", func(t *testing.T) {
		t.Parallel()
		want := ResolveResult{
			ContentType:     "audio/mp4",
			Codec:           "alac",
			BitDepth:        24,
			SampleRate:      96000,
			DurationMS:      215400,
			DurationSeconds: 215.402,
			Quality:         "hires",
			MediaURL:        "https://cdn.example/stream.m4a",
			Direct:          true,
			InitRange:       &ByteRange{Offset: 0, Length: 812},
			Segments:        []Segment{{Offset: 812, Length: 4096, DurationMS: 6000, DurationSeconds: 6.005, KeyURI: "skd://k1"}},
			Keys:            []KeyMaterial{{URI: "skd://k1", Key: "AAAAAAAAAAAAAAAAAAAAAA==", IV: "BBBBBBBBBBBBBBBBBBBBBB=="}},
		}
		var gotMethod string
		var gotParams map[string]any
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			gotMethod = method
			if err := json.Unmarshal(params, &gotParams); err != nil {
				return nil, err
			}
			return json.Marshal(Reply[ResolveResult]{Method: string(Resolve), Result: want})
		})

		got, err := c.Resolve(t.Context(), ResolveRequest{
			SongID:     "1440857781",
			Account:    "jp",
			Storefront: "jp",
			Slot:       "alac",
			Level:      "hires",
			Policy:     "best",
			Atmos:      "auto",
			Ahead:      true,
			Refresh:    true,
		})
		if err != nil {
			t.Fatalf("Resolve failed: %v", err)
		}
		if gotMethod != "resolve" {
			t.Fatalf("wire method = %q, want resolve", gotMethod)
		}
		if gotParams["song_id"] != "1440857781" || gotParams["storefront"] != "jp" || gotParams["ahead"] != true || gotParams["refresh"] != true {
			t.Fatalf("unexpected wire params: %+v", gotParams)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Resolve result mismatch:\n got: %+v\nwant: %+v", got, want)
		}
	})

	t.Run("resolveVideo", func(t *testing.T) {
		t.Parallel()
		want := VideoResolveResult{
			Protocol:   "hls",
			Quality:    "1080p",
			StreamID:   "v1",
			AudioGroup: "aac-256",
			DurationMS: 180000,
			Streams:    []VideoStreamOption{{ID: "v1", Protocol: "hls", Label: "1080p", Width: 1920, Height: 1080, FrameRate: 23.976}},
			AudioTracks: []VideoAudioOption{{
				GroupID: "aac-256", Label: "Stereo", Codec: "mp4a.40.2", Bitrate: 256000,
			}},
			Subtitles: []VideoSubtitleOption{{ID: "en", Language: "en", Name: "English", Kind: "webvtt", URI: "https://cdn.example/en.vtt"}},
			HLS: &VideoPlan{
				Bandwidth: 8000000,
				Video: VideoTrack{
					Codec:    "avc1.640028",
					Key:      []byte{1, 2, 3, 4},
					IV:       []byte{5, 6, 7, 8},
					Init:     VideoPiece{URL: "https://cdn.example/vinit.mp4", Range: &ByteRange{Offset: 0, Length: 512}},
					Segments: []VideoPiece{{URL: "https://cdn.example/v1.m4s", Duration: 4.0}},
				},
				Audio: VideoTrack{
					Codec:    "mp4a.40.2",
					Init:     VideoPiece{URL: "https://cdn.example/ainit.mp4"},
					Segments: []VideoPiece{{URL: "https://cdn.example/a1.m4s", Duration: 4.0}},
				},
			},
		}
		var gotMethod string
		var gotParams map[string]any
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			gotMethod = method
			if err := json.Unmarshal(params, &gotParams); err != nil {
				return nil, err
			}
			return json.Marshal(Reply[VideoResolveResult]{Method: string(ResolveVideo), Result: want})
		})

		got, err := c.ResolveVideo(t.Context(), VideoResolveRequest{
			VideoID:      "1555555555",
			Quality:      "1080p",
			Enhanced:     true,
			DiscoverOnly: false,
		})
		if err != nil {
			t.Fatalf("ResolveVideo failed: %v", err)
		}
		if gotMethod != "resolveVideo" || gotParams["video_id"] != "1555555555" || gotParams["enhanced"] != true {
			t.Fatalf("unexpected wire request: method=%q params=%+v", gotMethod, gotParams)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("ResolveVideo result mismatch:\n got: %+v\nwant: %+v", got, want)
		}
	})

	t.Run("streams", func(t *testing.T) {
		t.Parallel()
		want := []stereo.Stream{{Slot: "alac", Codec: "alac", BitDepth: 24, SampleRate: 96000}}
		var gotMethod string
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			gotMethod = method
			return json.Marshal(Reply[[]stereo.Stream]{Method: string(Streams), Result: want})
		})
		got, err := c.Streams(t.Context(), SongRequest{SongID: "123", Storefront: "us"})
		if err != nil {
			t.Fatalf("Streams failed: %v", err)
		}
		if gotMethod != "streams" || !reflect.DeepEqual(got, want) {
			t.Fatalf("Streams = (%q, %+v), want (streams, %+v)", gotMethod, got, want)
		}

		// Empty JSON array [] must decode as a valid empty slice, unlike null.
		emptyClient := wireTransport(func(_ context.Context, _ string, _ json.RawMessage) ([]byte, error) {
			return []byte(`{"method":"streams","result":[]}`), nil
		})
		emptyGot, err := emptyClient.Streams(t.Context(), SongRequest{SongID: "123"})
		if err != nil {
			t.Fatalf("Streams([]) failed: %v", err)
		}
		if len(emptyGot) != 0 {
			t.Fatalf("Streams([]) returned %+v, want empty slice", emptyGot)
		}
	})

	t.Run("lyrics", func(t *testing.T) {
		t.Parallel()
		want := []lyrics.ResolvedLine{{Key: "L1", At: time.Second, End: 3 * time.Second, Text: "hello"}}
		var gotParams map[string]any
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			if method != "lyrics" {
				return nil, fmt.Errorf("unexpected method %q", method)
			}
			if err := json.Unmarshal(params, &gotParams); err != nil {
				return nil, err
			}
			return json.Marshal(Reply[[]lyrics.ResolvedLine]{Method: string(Lyrics), Result: want})
		})
		got, err := c.Lyrics(t.Context(), LyricsRequest{SongID: "123", Language: "ja-JP"})
		if err != nil {
			t.Fatalf("Lyrics failed: %v", err)
		}
		if gotParams["song_id"] != "123" || gotParams["lang"] != "ja-JP" {
			t.Fatalf("unexpected lyrics wire params: %+v", gotParams)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Lyrics = %+v, want %+v", got, want)
		}
	})

	t.Run("songCredits_argument_order", func(t *testing.T) {
		t.Parallel()
		want := SongCredits{
			ArtistID:      "99",
			AlbumID:       "88",
			ArtistName:    "Artist",
			AlbumName:     "Album",
			ArtistCredits: []ampapi.ArtistCredit{{ID: "99", Name: "Artist"}},
		}
		var gotMethod string
		var gotParams CatalogRequest
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			gotMethod = method
			if err := json.Unmarshal(params, &gotParams); err != nil {
				return nil, err
			}
			return json.Marshal(Reply[SongCredits]{Method: string(Credits), Result: want})
		})
		// SongCredits takes (storefront, songID) and must map them to their respective wire fields.
		got, err := c.SongCredits(t.Context(), "jp", "1440857781")
		if err != nil {
			t.Fatalf("SongCredits failed: %v", err)
		}
		if gotMethod != "credits" || gotParams.Storefront != "jp" || gotParams.SongID != "1440857781" {
			t.Fatalf("SongCredits wire request = (%q, %+v), want (credits, {SongID:1440857781 Storefront:jp})", gotMethod, gotParams)
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("SongCredits = %+v, want %+v", got, want)
		}
	})

	t.Run("songMotion_argument_order", func(t *testing.T) {
		t.Parallel()
		var gotMethod string
		var gotParams CatalogRequest
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			gotMethod = method
			if err := json.Unmarshal(params, &gotParams); err != nil {
				return nil, err
			}
			return json.Marshal(Reply[string]{Method: string(Motion), Result: "https://cdn.example/motion.m3u8"})
		})
		got, err := c.SongMotion(t.Context(), "us", "777")
		if err != nil {
			t.Fatalf("SongMotion failed: %v", err)
		}
		if gotMethod != "motion" || gotParams.Storefront != "us" || gotParams.SongID != "777" {
			t.Fatalf("SongMotion wire request = (%q, %+v)", gotMethod, gotParams)
		}
		if got != "https://cdn.example/motion.m3u8" {
			t.Fatalf("SongMotion = %q, want motion URL", got)
		}
	})

	t.Run("recordActivity_and_revokeActivity", func(t *testing.T) {
		t.Parallel()
		var recorded ActivityEvent
		var methods []string
		c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
			methods = append(methods, method)
			if method == string(RecordActivity) {
				if err := json.Unmarshal(params, &recorded); err != nil {
					return nil, err
				}
			}
			return []byte(fmt.Sprintf(`{"method":%q,"result":{}}`, method)), nil
		})
		ev := ActivityEvent{
			Kind:       "seek",
			SongID:     "123",
			Account:    "jp",
			Storefront: "jp",
			PositionMS: 42000,
			FromMS:     12000,
			DurationMS: 200000,
			Container:  &ActivityContainer{Kind: "playlist", ID: "p.abc", CatalogID: "pl.123"},
		}
		if err := c.RecordActivity(t.Context(), ev); err != nil {
			t.Fatalf("RecordActivity failed: %v", err)
		}
		if !reflect.DeepEqual(recorded, ev) {
			t.Fatalf("recorded event = %+v, want %+v", recorded, ev)
		}
		if err := c.RevokeActivity(t.Context()); err != nil {
			t.Fatalf("RevokeActivity failed: %v", err)
		}
		if !reflect.DeepEqual(methods, []string{"recordActivity", "revokeActivity"}) {
			t.Fatalf("methods = %v, want [recordActivity revokeActivity]", methods)
		}
	})
}

func TestClientLyricsContextPriorityPropagation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		ctx       func(context.Context) context.Context
		reqAhead  bool
		wantAhead bool
	}{
		{
			name:      "default_context_stays_false",
			ctx:       func(ctx context.Context) context.Context { return ctx },
			reqAhead:  false,
			wantAhead: false,
		},
		{
			name:      "prefetch_context_promotes_ahead",
			ctx:       schedule.WithPrefetch,
			reqAhead:  false,
			wantAhead: true,
		},
		{
			name:      "non_background_priority_stays_false",
			ctx:       func(ctx context.Context) context.Context { return schedule.WithPriority(ctx, 1) },
			reqAhead:  false,
			wantAhead: false,
		},
		{
			name:      "explicit_ahead_preserved_under_non_background_priority",
			ctx:       func(ctx context.Context) context.Context { return schedule.WithPriority(ctx, 1) },
			reqAhead:  true,
			wantAhead: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got LyricsRequest
			c := wireTransport(func(_ context.Context, _ string, params json.RawMessage) ([]byte, error) {
				if err := json.Unmarshal(params, &got); err != nil {
					return nil, err
				}
				return []byte(`{"method":"lyrics","result":[]}`), nil
			})
			if _, err := c.Lyrics(tc.ctx(t.Context()), LyricsRequest{SongID: "123", Ahead: tc.reqAhead}); err != nil {
				t.Fatalf("Lyrics failed: %v", err)
			}
			if got.Ahead != tc.wantAhead {
				t.Fatalf("wire Ahead = %t, want %t", got.Ahead, tc.wantAhead)
			}
		})
	}
}

func TestClientRejectsInvalidReplies(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		invoke func(Client) error
		reply  string
		wantIn string
	}{
		{
			name:   "mismatched_method_name",
			invoke: func(c Client) error { _, err := c.Resolve(t.Context(), ResolveRequest{SongID: "1"}); return err },
			reply:  `{"method":"streams","result":{"codec":"alac"}}`,
			wantIn: "invalid reply for resolve",
		},
		{
			name:   "missing_result_field",
			invoke: func(c Client) error { _, err := c.Resolve(t.Context(), ResolveRequest{SongID: "1"}); return err },
			reply:  `{"method":"resolve"}`,
			wantIn: "invalid reply for resolve",
		},
		{
			name:   "null_result_struct",
			invoke: func(c Client) error { _, err := c.Resolve(t.Context(), ResolveRequest{SongID: "1"}); return err },
			reply:  `{"method":"resolve","result":null}`,
			wantIn: "invalid reply for resolve",
		},
		{
			name:   "null_result_slice",
			invoke: func(c Client) error { _, err := c.Streams(t.Context(), SongRequest{SongID: "1"}); return err },
			reply:  `{"method":"streams","result":null}`,
			wantIn: "invalid reply for streams",
		},
		{
			name:   "null_result_string",
			invoke: func(c Client) error { _, err := c.SongMotion(t.Context(), "us", "1"); return err },
			reply:  `{"method":"motion","result":null}`,
			wantIn: "invalid reply for motion",
		},
		{
			name:   "null_result_empty_struct",
			invoke: func(c Client) error { return c.RevokeActivity(t.Context()) },
			reply:  `{"method":"revokeActivity","result":null}`,
			wantIn: "invalid reply for revokeActivity",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := wireTransport(func(_ context.Context, _ string, _ json.RawMessage) ([]byte, error) {
				return []byte(tc.reply), nil
			})
			err := tc.invoke(c)
			if err == nil || !strings.Contains(err.Error(), tc.wantIn) {
				t.Fatalf("err = %v, want substring %q", err, tc.wantIn)
			}
		})
	}
}

func TestClientPropagatesTransportErrorsAndReturnsZeroResult(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("upstream unavailable")
	c := Client(func(_ context.Context, _ any, reply any) error {
		// Even if a faulty transport partially populates reply before failing,
		// Client must discard it and return the zero value + exact error.
		r := reply.(*Reply[*ResolveResult])
		r.Method = string(Resolve)
		r.Result = &ResolveResult{Codec: "alac", MediaURL: "https://partial.invalid"}
		return fmt.Errorf("transport: %w", sentinel)
	})

	got, err := c.Resolve(t.Context(), ResolveRequest{SongID: "1"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("err = %v, want %v", err, sentinel)
	}
	if !reflect.DeepEqual(got, ResolveResult{}) {
		t.Fatalf("got non-zero result %+v on transport error", got)
	}
}

func TestVideoResolveResultNeverSerializesQualityLimit(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(VideoResolveResult{
		Protocol:     "classic",
		Quality:      "1080p",
		QualityLimit: "720p",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "720p") || strings.Contains(strings.ToLower(string(raw)), "quality_limit") || strings.Contains(string(raw), "QualityLimit") {
		t.Fatalf("internal QualityLimit leaked onto wire JSON: %s", raw)
	}

	var decoded VideoResolveResult
	if err := json.Unmarshal([]byte(`{"protocol":"classic","quality":"1080p","quality_limit":"720p","QualityLimit":"720p"}`), &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.QualityLimit != "" {
		t.Fatalf("QualityLimit decoded from untrusted wire JSON: %q", decoded.QualityLimit)
	}
}

func TestClientConcurrentCalls(t *testing.T) {
	t.Parallel()
	c := wireTransport(func(_ context.Context, method string, params json.RawMessage) ([]byte, error) {
		switch method {
		case string(Motion):
			var req CatalogRequest
			if err := json.Unmarshal(params, &req); err != nil {
				return nil, err
			}
			return json.Marshal(Reply[string]{Method: method, Result: req.Storefront + ":" + req.SongID})
		case string(RevokeActivity):
			return []byte(`{"method":"revokeActivity","result":{}}`), nil
		default:
			return nil, fmt.Errorf("unexpected method %q", method)
		}
	})

	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id := fmt.Sprintf("%d", 1000+i)
			got, err := c.SongMotion(t.Context(), "us", id)
			if err != nil {
				t.Errorf("SongMotion(%s): %v", id, err)
				return
			}
			if want := "us:" + id; got != want {
				t.Errorf("SongMotion(%s) = %q, want %q", id, got, want)
			}
			if err := c.RevokeActivity(t.Context()); err != nil {
				t.Errorf("RevokeActivity: %v", err)
			}
		}()
	}
	wg.Wait()
}
