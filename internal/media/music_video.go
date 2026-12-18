package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"

	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
)

type musicVideoCatalog interface {
	MusicVideo(ctx context.Context, storefront, id string) (applemusic.Song, error)
}

func musicVideoQualityLabel(flavor string) string {
	switch strings.ToLower(strings.TrimSpace(flavor)) {
	case "1080p":
		return "1080p"
	case "hdmv", "720p":
		return "720p"
	case "480p":
		return "480p"
	case "sdmv", "sd":
		return "sd"
	default:
		if f := strings.TrimSpace(flavor); f != "" {
			return f
		}
		return "classic"
	}
}

func musicVideoCodecFromTracks(codecs map[string][]string) string {
	for _, tag := range codecs["vide"] {
		switch strings.ToLower(tag) {
		case "avc1", "avc3":
			return "h264"
		case "hvc1", "hev1":
			return "hevc"
		}
	}
	if len(codecs["vide"]) > 0 {
		return strings.ToLower(codecs["vide"][0])
	}
	return "m4v"
}

func musicVideoMetaString(meta map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := meta[k].(string); ok {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
	}
	return ""
}

// enrichMusicVideoFromAsset fills missing catalog metadata fields from
// authoritative subPlaybackDispatch Classic asset metadata without overwriting
// non-empty catalog values.
func enrichMusicVideoFromAsset(song applemusic.Song, dispatchTitle string, asset amclassic.ClassicAsset) applemusic.Song {
	if song.Name == "" || song.Name == song.ID {
		if name := firstNonEmpty(asset.Title(), strings.TrimSpace(dispatchTitle)); name != "" {
			song.Name = name
		}
	}
	if song.ArtistName == "" {
		song.ArtistName = musicVideoMetaString(asset.Metadata, "artistName")
	}
	if song.AlbumName == "" {
		song.AlbumName = musicVideoMetaString(asset.Metadata, "playlistName", "albumName")
	}
	if song.AlbumArtist == "" {
		song.AlbumArtist = firstNonEmpty(musicVideoMetaString(asset.Metadata, "playlistArtistName"), song.ArtistName)
	}
	if len(song.GenreNames) == 0 {
		if genre := musicVideoMetaString(asset.Metadata, "genre"); genre != "" {
			song.GenreNames = []string{genre}
			song.PrimaryGenre = genre
		}
	}
	if song.ReleaseDate == "" {
		song.ReleaseDate = musicVideoMetaString(asset.Metadata, "releaseDate")
	}
	if song.DurationInMillis <= 0 {
		if ms := asset.DurationMS(); ms > 0 {
			song.DurationInMillis = ms
		}
	}
	if song.ArtworkURL == "" && strings.TrimSpace(asset.ArtworkURL) != "" {
		song.ArtworkURL = strings.TrimSpace(asset.ArtworkURL)
	}
	return song
}

