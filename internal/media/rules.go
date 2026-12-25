package media

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
	"amdl/internal/outputrule"
	"amdl/internal/pathformat"
)

// AlbumDirChecker queries persisted album file ownership for automatic folder
// collision disambiguation and sticky folder resolution across rule changes.
// *db.Store satisfies this interface directly.
type AlbumDirChecker interface {
	FindAlbumDirOwner(ctx context.Context, dir, excludeAlbumID string) (string, error)
	HasAlbumFilesInDir(ctx context.Context, albumID, dir string) (bool, error)
	AlbumExistingFilePath(ctx context.Context, albumID string) (string, error)
}

type albumDirClaim struct {
	albumID string
	refs    int
}

// albumDirRegistry coordinates in-flight album directory claims across
// concurrent jobs so two same-name albums downloading simultaneously never
// collide before their first file row commits to SQLite.
type albumDirRegistry struct {
	mu     sync.Mutex
	claims map[string]*albumDirClaim
}

func newAlbumDirRegistry() *albumDirRegistry {
	return &albumDirRegistry{claims: map[string]*albumDirClaim{}}
}

// tryClaim atomically claims key for albumID if unoccupied or already owned by
// albumID. Returns (nil, false) when another album currently holds key so one
// album can never increment or leak another album's reference count.
func (r *albumDirRegistry) tryClaim(key, albumID string) (func(), bool) {
	if r == nil || key == "" || albumID == "" {
		return func() {}, true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.claims[key]
	if c != nil && c.albumID != albumID {
		return nil, false
	}
	if c == nil {
		c = &albumDirClaim{albumID: albumID}
		r.claims[key] = c
	}
	c.refs++
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			cur := r.claims[key]
			if cur == nil || cur.albumID != albumID {
				return
			}
			cur.refs--
			if cur.refs <= 0 {
				delete(r.claims, key)
			}
		})
	}, true
}

func normalizeAlbumDirKey(downloadsDir, dir string) string {
	rel := dir
	if downloadsDir != "" {
		if r, err := filepath.Rel(filepath.Clean(downloadsDir), filepath.Clean(dir)); err == nil && r != "." && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			rel = r
		}
	}
	return pathformat.FoldPath(rel)
}

// SetRules attaches the live processing-rule manager to Downloader.
func (d *Downloader) SetRules(mgr *outputrule.Manager) {
	d.rules = mgr
}

// LibraryOwnerLookup resolves which signed-in account owns a cached Apple
// Music library item (e.g. an uploaded song i.* or library album l.*).
type LibraryOwnerLookup interface {
	AppleLibraryItemOwner(ctx context.Context, kind, itemID string) (accountID string, found bool, err error)
}

// SetLibraryOwnerLookup attaches the cached Apple library owner lookup so
// personal library reads/downloads stay pinned to their owning account.
func (d *Downloader) SetLibraryOwnerLookup(lookup LibraryOwnerLookup) {
	d.libraryOwnerLookup = lookup
}

// SetAlbumDirChecker attaches the database-backed folder ownership checker
// used for automatic [AlbumId] collision disambiguation.
func (d *Downloader) SetAlbumDirChecker(checker AlbumDirChecker) {
	d.albumDirChecker = checker
}

func (d *Downloader) currentRules() *outputrule.Pipeline {
	if d == nil {
		return nil
	}
	if d.rules != nil {
		return d.rules.Pipeline()
	}
	return d.activeRules
}

type albumTrackCountCtxKey struct{}

func withAlbumTrackCount(ctx context.Context, count int) context.Context {
	if count <= 0 {
		return ctx
	}
	return context.WithValue(ctx, albumTrackCountCtxKey{}, count)
}

func albumTrackCountFromContext(ctx context.Context) int {
	if ctx == nil {
		return 0
	}
	if n, ok := ctx.Value(albumTrackCountCtxKey{}).(int); ok && n > 0 {
		return n
	}
	return 0
}

