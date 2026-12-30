package media

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/logging"
	"amdl/internal/pathformat"

	amcore "github.com/SyngUp/amcore-hiro-go"
	amclassic "github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/hls"
)

type musicVideoCatalog interface {
	MusicVideo(ctx context.Context, storefront, id string) (applemusic.Song, error)
}

// FilePathOwnerChecker queries persisted file ownership (SQLite files.path_fold)
// so distinct music videos that expand to the same output path are disambiguated
// instead of colliding or falsely skipping each other.
type FilePathOwnerChecker interface {
	FindFilePathOwner(ctx context.Context, path, excludeSongID string) (string, error)
}

// SetFilePathOwnerChecker attaches the database-backed file path ownership
// checker used for same-name music-video collision disambiguation.
func (d *Downloader) SetFilePathOwnerChecker(checker FilePathOwnerChecker) {
	d.filePathOwnerChecker = checker
}

func (d *Downloader) pathOwnerChecker() FilePathOwnerChecker {
	if d.filePathOwnerChecker != nil {
		return d.filePathOwnerChecker
	}
	if checker, ok := d.albumDirChecker.(FilePathOwnerChecker); ok {
		return checker
	}
	return nil
}

// errVideoAdoptedOnReclaim signals that a post-decrypt {Codec} path re-claim
// adopted an existing file at the resolved final path without overwriting it.
var errVideoAdoptedOnReclaim = errors.New("video adopted on reclaim")

type mvPathClaim struct {
	songID string
	refs   int
}

// mvPathRegistry serializes in-flight music-video output path ownership across
// concurrent jobs/tracks in the same process so two distinct music videos with
// identical ArtistName/SongName never race onto the same .m4v path.
type mvPathRegistry struct {
	mu     sync.Mutex
	claims map[string]mvPathClaim
}

func newMVPathRegistry() *mvPathRegistry {
	return &mvPathRegistry{claims: make(map[string]mvPathClaim)}
}

func (reg *mvPathRegistry) claim(
	ctx context.Context,
	basePath, songID string,
	checkExternal func(context.Context, string) (bool, error),
) (chosenPath, claimKey string, err error) {
	if songID == "" {
		return basePath, "", nil
	}
	for attempt := 0; attempt < 64; attempt++ {
		cand := basePath
		if attempt == 1 {
			cand = appendVideoCollisionSuffix(basePath, fmt.Sprintf(" [%s]", songID))
		} else if attempt > 1 {
			cand = appendVideoCollisionSuffix(basePath, fmt.Sprintf(" [%s-%d]", songID, attempt))
		}
		key := pathformat.FoldPath(filepath.Clean(cand))

		// Reserve the candidate slot before checking external ownership so no
		// competing song ID can claim, write to SQLite, and release the path in
		// the gap between checkExternal and registration.
		reg.mu.Lock()
		if existing, ok := reg.claims[key]; ok && existing.songID != songID {
			reg.mu.Unlock()
			continue
		}
		cur := reg.claims[key]
		cur.songID = songID
		cur.refs++
		reg.claims[key] = cur
		reg.mu.Unlock()

		if checkExternal != nil {
			taken, cerr := checkExternal(ctx, cand)
			if cerr != nil {
				reg.release(key)
				return "", "", cerr
			}
			if taken {
				reg.release(key)
				continue
			}
		}

		return cand, key, nil
	}
	return "", "", fmt.Errorf("music-video path collision for %q: %w", basePath, db.ErrPathTaken)
}

func (reg *mvPathRegistry) release(key string) {
	if reg == nil || key == "" {
		return
	}
	reg.mu.Lock()
	defer reg.mu.Unlock()
	cur, ok := reg.claims[key]
	if !ok {
		return
	}
	cur.refs--
	if cur.refs <= 0 {
		delete(reg.claims, key)
	} else {
		reg.claims[key] = cur
	}
}

