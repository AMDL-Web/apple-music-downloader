package media

import (
	"bytes"
	"context"
	"crypto/md5"
	"math"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/drm"

	"github.com/SyngUp/amcore-hiro-go/hls"
	flacpcm "github.com/tphakala/go-flac/pcm"
)

func buildTinyValidFLACSeed() []byte {
	enc, err := flacpcm.NewFrameEncoder(flacpcm.Config{
		SampleRate: 44100, BitDepth: 16, Channels: 2, CompressionLevel: 0, SkipMD5: true,
	})
	if err != nil {
		panic(err)
	}
	pcm := make([]byte, 4096*4)
	for i := 0; i < len(pcm); i += 4 {
		pcm[i] = byte(i & 0x7F)
		pcm[i+2] = byte((i >> 2) & 0x7F)
	}
	sum := md5.Sum(pcm)
	var frameBytes []byte
	if err := enc.EncodeInterleaved(pcm, func(frame []byte, _ int) error {
		frameBytes = append(frameBytes, frame...)
		return nil
	}); err != nil {
		panic(err)
	}
	var out bytes.Buffer
	out.WriteString("fLaC")
	_ = writeFLACBlockHeader(&out, flacBlockStreamInfo, true, 34)
	si := encodeFLACStreamInfo(44100, 2, 16, 4096, 4096, 4096, len(frameBytes), len(frameBytes), sum[:])
	out.Write(si[:])
	out.Write(frameBytes)
	return out.Bytes()
}

func FuzzReplayGainParseAndMeter(f *testing.F) {
	f.Add("+3.25 dB", "0.987654", 44100, 2, 16, make([]byte, 4096))
	f.Add("-0.00 dB", "1.000000", 48000, 2, 24, []byte{0x00, 0x00, 0x80, 0xFF, 0xFF, 0x7F})
	f.Add("NaN dB", "-0.5", 96000, 1, 16, []byte{0x00, 0x80, 0xFF, 0x7F})
	f.Add("+Inf dB", "Inf", 192000, 1, 24, []byte{0x01, 0x02, 0x03})
	f.Add("-12.34DB", "0", 8000, 2, 16, buildTinyValidFLACSeed())

	f.Fuzz(func(t *testing.T, gainStr, peakStr string, sr, ch, bd int, pcm []byte) {
		if g, ok := parseReplayGainDB(gainStr); ok {
			if math.IsNaN(g) || math.IsInf(g, 0) {
				t.Fatalf("parseReplayGainDB(%q) returned non-finite %v", gainStr, g)
			}
			if math.Abs(g) < 1e6 {
				formatted := formatReplayGainDB(g)
				if formatted == "-0.00 dB" {
					t.Fatalf("formatReplayGainDB(%v) produced -0.00 dB", g)
				}
				g2, ok2 := parseReplayGainDB(formatted)
				if !ok2 || math.Abs(g2-g) > 0.011 {
					t.Fatalf("ReplayGain DB roundtrip drift: %v -> %q -> (%v, %v)", g, formatted, g2, ok2)
				}
			}
		}

		if p, ok := parseReplayGainPeak(peakStr); ok {
			if math.IsNaN(p) || math.IsInf(p, 0) || p < 0 {
				t.Fatalf("parseReplayGainPeak(%q) returned invalid %v", peakStr, p)
			}
			if p > 0 && p < 1e6 {
				formatted := formatReplayGainPeak(p)
				if formatted == "" {
					t.Fatalf("formatReplayGainPeak(%v) returned empty", p)
				}
				p2, ok2 := parseReplayGainPeak(formatted)
				if !ok2 || math.Abs(p2-p) > 1e-5 {
					t.Fatalf("ReplayGain Peak roundtrip drift: %v -> %q -> (%v, %v)", p, formatted, p2, ok2)
				}
			}
		}

		// Map fuzz ints onto supported meter parameter space as well as out-of-range values.
		if len(pcm) > 32<<10 {
			pcm = pcm[:32<<10]
		}
		validRates := []int{8000, 44100, 48000, 96000, 192000}
		meterRate := validRates[absInt(sr)%len(validRates)]
		meterCh := 1 + absInt(ch)%2
		meterBD := 16
		if bd&1 != 0 {
			meterBD = 24
		}
		m, err := newLoudnessMeter(meterRate, meterCh, meterBD)
		if err != nil {
			t.Fatalf("newLoudnessMeter(%d,%d,%d): %v", meterRate, meterCh, meterBD, err)
		}
		m.WriteInterleavedLE(pcm)
		if res, ok := m.Result(); ok {
			if math.IsNaN(res.LUFS) || math.IsInf(res.LUFS, 0) {
				t.Fatalf("loudnessMeter produced non-finite LUFS %v", res.LUFS)
			}
			if math.IsNaN(res.Peak) || math.IsInf(res.Peak, 0) || res.Peak < 0 {
				t.Fatalf("loudnessMeter produced invalid Peak %v", res.Peak)
			}
			if ag, ap, aok := computeAlbumReplayGain([]trackLoudness{res}); aok {
				if math.IsNaN(ag) || math.IsInf(ag, 0) || math.IsNaN(ap) || math.IsInf(ap, 0) {
					t.Fatalf("computeAlbumReplayGain returned non-finite (%v, %v)", ag, ap)
				}
			}
		}

		// Also probe arbitrary bytes through the pure-Go FLAC loudness decoder;
		// must never panic or hang on malformed streams.
		_, _, _ = analyzeFLACReaderLoudness(context.Background(), bytes.NewReader(pcm))
	})
}

