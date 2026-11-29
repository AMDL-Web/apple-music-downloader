package media

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
)

func TestDeviceManifestCacheExpiresAfterTTL(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newDeviceManifestCache()
	cache.now = func() time.Time { return now }
	key := deviceManifestKey{storefront: "cn", songID: "1"}

	cache.put(key, "https://cdn.invalid/a.m3u8")
	now = now.Add(deviceManifestTTL - time.Second)
	if url, ok := cache.get(key); !ok || url != "https://cdn.invalid/a.m3u8" {
		t.Fatalf("get just before the TTL = %q, %v; want the stored URL", url, ok)
	}
	now = now.Add(time.Second)
	if url, ok := cache.get(key); ok {
		t.Fatalf("get at the TTL = %q, true; want a miss", url)
	}
}

func TestDeviceManifestCacheKeysByStorefrontAndSong(t *testing.T) {
	cache := newDeviceManifestCache()
	cache.put(deviceManifestKey{storefront: "cn", songID: "1"}, "cn-1")
	cache.put(deviceManifestKey{storefront: "us", songID: "1"}, "us-1")
	if url, _ := cache.get(deviceManifestKey{storefront: "us", songID: "1"}); url != "us-1" {
		t.Fatalf("us/1 = %q, want us-1", url)
	}
	if _, ok := cache.get(deviceManifestKey{storefront: "cn", songID: "2"}); ok {
		t.Fatal("cn/2 hit, want a miss")
	}
	cache.forget(deviceManifestKey{storefront: "cn", songID: "1"})
	if _, ok := cache.get(deviceManifestKey{storefront: "cn", songID: "1"}); ok {
		t.Fatal("cn/1 hit after forget")
	}
	if _, ok := cache.get(deviceManifestKey{storefront: "us", songID: "1"}); !ok {
		t.Fatal("forgetting cn/1 dropped us/1")
	}
}

func TestDeviceManifestCacheIsBounded(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newDeviceManifestCache()
	cache.now = func() time.Time { return now }
	for i := range deviceManifestCacheCap {
		now = now.Add(time.Second)
		cache.put(deviceManifestKey{storefront: "cn", songID: strconv.Itoa(i)}, "url")
	}
	now = now.Add(time.Second)
	cache.put(deviceManifestKey{storefront: "cn", songID: "new"}, "url")

	if len(cache.entries) != deviceManifestCacheCap {
		t.Fatalf("entries = %d, want the cap %d", len(cache.entries), deviceManifestCacheCap)
	}
	if _, ok := cache.get(deviceManifestKey{storefront: "cn", songID: "0"}); ok {
		t.Fatal("the oldest entry survived a full cache")
	}
	if _, ok := cache.get(deviceManifestKey{storefront: "cn", songID: "new"}); !ok {
		t.Fatal("the newest entry is missing")
	}

	// Expired entries go first, so a full cache of stale entries loses all of them.
	now = now.Add(deviceManifestTTL)
	cache.put(deviceManifestKey{storefront: "cn", songID: "fresh"}, "url")
	if len(cache.entries) != 1 {
		t.Fatalf("entries after expiry = %d, want only the fresh one", len(cache.entries))
	}
}

func TestNilDeviceManifestCacheStoresNothing(t *testing.T) {
	var cache *deviceManifestCache
	key := deviceManifestKey{storefront: "cn", songID: "1"}
	cache.put(key, "url")
	cache.forget(key)
	if _, ok := cache.get(key); ok {
		t.Fatal("a nil cache returned a hit")
	}
}