func appendVideoCollisionSuffix(path, suffix string) string {
	ext := filepath.Ext(path)
	if ext == "" {
		ext = ".m4v"
	}
	base := strings.TrimSuffix(filepath.Base(path), ext)
	budget := maxSegmentBytes - len(suffix) - len(ext)
	if budget < 1 {
		budget = 1
	}
	return filepath.Join(filepath.Dir(path), pathformat.CleanCapped(base, budget)+suffix+ext)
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
		if norm := normalizeVideoCodecTag(tag); norm != "" {
			return norm
		}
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
	song.Kind = applemusic.TypeVideo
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

func (d *Downloader) resolveMusicVideo(ctx context.Context, storefront, id string) (applemusic.Song, error) {
	mc, ok := d.catalog.(musicVideoCatalog)
	if !ok {
		return applemusic.Song{ID: id, Kind: applemusic.TypeVideo, Name: id}, nil
	}
	song, err := mc.MusicVideo(ctx, storefront, id)
	if err != nil {
		return applemusic.Song{}, err
	}
	song.Kind = applemusic.TypeVideo
	if song.ID == "" {
		song.ID = id
	}
	if song.Name == "" {
		song.Name = id
	}
	return song, nil
}

func (r *trackRun) isMusicVideo() bool {
	return r.target.collectionType == applemusic.TypeVideo ||
		r.song.IsMusicVideo() || r.initial.IsMusicVideo() ||
		r.item.Kind == string(applemusic.TypeVideo)
}

func (r *trackRun) releaseMVPathClaim() {
	if r.mvClaimedKey != "" {
		r.d.mvPathClaims.release(r.mvClaimedKey)
		r.mvClaimedKey = ""
	}
}

func (r *trackRun) videoTemplateUsesCodec() bool {
	if r.target.fixedPath != "" {
		return false
	}
	pattern := pathPattern(r.d.cfg, r.target.collectionType)
	return pathformat.References(pattern, "Codec")
}

func classicVideoQuality(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "", "best", "4k", "2160p":
		return "best"
	default:
		return strings.ToLower(strings.TrimSpace(q))
	}
}

func classicQualityMaxHeight(q string) int {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "", "best", "4k", "2160p":
		return 2160
	case "1080p":
		return 1080
	case "720p", "hdmv":
		return 720
	case "480p":
		return 480
	case "sd", "sdmv":
		return 360
	default:
		return 2160
	}
}

func classicAssetTierHeight(a amclassic.ClassicAsset) int {
	f := strings.ToLower(strings.TrimSpace(a.Flavor))
	switch f {
	case "1080p":
		return 1080
	case "hdmv", "720p":
		return 720
	case "480p":
		return 480
	case "sdmv", "sd":
		return 360
	default:
		switch {
		case strings.Contains(f, "2160") || strings.Contains(f, "4k"):
			return 2160
		case strings.Contains(f, "1080"):
			return 1080
		case strings.Contains(f, "720"):
			return 720
		case strings.Contains(f, "480"):
			return 480
		default:
			return 1080
		}
	}
}

func filterClassicVideoAssetsByMaxQuality(videos []amclassic.ClassicAsset, maxQuality string) []amclassic.ClassicAsset {
	capH := classicQualityMaxHeight(maxQuality)
	out := make([]amclassic.ClassicAsset, 0, len(videos))
	for _, a := range videos {
		if classicAssetTierHeight(a) <= capH {
			out = append(out, a)
		}
	}
	return out
}

func videoPathWithExt(path, ext string) string {
	if ext == "" || path == "" {
		return path
	}
	cur := filepath.Ext(path)
	if strings.EqualFold(cur, ext) {
		return path
	}
	if cur == "" {
		return path + ext
	}
	return strings.TrimSuffix(path, cur) + ext
}

func altVideoExtPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4":
		return videoPathWithExt(path, ".m4v")
	case ".m4v":
		return videoPathWithExt(path, ".mp4")
	default:
		return ""
	}
}

func (r *trackRun) isVideoPathOwnedByOther(ctx context.Context, cand string) (bool, error) {
	if r.song.ID == "" {
		return false, nil
	}
	if checker := r.d.pathOwnerChecker(); checker != nil {
		owner, cerr := checker.FindFilePathOwner(ctx, cand, r.song.ID)
		if cerr != nil {
			return false, cerr
		}
		if owner != "" {
			return true, nil
		}
	}
	if !r.d.cfg.Simulate.Enabled {
		if _, exists := statDiskOutput(cand); exists {
			if cnID := readMP4CatalogID64(cand); cnID > 0 && strconv.FormatInt(cnID, 10) != r.song.ID {
				return true, nil
			}
		}
	}
	return false, nil
}

// resolveVideoOutputPath expands the music-video output path and, when the path
// is not pinned by a fixed slot path, disambiguates same-name collisions
// against concurrent downloads, SQLite tracked files, and on-disk MP4 cnID tags.
func (r *trackRun) resolveVideoOutputPath(ctx context.Context, codec, quality string) (string, error) {
	return r.resolveVideoOutputPathWithExt(ctx, codec, quality, ".m4v")
}

