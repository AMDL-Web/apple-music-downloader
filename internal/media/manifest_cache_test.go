package media

import (
	"context"
	"sync/atomic"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
)

func TestSelectEnhancedStreamInvalidatesAndRefreshesStaleManifest(t *testing.T) {
	t.Parallel()
	webMaster, deviceMaster := hiResManifests(t)
	log := &callLog{}
	var m3u8Calls atomic.Int32
	var invalidated atomic.Int32
	d := newTestDownloader(&Downloader{
		cfg: config.Default(),
		wrapper: fakeDownloaderWrapper{
			status: readyWrapper,
			calls:  log,
			m3u8Hook: func(_ context.Context, _ string) (string, error) {
				if m3u8Calls.Add(1) == 1 {
					return deviceMaster + ".gone", nil
				}
				return deviceMaster, nil
			},
			invalidateM3U8: func(_ context.Context, _ string) {
				invalidated.Add(1)
			},
		},
	})

	info, err := d.selectEnhancedStream(context.Background(), "cn", applemusic.Song{ID: "song-1", EnhancedHLS: webMaster, HiResLossless: true}, "alac")
	if err != nil {
		t.Fatal(err)
	}
	if m3u8Calls.Load() != 2 || invalidated.Load() != 1 || info.SampleRate != 88200 {
		t.Fatalf("selected %+v after %d m3u8 calls and %d invalidations, want 88.2 kHz after 2 calls and 1 invalidation", info, m3u8Calls.Load(), invalidated.Load())
	}
}

func TestSelectEnhancedStreamInvalidatesManifestThatDoesNotLoad(t *testing.T) {
	t.Parallel()
	webMaster, deviceMaster := hiResManifests(t)
	log := &callLog{}
	var invalidated atomic.Int32
	d := newTestDownloader(&Downloader{
		cfg: config.Default(),
		wrapper: fakeDownloaderWrapper{
			status: readyWrapper,
			m3u8:   deviceMaster + ".gone",
			calls:  log,
			invalidateM3U8: func(_ context.Context, _ string) {
				invalidated.Add(1)
			},
		},
	})
	song := applemusic.Song{ID: "song-1", EnhancedHLS: webMaster, HiResLossless: true}

	if _, err := d.selectEnhancedStream(context.Background(), "cn", song, "alac"); err == nil {
		t.Fatal("selection from a manifest that does not exist succeeded")
	}
	if invalidated.Load() == 0 {
		t.Fatal("expected failed manifest fetch to invalidate cached M3U8")
	}
}