func TestWantsDeviceManifest(t *testing.T) {
	tests := []struct {
		name    string
		hiRes   bool
		codec   string
		maxRate int
		want    bool
	}{
		{name: "hi-res ALAC above 48 kHz", hiRes: true, codec: "alac", maxRate: 192000, want: true},
		{name: "hi-res ALAC capped at 96 kHz", hiRes: true, codec: "alac", maxRate: 96000, want: true},
		{name: "hi-res ALAC capped at 48 kHz", hiRes: true, codec: "alac", maxRate: 48000},
		{name: "hi-res ALAC capped at 44.1 kHz", hiRes: true, codec: "alac", maxRate: 44100},
		{name: "hi-res ALAC without a ceiling (0)", hiRes: true, codec: "alac", maxRate: 0, want: true},
		{name: "hi-res ALAC without a ceiling (negative)", hiRes: true, codec: "alac", maxRate: -1, want: true},
		{name: "ALAC without a ceiling of a track without the trait", codec: "alac", maxRate: 0},
		{name: "ALAC of a track without the trait", codec: "alac", maxRate: 192000},
		{name: "Atmos of a hi-res track", hiRes: true, codec: "ec3", maxRate: 192000},
		{name: "AAC of a hi-res track", hiRes: true, codec: "aac", maxRate: 192000},
		{name: "binaural AAC of a hi-res track", hiRes: true, codec: "aac-binaural", maxRate: 192000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Download.ALACMaxSampleRate = tt.maxRate
			d := &Downloader{cfg: cfg}
			if got := d.wantsDeviceManifest(applemusic.Song{HiResLossless: tt.hiRes}, tt.codec); got != tt.want {
				t.Fatalf("wantsDeviceManifest = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSelectEnhancedStreamReusesTheDeviceManifest(t *testing.T) {
	webMaster, deviceMaster := hiResManifests(t)
	log := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg: config.Default(), wrapper: fakeDownloaderWrapper{status: readyWrapper, m3u8: deviceMaster, calls: log},
	})
	song := applemusic.Song{ID: "song-1", EnhancedHLS: webMaster, HiResLossless: true}

	for range 3 {
		if _, err := d.selectEnhancedStream(context.Background(), "cn", song, "alac"); err != nil {
			t.Fatal(err)
		}
	}
	if calls := len(log.with("wrapper m3u8 ")); calls != 1 {
		t.Fatalf("wrapper.M3U8 calls after three selections = %d, want 1", calls)
	}
	// A clone bound to a job's overrides shares the cache.
	clone := d.withConfig(d.cfg)
	if _, err := clone.selectEnhancedStream(context.Background(), "cn", song, "alac"); err != nil {
		t.Fatal(err)
	}
	if calls := len(log.with("wrapper m3u8 ")); calls != 1 {
		t.Fatalf("wrapper.M3U8 calls after a job-scoped clone = %d, want 1", calls)
	}
	if _, err := d.selectEnhancedStream(context.Background(), "us", song, "alac"); err != nil {
		t.Fatal(err)
	}
	if calls := len(log.with("wrapper m3u8 ")); calls != 2 {
		t.Fatalf("wrapper.M3U8 calls after another storefront = %d, want 2", calls)
	}
}

func TestSelectEnhancedStreamAsksAgainWhenACachedManifestIsGone(t *testing.T) {
	webMaster, deviceMaster := hiResManifests(t)
	log := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg: config.Default(), wrapper: fakeDownloaderWrapper{status: readyWrapper, m3u8: deviceMaster, calls: log},
	})
	key := deviceManifestKey{storefront: "cn", songID: "song-1"}
	d.deviceManifests.put(key, deviceMaster+".gone")

	info, err := d.selectEnhancedStream(context.Background(), "cn", applemusic.Song{ID: "song-1", EnhancedHLS: webMaster, HiResLossless: true}, "alac")
	if err != nil {
		t.Fatal(err)
	}
	if calls := len(log.with("wrapper m3u8 ")); calls != 1 || info.SampleRate != 88200 {
		t.Fatalf("selected %+v after %d wrapper.M3U8 calls, want the 88.2 kHz rendition from one fresh request", info, calls)
	}
	if url, _ := d.deviceManifests.get(key); url != deviceMaster {
		t.Fatalf("cached URL = %q, want the wrapper's current answer %q", url, deviceMaster)
	}
}

func TestSelectEnhancedStreamForgetsAManifestThatDoesNotLoad(t *testing.T) {
	webMaster, deviceMaster := hiResManifests(t)
	log := &callLog{}
	d := newTestDownloader(&Downloader{
		cfg: config.Default(), wrapper: fakeDownloaderWrapper{status: readyWrapper, m3u8: deviceMaster + ".gone", calls: log},
	})
	song := applemusic.Song{ID: "song-1", EnhancedHLS: webMaster, HiResLossless: true}

	if _, err := d.selectEnhancedStream(context.Background(), "cn", song, "alac"); err == nil {
		t.Fatal("selection from a manifest that does not exist succeeded")
	}
	if _, ok := d.deviceManifests.get(deviceManifestKey{storefront: "cn", songID: "song-1"}); ok {
		t.Fatal("the failed manifest is still cached")
	}
}

