package media

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/drm"
	"amdl/internal/mvstream"
	"amdl/internal/wrapper"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/widevine"
)

func TestRemoteDecryptionBackendClassicAndMVAcceptance(t *testing.T) {
	t.Parallel()

	audioKey := bytes.Repeat([]byte{0x12}, 16)
	audioIV := bytes.Repeat([]byte{0x34}, 16)
	mvFPKey := bytes.Repeat([]byte{0x56}, 16)
	mvFPIV := bytes.Repeat([]byte{0x78}, 16)
	wvContentKey := bytes.Repeat([]byte{0x9a}, 16)
	wvKID := bytes.Repeat([]byte{0xbc}, 16)

	wvdRaw, wvPriv := testBuildWVD(t, widevine.SecurityLevelL3, 22584, "Remote", "L3")

	// Build a Widevine PSSH box matching wvKID for the HLS media playlist.
	psshPayload := testPBFieldBytes(2, wvKID)
	psshBox := make([]byte, 32+len(psshPayload))
	psshBox[3] = byte(len(psshBox))
	copy(psshBox[4:8], "pssh")
	copy(psshBox[12:28], []byte{0xed, 0xef, 0x8b, 0xa9, 0x79, 0xd6, 0x4a, 0xce, 0xa3, 0xc8, 0x27, 0xdc, 0xd5, 0x1d, 0x21, 0xed})
	psshBox[31] = byte(len(psshPayload))
	copy(psshBox[32:], psshPayload)
	wvPSSH := base64.StdEncoding.EncodeToString(psshBox)

	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-aac\",NAME=\"AAC\",DEFAULT=YES,AUTOSELECT=YES,CHANNELS=\"2\",URI=\"/audio.m3u8\"\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=6000000,RESOLUTION=1920x1080,CODECS=\"hvc1.2.4.L120.B0,mp4a.40.2\",AUDIO=\"audio-aac\"\n" +
				"/video-1080p.m3u8\n"))
		case "/video-1080p.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/mv-video-1\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"data:text/plain;base64," + wvPSSH + "\",KEYFORMAT=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed\"\n" +
				"#EXT-X-MAP:URI=\"/v-init.mp4\"\n#EXTINF:4.0,\n/v-seg0.m4s\n#EXT-X-ENDLIST\n"))
		case "/audio.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/mv-audio-1\",KEYFORMAT=\"com.apple.streamingkeydelivery\"\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"data:text/plain;base64," + wvPSSH + "\",KEYFORMAT=\"urn:uuid:edef8ba9-79d6-4ace-a3c8-27dcd51d21ed\"\n" +
				"#EXT-X-MAP:URI=\"/a-init.mp4\"\n#EXTINF:4.0,\n/a-seg0.m4s\n#EXT-X-ENDLIST\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdnSrv.Close()

	var (
		mu            sync.Mutex
		caps          map[string]any
		hitLicense    atomic.Int32
		hitMVFairPlay atomic.Int32
		hitClassic    atomic.Int32
	)
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		c := caps
		mu.Unlock()
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"ready": true, "regions": []string{"jp"}, "capabilities": c},
			})
		case "/webplayback":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId":    r.URL.Query().Get("adamId"),
					"m3u8":      cdnSrv.URL + "/master.m3u8",
					"keyServer": "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/acquireWebPlaybackLicense",
					"keyCert":   "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/fpsCert",
				},
			})
		case "/key":
			if r.URL.Query().Get("kind") == "mv" {
				hitMVFairPlay.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0, "msg": "SUCCESS",
					"data": map[string]any{
						"arch": "aes128cbc",
						"key":  base64.RawStdEncoding.EncodeToString(mvFPKey),
						"iv":   base64.RawStdEncoding.EncodeToString(mvFPIV),
					},
				})
				return
			}
			http.NotFound(w, r)
		case "/license":
			hitLicense.Add(1)
			var body struct {
				Challenge string `json:"challenge"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			chBytes, err := base64.StdEncoding.DecodeString(body.Challenge)
			if err != nil {
				http.Error(w, "bad challenge", http.StatusBadRequest)
				return
			}
			lic := testSignWidevineLicense(t, &wvPriv.PublicKey, chBytes, wvKID, wvContentKey)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"license": base64.StdEncoding.EncodeToString(lic)},
			})
		case "/classic":
			hitClassic.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{
					"adamId": r.URL.Query().Get("adamId"),
					"title":  "Remote Classic Item",
					"assets": []map[string]any{
						{
							"flavor":        "HQ",
							"fileExtension": "m4p",
							"kind":          "song",
							"fileSize":      456789,
							"url":           cdnSrv.URL + "/hq.m4p",
							"metadata":      map[string]any{"bitRate": 256, "sampleRate": 44100},
							"keys": map[string]any{
								"audio": map[string]any{
									"trackId": 1,
									"key":     hex.EncodeToString(audioKey),
									"iv":      hex.EncodeToString(audioIV),
								},
							},
						},
						{
							"flavor":        "1080p",
							"isVideo":       true,
							"fileExtension": "m4v",
							"kind":          "music-video",
							"fileSize":      12345678,
							"url":           cdnSrv.URL + "/mv-1080p.m4v",
							"metadata":      map[string]any{"bitRate": 8000},
							"keys": map[string]any{
								"video": map[string]any{
									"trackId": 1,
									"key":     hex.EncodeToString(audioKey),
									"iv":      hex.EncodeToString(audioIV),
								},
								"audio": map[string]any{
									"trackId": 2,
									"key":     hex.EncodeToString(audioKey),
									"iv":      hex.EncodeToString(audioIV),
								},
							},
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()

	wc, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{
		KeyCacheDir: t.TempDir(),
		HTTPClient:  cdnSrv.Client(),
		Wrapper:     config.WrapperConfig{Enabled: true, Address: remoteSrv.URL},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer wc.Close()

	drmStore, err := drm.NewStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer drmStore.Close()
	if _, err := drmStore.Import(t.Context(), "test.wvd", wvdRaw, false); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	d := newTestDownloader(&Downloader{
		cfg:      cfg,
		wrapper:  wc,
		drmLive:  wc,
		drmStore: drmStore,
	})

	// 1. Remote classic=true (with TrackKeys and zero Sinfs): aac-classic quality + stream selection
	// AND Classic MV quality probe all succeed without local Sinfs.
	mu.Lock()
	caps = map[string]any{"key": true, "classic": true}
	mu.Unlock()
	if _, err := wc.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	song := applemusic.Song{ID: "1436643507", Name: "Classic Track"}
	info, err := d.selectEnhancedStream(t.Context(), "jp", song, "aac-classic")
	if err != nil || info.Classic == nil || !bytes.Equal(info.Classic.audioKey.Key, audioKey) || !bytes.Equal(info.Classic.audioKey.IV, audioIV) {
		t.Fatalf("remote selectEnhancedStream(aac-classic) = (%+v, %v)", info, err)
	}
	mvOpts, err := d.queryMusicVideoOptions(t.Context(), "jp", &applemusic.Song{ID: "15000001", Name: "Remote MV"})
	if err != nil {
		t.Fatalf("queryMusicVideoOptions(classic-only remote): %v", err)
	}
	found1080 := false
	for _, opt := range mvOpts {
		if opt.ID == "1080p" && opt.Available {
			found1080 = true
		}
	}
	if !found1080 {
		t.Fatalf("Classic-only remote with pre-derived TrackKeys did not report 1080p MV available: %+v", mvOpts)
	}

	// 2. Remote with webPlayback + mvFairPlayKey + classic and license=false (Hiro Manager without license):
	// ResolveHLSVideo uses built-in FairPlay 1080p and NEVER calls POST /license even though drmStore has an enabled WVD.
	mu.Lock()
	caps = map[string]any{
		"key": true, "keyFormats": []string{"aes128cbc"},
		"webPlayback": true, "license": false, "mvFairPlayKey": true, "classic": true,
	}
	mu.Unlock()
	if _, err := wc.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	hlsCtx := mvstream.WithHTTPClient(amcore.WithRegion(t.Context(), "jp"), cdnSrv.Client())
	resFP, err := d.ResolveHLSVideo(hlsCtx, mvstream.Request{VideoID: "15000001", Quality: "1080p"}, cfg.Download)
	if err != nil || resFP.Protocol != "hls" || resFP.Quality != "1080p" {
		t.Fatalf("ResolveHLSVideo(license=false, mvFairPlayKey=true) = (%+v, %v)", resFP, err)
	}
	if hitLicense.Load() != 0 || hitMVFairPlay.Load() == 0 {
		t.Fatalf("expected FairPlay MV key without /license calls: fp=%d lic=%d", hitMVFairPlay.Load(), hitLicense.Load())
	}

	// 3. Remote with webPlayback + license(["wv"]) and mvFairPlayKey=false:
	// ResolveHLSVideo skips FairPlay (zero /key?kind=mv calls) and resolves via Widevine POST /license.
	mu.Lock()
	caps = map[string]any{
		"key": true, "webPlayback": true, "license": true, "licenseDrmTypes": []string{"wv"}, "mvFairPlayKey": false,
	}
	mu.Unlock()
	if _, err := wc.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	beforeFP := hitMVFairPlay.Load()
	resWV, err := d.ResolveHLSVideo(hlsCtx, mvstream.Request{VideoID: "15000001", Quality: "1080p", Refresh: true}, cfg.Download)
	if err != nil || resWV.Protocol != "hls" || resWV.Quality != "1080p" {
		t.Fatalf("ResolveHLSVideo(wv-only remote) = (%+v, %v)", resWV, err)
	}
	if hitMVFairPlay.Load() != beforeFP || hitLicense.Load() == 0 {
		t.Fatalf("expected WV license without extra FairPlay MV key calls: fpDelta=%d lic=%d", hitMVFairPlay.Load()-beforeFP, hitLicense.Load())
	}
}