// processMusicVideo downloads a single Apple Music music video via
// amcore-hiro-go's Classic FairPlay (.m4v) dispatch and streaming MP4
// decrypter, writes metadata + embedded cover art, and commits the .m4v file.
func (d *Downloader) processMusicVideo(
	ctx context.Context,
	job domain.Job,
	parsed applemusic.ParsedURL,
	reporter jobs.Reporter,
) error {
	song, err := d.resolveMusicVideo(ctx, job.ID, parsed, reporter)
	if err != nil {
		return err
	}

	artworkURL, colors := song.DisplayArtwork()
	resolved := resolvedCollection{
		Tracks:        []applemusic.Song{song},
		ID:            parsed.ID,
		Name:          song.Name,
		ArtworkURL:    artworkURL,
		ArtistName:    song.ArtistName,
		ArtistURL:     song.ArtistURL,
		ReleaseDate:   song.ReleaseDate,
		Genre:         applemusic.PrimaryGenre(song.GenreNames),
		ArtworkColors: colors,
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
		Payload: domain.MarshalEventPayload(job, map[string]any{"message": string(parsed.Type)}),
	}); err != nil {
		return err
	}

	items, _, err := syncJobItems(ctx, job, resolved.Tracks, reporter)
	if err != nil {
		return err
	}
	item := &items[0]

	if d.cfg.Simulate.Enabled {
		quality := d.cfg.Download.MusicVideoQuality
		if quality == "" {
			quality = "best"
		}
		outPath := outputPathWithRules(d.cfg, d.activeRules, song, applemusic.TypeVideo, 1, "", "", "h264", quality)
		size := estimatedMediaBytes(song.DurationInMillis, 4_000_000)
		item.Codec = "h264"
		item.Status = domain.ItemCompleted
		item.OutputPath = domain.AbsolutePath(outPath)
		item.FileSize = size
		markResolved(&item.Progress)
		item.Progress.Download = 1
		item.Progress.Decrypt = 1
		markTagged(&item.Progress)
		markSaved(&item.Progress)
		item.StatusMessage = "Music video download simulated"
		d.persistTerminal(ctx, reporter, item, func() domain.Event {
			return domain.Event{
				JobID:   job.ID,
				ItemID:  item.ID,
				Type:    domain.EventItemCompleted,
				Message: item.StatusMessage,
				Payload: domain.MarshalEventPayload(*item, map[string]any{"codec": item.Codec, "quality": quality}),
			}
		})
		return nil
	}

	resolver, ok := d.wrapper.(classicDispatchResolver)
	if !ok || d.wrapper == nil {
		return d.failMusicVideoItem(ctx, job, item, reporter, errors.New("music video download requires a logged-in native Apple Music engine"))
	}

	ctx, flushRoutes := d.attachRouteTracker(ctx, job.ID, reporter)
	defer flushRoutes()

	disp, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (*amcore.ClassicDispatch, error) {
		return resolver.ClassicDispatch(amcore.WithRegion(ctx, parsed.Storefront), parsed.ID)
	}, func(failure retryFailure) {
		d.emitRetryEvent(ctx, reporter, job.ID, item, "dispatch_music_video", parsed.ID, failure)
	})
	if err != nil {
		return d.failMusicVideoItem(ctx, job, item, reporter, fmt.Errorf("dispatch music video %s: %w", parsed.ID, err))
	}
	if disp == nil || len(disp.Assets) == 0 {
		return d.failMusicVideoItem(ctx, job, item, reporter, fmt.Errorf("dispatch music video %s: %w", parsed.ID, amcore.ErrNoClassicAssets))
	}

	var videos []amclassic.ClassicAsset
	for _, a := range disp.Assets {
		if a.IsVideo() && strings.TrimSpace(a.URL) != "" && len(a.Sinfs) > 0 {
			videos = append(videos, a)
		}
	}
	if len(videos) == 0 {
		return d.failMusicVideoItem(ctx, job, item, reporter, fmt.Errorf("music video %s has no Classic video assets", parsed.ID))
	}
	ordered, err := amclassic.OrderClassicAssets(videos, d.cfg.Download.MusicVideoQuality, true)
	if err != nil {
		return d.failMusicVideoItem(ctx, job, item, reporter, fmt.Errorf("select music video quality: %w", err))
	}

	stopCoverWarmup := d.prefetchEmbeddedCovers(ctx, parsed.Type, resolved)
	defer stopCoverWarmup()

	backend := d.backend()
	var lastErr error
	for _, asset := range ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		trackKeys, kerr := disp.DeriveKeys(asset, true)
		if kerr != nil {
			lastErr = fmt.Errorf("derive music video keys (%s): %w", asset.Flavor, kerr)
			continue
		}
		if _, hasVideo := trackKeys["video"]; !hasVideo {
			lastErr = fmt.Errorf("music video asset %q missing video track key", asset.Flavor)
			continue
		}

		enrichedSong := enrichMusicVideoFromAsset(song, disp.Title, asset)
		qualityLabel := musicVideoQualityLabel(asset.Flavor)
		outPath := outputPathWithRules(d.cfg, d.activeRules, enrichedSong, applemusic.TypeVideo, 1, "", "", "m4v", qualityLabel)

		if !d.cfg.Download.OverwriteExisting {
			if existingSize, exists := backend.statOutput(outPath); exists {
				item.Codec = "m4v"
				item.OutputPath = domain.AbsolutePath(outPath)
				item.Status = domain.ItemSkipped
				item.FileSize = existingSize
				markResolved(&item.Progress)
				item.StatusMessage = "File already exists; kept"
				d.persistTerminal(ctx, reporter, item, func() domain.Event {
					return domain.Event{
						JobID:   job.ID,
						ItemID:  item.ID,
						Type:    domain.EventItemSkipped,
						Message: "already exists",
						Payload: domain.MarshalEventPayload(*item, map[string]any{"message": "already exists"}),
					}
				})
				return nil
			}
		}

		if err := d.downloadAndDecryptMusicVideo(ctx, backend, job, item, enrichedSong, asset, trackKeys, qualityLabel, outPath, reporter); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// If decryption itself failed for this flavor, try the next flavor.
			if strings.Contains(err.Error(), "classic:") {
				lastErr = err
				continue
			}
			return d.failMusicVideoItem(ctx, job, item, reporter, err)
		}
		return nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("music video %s download failed", parsed.ID)
	}
	return d.failMusicVideoItem(ctx, job, item, reporter, lastErr)
}

