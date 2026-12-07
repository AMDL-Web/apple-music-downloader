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
