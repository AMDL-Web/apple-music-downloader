package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Eyevinn/mp4ff/avc"
	mp4ff "github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/internal/config"
	"amdl/internal/mvstream"
)

func TestWriteMVSubtitleSidecarsAndTrackConversion(t *testing.T) {
	t.Parallel()
	tracks := []subtitles.Track{
		{
			Language: "en",
			Name:     "English (CC)",
			Kind:     subtitles.KindCLCP,
			Cues: []subtitles.Cue{
				{Start: 1200 * time.Millisecond, End: 3500 * time.Millisecond, Text: "♪ This ain't for the best ♪"},
			},
		},
		{
			Language: "ja",
			Name:     "Japanese",
			Kind:     subtitles.KindWebVTT,
			Cues: []subtitles.Cue{
				{Start: 1200 * time.Millisecond, End: 3500 * time.Millisecond, Text: "テスト字幕"},
			},
		},
	}

	inputs := toMP4SubtitleInputs(tracks)
	if len(inputs) != 2 || inputs[0].Language != "en" || len(inputs[0].Cues) != 1 || inputs[1].Language != "ja" {
		t.Fatalf("toMP4SubtitleInputs = %+v", inputs)
	}

	dir := t.TempDir()
	videoPath := filepath.Join(dir, "Delicate.mp4")

	// Empty format list writes nothing.
	if err := writeMVSubtitleSidecars(videoPath, tracks, nil); err != nil {
		t.Fatalf("writeMVSubtitleSidecars(empty): %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Delicate.srt")); !os.IsNotExist(err) {
		t.Fatal("expected no sidecar when formats is empty")
	}

	// Both srt and vtt write primary + language-suffixed secondary sidecars
	// with 0644 permissions via unified stageFileAtomic.
	if err := writeMVSubtitleSidecars(videoPath, tracks, []string{"srt", "vtt"}); err != nil {
		t.Fatalf("writeMVSubtitleSidecars(srt,vtt): %v", err)
	}
	srtPath := filepath.Join(dir, "Delicate.srt")
	vttPath := filepath.Join(dir, "Delicate.vtt")
	jaSRTPath := filepath.Join(dir, "Delicate.ja.srt")

	srtRaw, err := os.ReadFile(srtPath)
	if err != nil || !strings.Contains(string(srtRaw), "00:00:01,200 --> 00:00:03,500") || !strings.Contains(string(srtRaw), "This ain't for the best") {
		t.Fatalf("Delicate.srt = (%q, %v)", string(srtRaw), err)
	}
	vttRaw, err := os.ReadFile(vttPath)
	if err != nil || !strings.HasPrefix(string(vttRaw), "WEBVTT") || !strings.Contains(string(vttRaw), "00:00:01.200 --> 00:00:03.500") {
		t.Fatalf("Delicate.vtt = (%q, %v)", string(vttRaw), err)
	}
	jaSRT, err := os.ReadFile(jaSRTPath)
	if err != nil || !strings.Contains(string(jaSRT), "テスト字幕") {
		t.Fatalf("Delicate.ja.srt = (%q, %v)", string(jaSRT), err)
	}

	if runtime.GOOS != "windows" {
		for _, p := range []string{srtPath, vttPath, jaSRTPath} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatalf("stat %s: %v", p, err)
			}
			if got := fi.Mode().Perm(); got != 0o644 {
				t.Fatalf("%s mode = %04o, want 0644", filepath.Base(p), got)
			}
		}
	}
}

func TestFetchHLSWebVTTTrackUsesUnifiedHTTPRouting(t *testing.T) {
	t.Parallel()

	var segHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subs.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				"#EXTINF:5.0,",
				"seg0.webvtt",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/seg0.webvtt":
			segHits.Add(1)
			fmt.Fprint(w, "WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nHello routed VTT\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Dedicated foreground HTTPClient attached via mvstream.WithHTTPClient is
	// honored for both playlist and segment fetches.
	var fgTransportHits atomic.Int32
	fgClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			fgTransportHits.Add(1)
			return srv.Client().Transport.RoundTrip(req)
		}),
	}

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})
	cues, err := d.fetchHLSWebVTTTrack(mvstream.WithHTTPClient(t.Context(), fgClient), srv.URL+"/subs.m3u8", nil)
	if err != nil {
		t.Fatalf("fetchHLSWebVTTTrack: %v", err)
	}
	if len(cues) != 1 || cues[0].Text != "Hello routed VTT" {
		t.Fatalf("cues = %+v", cues)
	}
	if segHits.Load() != 1 || fgTransportHits.Load() != 2 {
		t.Fatalf("segHits=%d fgTransportHits=%d, want 1 and 2 (playlist + segment via unified client)", segHits.Load(), fgTransportHits.Load())
	}
}