func (r *trackRun) resolveVideoOutputPathWithExt(ctx context.Context, codec, quality, ext string) (string, error) {
	basePath := r.target.outputPath(r.d.cfg, r.song, codec, quality)
	if ext != "" && (r.target.fixedPath == "" || r.target.replace) {
		basePath = videoPathWithExt(basePath, ext)
	}
	if r.song.ID == "" || r.d.mvPathClaims == nil {
		return basePath, nil
	}
	if r.target.fixedPath != "" && filepath.Clean(basePath) == filepath.Clean(r.target.fixedPath) {
		return basePath, nil
	}
	r.releaseMVPathClaim()
	chosen, key, err := r.d.mvPathClaims.claim(ctx, basePath, r.song.ID, r.isVideoPathOwnedByOther)
	if err != nil {
		return "", err
	}
	r.mvClaimedKey = key
	return chosen, nil
}

// claimVideoOutput acquires outPath and, when overwrite_existing is off and the
// run is not a replacing reset, adopts a matching sibling-extension (.m4v/.mp4)
// file already on disk for the same music video instead of downloading a duplicate.
func (r *trackRun) claimVideoOutput(ctx context.Context, outPath, quality string) (bool, error) {
	if !r.target.replace && !r.d.cfg.Download.OverwriteExisting {
		if _, exists := r.media.statOutput(outPath); !exists {
			if alt := altVideoExtPath(outPath); alt != "" {
				if _, altExists := r.media.statOutput(alt); altExists {
					ownedByOther, err := r.isVideoPathOwnedByOther(ctx, alt)
					if err != nil {
						return false, err
					}
					if !ownedByOther {
						return r.claimOutput(ctx, alt, quality)
					}
				}
			}
		}
	}
	return r.claimOutput(ctx, outPath, quality)
}

func probeEncryptedVideoCodec(path string) string {
	if path == "" {
		return "m4v"
	}
	vinfo, err := probeMP4VideoInfo(path)
	if err != nil || vinfo.Codec == "" {
		return "m4v"
	}
	return normalizeVideoCodecTag(vinfo.Codec)
}

func (r *trackRun) syncVideoMetadata(ctx context.Context, song applemusic.Song) {
	r.song = song
	item := &r.item
	item.Kind = string(applemusic.TypeVideo)
	item.Title = firstNonEmpty(song.Name, item.Title)
	item.Artist = firstNonEmpty(song.ArtistName, item.Artist)
	item.Album = firstNonEmpty(song.AlbumName, item.Album)
	if song.DurationInMillis > 0 {
		item.DurationMS = song.DurationInMillis
	}
	artworkURL, colors := song.DisplayArtwork()
	item.ArtworkURL = firstNonEmpty(artworkURL, item.ArtworkURL)
	_ = r.reporter.UpdateItem(ctx, item)

	if r.target.collectionType == applemusic.TypeVideo {
		changed := false
		if r.job.Title == "" || r.job.Title == r.song.ID {
			if song.Name != "" && song.Name != r.job.Title {
				r.job.Title = song.Name
				changed = true
			}
		}
		if r.job.ArtistName == "" && song.ArtistName != "" {
			r.job.ArtistName = song.ArtistName
			changed = true
		}
		if r.job.ArtworkURL == "" && artworkURL != "" {
			r.job.ArtworkURL = artworkURL
			r.job.ArtworkBgColor = colors.BgColor
			r.job.ArtworkTextColor1 = colors.TextColor1
			r.job.ArtworkTextColor2 = colors.TextColor2
			r.job.ArtworkTextColor3 = colors.TextColor3
			r.job.ArtworkTextColor4 = colors.TextColor4
			changed = true
		}
		if r.job.ReleaseDate == "" && song.ReleaseDate != "" {
			r.job.ReleaseDate = song.ReleaseDate
			changed = true
		}
		if r.job.Genre == "" {
			if g := applemusic.PrimaryGenre(song.GenreNames); g != "" {
				r.job.Genre = g
				changed = true
			}
		}
		if changed {
			_ = r.base.SetJob(ctx, &r.job)
		}
	}
}

type musicVideoCandidate struct {
	variant      *hls.VideoVariant
	asset        amclassic.ClassicAsset
	qualityLabel string
	simulated    bool
}

func (c musicVideoCandidate) height() int {
	if c.variant != nil {
		return c.variant.EffectiveHeight()
	}
	return classicAssetTierHeight(c.asset)
}

