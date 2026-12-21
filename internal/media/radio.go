package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"github.com/SyngUp/amcore-hiro-go/amhelper"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

type stationInfoCatalog interface {
	Station(ctx context.Context, storefront, id string) (applemusic.StationInfo, error)
}

type radioEngineProvider interface {
	RadioEngine() amhelper.RadioEngine
}

const defaultRadioCaptureSeconds = 30

func (d *Downloader) radioCaptureDuration() time.Duration {
	secs := d.cfg.Download.RadioDurationSeconds
	if secs <= 0 {
		secs = defaultRadioCaptureSeconds
	}
	return time.Duration(secs) * time.Second
}

// processLiveStation records a bounded segment of a live Apple Music radio
// broadcast via amcore-hiro-go's multi-key CMAF FairPlay streamer, flattens it
// into a standard progressive M4A, tags station metadata + cover art, and
// commits it to the station output directory.
func (d *Downloader) processLiveStation(
	ctx context.Context,
	job domain.Job,
	parsed applemusic.ParsedURL,
	info applemusic.StationInfo,
	reporter jobs.Reporter,
) error {
	captureDur := d.radioCaptureDuration()
	stationName := info.Name
	if stationName == "" {
		stationName = parsed.ID
	}
	stamp := time.Now().Format("2006-01-02 15-04-05")
	song := applemusic.Song{
		ID:               parsed.ID,
		Name:             fmt.Sprintf("%s (%s)", stationName, stamp),
		ArtistName:       applemusic.StationCuratorName,
		AlbumName:        stationName,
		AlbumArtist:      applemusic.StationCuratorName,
		ArtworkURL:       info.ArtworkURL,
		ArtworkColors:    info.ArtworkColors,
		DurationInMillis: int(captureDur.Milliseconds()),
		TrackNumber:      1,
		TrackCount:       1,
		DiscNumber:       1,
		DiscCount:        1,
	}

	resolved := resolvedCollection{
		Tracks:        []applemusic.Song{song},
		ID:            parsed.ID,
		Name:          stationName,
		ArtworkURL:    info.ArtworkURL,
		CuratorName:   applemusic.StationCuratorName,
		ArtworkColors: info.ArtworkColors,
	}
	job.TotalItems = 1
	describeJob(&job, resolved)
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	if err := reporter.Event(ctx, domain.Event{
		JobID:   job.ID,
		Type:    domain.EventResolvedInput,
		Message: string(parsed.Type),
		Payload: domain.MarshalEventPayload(job, map[string]any{"message": string(parsed.Type), "live": true}),
	}); err != nil {
		return err
	}

	items, _, err := syncJobItems(ctx, job, resolved.Tracks, reporter)
	if err != nil {
		return err
	}
	item := &items[0]
	item.Codec = "aac"
	outPath := outputPathWithRules(d.cfg, d.activeRules, song, applemusic.TypeStation, 1, stationName, parsed.ID, "aac", "Live")
	backend := d.backend()

	item.Status = domain.ItemDownloading
	item.StatusMessage = fmt.Sprintf("Recording live radio (%ds)", int(captureDur.Seconds()))
	publishItemProgress(ctx, reporter, job.ID, item)

	if d.cfg.Simulate.Enabled {
		size := estimatedMediaBytes(song.DurationInMillis, defaultEstimatedBitrate)
		item.Status = domain.ItemCompleted
		item.QualityLabel = "Live"
		item.OutputPath = domain.AbsolutePath(outPath)
		item.FileSize = size
		item.StatusMessage = "Live radio recording simulated"
		d.persistTerminal(ctx, reporter, item, func() domain.Event {
			return domain.Event{JobID: job.ID, ItemID: item.ID, Type: domain.EventItemCompleted, Message: item.StatusMessage, Payload: domain.MarshalEventPayload(*item, map[string]any{"codec": "aac", "live": true})}
		})
		return nil
	}

	provider, ok := d.wrapper.(radioEngineProvider)
	if !ok || provider.RadioEngine() == nil {
		return d.failLiveStationItem(ctx, job, item, reporter, errors.New("live radio requires a logged-in native Apple Music engine"))
	}

	rawFile, err := os.CreateTemp(d.cfg.Download.TempDir, "radio-raw-*.fmp4")
	if err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("create radio capture temp file: %w", err))
	}
	rawPath := rawFile.Name()
	defer func() {
		_ = rawFile.Close()
		_ = os.Remove(rawPath)
	}()

	stopCoverWarmup := d.prefetchEmbeddedCovers(ctx, parsed.Type, resolved)
	defer stopCoverWarmup()

	res, err := amhelper.StreamRadio(ctx, provider.RadioEngine(), parsed.ID, rawFile, amhelper.RadioStreamOptions{
		Selector:   parsed.Storefront,
		Storefront: parsed.Storefront,
		Duration:   captureDur,
		HTTPClient: d.http,
	})
	if err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("record live radio %s: %w", parsed.ID, err))
	}
	if res != nil && res.Duration > 0 {
		song.DurationInMillis = int(res.Duration.Milliseconds())
	}
	if _, err := rawFile.Seek(0, io.SeekStart); err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("rewind radio capture: %w", err))
	}

	staged, cleanupStaged, err := backend.stage(encryptedMedia{})
	if err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("stage live radio output: %w", err))
	}
	defer cleanupStaged()

	item.Status = domain.ItemRemuxing
	item.StatusMessage = "Flattening live radio recording"
	publishItemProgress(ctx, reporter, job.ID, item)

	var coverBytes int
	embedFormat, embedSize := d.cfg.Download.EffectiveEmbedCoverFormat(), d.cfg.Download.EffectiveEmbedCoverSize()
	if d.cfg.Download.EmbedCover && info.ArtworkURL != "" && d.covers != nil {
		coverBytes = d.covers.peekOrWaitSize(ctx, []string{info.ArtworkURL}, embedFormat, embedSize, headReserveCoverWaitBudget)
	}
	clearKeySource := func(int, bool) (ammp4.SampleDecrypter, error) {
		return ammp4.SampleDecrypterFunc(func([]byte, ammp4.SampleEncryption) error { return nil }), nil
	}
	if _, err := d.mp4.decryptToFlatAudioFile(ctx, rawFile, staged.path, clearKeySource, decryptToFlatOptions{
		verifyInline: d.cfg.Download.CheckIntegrity,
		headReserveHint: &headReserveHint{
			durationMS: song.DurationInMillis,
			embedCover: d.cfg.Download.EmbedCover,
			coverBytes: coverBytes,
		},
		workers: config.MaxParallelDecrypts,
	}); err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("flatten live radio capture: %w", err))
	}

	var cover []byte
	if d.cfg.Download.EmbedCover && info.ArtworkURL != "" {
		cover, _ = backend.coverArt(ctx, []string{info.ArtworkURL}, embedFormat, embedSize)
	}
	staged.tagCodec = "aac"
	staged.tagQuality = "Live"
	if err := backend.tag(ctx, staged, song, "", cover); err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("tag live radio capture: %w", err))
	}
	if err := backend.mkdirAll(filepath.Dir(outPath)); err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("create live radio output directory: %w", err))
	}
	size, err := backend.commit(ctx, staged, outPath)
	if err != nil {
		return d.failLiveStationItem(ctx, job, item, reporter, fmt.Errorf("commit live radio capture: %w", err))
	}
	if d.cfg.Download.SavePlaylistCover && info.ArtworkURL != "" {
		folder := collectionFolderPath(d.cfg, song, applemusic.TypeStation, stationName, parsed.ID)
		_ = d.savePlaylistCover(ctx, info.ArtworkURL, folder, false)
	}

	item.Status = domain.ItemCompleted
	item.QualityLabel = "Live"
	item.OutputPath = domain.AbsolutePath(outPath)
	item.FileSize = size
	item.StatusMessage = fmt.Sprintf("Live radio recording completed (%.1fs)", float64(song.DurationInMillis)/1000)
	d.persistTerminal(ctx, reporter, item, func() domain.Event {
		return domain.Event{
			JobID:   job.ID,
			ItemID:  item.ID,
			Type:    domain.EventItemCompleted,
			Message: item.StatusMessage,
			Payload: domain.MarshalEventPayload(*item, map[string]any{"codec": "aac", "live": true}),
		}
	})
	return nil
}

func (d *Downloader) failLiveStationItem(ctx context.Context, job domain.Job, item *domain.JobItem, reporter jobs.Reporter, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	item.Status = domain.ItemFailed
	item.Error = err.Error()
	item.StatusMessage = err.Error()
	d.persistTerminal(ctx, reporter, item, func() domain.Event {
		return domain.Event{
			JobID:   job.ID,
			ItemID:  item.ID,
			Type:    domain.EventItemFailed,
			Message: err.Error(),
			Payload: domain.MarshalEventPayload(*item, map[string]any{"error": err.Error(), "live": true}),
		}
	})
	return err
}