func (d *Downloader) resolveMusicVideo(
	ctx context.Context,
	jobID string,
	parsed applemusic.ParsedURL,
	reporter jobs.Reporter,
) (applemusic.Song, error) {
	mc, ok := d.catalog.(musicVideoCatalog)
	if !ok {
		return applemusic.Song{ID: parsed.ID, Name: parsed.ID}, nil
	}
	song, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (applemusic.Song, error) {
		return mc.MusicVideo(ctx, parsed.Storefront, parsed.ID)
	}, func(failure retryFailure) {
		d.emitRetryEvent(ctx, reporter, jobID, nil, "resolve_music_video", parsed.ID, failure)
	})
	if err != nil {
		return applemusic.Song{}, err
	}
	if song.ID == "" {
		song.ID = parsed.ID
	}
	if song.Name == "" {
		song.Name = parsed.ID
	}
	return song, nil
}

func publishItemProgress(ctx context.Context, reporter jobs.Reporter, jobID string, item *domain.JobItem) {
	if pub, ok := reporter.(itemProgressPublisher); ok {
		_ = pub.PublishItemProgress(ctx, item, func() domain.Event {
			return itemProgressEvent(jobID, *item)
		})
		return
	}
	_ = reporter.UpdateItem(ctx, item)
	_ = reporter.Event(ctx, itemProgressEvent(jobID, *item))
}