func TestFetchHLSWebVTTNonRangeSegmentShortReadRetries(t *testing.T) {
	t.Parallel()

	const validVTT = "WEBVTT\n\n00:00:01.000 --> 00:00:02.500\nRetried subtitle\n"
	var segAttempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subs.m3u8":
			fmt.Fprint(w, strings.Join([]string{
				"#EXTM3U",
				"#EXT-X-TARGETDURATION:6",
				"#EXTINF:5.0,",
				"seg0.webvtt",
				"#EXT-X-ENDLIST",
			}, "\n"))
		case "/seg0.webvtt":
			if segAttempts.Add(1) == 1 {
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(validVTT)+64))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("WEBVTT\n"))
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				if hj, ok := w.(http.Hijacker); ok {
					if conn, _, err := hj.Hijack(); err == nil {
						_ = conn.Close()
					}
				}
				return
			}
			fmt.Fprint(w, validVTT)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	d := newTestDownloader(&Downloader{
		cfg:  config.Default(),
		http: srv.Client(),
	})
	cues, err := d.fetchHLSWebVTTTrack(t.Context(), srv.URL+"/subs.m3u8", nil)
	if err != nil {
		t.Fatalf("fetchHLSWebVTTTrack short-read retry failed: %v", err)
	}
	if segAttempts.Load() != 2 {
		t.Fatalf("segAttempts = %d, want 2", segAttempts.Load())
	}
	if len(cues) != 1 || cues[0].Text != "Retried subtitle" {
		t.Fatalf("cues = %+v, want Retried subtitle", cues)
	}
}

type trackingReadSeeker struct {
	rs        io.ReadSeeker
	reads     int64
	seeks     int64
	bytesRead int64
}

func (tr *trackingReadSeeker) Read(p []byte) (int, error) {
	n, err := tr.rs.Read(p)
	tr.reads++
	tr.bytesRead += int64(n)
	return n, err
}

func (tr *trackingReadSeeker) Seek(offset int64, whence int) (int64, error) {
	tr.seeks++
	return tr.rs.Seek(offset, whence)
}

func makeTestAVCSEISample(totalSize int, ccPairs ...[2]byte) []byte {
	var buf bytes.Buffer
	if len(ccPairs) > 0 {
		t35 := make([]byte, 0, 10+len(ccPairs)*3)
		t35 = append(t35, 0xB5, 0x00, 0x31, 'G', 'A', '9', '4', 0x03)
		t35 = append(t35, 0x40|byte(len(ccPairs)&0x1F), 0xFF)
		for _, pair := range ccPairs {
			t35 = append(t35, 0xFC, pair[0], pair[1])
		}
		var sei bytes.Buffer
		sei.WriteByte(0x06) // H.264 SEI NAL
		sei.WriteByte(0x04) // ITU-T T.35
		sei.WriteByte(byte(len(t35)))
		sei.Write(t35)
		sei.WriteByte(0x80)
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(sei.Len()))
		buf.Write(lenBuf[:])
		buf.Write(sei.Bytes())
	}
	rem := totalSize - buf.Len()
	if rem < 8 {
		rem = 8
	}
	sliceLen := rem - 4
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(sliceLen))
	buf.Write(lenBuf[:])
	buf.WriteByte(0x41) // H.264 non-IDR slice
	if sliceLen > 1 {
		buf.Write(make([]byte, sliceLen-1))
	}
	return buf.Bytes()
}

func makeTestCdatSample(pairs ...[2]byte) []byte {
	body := make([]byte, 0, len(pairs)*2)
	for _, p := range pairs {
		body = append(body, p[0], p[1])
	}
	out := make([]byte, 8+len(body))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], "cdat")
	copy(out[8:], body)
	return out
}

func makeTestTx3gSample(text string) []byte {
	out := make([]byte, 2+len(text))
	binary.BigEndian.PutUint16(out[0:2], uint16(len(text)))
	copy(out[2:], text)
	return out
}

