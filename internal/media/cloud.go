package media

import (
	"context"
	"os"
	"path/filepath"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/domain"

	"github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

// FetchSongToDir borrows the download pipeline below record/output
// management. The clone shares the request gate, permits and CDN pool.
func (d *Downloader) FetchSongToDir(ctx context.Context, r cloudupload.FetchSongRequest) (cloudupload.FetchSongResult, error) {
	var out cloudupload.FetchSongResult
	if r.Dir == "" || r.Song.ID == "" || r.Song.IsMusicVideo() || !applemusic.ValidStorefront(r.Storefront) || r.Codec != "aac" && r.Codec != "alac" {
		return out, cloudupload.ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	cfg := d.baseConfig()
	if cfg.Simulate.Enabled {
		return out, cloudupload.ErrAccountUnavailable
	}
	cfg.Download.TempDir = r.Dir
	cfg.Download.DownloadsDir = r.Dir
	cfg.Download.LosslessFormat = config.LosslessFormatALAC
	cfg.Download.ReplayGain = config.ReplayGainOff
	cfg.Download.LyricsFiles = nil
	worker := d.withConfig(cfg)
	worker.storefront = r.Storefront
	ctx = amcore.WithRegion(ctx, r.Storefront)
	info, err := worker.selectEnhancedStream(ctx, r.Storefront, r.Song, r.Codec)
	if err != nil {
		return out, err
	}
	f, err := os.CreateTemp(r.Dir, "track-*.m4a")
	if err != nil {
		return out, err
	}
	path := filepath.Clean(f.Name())
	if err = f.Close(); err != nil {
		_ = os.Remove(path)
		return out, err
	}
	defer func() {
		if out.Path == "" {
			_ = os.Remove(path)
		}
	}()
	set := func(domain.ItemStatus, string, func(*domain.ItemProgress)) {}
	selection := selectedDownloadMedia{info: info, songID: r.Song.ID, estimatedBytes: estimatedMediaBytes(r.Song.DurationInMillis, info.Bandwidth), reserve: headReserveSpec{durationMS: r.Song.DurationInMillis}}
	var keys keyPrefetch
	defer keys.end()
	const owner = "cloud"
	defer worker.backend().discardCheckpoint(owner, path)
	selected, err := worker.downloadSelectedEnhancedMedia(ctx, selection, r.Codec, owner, path, &keys, set)
	if err != nil {
		return out, err
	}
	defer selected.release()
	item := domain.JobItem{AdamID: r.Song.ID, Codec: r.Codec, BitDepth: info.BitDepth, SampleRate: info.SampleRate, Bitrate: info.Bandwidth}
	err = worker.downloadEnhancedCodec(ctx, domain.Job{Storefront: r.Storefront}, &item, r.Song, r.Codec, nil, path, selected, &keys, nil, set, nil)
	if err != nil {
		return out, err
	}
	out = cloudupload.FetchSongResult{Path: path, Codec: item.Codec, Format: cloudlibrary.FormatM4A, SampleRate: item.SampleRate, BitRateKbps: item.Bitrate / 1000}
	return out, nil
}