func albumCompilationFlag(album applemusic.Collection) bool {
	if len(album.Tracks) == 0 {
		return false
	}
	for _, tr := range album.Tracks {
		if !tr.IsCompilation {
			return false
		}
	}
	return true
}

func songOutputMetadata(song applemusic.Song, albumTrackCount int) outputrule.OutputMetadata {
	// The album folder cannot use a track's own date. Keep the same input for
	// filename and tag templates even when the album date is unavailable.
	release := song.AlbumRelease
	if song.AlbumID == "" && release == "" {
		release = song.ReleaseDate
	}
	return outputrule.OutputMetadata{
		Artists: song.Artists, AlbumArtists: song.AlbumArtists,
		Genres: song.GenreNames, AudioTraits: song.AudioTraits,
		AlbumID: song.AlbumID, ReleaseDate: release,
		ContentRating:      song.ContentRating,
		IsCompilation:      song.IsCompilation,
		AppleDigitalMaster: song.AppleDigitalMaster,
		HasLyrics:          song.HasLyrics,
		AlbumTrackCount:    albumTrackCount,
		TrackNumber:        song.TrackNumber,
		TrackCount:         song.TrackCount,
		DiscNumber:         song.DiscNumber,
		DiscCount:          song.DiscCount,
		ArtistSort:         song.ArtistName, AlbumArtistSort: firstNonEmpty(song.AlbumArtist, song.ArtistName),
		Title:       song.Name,
		Artist:      song.ArtistName,
		Album:       song.AlbumName,
		AlbumArtist: firstNonEmpty(song.AlbumArtist, song.ArtistName),
		Genre:       firstGenre(song.GenreNames),
	}
}

func applyOutputToSongForPaths(pipeline *outputrule.Pipeline, song applemusic.Song) applemusic.Song {
	return applyOutputToSongForPathsWithAlbumCount(pipeline, song, 0)
}

func applyOutputToSongForPathsWithAlbumCount(pipeline *outputrule.Pipeline, song applemusic.Song, albumTrackCount int) applemusic.Song {
	if !pipeline.AffectsPaths() {
		return song
	}
	raw := songOutputMetadata(song, albumTrackCount)
	out := pipeline.ApplyOutputForPaths(raw)

	cp := song
	if out.Title != raw.Title {
		cp.Name = out.Title
	}
	if out.Artist != raw.Artist {
		cp.ArtistName = out.Artist
		cp.Artists = out.Artists
	}
	if out.Album != raw.Album {
		cp.AlbumName = out.Album
	}
	if out.AlbumArtist != raw.AlbumArtist {
		cp.AlbumArtist = out.AlbumArtist
		cp.AlbumArtists = out.AlbumArtists
	} else if cp.AlbumArtist == "" && out.Artist != raw.Artist {
		// Preserve the raw display fallback for {AlbumArtist} when rules only
		// rewrote track artist and the track has no dedicated album artist.
		cp.AlbumArtist = raw.AlbumArtist
	}
	return cp
}

func applyOutputToAlbumForPaths(pipeline *outputrule.Pipeline, album applemusic.Collection) applemusic.Collection {
	if !pipeline.AffectsPaths() {
		return album
	}
	raw := outputrule.OutputMetadata{
		AlbumArtists:    album.Artists,
		AlbumArtistSort: album.Artist,
		AlbumID:         album.ID,
		ReleaseDate:     album.ReleaseDate,
		IsCompilation:   albumCompilationFlag(album),
		AlbumTrackCount: album.TrackCount,
		Album:           album.Name,
		AlbumArtist:     album.Artist,
		Genre:           firstGenre(album.GenreNames),
	}
	out := pipeline.ApplyOutputForPaths(raw)

	cp := album
	if out.Album != raw.Album {
		cp.Name = out.Album
	}
	if out.AlbumArtist != raw.AlbumArtist {
		cp.Artist = out.AlbumArtist
		cp.Artists = out.AlbumArtists
	}
	return cp
}