func buildTestVideoFMP4(t *testing.T, originTicks uint64, frames [][]byte) []byte {
	t.Helper()
	init := mp4ff.CreateEmptyInit()
	init.AddEmptyTrack(1000, "vide", "eng")
	trak := init.Moov.Traks[0]
	avcC := &mp4ff.AvcCBox{DecConfRec: avc.DecConfRec{AVCProfileIndication: 100, AVCLevelIndication: 40}}
	vse := mp4ff.CreateVisualSampleEntryBox("avc1", 1920, 1080, avcC)
	trak.Mdia.Minf.Stbl.Stsd.AddChild(vse)
	trak.Tkhd.Width = 1920 << 16
	trak.Tkhd.Height = 1080 << 16

	var out bytes.Buffer
	if err := init.Encode(&out); err != nil {
		t.Fatal(err)
	}
	frag, err := mp4ff.CreateFragment(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	dts := originTicks
	for _, frame := range frames {
		frag.AddFullSample(mp4ff.FullSample{
			Sample:     mp4ff.Sample{Flags: 0x02000000, Dur: 1000, Size: uint32(len(frame))},
			DecodeTime: dts,
			Data:       frame,
		})
		dts += 1000
	}
	if err := frag.Encode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func buildTestVideoWithDedicatedSubTrackFMP4(t *testing.T, kind string) []byte {
	t.Helper()
	init := mp4ff.CreateEmptyInit()
	init.AddEmptyTrack(1000, "vide", "eng")
	vTrak := init.Moov.Traks[0]
	avcC := &mp4ff.AvcCBox{DecConfRec: avc.DecConfRec{AVCProfileIndication: 100, AVCLevelIndication: 40}}
	vse := mp4ff.CreateVisualSampleEntryBox("avc1", 1920, 1080, avcC)
	vTrak.Mdia.Minf.Stbl.Stsd.AddChild(vse)
	vTrak.Tkhd.Width = 1920 << 16
	vTrak.Tkhd.Height = 1080 << 16

	var subSample1, subSample2 []byte
	switch kind {
	case "clcp":
		init.AddEmptyTrack(1000, "subt", "eng")
		init.Moov.Traks[1].Mdia.Hdlr.HandlerType = "clcp"
		c608Raw := []byte{
			0, 0, 0, 16, 'c', '6', '0', '8',
			0, 0, 0, 0, 0, 0, 0, 1,
		}
		c608Box, err := mp4ff.DecodeBox(0, bytes.NewReader(c608Raw))
		if err != nil {
			t.Fatal(err)
		}
		init.Moov.Traks[1].Mdia.Minf.Stbl.Stsd.AddChild(c608Box)
		subSample1 = makeTestCdatSample(
			[2]byte{0x14, 0x20},
			[2]byte{0x14, 0x2E},
			[2]byte{0x14, 0x70},
			[2]byte{'C', 'C'},
			[2]byte{0x14, 0x2F},
		)
		subSample2 = makeTestCdatSample([2]byte{0x14, 0x2C})
	case "tx3g":
		init.AddEmptyTrack(1000, "sbtl", "eng")
		// Minimal valid tx3g sample entry (38 bytes).
		tx3gRaw := make([]byte, 38)
		binary.BigEndian.PutUint32(tx3gRaw[0:4], uint32(len(tx3gRaw)))
		copy(tx3gRaw[4:8], "tx3g")
		binary.BigEndian.PutUint16(tx3gRaw[14:16], 1) // data_reference_index
		tx3gBox, err := mp4ff.DecodeBox(0, bytes.NewReader(tx3gRaw))
		if err != nil {
			t.Fatal(err)
		}
		init.Moov.Traks[1].Mdia.Minf.Stbl.Stsd.AddChild(tx3gBox)
		subSample1 = makeTestTx3gSample("Dedicated tx3g cue")
		subSample2 = makeTestTx3gSample("")
	default:
		t.Fatalf("unsupported kind %q", kind)
	}

	var out bytes.Buffer
	if err := init.Encode(&out); err != nil {
		t.Fatal(err)
	}

	vFrag, err := mp4ff.CreateFragment(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	vFrame := makeTestAVCSEISample(16 << 10)
	vFrag.AddFullSample(mp4ff.FullSample{
		Sample:     mp4ff.Sample{Flags: 0x02000000, Dur: 2000, Size: uint32(len(vFrame))},
		DecodeTime: 0,
		Data:       vFrame,
	})
	if err := vFrag.Encode(&out); err != nil {
		t.Fatal(err)
	}

	sFrag, err := mp4ff.CreateFragment(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	sFrag.AddFullSample(mp4ff.FullSample{
		Sample:     mp4ff.Sample{Flags: 0x02000000, Dur: 1000, Size: uint32(len(subSample1))},
		DecodeTime: 1000,
		Data:       subSample1,
	})
	if len(subSample2) > 0 {
		sFrag.AddFullSample(mp4ff.FullSample{
			Sample:     mp4ff.Sample{Flags: 0x02000000, Dur: 1000, Size: uint32(len(subSample2))},
			DecodeTime: 3000,
			Data:       subSample2,
		})
	}
	if err := sFrag.Encode(&out); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestExtractMVSubtitlesClosedCaptionsNoneSkipsVideoMdatScan(t *testing.T) {
	t.Parallel()

	// Build a ~8 MiB video-only fMP4 (128 frames x 64 KiB) with no captions.
	const numFrames = 128
	const frameSize = 64 << 10
	filler := makeTestAVCSEISample(frameSize)
	frames := make([][]byte, numFrames)
	for i := range frames {
		frames[i] = filler
	}
	videoBytes := buildTestVideoFMP4(t, 10_000, frames)

	d := newTestDownloader(&Downloader{cfg: config.Default()})
	master := &hls.MasterPlaylist{}
	variantNone := hls.VideoVariant{ClosedCaptions: "NONE"}

	trNone := &trackingReadSeeker{rs: bytes.NewReader(videoBytes)}
	tracks := d.extractMVSubtitlesFromReader(t.Context(), master, variantNone, trNone)
	if len(tracks) != 0 {
		t.Fatalf("CLOSED-CAPTIONS=NONE tracks = %+v, want empty", tracks)
	}
	// Only ftyp + moov (~1 KiB) should be inspected; mdat (~8 MiB) must not be scanned.
	if trNone.bytesRead >= 16<<10 {
		t.Fatalf("CLOSED-CAPTIONS=NONE read %d bytes (reads=%d, seeks=%d), want < 16 KiB (mdat was scanned)", trNone.bytesRead, trNone.reads, trNone.seeks)
	}

	// Contrast: omitting CLOSED-CAPTIONS still runs full extraction (control check).
	trOmitted := &trackingReadSeeker{rs: bytes.NewReader(videoBytes)}
	_ = d.extractMVSubtitlesFromReader(t.Context(), master, hls.VideoVariant{ClosedCaptions: ""}, trOmitted)
	if trOmitted.bytesRead < int64(numFrames*frameSize) {
		t.Fatalf("control omitted CLOSED-CAPTIONS read %d bytes, expected full mdat scan >= %d", trOmitted.bytesRead, numFrames*frameSize)
	}
}

func TestExtractMVSubtitlesClosedCaptionsNoneStillExtractsDedicatedTracks(t *testing.T) {
	t.Parallel()

	d := newTestDownloader(&Downloader{cfg: config.Default()})
	variantNone := hls.VideoVariant{ClosedCaptions: "NONE"}

	t.Run("clcp_track", func(t *testing.T) {
		t.Parallel()
		data := buildTestVideoWithDedicatedSubTrackFMP4(t, "clcp")
		tracks := d.extractMVSubtitlesFromReader(t.Context(), &hls.MasterPlaylist{}, variantNone, bytes.NewReader(data))
		if len(tracks) != 1 || tracks[0].Kind != subtitles.KindCLCP || len(tracks[0].Cues) != 1 || tracks[0].Cues[0].Text != "CC" {
			t.Fatalf("clcp tracks = %+v, want 1 KindCLCP track with cue 'CC'", tracks)
		}
	})

	t.Run("tx3g_track", func(t *testing.T) {
		t.Parallel()
		data := buildTestVideoWithDedicatedSubTrackFMP4(t, "tx3g")
		tracks := d.extractMVSubtitlesFromReader(t.Context(), &hls.MasterPlaylist{}, variantNone, bytes.NewReader(data))
		if len(tracks) != 1 || tracks[0].Kind != subtitles.KindTx3g || len(tracks[0].Cues) != 1 || tracks[0].Cues[0].Text != "Dedicated tx3g cue" {
			t.Fatalf("tx3g tracks = %+v, want 1 KindTx3g track with cue 'Dedicated tx3g cue'", tracks)
		}
	})
}

func TestExtractMVSubtitlesClosedCaptionsNoneWithWebVTTRebasesOriginWithoutMdatScan(t *testing.T) {
	t.Parallel()

	// Video fMP4 with 10s tfdt origin and ~4 MiB mdat payload, no in-stream captions.
	const numFrames = 64
	const frameSize = 64 << 10
	filler := makeTestAVCSEISample(frameSize)
	frames := make([][]byte, numFrames)
	for i := range frames {
		frames[i] = filler
	}
	videoBytes := buildTestVideoFMP4(t, 10_000, frames)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/subs.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-TARGETDURATION:6\n#EXTINF:5.0,\nseg0.vtt\n#EXT-X-ENDLIST\n")
		case "/seg0.vtt":
			// MPEGTS=900000 equals 10.000s (matches video tfdt=10s), so cue at LOCAL 00:00:02.000 rebases to 00:00:02.000.
			fmt.Fprint(w, "WEBVTT\nX-TIMESTAMP-MAP=LOCAL:00:00:00.000,MPEGTS:900000\n\n00:00:02.000 --> 00:00:04.500\nRebased VTT cue\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	master := &hls.MasterPlaylist{
		Media: []hls.MediaRendition{{
			Type:     "SUBTITLES",
			GroupID:  "subs",
			Language: "en",
			Name:     "English",
			URI:      srv.URL + "/subs.m3u8",
		}},
	}
	variant := hls.VideoVariant{ClosedCaptions: "NONE", Subtitles: "subs"}
	d := newTestDownloader(&Downloader{cfg: config.Default(), http: srv.Client()})

	tr := &trackingReadSeeker{rs: bytes.NewReader(videoBytes)}
	tracks := d.extractMVSubtitlesFromReader(t.Context(), master, variant, tr)
	if len(tracks) != 1 || tracks[0].Kind != subtitles.KindWebVTT || len(tracks[0].Cues) != 1 {
		t.Fatalf("tracks = %+v, want 1 WebVTT track with 1 cue", tracks)
	}
	cue := tracks[0].Cues[0]
	if cue.Text != "Rebased VTT cue" || cue.Start != 2*time.Second || cue.End != 4500*time.Millisecond {
		t.Fatalf("cue = %+v, want 2s..4.5s 'Rebased VTT cue'", cue)
	}
	if tr.bytesRead >= 32<<10 {
		t.Fatalf("WebVTT + CLOSED-CAPTIONS=NONE read %d bytes, want < 32 KiB (mdat was scanned)", tr.bytesRead)
	}
}

func TestExtractMVSubtitlesSEIFallbackWhenDeclaredOrOmitted(t *testing.T) {
	t.Parallel()

	seiShow := makeTestAVCSEISample(1024,
		[2]byte{0x14, 0x20}, // RCL
		[2]byte{0x14, 0x2E}, // ENM
		[2]byte{0x14, 0x70}, // PAC row 15
		[2]byte{'H', 'i'},
		[2]byte{0x14, 0x2F}, // EOC
	)
	seiClear := makeTestAVCSEISample(1024, [2]byte{0x14, 0x2C}) // EDM
	videoBytes := buildTestVideoFMP4(t, 0, [][]byte{
		makeTestAVCSEISample(1024),
		seiShow,
		makeTestAVCSEISample(1024),
		seiClear,
	})

	master := &hls.MasterPlaylist{
		Media: []hls.MediaRendition{{
			Type:       "CLOSED-CAPTIONS",
			GroupID:    "cc",
			Language:   "en",
			Name:       "English CC",
			InstreamID: "CC1",
		}},
	}
	d := newTestDownloader(&Downloader{cfg: config.Default()})

	for _, tc := range []struct {
		name      string
		ccAttr    string
		wantName  string
		wantFound bool
	}{
		{name: "declared_cc_group", ccAttr: "cc", wantName: "English CC", wantFound: true},
		{name: "omitted_closed_captions", ccAttr: "", wantName: "English CC", wantFound: true},
		{name: "explicit_none_skips_sei", ccAttr: "NONE", wantFound: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tracks := d.extractMVSubtitlesFromReader(
				t.Context(),
				master,
				hls.VideoVariant{ClosedCaptions: tc.ccAttr},
				bytes.NewReader(videoBytes),
			)
			if !tc.wantFound {
				if len(tracks) != 0 {
					t.Fatalf("tracks = %+v, want empty when CLOSED-CAPTIONS=NONE", tracks)
				}
				return
			}
			if len(tracks) != 1 || tracks[0].Kind != subtitles.KindCC || len(tracks[0].Cues) != 1 {
				t.Fatalf("tracks = %+v, want 1 KindCC track with 1 cue", tracks)
			}
			if tracks[0].Cues[0].Text != "Hi" || tracks[0].Name != tc.wantName || tracks[0].Language != "en" {
				t.Fatalf("got track = %+v", tracks[0])
			}
		})
	}
}

func TestMP4HasDedicatedSubtitleTrackSkipsMdatBeforeMoov(t *testing.T) {
	t.Parallel()

	// Build a non-faststart progressive MP4 layout: ftyp -> 2 MiB mdat -> moov.
	ftyp := mp4ff.NewFtyp("mp42", 0, []string{"mp42", "isom"})
	var ftypBuf bytes.Buffer
	if err := ftyp.Encode(&ftypBuf); err != nil {
		t.Fatal(err)
	}
	const mdatPayload = 2 << 20
	mdatHdr := make([]byte, 8)
	binary.BigEndian.PutUint32(mdatHdr[0:4], uint32(8+mdatPayload))
	copy(mdatHdr[4:8], "mdat")

	init := mp4ff.CreateEmptyInit()
	init.AddEmptyTrack(1000, "vide", "eng")
	var moovBuf bytes.Buffer
	if err := init.Moov.Encode(&moovBuf); err != nil {
		t.Fatal(err)
	}

	raw := make([]byte, 0, ftypBuf.Len()+8+mdatPayload+moovBuf.Len())
	raw = append(raw, ftypBuf.Bytes()...)
	raw = append(raw, mdatHdr...)
	raw = append(raw, make([]byte, mdatPayload)...)
	raw = append(raw, moovBuf.Bytes()...)

	tr := &trackingReadSeeker{rs: bytes.NewReader(raw)}
	hasTrack, ok := mp4HasDedicatedSubtitleTrack(tr)
	if !ok || hasTrack {
		t.Fatalf("mp4HasDedicatedSubtitleTrack = (%v, %v), want (false, true)", hasTrack, ok)
	}
	if tr.bytesRead >= 16<<10 {
		t.Fatalf("non-faststart moov probe read %d bytes, want < 16 KiB (mdat was not skipped via Seek)", tr.bytesRead)
	}

	// Malformed/truncated input returns ok=false so caller falls back safely.
	if has, ok := mp4HasDedicatedSubtitleTrack(bytes.NewReader([]byte("not an mp4"))); ok || has {
		t.Fatalf("malformed mp4HasDedicatedSubtitleTrack = (%v, %v), want (false, false)", has, ok)
	}
}

func TestVariantDeclaresNoClosedCaptionsDistinguishesGroupIDAndCase(t *testing.T) {
	t.Parallel()
	master := &hls.MasterPlaylist{
		Media: []hls.MediaRendition{
			{Type: "CLOSED-CAPTIONS", GroupID: "NONE", Name: "English"},
		},
	}
	// Exact uppercase NONE with no matching CLOSED-CAPTIONS group -> declares no captions.
	if !variantDeclaresNoClosedCaptions(&hls.MasterPlaylist{}, hls.VideoVariant{ClosedCaptions: "NONE"}) {
		t.Fatal("expected CLOSED-CAPTIONS=NONE without matching group to return true")
	}
	// Lowercase "none" is a quoted group ID, never the RFC 8216 NONE enum.
	if variantDeclaresNoClosedCaptions(&hls.MasterPlaylist{}, hls.VideoVariant{ClosedCaptions: "none"}) {
		t.Fatal("lowercase closed-captions group \"none\" must not be treated as NONE enum")
	}
	// Quoted group ID "NONE" matching an #EXT-X-MEDIA TYPE=CLOSED-CAPTIONS group must not skip scan.
	if variantDeclaresNoClosedCaptions(master, hls.VideoVariant{ClosedCaptions: "NONE"}) {
		t.Fatal("variant referencing declared CLOSED-CAPTIONS group \"NONE\" must not skip scan")
	}
}