func absInt(x int) int {
	if x < 0 {
		if x == math.MinInt {
			return 0
		}
		return -x
	}
	return x
}

func FuzzHLSMVPlaylistAndOptions(f *testing.F) {
	sampleMaster := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-aac-256",NAME="Stereo",CHANNELS="2",URI="audio_aac.m3u8"
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-atmos",NAME="Atmos",CHANNELS="16/JOC",URI="audio_ec3.m3u8"
#EXT-X-MEDIA:TYPE=SUBTITLES,GROUP-ID="subs",LANGUAGE="en",NAME="English",URI="subs_en.m3u8"
#EXT-X-MEDIA:TYPE=CLOSED-CAPTIONS,GROUP-ID="cc",LANGUAGE="en",NAME="English CC",INSTREAM-ID="CC1"
#EXT-X-STREAM-INF:BANDWIDTH=18000000,RESOLUTION=3840x2160,FRAME-RATE=23.976,CODECS="hvc1.2.4.L150.B0,ec-3",VIDEO-RANGE=PQ,AUDIO="audio-atmos",SUBTITLES="subs",CLOSED-CAPTIONS="cc"
video_4k.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=6000000,RESOLUTION=1920x1080,FRAME-RATE=24.000,CODECS="avc1.640028,mp4a.40.2",VIDEO-RANGE=SDR,AUDIO="audio-aac-256"
video_1080.m3u8
`
	sampleMedia := `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:6
#EXT-X-MAP:URI="init.mp4",BYTERANGE="1024@0"
#EXTINF:6.000,
#EXT-X-BYTERANGE:65536@1024
seg.mp4
#EXT-X-ENDLIST
`
	f.Add(sampleMaster, sampleMedia, true, false)
	f.Add("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1,CODECS=\"dvh1.05.06\"\nv.m3u8\n", "#EXTM3U\n", false, true)

	caps := drm.Capabilities{
		HasEnabled:     true,
		HasPlayReady:   true,
		HasWidevine:    true,
		Can4K:          true,
		CanPlayReady4K: true,
		CanWidevine4K:  true,
	}
	cfg := config.Default().Download

	f.Fuzz(func(t *testing.T, masterBody, mediaBody string, avcOnly, aacOnly bool) {
		if len(masterBody) > 64<<10 || len(mediaBody) > 64<<10 {
			return
		}
		if master, err := hls.ParseMasterPlaylist(masterBody, "https://example.com/master.m3u8"); err == nil && master != nil {
			streams := rawHLSStreamOptions(master, caps, true, avcOnly, aacOnly, config.MusicVideoAudioAtmos)
			seenID := make(map[string]bool, len(streams))
			for _, s := range streams {
				if seenID[s.ID] {
					t.Fatalf("duplicate stream option ID %q", s.ID)
				}
				seenID[s.ID] = true
			}
			audios := rawHLSAudioOptions(master, aacOnly)
			for _, a := range audios {
				if aacOnly && (strings.Contains(strings.ToLower(a.Label), "atmos") || strings.Contains(strings.ToLower(a.Label), "5.1")) {
					t.Fatalf("rawHLSAudioOptions(aacOnly=true) emitted non-AAC option: %+v", a)
				}
			}
			subs := rawHLSSubtitleOptions(master, "")
			seenSub := make(map[string]bool, len(subs))
			for _, sub := range subs {
				if seenSub[sub.ID] {
					t.Fatalf("duplicate subtitle option ID %q", sub.ID)
				}
				seenSub[sub.ID] = true
			}
			_, _ = hlsMVAudioSummary(master)
			_, _ = selectMVVideoVariantsWithFairPlay(master.Variants, cfg, caps, true)
			for _, v := range master.Variants {
				tier := hlsVideoTierLabel(v.EffectiveHeight())
				switch tier {
				case "2160p", "1080p", "720p", "480p", "sd":
				default:
					t.Fatalf("unexpected tier label %q", tier)
				}
				_, _ = mvCodecs(master, v, v.Audio)
				for _, a := range master.AudioRenditions("") {
					_ = hlsMusicVideoQualityLabel(v, a)
				}
			}
		}
		if variants, err := hls.ParseVideoMaster(masterBody, "https://example.com/motion.m3u8"); err == nil {
			for _, q := range []string{"hevc", "balanced", "h264"} {
				_, _ = selectMotionVariant(variants, q)
			}
		}
		_, _ = hls.ParseVideoMedia(mediaBody, "https://example.com/media.m3u8")
	})
}

func FuzzLyricsRenderAndALACTags(f *testing.F) {
	syncedTTML := `<?xml version="1.0" encoding="UTF-8"?>
<tt xmlns="http://www.w3.org/ns/ttml" xmlns:itunes="http://music.apple.com/lyric-ttml-internal" itunes:timing="Line">
  <body><div><p begin="00:01.000" end="00:04.000">Hello world</p></div></body>
</tt>`
	plainTTML := `<?xml version="1.0" encoding="UTF-8"?>
<tt xmlns="http://www.w3.org/ns/ttml" xmlns:itunes="http://music.apple.com/lyric-ttml-internal" itunes:timing="None">
  <body><div><p>Untimed plain lyric line</p></div></body>
</tt>`
	f.Add(syncedTTML, "zh-Hans_CN", "packager;evil=1\r\n", "via;x=2\n", 12, 44100)
	f.Add(plainTTML, "en_US", "CoreAudio", "repair.amdl.dev", 0, 0)
	f.Add("<tt>broken", "zh_Hant_TW", "a=b;c=d", " ", -3, 96000)

	dlCfg := config.Default().Download
	dlCfg.EmbedLyrics = true
	dlCfg.LyricsFiles = []string{"lrc", "ttml"}

	f.Fuzz(func(t *testing.T, rawTTML, lang, packager, via string, frameIdx, sr int) {
		if len(rawTTML) > 64<<10 || len(packager) > 1024 || len(via) > 1024 {
			return
		}
		_ = normalizeLyricsLanguage(lang)
		if rendered, err := renderLyrics(rawTTML, dlCfg, lang); err == nil && rendered.valid {
			if rendered.lrc != "" && !strings.Contains(rendered.lrc, "[") {
				t.Fatalf("renderLyrics emitted untimed LRC sidecar: %q", rendered.lrc)
			}
		}

		dmg := &domain.ALACDamage{
			PatchedPackets:      1,
			DamagedEscapeFrames: 1,
			TotalFrames:         100,
			EscapeFrames:        2,
			SamplesPerFrame:     4096,
			FrameIndices:        []int{frameIdx},
			DamagedFrames:       []domain.ALACDamagedFrame{{Index: frameIdx, Verdict: "noEnd"}},
			PackagedAt:          "2026-01-01T00:00:00Z",
			Packager:            packager,
			RemoteRepaired:      true,
			RepairedVia:         via,
		}
		ts := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
		for _, tag := range []string{
			formatAlacBrokenTag(dmg, 16, sr, ts),
			formatAlacRepairedTag(dmg, sr, ts),
		} {
			if tag == "" {
				continue
			}
			if strings.ContainsAny(tag, "\r\n") {
				t.Fatalf("ALAC diagnostic tag contains newline: %q", tag)
			}
			for _, part := range strings.Split(tag, "; ") {
				k, v, ok := strings.Cut(part, "=")
				if !ok || k == "" || v == "" {
					t.Fatalf("malformed ALAC diagnostic field %q in %q", part, tag)
				}
				if strings.ContainsAny(v, ";=\r\n") {
					t.Fatalf("ALAC diagnostic field %q value %q contains delimiter", k, v)
				}
			}
		}
	})
}

func TestFormatReplayGainDBRejectsNonFiniteAndSingleTrackNaN(t *testing.T) {
	t.Parallel()

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if got := formatReplayGainDB(bad); got != "" {
			t.Fatalf("formatReplayGainDB(%v) = %q, want empty", bad, got)
		}
		if _, _, ok := computeAlbumReplayGain([]trackLoudness{{LUFS: bad, Peak: 0.5, DurationSec: 10}}); ok {
			t.Fatalf("computeAlbumReplayGain accepted single non-finite track LUFS=%v", bad)
		}
	}
}