// deriveExistingAlbumDirs recovers the album's cover, track-base, and artist
// directories from one persisted tracked file path under DownloadsDir so
// toggling processing rules or resetting covers/tracks never splits covers from
// existing audio files (including multi-disc albums with disc subfolders).
func deriveExistingAlbumDirs(cfg config.Config, existingFile string) (coverDir, trackDir, artistDir string, ok bool) {
	if existingFile == "" || cfg.Download.DownloadsDir == "" {
		return "", "", "", false
	}
	downloads := filepath.Clean(cfg.Download.DownloadsDir)
	rel, err := filepath.Rel(downloads, filepath.Clean(existingFile))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", "", "", false
	}
	dirRel := filepath.ToSlash(filepath.Dir(rel))
	if dirRel == "." || dirRel == "" {
		return "", "", "", false
	}
	dirParts := strings.Split(dirRel, "/")

	segments := strings.Split(cfg.Download.LibraryPathFormat, "/")
	if len(segments) < 2 {
		return "", "", "", false
	}
	dirSegments := segments[:len(segments)-1]
	// Accept exact template folder depth, or +1 when a disc subfolder was appended.
	if len(dirParts) < len(dirSegments) || len(dirParts) > len(dirSegments)+1 {
		return "", "", "", false
	}
	if len(dirParts) == len(dirSegments)+1 && cfg.Download.DiscFolderFormat == "" {
		return "", "", "", false
	}
	albumIdx, artistIdx := len(dirSegments)-1, -1
	for i, seg := range dirSegments {
		if !strings.Contains(seg, "{") && !strings.EqualFold(dirParts[i], safeName(seg)) {
			// Static prefix changed (e.g. library/ -> music/); follow the new template.
			return "", "", "", false
		}
		if pathformat.References(seg, "AlbumName", "AlbumId") {
			albumIdx = i
		}
		if pathformat.References(seg, "AlbumArtist", "PrimaryAlbumArtist") {
			artistIdx = i
		}
	}
	trackDir = filepath.Join(append([]string{downloads}, dirParts[:len(dirSegments)]...)...)
	coverDir = filepath.Join(append([]string{downloads}, dirParts[:albumIdx+1]...)...)
	if artistIdx >= 0 {
		artistDir = filepath.Join(append([]string{downloads}, dirParts[:artistIdx+1]...)...)
	}
	return coverDir, trackDir, artistDir, true
}

