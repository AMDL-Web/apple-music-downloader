package media

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"github.com/AMDL-Web/amcore-go/widevine"
	"github.com/Eyevinn/mp4ff/mp4"
)

func TestExtractAACLCMedia(t *testing.T) {
	kid := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-KEY:METHOD=SAMPLE-AES-CTR,URI=\"data:;base64," + kid + "\"\n#EXT-X-MAP:URI=\"audio.m4a\"\n"))
	}))
	defer server.Close()

	got, err := extractAACLCMedia(context.Background(), server.Client(), server.URL+"/track.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	if got.MediaURI != server.URL+"/audio.m4a" || got.KID != kid || got.KeyURI == "" {
		t.Fatalf("unexpected AAC-LC media: %+v", got)
	}
}

func TestMakeWidevinePSSH(t *testing.T) {
	kid := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	if _, err := makeWidevinePSSH(kid); err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedWidevineDeviceLoads(t *testing.T) {
	kid := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	if _, _, err := newWidevineSession(kid); err != nil {
		t.Fatal(err)
	}
}

func TestWidevineDecryptStreamsRealCENCToFlatFile(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	tmp := t.TempDir()
	plainPath := filepath.Join(tmp, "plain-fragmented.m4a")
	gen := exec.Command("ffmpeg", "-y", "-v", "error",
		"-f", "lavfi", "-i", "sine=frequency=523:duration=2",
		"-c:a", "aac", "-f", "mp4",
		"-movflags", "frag_keyframe+empty_moov+default_base_moof",
		"-frag_duration", "500000", plainPath)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("generate fragmented AAC: %v: %s", err, out)
	}
	plain, err := os.ReadFile(plainPath)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("0123456789abcdef")
	iv := []byte("12345678")
	kid := mp4.UUID([]byte("fedcba9876543210"))
	fixture := buildEncryptedFixture(t, plain, key, iv, kid)
	keys := []widevine.Key{{
		Type: widevine.KeyTypeContent,
		KID:  kid,
		Key:  key,
	}}

	// The direct pipe helper must not consult Download.TempDir. Point it at a
	// regular file so the old flattenToFile path (MkdirTemp + fix-*/in.m4a)
	// would fail deterministically instead of creating and quickly removing an
	// intermediate that an after-the-fact directory scan could miss.
	blockedFixDir := filepath.Join(tmp, "must-not-create-fix-input")
	if err := os.WriteFile(blockedFixDir, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{}
	cfg.Download.TempDir = blockedFixDir
	cfg.Tools.FFmpeg = "ffmpeg"
	p := newMP4Processor(cfg)
	flatPath := filepath.Join(tmp, "aaclc-flat.m4a")
	callbackCalled := false
	if _, err := p.decryptWidevineToFlatFile(context.Background(), bytes.NewReader(fixture.raw), keys, flatPath, true, func() {
		callbackCalled = true
	}); err != nil {
		t.Fatalf("stream Widevine decrypt to flat file: %v", err)
	}
	if !callbackCalled {
		t.Fatal("post-input remux callback was not called")
	}
	flat, err := os.ReadFile(flatPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(flat) < 12 || string(flat[8:12]) != "M4A " {
		t.Fatalf("flat output has invalid M4A brand: %q", flat[:min(len(flat), 12)])
	}
	if err := p.checkIntegrityFile(context.Background(), flatPath); err != nil {
		t.Fatalf("streamed AAC-LC output failed integrity check: %v", err)
	}

	// Decryption must be lossless: every AAC access unit and its duration
	// survives the decrypt+flatten unchanged. Compare the coded samples, not
	// decoded PCM: the flat file carries an edit list that newer ffmpeg (9.x)
	// honours by trimming the padding of the last frame, while the fragmented
	// source has none, so decoded PCM lengths differ by ffmpeg version even
	// though the audio is identical. The last frame's duration is left out
	// too: ffmpeg 6 writes the padding-trimmed duration (136) into the
	// fragmented source and ffmpeg 9 the full frame (1024), while the flat
	// file always carries the full frame and trims through its edit list.
	got, want := readAudioSamples(t, flatPath), readAudioSamples(t, plainPath)
	if len(want) == 0 || len(got) != len(want) {
		t.Fatalf("streamed AAC-LC output has %d samples, want %d", len(got), len(want))
	}
	for i := range want {
		durDiffers := got[i].dur != want[i].dur && i < len(want)-1
		if durDiffers || !bytes.Equal(got[i].data, want[i].data) {
			t.Fatalf("sample %d differs: got %d bytes/dur %d, want %d bytes/dur %d",
				i, len(got[i].data), got[i].dur, len(want[i].data), want[i].dur)
		}
	}
	if fixDirs, err := filepath.Glob(filepath.Join(tmp, "fix-*")); err != nil {
		t.Fatal(err)
	} else if len(fixDirs) != 0 {
		t.Fatalf("AAC-LC streaming path created fix input intermediates: %v", fixDirs)
	}
}

func TestWidevineDecryptMixedClearAndEncryptedFragments(t *testing.T) {
	key := []byte("0123456789abcdef")
	kid := mp4.UUID([]byte("fedcba9876543210"))

	init := mp4.CreateEmptyInit()
	trak := init.AddEmptyTrack(44100, "audio", "und")
	entry := mp4.NewAudioSampleEntryBox("enca")
	sinf := &mp4.SinfBox{}
	sinf.AddChild(&mp4.FrmaBox{DataFormat: "mp4a"})
	sinf.AddChild(&mp4.SchmBox{SchemeType: "cenc", SchemeVersion: 0x00010000})
	schi := &mp4.SchiBox{}
	schi.AddChild(&mp4.TencBox{
		Version:                1,
		DefaultIsProtected:     1,
		DefaultPerSampleIVSize: 8,
		DefaultKID:             kid,
	})
	sinf.AddChild(schi)
	entry.AddChild(sinf)
	trak.Mdia.Minf.Stbl.Stsd.AddChild(entry)

	var in bytes.Buffer
	if err := init.Encode(&in); err != nil {
		t.Fatal(err)
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}

	const sampleDur = 1024
	var want [][]byte
	var dt uint64

	// Fragment 1: clear (no senc box).
	clearFrag, err := mp4.CreateFragment(1, trak.Tkhd.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		plain := []byte{0x20, byte(i), 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
		want = append(want, plain)
		clearFrag.AddFullSample(mp4.FullSample{
			Sample:     mp4.NewSample(mp4.SyncSampleFlags, sampleDur, uint32(len(plain)), 0),
			DecodeTime: dt,
			Data:       bytes.Clone(plain),
		})
		dt += sampleDur
	}
	if err := clearFrag.Encode(&in); err != nil {
		t.Fatal(err)
	}

	// Fragment 2: CENC-encrypted with 8-byte per-sample IVs.
	encFrag, err := mp4.CreateFragment(2, trak.Tkhd.TrackID)
	if err != nil {
		t.Fatal(err)
	}
	senc := mp4.CreateSencBox()
	senc.SetPerSampleIVSize(8)
	for i := range 4 {
		plain := []byte{0x20, byte(0x10 + i), 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14}
		want = append(want, plain)
		iv8 := []byte{0, 0, 0, 0, 0, 0, 0, byte(i + 1)}
		var iv16 [aes.BlockSize]byte
		copy(iv16[:], iv8)
		ct := bytes.Clone(plain)
		cipher.NewCTR(block, iv16[:]).XORKeyStream(ct, ct)
		encFrag.AddFullSample(mp4.FullSample{
			Sample:     mp4.NewSample(mp4.SyncSampleFlags, sampleDur, uint32(len(ct)), 0),
			DecodeTime: dt,
			Data:       ct,
		})
		if err := senc.AddSample(mp4.SencSample{IV: iv8}); err != nil {
			t.Fatal(err)
		}
		dt += sampleDur
	}
	encFrag.Moof.Traf.AddChild(senc)
	if err := encFrag.Encode(&in); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	keys := []widevine.Key{{Type: widevine.KeyTypeContent, KID: kid, Key: key}}
	if err := decryptWidevineMP4ToWriter(context.Background(), bytes.NewReader(in.Bytes()), keys, &out); err != nil {
		t.Fatalf("decryptWidevineMP4ToWriter on mixed clear+encrypted stream: %v", err)
	}
	decoded, err := mp4.DecodeFile(bytes.NewReader(out.Bytes()))
	if err != nil {
		t.Fatalf("DecodeFile: %v", err)
	}
	idx := 0
	for _, seg := range decoded.Segments {
		for _, frag := range seg.Fragments {
			samples, err := frag.GetFullSamples(decoded.Init.Moov.Mvex.Trex)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range samples {
				if idx >= len(want) || !bytes.Equal(s.Data, want[idx]) {
					t.Fatalf("sample %d mismatch: got %x, want %x", idx, s.Data, want[idx])
				}
				idx++
			}
		}
	}
	if idx != len(want) {
		t.Fatalf("got %d samples, want %d", idx, len(want))
	}
}

// TestFetchAACLCMediaCodecSelectedCarriesRESTItemSnapshot guards against the
// real (non-simulate) AAC-LC codec_selected event regressing back to the
// bare codec/attempt payload used before MarshalEventPayload was introduced;
// selectEnhancedMedia's tests cover the REST-snapshot fields of the enhanced
// codecs, this covers the real AAC-LC path.
func TestFetchAACLCMediaCodecSelectedCarriesRESTItemSnapshot(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/track.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES-CTR,URI=\"data:;base64,MDEyMzQ1Njc4OWFiY2RlZg==\"\n" +
				"#EXT-X-MAP:URI=\"audio.m4a\"\n"))
		case "/audio.m4a":
			_, _ = w.Write([]byte("encrypted aac-lc bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	downloader := newTestDownloader(&Downloader{
		cfg:     cfg,
		http:    server.Client(),
		wrapper: fakeDownloaderWrapper{webPlayback: server.URL + "/track.m3u8"},
	})
	createdAt := time.Now().UTC().Add(-time.Minute)
	item := &domain.JobItem{
		ID: "item-1", ArtworkURL: "https://example.com/track/{w}x{h}bb.jpg",
		CreatedAt: createdAt, UpdatedAt: createdAt, Attempt: 2, MaxAttempts: 5,
	}
	reporter := &recordingReporter{}

	if download, err := downloader.fetchAACLCMedia(
		context.Background(),
		domain.Job{ID: "job-1"},
		item,
		applemusic.Song{ID: "song-1"},
		reporter,
		func(domain.ItemStatus, string, func(*domain.ItemProgress)) {},
		nil,
	); err != nil {
		t.Fatal(err)
	} else {
		defer download.release()
	}

	var found bool
	for _, ev := range reporter.events {
		if ev.Type != "codec_selected" || ev.Phase != "aac-lc" {
			continue
		}
		found = true
		var snapshot domain.JobItem
		if err := json.Unmarshal(ev.Payload, &snapshot); err != nil {
			t.Fatalf("decode codec_selected payload: %v", err)
		}
		if snapshot.ID != item.ID || snapshot.ArtworkURL != item.ArtworkURL || !snapshot.CreatedAt.Equal(createdAt) {
			t.Fatalf("codec_selected snapshot = %+v, want REST item identity/artwork/timestamps", snapshot)
		}
		var raw map[string]any
		if err := json.Unmarshal(ev.Payload, &raw); err != nil {
			t.Fatalf("decode codec_selected payload as map: %v", err)
		}
		if raw["codec_id"] != "aac-lc" || raw["attempt"] != float64(2) || raw["max_attempts"] != float64(5) {
			t.Fatalf("codec_selected payload = %+v, want codec_id/attempt/max_attempts merged in", raw)
		}
		if raw["bitrate"] != float64(aacLCBandwidth) || snapshot.Bitrate != aacLCBandwidth {
			t.Fatalf("codec_selected bitrate = %v (snapshot %d), want %d", raw["bitrate"], snapshot.Bitrate, aacLCBandwidth)
		}
	}
	if !found {
		t.Fatal("missing codec_selected event for real AAC-LC download path")
	}
}