func TestSelectEnhancedStreamReusesExtendedAssetURLsForNonHiResAndCappedALAC(t *testing.T) {
	t.Parallel()
	webMaster, deviceMaster := hiResManifests(t)

	t.Run("non-hires alac skips subPlaybackDispatch", func(t *testing.T) {
		t.Parallel()
		var m3u8Calls atomic.Int32
		d := newTestDownloader(&Downloader{
			cfg: config.Default(),
			wrapper: fakeDownloaderWrapper{
				status: readyWrapper,
				m3u8Hook: func(_ context.Context, _ string) (string, error) {
					m3u8Calls.Add(1)
					return deviceMaster, nil
				},
			},
		})
		info, err := d.selectEnhancedStream(context.Background(), "jp", applemusic.Song{
			ID: "song-std", EnhancedHLS: webMaster, HiResLossless: false,
		}, "alac")
		if err != nil {
			t.Fatal(err)
		}
		if m3u8Calls.Load() != 0 {
			t.Fatalf("wrapper M3U8 called %d time(s) for non-Hi-Res ALAC, want 0", m3u8Calls.Load())
		}
		if info.SampleRate != 48000 {
			t.Fatalf("sample rate = %d, want 48000 from web manifest", info.SampleRate)
		}
	})

	t.Run("hires alac capped at 48kHz skips subPlaybackDispatch", func(t *testing.T) {
		t.Parallel()
		var m3u8Calls atomic.Int32
		cfg := config.Default()
		cfg.Download.ALACMaxSampleRate = 48000
		d := newTestDownloader(&Downloader{
			cfg: cfg,
			wrapper: fakeDownloaderWrapper{
				status: readyWrapper,
				m3u8Hook: func(_ context.Context, _ string) (string, error) {
					m3u8Calls.Add(1)
					return deviceMaster, nil
				},
			},
		})
		info, err := d.selectEnhancedStream(context.Background(), "jp", applemusic.Song{
			ID: "song-cap", EnhancedHLS: webMaster, HiResLossless: true,
		}, "alac")
		if err != nil {
			t.Fatal(err)
		}
		if m3u8Calls.Load() != 0 {
			t.Fatalf("wrapper M3U8 called %d time(s) when capped <=48kHz, want 0", m3u8Calls.Load())
		}
		if info.SampleRate != 48000 {
			t.Fatalf("sample rate = %d, want 48000", info.SampleRate)
		}
	})

	t.Run("stale enhancedHls falls back to native device m3u8", func(t *testing.T) {
		t.Parallel()
		var m3u8Calls atomic.Int32
		d := newTestDownloader(&Downloader{
			cfg: config.Default(),
			wrapper: fakeDownloaderWrapper{
				status: readyWrapper,
				m3u8Hook: func(_ context.Context, _ string) (string, error) {
					m3u8Calls.Add(1)
					return deviceMaster, nil
				},
			},
		})
		info, err := d.selectEnhancedStream(context.Background(), "jp", applemusic.Song{
			ID: "song-stale", EnhancedHLS: webMaster + ".gone", HiResLossless: false,
		}, "alac")
		if err != nil {
			t.Fatal(err)
		}
		if m3u8Calls.Load() != 1 {
			t.Fatalf("wrapper M3U8 called %d time(s) on stale enhancedHls fallback, want 1", m3u8Calls.Load())
		}
		if info.SampleRate != 88200 {
			t.Fatalf("sample rate = %d, want 88200 from device fallback", info.SampleRate)
		}
	})

	t.Run("he and spatial codecs reuse catalog enhancedHls while uncapped hires alac checks device", func(t *testing.T) {
		t.Parallel()
		d := newTestDownloader(&Downloader{cfg: config.Default()})
		if d.wantsDeviceManifest(applemusic.Song{ID: "song-he", EnhancedHLS: webMaster, HiResLossless: false}, "he") {
			t.Fatal("wantsDeviceManifest(he) = true, want false")
		}
		if !d.wantsDeviceManifest(applemusic.Song{ID: "song-hires", EnhancedHLS: webMaster, HiResLossless: true}, "alac") {
			t.Fatal("wantsDeviceManifest(hires alac) = false, want true")
		}
		if d.wantsDeviceManifest(applemusic.Song{ID: "song-atmos", EnhancedHLS: webMaster, HiResLossless: true}, "ec3") {
			t.Fatal("wantsDeviceManifest(ec3) = true, want false")
		}
		if d.wantsDeviceManifest(applemusic.Song{ID: "song-ac3", EnhancedHLS: webMaster, HiResLossless: true}, "ac3") {
			t.Fatal("wantsDeviceManifest(ac3) = true, want false")
		}
	})

	t.Run("missing codec in web enhancedHls falls back to native device m3u8", func(t *testing.T) {
		t.Parallel()
		var m3u8Calls atomic.Int32
		d := newTestDownloader(&Downloader{
			cfg: config.Default(),
			wrapper: fakeDownloaderWrapper{
				status: readyWrapper,
				m3u8Hook: func(_ context.Context, _ string) (string, error) {
					m3u8Calls.Add(1)
					return deviceMaster, nil
				},
			},
		})
		// Request ec3 which is not in webMaster; selectEnhancedStream must fall
		// back once to deviceMaster before reporting codecNotFound.
		_, _ = d.selectEnhancedStream(context.Background(), "jp", applemusic.Song{
			ID: "song-fallback-codec", EnhancedHLS: webMaster, HiResLossless: false,
		}, "ec3")
		if m3u8Calls.Load() != 1 {
			t.Fatalf("wrapper M3U8 called %d time(s) on web codecNotFound fallback, want 1", m3u8Calls.Load())
		}
	})
}