// preparePlacements applies output-stage path rules, sticky existing-directory
// resolution, and automatic [AlbumId] folder collision disambiguation to every
// library placement in resolved. Callers must invoke the returned release
// function when the job finishes.
func (d *Downloader) preparePlacements(ctx context.Context, resolved *resolvedCollection) (func(), error) {
	if resolved == nil || len(resolved.Placements) == 0 {
		return func() {}, nil
	}
	pipeline := d.activeRules
	if !pipeline.AffectsPaths() && d.albumDirChecker == nil {
		return func() {}, nil
	}

	type resolvedAlbumPath struct {
		album             applemusic.Collection
		suffix            string
		existingCoverDir  string
		existingTrackDir  string
		existingArtistDir string
	}
	byAlbum := make(map[string]resolvedAlbumPath)
	var releases []func()
	releaseAll := func() {
		for _, fn := range releases {
			if fn != nil {
				fn()
			}
		}
	}

	// A previous job may have claimed the plain folder with a rule that is
	// now disabled. Ownership outlives the rule, even across restarts.
	needCollisionGuard := d.albumDirChecker != nil || pipeline.AffectsAlbumPath()

	for i := range resolved.Placements {
		p := &resolved.Placements[i]
		p.PathRules = pipeline
		albumID := p.Album.ID
		key := albumID
		if key == "" {
			key = p.Album.Artist + "\x00" + p.Album.Name
		}
		cached, ok := byAlbum[key]
		if !ok {
			pathAlbum := applyOutputToAlbumForPaths(pipeline, p.Album)
			entry := resolvedAlbumPath{album: pathAlbum}

			// First check whether this album already has tracked files on disk
			// under the current library template structure so covers and re-runs
			// stay in the established directory even when rules are toggled.
			pinned := false
			if albumID != "" && d.albumDirChecker != nil {
				existingFile, err := d.albumDirChecker.AlbumExistingFilePath(ctx, albumID)
				if err != nil {
					releaseAll()
					return nil, fmt.Errorf("lookup existing album directory for %s: %w", albumID, err)
				}
				if cov, trk, art, ok := deriveExistingAlbumDirs(d.cfg, existingFile); ok {
					entry.existingCoverDir = cov
					entry.existingTrackDir = trk
					entry.existingArtistDir = art
					if d.albumDirClaims != nil {
						covKey := normalizeAlbumDirKey(d.cfg.Download.DownloadsDir, cov)
						if rel, claimed := d.albumDirClaims.tryClaim(covKey, albumID); claimed {
							releases = append(releases, rel)
						}
					}
					pinned = true
				}
			}

			if !pinned && needCollisionGuard && albumID != "" {
				suffix, rel, err := d.resolveAlbumCollision(ctx, pathAlbum)
				if err != nil {
					releaseAll()
					return nil, err
				}
				entry.suffix = suffix
				releases = append(releases, rel)
			}
			cached = entry
			byAlbum[key] = cached
		}
		albumCopy := cached.album
		p.PathAlbum = &albumCopy
		p.AlbumFolderSuffix = cached.suffix
		p.ExistingCoverDir = cached.existingCoverDir
		p.ExistingTrackDir = cached.existingTrackDir
		p.ExistingArtistDir = cached.existingArtistDir
	}

	return releaseAll, nil
}

// resolveAlbumCollision selects a collision-free album cover directory for
// album across both persisted SQLite files and concurrent in-flight jobs. It
// tries the clean directory first, then appends " [<AlbumID>]" (and
// " [<AlbumID>-2]", ... on rare secondary collisions) without holding the
// global registry lock across SQLite queries.
func (d *Downloader) resolveAlbumCollision(ctx context.Context, album applemusic.Collection) (string, func(), error) {
	if d.albumDirClaims == nil {
		d.albumDirClaims = newAlbumDirRegistry()
	}
	const maxCollisionAttempts = 1000
	var firstCollidedWith string

	for attempt := range maxCollisionAttempts {
		var suffix string
		switch attempt {
		case 0:
			suffix = ""
		case 1:
			suffix = " [" + album.ID + "]"
		default:
			suffix = fmt.Sprintf(" [%s-%d]", album.ID, attempt)
		}
		candDir, _ := libraryCoverDirsFor(d.cfg, album, suffix)
		candKey := normalizeAlbumDirKey(d.cfg.Download.DownloadsDir, candDir)

		if d.albumDirChecker != nil {
			owner, err := d.albumDirChecker.FindAlbumDirOwner(ctx, candDir, album.ID)
			if err != nil {
				return "", nil, fmt.Errorf("check album folder collision for %s (%s): %w", album.ID, candDir, err)
			}
			if owner != "" {
				if firstCollidedWith == "" {
					firstCollidedWith = owner
				}
				continue
			}
		}

		rel, claimed := d.albumDirClaims.tryClaim(candKey, album.ID)
		if !claimed {
			if firstCollidedWith == "" {
				firstCollidedWith = "in-flight"
			}
			continue
		}

		// Re-check DB once after claiming in memory to close the window where
		// another album released its claim and committed a file between the
		// pre-check and tryClaim.
		if d.albumDirChecker != nil {
			owner, err := d.albumDirChecker.FindAlbumDirOwner(ctx, candDir, album.ID)
			if err != nil {
				rel()
				return "", nil, fmt.Errorf("re-check album folder collision for %s (%s): %w", album.ID, candDir, err)
			}
			if owner != "" {
				rel()
				if firstCollidedWith == "" {
					firstCollidedWith = owner
				}
				continue
			}
		}

		if suffix != "" {
			logging.FromContext(ctx, d.logger).Info("album folder collision detected; appending album id",
				"album_id", album.ID, "colliding_album_id", firstCollidedWith, "dir", candDir)
		}
		return suffix, rel, nil
	}
	return "", nil, fmt.Errorf("could not find collision-free album folder for %s after %d attempts", album.ID, maxCollisionAttempts)
}