// adoptExistingVideo adopts an already-downloaded .mp4 or .m4v file for this
// music video before issuing any HLS or Classic network dispatch when the
// output path does not depend on codec/quality and overwrite_existing is off.
func (r *trackRun) adoptExistingVideo(ctx context.Context) (bool, error) {
	d, item := r.d, &r.item
	if r.target.replace || d.cfg.Download.OverwriteExisting {
		return false, nil
	}
	if r.target.fixedPath == "" && pathNamesQuality(pathPattern(d.cfg, r.target.collectionType)) {
		return false, nil
	}

	var candidates []string
	if r.target.fixedPath != "" {
		candidates = append(candidates, r.target.fixedPath)
		if alt := altVideoExtPath(r.target.fixedPath); alt != "" {
			candidates = append(candidates, alt)
		}
	} else {
		mp4Path, err := r.resolveVideoOutputPathWithExt(ctx, "m4v", "", ".mp4")
		if err != nil {
			return true, err
		}
		m4vPath, err := r.resolveVideoOutputPathWithExt(ctx, "m4v", "", ".m4v")
		if err != nil {
			return true, err
		}
		candidates = append(candidates, mp4Path, m4vPath)
	}

	for _, prePath := range candidates {
		if prePath == "" {
			continue
		}
		if _, exists := r.media.statOutput(prePath); !exists {
			continue
		}
		ownedByOther, err := r.isVideoPathOwnedByOther(ctx, prePath)
		if err != nil {
			return true, err
		}
		if ownedByOther {
			continue
		}
		prevCodec := item.Codec
		item.Codec = ""
		skip, err := r.claimOutput(ctx, prePath, "")
		if skip || err != nil {
			r.output.release()
			return true, err
		}
		r.output.release()
		item.Codec = prevCodec
	}
	return false, nil
}

func (r *trackRun) classicVideoCandidates(ctx context.Context, set publishStage) (*amcore.ClassicDispatch, []musicVideoCandidate, error) {
	d, item := r.d, &r.item
	maxAttempts := r.maxAttempts()
	resolver, ok := d.wrapper.(classicDispatchResolver)
	if !ok || d.wrapper == nil {
		return nil, nil, errors.New("music video download requires a logged-in native Apple Music engine")
	}
	set(domain.ItemResolving, "Selecting music video stream", nil)
	selectStart := time.Now()
	disp, _, derr := retryValue(ctx, maxAttempts, retryBackoff, func(attempt int) (*amcore.ClassicDispatch, error) {
		attempts := clampAttempts(maxAttempts)
		d.setItemAttempt(ctx, r.reporter, item, "download", attempt, attempts, fmt.Sprintf("Dispatching music video (%d/%d)", attempt, attempts))
		return resolver.ClassicDispatch(amcore.WithRegion(ctx, r.target.storefront), r.song.ID)
	}, func(failure retryFailure) {
		d.setRetryFailure(ctx, r.reporter, item, "download", "music-video", failure)
		d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "dispatch_music_video", "m4v", failure)
	})
	r.timings.selectStream += time.Since(selectStart)
	if derr != nil {
		if errors.Is(derr, amcore.ErrNoClassicAssets) && r.slot != nil {
			return nil, nil, slotUnavailableError{err: fmt.Errorf("dispatch music video %s: %w", r.song.ID, derr)}
		}
		return nil, nil, fmt.Errorf("dispatch music video %s: %w", r.song.ID, derr)
	}
	if disp == nil || len(disp.Assets) == 0 {
		err := fmt.Errorf("dispatch music video %s: %w", r.song.ID, amcore.ErrNoClassicAssets)
		if r.slot != nil {
			return nil, nil, slotUnavailableError{err: err}
		}
		return nil, nil, err
	}
	var videos []amclassic.ClassicAsset
	for _, a := range disp.Assets {
		if a.IsVideo() && strings.TrimSpace(a.URL) != "" && a.HasKeyMaterial() {
			videos = append(videos, a)
		}
	}
	if len(videos) == 0 {
		err := fmt.Errorf("music video %s has no Classic video assets", r.song.ID)
		if r.slot != nil {
			return nil, nil, slotUnavailableError{err: err}
		}
		return nil, nil, err
	}
	videos = filterClassicVideoAssetsByMaxQuality(videos, d.cfg.Download.MusicVideoQuality)
	if len(videos) == 0 {
		err := fmt.Errorf("music video %s has no Classic video assets within %s cap", r.song.ID, classicVideoQuality(d.cfg.Download.MusicVideoQuality))
		if r.slot != nil {
			return nil, nil, slotUnavailableError{err: err}
		}
		return nil, nil, err
	}
	ordered, oerr := amclassic.OrderClassicAssets(videos, classicVideoQuality(d.cfg.Download.MusicVideoQuality), true)
	if oerr != nil {
		return nil, nil, fmt.Errorf("select music video quality: %w", oerr)
	}
	candidates := make([]musicVideoCandidate, 0, len(ordered))
	for _, asset := range ordered {
		candidates = append(candidates, musicVideoCandidate{
			asset:        asset,
			qualityLabel: musicVideoQualityLabel(asset.Flavor),
		})
	}
	return disp, candidates, nil
}