func TestSelectEnhancedStreamWebShortcutAvoidsDoubleFetchAndFallsBackOnMedia404(t *testing.T) {
	const webMasterBody = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-96000-24",NAME="ALAC 96",SAMPLE-RATE="96000",BIT-DEPTH="24"
#EXT-X-STREAM-INF:BANDWIDTH=4600000,AVERAGE-BANDWIDTH=3900000,CODECS="alac",AUDIO="audio-alac-stereo-96000-24"
alac-96/media.m3u8
`
	const deviceMasterBody = `#EXTM3U
#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID="audio-alac-stereo-96000-24",NAME="ALAC 96",SAMPLE-RATE="96000",BIT-DEPTH="24"
#EXT-X-STREAM-INF:BANDWIDTH=4600000,AVERAGE-BANDWIDTH=3900000,CODECS="alac",AUDIO="audio-alac-stereo-96000-24"
device-alac-96/media.m3u8
`
	const mediaPlaylist = `#EXTM3U
#EXT-X-KEY:METHOD=SAMPLE-AES,URI="skd://key-c23"
#EXT-X-MAP:URI="encrypted.mp4"
`

	var webMedia404 atomic.Bool
	var webMasterHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/web/master.m3u8":
			webMasterHits.Add(1)
			_, _ = w.Write([]byte(webMasterBody))
		case "/web/alac-96/media.m3u8":
			if webMedia404.Load() {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(mediaPlaylist))
		case "/device/master.m3u8":
			_, _ = w.Write([]byte(deviceMasterBody))
		case "/device/device-alac-96/media.m3u8":
			_, _ = w.Write([]byte(mediaPlaylist))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.Download.ALACMaxSampleRate = 96000
	cfg.Download.ALACMaxBitDepth = 24
	song := applemusic.Song{
		ID:            "song-hires",
		EnhancedHLS:   srv.URL + "/web/master.m3u8",
		HiResLossless: true,
	}

	t.Run("web shortcut does not fetch web master twice", func(t *testing.T) {
		webMedia404.Store(false)
		webMasterHits.Store(0)
		log := &callLog{}
		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			http:    srv.Client(),
			wrapper: fakeDownloaderWrapper{status: readyWrapper, m3u8: srv.URL + "/device/master.m3u8", calls: log},
		})
		info, err := d.selectEnhancedStream(context.Background(), "us", song, "alac")
		if err != nil {
			t.Fatal(err)
		}
		if webMasterHits.Load() != 1 {
			t.Fatalf("web master fetches = %d, want 1", webMasterHits.Load())
		}
		if calls := len(log.with("wrapper m3u8 ")); calls != 0 {
			t.Fatalf("wrapper.M3U8 calls = %d, want 0 when web shortcut succeeds", calls)
		}
		if info.SampleRate != 96000 || !strings.HasSuffix(info.MediaURI, "/web/alac-96/encrypted.mp4") {
			t.Fatalf("selected = %+v, want web 96k rendition", info)
		}
	})

	t.Run("falls back to wrapper device manifest when web media playlist 404s", func(t *testing.T) {
		webMedia404.Store(true)
		webMasterHits.Store(0)
		log := &callLog{}
		d := newTestDownloader(&Downloader{
			cfg:     cfg,
			http:    srv.Client(),
			wrapper: fakeDownloaderWrapper{status: readyWrapper, m3u8: srv.URL + "/device/master.m3u8", calls: log},
		})
		info, err := d.selectEnhancedStream(context.Background(), "us", song, "alac")
		if err != nil {
			t.Fatalf("selectEnhancedStream did not fall back to wrapper: %v", err)
		}
		if webMasterHits.Load() != 1 {
			t.Fatalf("web master fetches = %d, want 1", webMasterHits.Load())
		}
		if calls := len(log.with("wrapper m3u8 ")); calls != 1 {
			t.Fatalf("wrapper.M3U8 calls = %d, want 1 fallback call", calls)
		}
		if info.SampleRate != 96000 || !strings.HasSuffix(info.MediaURI, "/device/device-alac-96/encrypted.mp4") {
			t.Fatalf("selected = %+v, want device 96k rendition", info)
		}
	})
}