func (d *Downloader) downloadAndDecryptMusicVideo(
	ctx context.Context,
	backend mediaBackend,
	job domain.Job,
	item *domain.JobItem,
	song applemusic.Song,
	asset amclassic.ClassicAsset,
	trackKeys map[string]amclassic.TrackKey,
	qualityLabel string,
	outPath string,
	reporter jobs.Reporter,
) error {
	markResolved(&item.Progress)
	item.Codec = "m4v"
	item.Bitrate = asset.BitRate()
	item.SampleRate = asset.SampleRate()
	item.OutputPath = domain.AbsolutePath(outPath)
	item.Status = domain.ItemDownloading
	item.StatusMessage = fmt.Sprintf("Downloading music video (%s)", qualityLabel)
	publishItemProgress(ctx, reporter, job.ID, item)

	interval := progressEventInterval(d.cfg)
	var lastDownloadEmit time.Time
	owner := job.ID
	var enc encryptedMedia
	enc, _, err := retryValue(ctx, d.cfg.Download.MaxAttempts, retryBackoff, func(int) (encryptedMedia, error) {
		return backend.fetch(ctx, fetchRequest{
			uri:     asset.URL,
			owner:   owner,
			outPath: outPath,
			codec:   "m4v",
			songID:  song.ID,
			classic: &classicMediaInfo{
				flavor:     asset.Flavor,
				fileSize:   asset.FileSize,
				md5:        asset.MD5,
				chunks:     asset.Chunks,
				sampleRate: asset.SampleRate(),
			},
		}, func(done, total int64) {
			if total <= 0 {
				total = asset.FileSize
			}
			item.Progress.DownloadBytes = max(done, 0)
			if total > 0 {
				item.Progress.Download = clampFrac(float64(done) / float64(total))
			}
			now := time.Now()
			if interval <= 0 || lastDownloadEmit.IsZero() || now.Sub(lastDownloadEmit) >= interval {
				lastDownloadEmit = now
				publishItemProgress(ctx, reporter, job.ID, item)
			}
		})
	}, func(failure retryFailure) {
		d.emitRetryEvent(ctx, reporter, job.ID, item, "download_music_video", song.ID, failure)
	})
	if err != nil {
		return fmt.Errorf("download music video: %w", err)
	}
	defer backend.discardCheckpoint(owner, outPath)

	item.Progress.Download = 1
	item.Status = domain.ItemDecrypting
	item.StatusMessage = fmt.Sprintf("Decrypting music video (%s)", qualityLabel)
	publishItemProgress(ctx, reporter, job.ID, item)

	encFile, err := os.Open(enc.rawPath)
	if err != nil {
		return fmt.Errorf("open encrypted music video: %w", err)
	}
	defer encFile.Close()

	if d.cfg.Download.CheckIntegrity {
		ver, verr := amclassic.VerifyClassicReader(encFile, asset.Chunks, asset.MD5, asset.FileSize)
		if verr != nil {
			return fmt.Errorf("verify music video: %w", verr)
		}
		if !ver.OK {
			return fmt.Errorf("verify music video: %s", strings.Join(ver.Errors, "; "))
		}
		markVerified(&item.Progress)
		if _, err := encFile.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("rewind music video: %w", err)
		}
	}

	staged, cleanupStaged, err := backend.stage(enc)
	if err != nil {
		return fmt.Errorf("stage music video output: %w", err)
	}
	defer cleanupStaged()

	outFile, err := os.OpenFile(staged.path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("open staged music video: %w", err)
	}
	totalSize := enc.size
	if totalSize <= 0 {
		totalSize = asset.FileSize
	}
	var lastDecryptEmit time.Time
	var onProgress func(int64)
	if totalSize > 0 {
		onProgress = func(written int64) {
			item.Progress.Decrypt = clampFrac(float64(written) / float64(totalSize))
			now := time.Now()
			if interval <= 0 || lastDecryptEmit.IsZero() || now.Sub(lastDecryptEmit) >= interval {
				lastDecryptEmit = now
				publishItemProgress(ctx, reporter, job.ID, item)
			}
		}
	}
	stats, err := amclassic.DecryptMP4Stream(ctx, encFile, outFile, trackKeys, amclassic.DecryptStreamOptions{
		OnProgress: onProgress,
	})
	if closeErr := outFile.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("decrypt music video: %w", err)
	}

	videoCodec := musicVideoCodecFromTracks(stats.TrackCodecs)
	item.Codec = videoCodec
	item.Progress.Decrypt = 1
	item.Status = domain.ItemTagging
	item.StatusMessage = "Writing music video metadata"
	publishItemProgress(ctx, reporter, job.ID, item)

	// Recompute output path when the template references {Codec} so it carries
	// the detected video codec ("h264"/"hevc") rather than the initial "m4v".
	finalPath := outputPathWithRules(d.cfg, d.activeRules, song, applemusic.TypeVideo, 1, "", "", videoCodec, qualityLabel)

	var cover []byte
	if d.cfg.Download.EmbedCover {
		artworkURL, _ := song.DisplayArtwork()
		if artworkURL != "" {
			embedFormat, embedSize := d.cfg.Download.EffectiveEmbedCoverFormat(), d.cfg.Download.EffectiveEmbedCoverSize()
			cover, _ = backend.coverArt(ctx, []string{artworkURL}, embedFormat, embedSize)
		}
	}
	staged.tagCodec = videoCodec
	staged.tagQuality = qualityLabel
	if err := backend.tag(ctx, staged, song, "", cover); err != nil {
		return fmt.Errorf("tag music video: %w", err)
	}
	markTagged(&item.Progress)

	if err := backend.mkdirAll(filepath.Dir(finalPath)); err != nil {
		return fmt.Errorf("create music video output directory: %w", err)
	}
	size, err := backend.commit(ctx, staged, finalPath)
	if err != nil {
		return fmt.Errorf("commit music video: %w", err)
	}

	markSaved(&item.Progress)
	item.Status = domain.ItemCompleted
	item.OutputPath = domain.AbsolutePath(finalPath)
	item.FileSize = size
	item.StatusMessage = fmt.Sprintf("Music video completed (%s, %s)", strings.ToUpper(videoCodec), qualityLabel)
	d.persistTerminal(ctx, reporter, item, func() domain.Event {
		return domain.Event{
			JobID:   job.ID,
			ItemID:  item.ID,
			Type:    domain.EventItemCompleted,
			Message: item.StatusMessage,
			Payload: domain.MarshalEventPayload(*item, map[string]any{"codec": videoCodec, "quality": qualityLabel}),
		}
	})
	return nil
}

func (d *Downloader) failMusicVideoItem(ctx context.Context, job domain.Job, item *domain.JobItem, reporter jobs.Reporter, err error) error {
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
			Payload: domain.MarshalEventPayload(*item, map[string]any{"error": err.Error()}),
		}
	})
	return err
}