func (r *trackRun) videoFallback(ctx context.Context, requestedTier, prevTier, tier string, cause error) *domain.CodecFallback {
	if prevTier == "" || requestedTier == tier {
		return nil
	}
	d, item := r.d, &r.item
	reason := codecFailureReason(cause)
	pendingFallback := domain.NewCodecFallback(requestedTier, tier, reason)
	if prevTier == tier || classicQualityMaxHeight(prevTier) < classicQualityMaxHeight(tier) {
		return pendingFallback
	}
	logging.FromContext(ctx, d.logger).Debug("music video quality fallback",
		"job_id", r.job.ID, "item_id", item.ID, "adam_id", item.AdamID,
		"from_quality", prevTier, "to_quality", tier, "reason", reason)
	item.StatusMessage = fmt.Sprintf("Video quality %s failed; falling back to %s", prevTier, tier)
	_ = r.reporter.UpdateItem(ctx, item)
	_ = r.reporter.Event(ctx, domain.Event{
		JobID:   r.job.ID,
		ItemID:  item.ID,
		Type:    domain.EventCodecFallback,
		Phase:   tier,
		Message: item.StatusMessage,
		Payload: domain.MarshalEventPayload(*item, map[string]any{
			"from_codec": prevTier, "to_codec": tier, "requested_codec": requestedTier,
			"reason": reason, "is_downgrade": pendingFallback != nil && pendingFallback.IsDowngrade,
		}),
	})
	return pendingFallback
}

