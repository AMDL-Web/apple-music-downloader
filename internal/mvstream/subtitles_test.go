package mvstream

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"
)

func popOnCC1Packets(displayAt time.Duration, text string) []subtitles.CEA608Packet {
	pkts := []subtitles.CEA608Packet{
		{PTS: displayAt - 200*time.Millisecond, Seq: 1, B1: 0x14, B2: 0x20}, // RCL
		{PTS: displayAt - 180*time.Millisecond, Seq: 2, B1: 0x14, B2: 0x2E}, // ENM
		{PTS: displayAt - 160*time.Millisecond, Seq: 3, B1: 0x14, B2: 0x70}, // PAC row 15
	}
	seq := 4
	for i := 0; i < len(text); i += 2 {
		b1 := text[i]
		var b2 byte
		if i+1 < len(text) {
			b2 = text[i+1]
		}
		pkts = append(pkts, subtitles.CEA608Packet{
			PTS: displayAt - 100*time.Millisecond, Seq: seq, B1: b1, B2: b2,
		})
		seq++
	}
	pkts = append(pkts, subtitles.CEA608Packet{
		PTS: displayAt, Seq: seq, B1: 0x14, B2: 0x2F, // EOC
	})
	return pkts
}

func TestCC1CollectorRebasesTFDTOriginAndIsolatesSeekGaps(t *testing.T) {
	t.Parallel()

	t.Run("startup with 10s tfdt origin and empty instrumental seg0", func(t *testing.T) {
		t.Parallel()
		var c CC1Collector
		// Seg 0 has tfdt=10s and no CC1 packets (instrumental intro).
		if cues := c.ObserveOrigin(0, 0, 10*time.Second); len(cues) != 0 {
			t.Fatalf("unexpected cues on empty seg 0: %+v", cues)
		}
		// Seg 1 starts at playlist 10s (tfdt=20s) and displays a caption at raw 23.4s, cleared at raw 25.4s.
		c.ObserveOrigin(1, 10*time.Second, 20*time.Second)
		pkts := append(
			popOnCC1Packets(23400*time.Millisecond, "Hello"),
			subtitles.CEA608Packet{PTS: 25400 * time.Millisecond, Seq: 99, B1: 0x14, B2: 0x2C}, // EDM
		)
		cues := c.Add(1, pkts)
		if len(cues) != 1 {
			t.Fatalf("cues = %+v, want 1", cues)
		}
		if cues[0].Start != 13400*time.Millisecond || cues[0].End != 15400*time.Millisecond || cues[0].Text != "Hello" {
			t.Fatalf("got cue = %+v, want 13.4s..15.4s Hello", cues[0])
		}
	})

	t.Run("mid-stream quality switch derives origin without seg0", func(t *testing.T) {
		t.Parallel()
		var c CC1Collector
		// Quality switch lands directly at seg 5 (playlist start 50s, raw tfdt 60s -> origin 10s).
		c.ObserveOrigin(5, 50*time.Second, 60*time.Second)
		pkts := append(
			popOnCC1Packets(62*time.Second, "Switch"),
			subtitles.CEA608Packet{PTS: 65 * time.Second, Seq: 99, B1: 0x14, B2: 0x2C},
		)
		cues := c.Add(5, pkts)
		if len(cues) != 1 || cues[0].Start != 52*time.Second || cues[0].End != 55*time.Second {
			t.Fatalf("mid-stream switch cues = %+v, want 52s..55s", cues)
		}
	})

	t.Run("seek gap prevents stale caption bleed across skipped segments", func(t *testing.T) {
		t.Parallel()
		var c CC1Collector
		c.ObserveOrigin(0, 0, 10*time.Second)
		// Seg 0 displays a caption at raw 14s without EDM (its EDM lived in skipped seg 1).
		c.Add(0, popOnCC1Packets(14*time.Second, "Early"))
		// User seeks directly to seg 10 (playlist 100s, raw tfdt 110s).
		c.ObserveOrigin(10, 100*time.Second, 110*time.Second)
		pkts10 := append(
			popOnCC1Packets(112*time.Second, "Later"),
			subtitles.CEA608Packet{PTS: 115 * time.Second, Seq: 99, B1: 0x14, B2: 0x2C},
		)
		cues := c.Add(10, pkts10)
		if len(cues) != 2 {
			t.Fatalf("cues = %+v, want 2", cues)
		}
		if cues[0].Text != "Early" || cues[0].Start != 4*time.Second || cues[0].End >= 10*time.Second {
			t.Fatalf("early cue bled across seek gap: %+v", cues[0])
		}
		if cues[1].Text != "Later" || cues[1].Start != 102*time.Second || cues[1].End != 105*time.Second {
			t.Fatalf("later cue = %+v, want 102s..105s Later", cues[1])
		}
	})
}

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
		case "/mapped.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-TARGETDURATION:10\n#EXTINF:10.0,\nmapped0.vtt\n#EXT-X-ENDLIST\n"))
		case "/mapped0.vtt":
			_, _ = w.Write([]byte("WEBVTT\nX-TIMESTAMP-MAP=MPEGTS:900000,LOCAL:00:00:00.000\n\n00:00:02.000 --> 00:00:04.500\n\nMapped cue\n"))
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

	origin := 10 * time.Second
	mapped, err := FetchWebVTTSubtitlesWithOrigin(t.Context(), srv.Client(), srv.URL+"/mapped.m3u8", &origin)
	if err != nil {
		t.Fatalf("mapped WebVTT error: %v", err)
	}
	if len(mapped) != 1 || mapped[0].Text != "Mapped cue" || mapped[0].Start != 2*time.Second || mapped[0].End != 4500*time.Millisecond {
		t.Fatalf("mapped cues = %+v, want 2s..4.5s Mapped cue", mapped)
	}
}
