package mvstream

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchWebVTTSubtitlesDirectAndPlaylist(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/direct.vtt":
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nDirect line\n"))
		case "/subs.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\nseg0.vtt\n#EXTINF:4.0,\nseg1.vtt\n#EXT-X-ENDLIST\n"))
		case "/seg0.vtt":
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nFirst cue\n"))
		case "/seg1.vtt":
			_, _ = w.Write([]byte("WEBVTT\n\n00:00:05.000 --> 00:00:07.000\nSecond cue\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	direct, err := FetchWebVTTSubtitles(t.Context(), srv.Client(), srv.URL+"/direct.vtt")
	if err != nil {
		t.Fatalf("direct WebVTT error: %v", err)
	}
	if len(direct) != 1 || direct[0].Text != "Direct line" {
		t.Fatalf("direct cues = %+v, want 1 cue 'Direct line'", direct)
	}

	cues, err := FetchWebVTTSubtitles(t.Context(), srv.Client(), srv.URL+"/subs.m3u8")
	if err != nil {
		t.Fatalf("playlist WebVTT error: %v", err)
	}
	if len(cues) != 2 || cues[0].Text != "First cue" || cues[1].Text != "Second cue" {
		t.Fatalf("playlist cues = %+v, want [First cue, Second cue]", cues)
	}
}