// Exhaust compatible HLS renditions before dispatching Classic, even when
// Classic might have a higher resolution than the next HLS candidate.
func (r *trackRun) runMusicVideo(ctx context.Context, set publishStage) error {
	d, item := r.d, &r.item
	r.song.Kind = applemusic.TypeVideo
	item.Kind = string(applemusic.TypeVideo)
	maxAttempts := r.maxAttempts()
	templateUsesCodec := r.videoTemplateUsesCodec()

	if done, err := r.adoptExistingVideo(ctx); done {
		return err
	}

	var (
		disp                    *amcore.ClassicDispatch
		source                  hlsVideoSource
		candidates              []musicVideoCandidate
		lastErr, retryableErr   error
		failedCheckpoints       []string
		requestedTier, prevTier string
	)
	needClassic := !d.cfg.Simulate.Enabled
	if d.cfg.Simulate.Enabled {
		tier := classicVideoQuality(d.cfg.Download.MusicVideoQuality)
		if tier == "best" {
			tier = "1080p"
		}
		candidates = []musicVideoCandidate{{
			asset: amclassic.ClassicAsset{
				Flavor:   tier,
				FileSize: estimatedMediaBytes(r.song.DurationInMillis, 4_000_000),
			},
			qualityLabel: musicVideoQualityLabel(tier),
			simulated:    true,
		}}
	} else {
		source, candidates, lastErr = r.hlsVideoCandidates(ctx, set)
		if lastErr != nil {
			if ctx.Err() != nil || isAccountFatalError(lastErr) {
				return lastErr
			}
			logging.FromContext(ctx, d.logger).Warn("HLS music video unavailable; trying Classic", "adam_id", item.AdamID, "error", lastErr)
		}
	}

	for i := 0; i < len(candidates) || needClassic; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if needClassic && i == len(candidates) {
			needClassic = false
			var classic []musicVideoCandidate
			var err error
			disp, classic, err = r.classicVideoCandidates(ctx, set)
			if err != nil {
				if ctx.Err() != nil || isAccountFatalError(err) {
					return err
				}
				return errors.Join(err, lastErr)
			}
			slices.SortStableFunc(classic, func(a, b musicVideoCandidate) int { return b.height() - a.height() })
			candidates = append(candidates, classic...)
		}

		cand := candidates[i]
		tier := cand.qualityLabel
		if i == 0 {
			requestedTier = tier
		} else {
			prevTier = candidates[i-1].qualityLabel
		}
		if cand.variant != nil {
			handled, err := r.tryHLSVariant(ctx, set, source, *cand.variant, requestedTier, prevTier, lastErr)
			if handled {
				if err == nil {
					for _, cp := range failedCheckpoints {
						r.media.discardCheckpoint(r.owner, cp)
					}
				}
				return err
			}
			lastErr = err
			continue
		}
		item.Codec = "m4v"
		if cand.simulated {
			item.Codec = "h264"
		}
		item.QualityLabel = ""
		item.BitDepth, item.SampleRate, item.Bitrate = 0, 0, 0
		item.ALACDamage = nil
		item.CodecFallback = nil
		item.Progress.ResetForAttempt()

		pendingFallback := r.videoFallback(ctx, requestedTier, prevTier, tier, lastErr)
		var trackKeys map[string]amclassic.TrackKey
		if !cand.simulated {
			var kerr error
			trackKeys, kerr = disp.DeriveKeys(cand.asset, true)
			if kerr != nil {
				lastErr = fmt.Errorf("derive music video keys (%s): %w", cand.asset.Flavor, kerr)
				if !isNonRetryableError(lastErr) {
					retryableErr = lastErr
				}
				continue
			}
			if _, hasVideo := trackKeys["video"]; !hasVideo {
				lastErr = fmt.Errorf("music video asset %q missing video track key", cand.asset.Flavor)
				continue
			}
			r.syncVideoMetadata(ctx, enrichMusicVideoFromAsset(r.song, disp.Title, cand.asset))
		}

		info := selectedMediaInfo{
			MediaURI:   cand.asset.URL,
			CodecID:    classicCodecID(cand.asset),
			SampleRate: cand.asset.SampleRate(),
			Bandwidth:  cand.asset.BitRate(),
			Classic: &classicMediaInfo{
				flavor:       cand.asset.Flavor,
				fileSize:     cand.asset.FileSize,
				md5:          cand.asset.MD5,
				chunks:       cand.asset.Chunks,
				trackKeys:    trackKeys,
				isVideo:      true,
				qualityLabel: tier,
				sampleRate:   cand.asset.SampleRate(),
			},
		}
		d.setItemQuality(ctx, r.reporter, item, 0, info.SampleRate, info.Bandwidth)
		_ = r.reporter.Event(ctx, domain.Event{
			JobID:  r.job.ID,
			ItemID: item.ID,
			Type:   domain.EventCodecSelected,
			Phase:  tier,
			Payload: domain.MarshalEventPayload(*item, map[string]any{
				"codec_id": info.CodecID, "sample_rate": info.SampleRate, "bitrate": info.Bandwidth,
				"quality": tier, "attempt": item.Attempt, "max_attempts": item.MaxAttempts,
			}),
		})

		initialCodec := item.Codec
		outPath, perr := r.resolveVideoOutputPath(ctx, initialCodec, tier)
		if perr != nil {
			return perr
		}

		if !templateUsesCodec || cand.simulated {
			skipped, cerr := r.claimVideoOutput(ctx, outPath, tier)
			if cerr != nil {
				r.output.release()
				if ctx.Err() != nil || errors.Is(cerr, db.ErrPathTaken) {
					return cerr
				}
				lastErr = cerr
				if !isNonRetryableError(cerr) {
					retryableErr = cerr
				}
				continue
			}
			if skipped {
				r.output.release()
				for _, cp := range failedCheckpoints {
					r.media.discardCheckpoint(r.owner, cp)
				}
				return nil
			}
			r.startEnrich(ctx)
		}

		estimated := estimatedMediaBytes(r.song.DurationInMillis, info.Bandwidth)
		if cand.asset.FileSize > 0 {
			estimated = cand.asset.FileSize
		}
		selected := selectedDownloadMedia{
			info:           info,
			songID:         r.song.ID,
			estimatedBytes: estimated,
		}
		var keys keyPrefetch
		checkpointKey := outPath

		// Fetch phase through unified inFlight/download/disk-pressure/progressGate pipeline.
		fetchCap := clampAttempts(maxAttempts) - r.fetchRetriesUsed
		fetched, fetchAttempts, fetchErr := retryValue(ctx, fetchCap, retryBackoff, func(n int) (selectedDownloadMedia, error) {
			dlCtx := ctx
			if n == fetchCap {
				_, dlCtx = withFinalAttemptCaps(ctx)
			}
			d.setItemAttempt(ctx, r.reporter, item, "download", n, fetchCap, fmt.Sprintf("Downloading music video %s (%d/%d)", tier, n, fetchCap))
			dlStart := time.Now()
			res, err := d.downloadSelectedEnhancedMediaWithBackend(dlCtx, r.media, selected, initialCodec, r.owner, checkpointKey, &keys, set, r.downloadMeter(ctx, strings.ToUpper(initialCodec)+" download"))
			r.timings.download += time.Since(dlStart)
			return res, err
		}, func(failure retryFailure) {
			if r.output.held() && outPath != "" {
				r.media.discardOutput(outPath)
			}
			d.setRetryFailure(ctx, r.reporter, item, "download", tier, failure)
			d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "download", tier, failure)
		})
		r.fetchRetriesUsed += fetchAttempts - 1
		if fetchErr != nil {
			r.output.release()
			if isLocalStorageFatalError(fetchErr) {
				return wrapLocalStorageError(fetchErr)
			}
			if ctx.Err() != nil || isAccountFatalError(fetchErr) {
				return fetchErr
			}
			failedCheckpoints = append(failedCheckpoints, checkpointKey)
			d.reportCodecFailed(ctx, r.reporter, r.job, *item, tier, "download", fetchCap, fetchAttempts, fetchErr)
			lastErr = fetchErr
			if !isNonRetryableError(fetchErr) {
				retryableErr = fetchErr
			}
			continue
		}
		if fetchAttempts > 1 {
			r.gate.flush(ctx)
			d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "download", tier, fetchAttempts)
		}

		// When the output path template names {Codec}, probe the encrypted MP4
		// sample entry (sinf/frma) now to resolve "h264"/"hevc" and claim/adopt
		// BEFORE decrypting so overwrite_existing=false is strictly honored.
		attemptCodec := initialCodec
		if templateUsesCodec && !cand.simulated {
			probed := probeEncryptedVideoCodec(fetched.rawPath)
			attemptCodec = probed
			item.Codec = probed
			finalPath, rerr := r.resolveVideoOutputPath(ctx, probed, tier)
			if rerr != nil {
				cleanupResumableDownload(fetched.rawPath)
				fetched.release()
				return rerr
			}
			skipped, cerr := r.claimVideoOutput(ctx, finalPath, tier)
			if cerr != nil {
				r.output.release()
				cleanupResumableDownload(fetched.rawPath)
				fetched.release()
				if ctx.Err() != nil || errors.Is(cerr, db.ErrPathTaken) {
					return cerr
				}
				lastErr = cerr
				if !isNonRetryableError(cerr) {
					retryableErr = cerr
				}
				continue
			}
			if skipped {
				cleanupResumableDownload(fetched.rawPath)
				fetched.release()
				r.output.release()
				for _, cp := range failedCheckpoints {
					r.media.discardCheckpoint(r.owner, cp)
				}
				return nil
			}
			outPath = finalPath
			r.startEnrich(ctx)

			// Belt-and-suspenders: if DecryptMP4Stream discovers a different
			// video codec than the pre-decrypt probe, re-claim before commit.
			fetched.reclaimVideoOutput = func(reclaimCtx context.Context, detectedCodec string) (string, bool, error) {
				if detectedCodec == "" || detectedCodec == attemptCodec {
					return outPath, false, nil
				}
				newPath, nerr := r.resolveVideoOutputPath(reclaimCtx, detectedCodec, tier)
				if nerr != nil {
					return "", false, nerr
				}
				if filepath.Clean(newPath) == filepath.Clean(outPath) {
					return outPath, false, nil
				}
				item.Codec = detectedCodec
				r.output.release()
				skip, cerr := r.claimOutput(reclaimCtx, newPath, tier)
				if cerr != nil {
					return "", false, cerr
				}
				outPath = newPath
				return newPath, skip, nil
			}
		}

		replaceOldPath := ""
		var replaceOldInfo os.FileInfo
		if r.target.replace && r.target.fixedPath != "" && filepath.Clean(r.target.fixedPath) != filepath.Clean(outPath) {
			replaceOldPath = r.target.fixedPath
			replaceOldInfo = r.target.fixedPathInfo
		}

		// Decrypt, verify, tag (with stik=6 + embedded cover), and commit phase.
		adoptedOnReclaim := false
		_, decryptAttempts, decryptErr := retryValue(ctx, maxAttempts, retryBackoff, func(n int) (struct{}, error) {
			attempts := clampAttempts(maxAttempts)
			d.setItemAttempt(ctx, r.reporter, item, "decrypt", n, attempts, fmt.Sprintf("Decrypting music video %s (%d/%d)", tier, n, attempts))
			awaitEnrich := func(waitCtx context.Context) (trackLyrics, []byte, error) {
				return r.awaitEnrichWithPause(waitCtx, fetched.pauseNetWait)
			}
			err := d.downloadEnhancedCodec(ctx, r.job, item, r.song, attemptCodec, awaitEnrich, outPath, fetched, &keys, r.reporter, set, &r.timings)
			if errors.Is(err, errVideoAdoptedOnReclaim) {
				// Adopting an existing file on reclaim is a terminal success;
				// return nil so retryValue never retries and overwrites it.
				adoptedOnReclaim = true
				return struct{}{}, nil
			}
			return struct{}{}, err
		}, func(failure retryFailure) {
			if r.output.held() && outPath != "" {
				r.media.discardOutput(outPath)
			}
			d.setRetryFailure(ctx, r.reporter, item, "decrypt", tier, failure)
			d.emitRetryEvent(ctx, r.reporter, r.job.ID, item, "decrypt", tier, failure)
		})

		if ctx.Err() == nil {
			cleanupResumableDownload(fetched.rawPath)
		}
		fetched.release()
		keys.end()

		if adoptedOnReclaim {
			r.output.release()
			for _, cp := range failedCheckpoints {
				r.media.discardCheckpoint(r.owner, cp)
			}
			return nil
		}
		if decryptErr != nil {
			r.output.release()
			if isLocalStorageFatalError(decryptErr) {
				return wrapLocalStorageError(decryptErr)
			}
			if ctx.Err() != nil || errors.Is(decryptErr, db.ErrPathTaken) || isAccountFatalError(decryptErr) {
				return decryptErr
			}
			d.reportCodecFailed(ctx, r.reporter, r.job, *item, tier, "decrypt", maxAttempts, decryptAttempts, decryptErr)
			lastErr = decryptErr
			if !isNonRetryableError(decryptErr) {
				retryableErr = decryptErr
			}
			continue
		}
		if decryptAttempts > 1 {
			d.emitRecoveredEvent(ctx, r.reporter, r.job.ID, item, "decrypt", tier, decryptAttempts)
		}

		for _, cp := range failedCheckpoints {
			r.media.discardCheckpoint(r.owner, cp)
		}
		if !d.cfg.Simulate.Enabled && len(d.cfg.Download.MusicVideoSubtitleFiles) > 0 {
			extractClassicMVSubtitleSidecars(ctx, outPath, d.cfg.Download.MusicVideoSubtitleFiles, d)
		}
		r.finishSupersededOutput(ctx, replaceOldPath, replaceOldInfo, outPath)

		outCodec := firstNonEmpty(item.Codec, attemptCodec)
		outCodecName := strings.ToUpper(outCodec)
		item.CodecFallback = pendingFallback
		item.QualityLabel = firstNonEmpty(item.QualityLabel, tier)
		r.quality = firstNonEmpty(r.quality, item.QualityLabel)
		switch {
		case pendingFallback != nil:
			item.StatusMessage = fmt.Sprintf("Music video completed after fallback to %s (%s)", tier, outCodecName)
		case fetchAttempts > 1 || decryptAttempts > 1:
			item.StatusMessage = fmt.Sprintf("Music video completed (%s, %s; %d/%d attempts)", outCodecName, tier, fetchAttempts, decryptAttempts)
		default:
			item.StatusMessage = fmt.Sprintf("Music video completed (%s, %s)", outCodecName, tier)
		}
		d.persistTerminal(ctx, r.reporter, item, func() domain.Event {
			return domain.Event{
				JobID:   r.job.ID,
				ItemID:  item.ID,
				Type:    domain.EventItemCompleted,
				Message: item.StatusMessage,
				Payload: domain.MarshalEventPayload(*item, map[string]any{
					"codec": outCodec, "quality": tier,
					"download_attempts": fetchAttempts, "decrypt_attempts": decryptAttempts,
					"max_attempts": clampAttempts(maxAttempts),
				}),
			}
		})
		r.cover = nil
		r.output.release()
		return nil
	}

	if lastErr == nil {
		lastErr = fmt.Errorf("music video %s download failed", r.song.ID)
	}
	if retryableErr != nil && isNonRetryableError(lastErr) {
		return retryableErr
	}
	return lastErr
}