// tagRuleRuntime carries per-track runtime audio metadata passed into tags-stage
// processing rules.
type tagRuleRuntime struct {
	codec           string
	quality         string
	alacBroken      string
	alacRepaired    string
	alacDamage      *domain.ALACDamage
	bitDepth        int
	sampleRate      int
	albumTrackCount int
}

func buildTagRuleContext(raw, transformed outputrule.OutputMetadata, song applemusic.Song, rt tagRuleRuntime) outputrule.TagContext {
	var frames, bad, formatStr, status string
	if rt.alacDamage.HasDamage() {
		status = "damaged"
		if rt.alacDamage.TotalFrames > 0 {
			frames = strconv.Itoa(rt.alacDamage.TotalFrames)
		}
		affected := max(rt.alacDamage.PatchedPackets, rt.alacDamage.DamagedEscapeFrames, len(rt.alacDamage.DamagedFrames))
		if affected > 0 {
			bad = strconv.Itoa(affected)
		}
	}
	if rt.bitDepth > 0 && rt.sampleRate > 0 {
		formatStr = fmt.Sprintf("%d/%d", rt.bitDepth, rt.sampleRate)
	}
	return outputrule.TagContext{
		BitDepth: rt.bitDepth, SampleRate: rt.sampleRate, Composer: song.ComposerName,
		Raw:         raw,
		Transformed: transformed,
		ReleaseDate: firstNonEmpty(song.AlbumRelease, song.ReleaseDate), TrackReleaseDate: song.ReleaseDate,
		RecordLabel: song.RecordLabel,
		ISRC:        song.ISRC,
		UPC:         song.UPC,
		Copyright:   song.Copyright,
		Codec:       rt.codec,
		Quality:     rt.quality,
		ALACBroken:  rt.alacBroken,
		ALACStatus:  status,
		ALACFrames:  frames,
		ALACBad:     bad,
		ALACFormat:  formatStr,
	}
}

// applyOutputRulesToTagSet runs output-stage (for tags) and tags-stage rules
// on a unified TagSet before container encoding.
func applyOutputRulesToTagSet(pipeline *outputrule.Pipeline, cfg config.DownloadConfig, song applemusic.Song, rt tagRuleRuntime) outputrule.TagSet {
	rawMeta := songOutputMetadata(song, rt.albumTrackCount)
	tagMeta := rawMeta
	if pipeline.AffectsTags() {
		tagMeta = pipeline.ApplyOutputForTags(rawMeta)
	}

	rawAlbumArtist := firstNonEmpty(song.AlbumArtist, song.ArtistName)
	artist := formatArtistList(song.ArtistName, song.Artists, cfg.ArtistSeparator)
	albumArtist := formatArtistList(rawAlbumArtist, song.AlbumArtists, cfg.ArtistSeparator)
	if tagMeta.Artist != rawMeta.Artist {
		artist = tagMeta.Artist
	}
	if tagMeta.AlbumArtist != rawMeta.AlbumArtist {
		albumArtist = tagMeta.AlbumArtist
	}

	tagMeta.Artist, tagMeta.AlbumArtist = artist, albumArtist
	ctx := buildTagRuleContext(rawMeta, tagMeta, song, rt)
	ts := ctx.Tags(song.ReleaseDate)
	pipeline.ApplyTags(&ts, ctx)
	return ts
}

// sortedCustomKeys returns ts.Custom keys in deterministic order for FLAC tags.
func sortedCustomKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
