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
// collision disambiguation when path-modifying output rules are active.
// *db.Store satisfies this interface directly.
type AlbumDirChecker interface {
	FindAlbumDirOwner(ctx context.Context, dir, excludeAlbumID string) (string, error)
	HasAlbumFilesInDir(ctx context.Context, albumID, dir string) (bool, error)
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

func (r *albumDirRegistry) acquire(key, albumID string) func() {
	if r == nil || key == "" || albumID == "" {
		return func() {}
	}
	c := r.claims[key]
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
	}
}

func normalizeAlbumDirKey(downloadsDir, dir string) string {
	rel := dir
	if downloadsDir != "" {
		if r, err := filepath.Rel(filepath.Clean(downloadsDir), filepath.Clean(dir)); err == nil && r != "." && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			rel = r
		}
	}
	return strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(rel)), "/"))
}

// SetRules attaches the live processing-rule manager to Downloader.
func (d *Downloader) SetRules(mgr *outputrule.Manager) {
	d.rules = mgr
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

func songOutputMetadata(song applemusic.Song) outputrule.OutputMetadata {
	return outputrule.OutputMetadata{
		Title:       song.Name,
		Artist:      song.ArtistName,
		Album:       song.AlbumName,
		AlbumArtist: firstNonEmpty(song.AlbumArtist, song.ArtistName),
		Genre:       firstGenre(song.GenreNames),
	}
}

func applyOutputToSongForPaths(pipeline *outputrule.Pipeline, song applemusic.Song) applemusic.Song {
	if !pipeline.AffectsPaths() {
		return song
	}
	raw := songOutputMetadata(song)
	out := pipeline.ApplyOutputForPaths(raw)
	if out == raw {
		return song
	}
	cp := song
	if out.Title != raw.Title {
		cp.Name = out.Title
	}
	if out.Artist != raw.Artist {
		cp.ArtistName = out.Artist
		cp.Artists = nil
	}
	if out.Album != raw.Album {
		cp.AlbumName = out.Album
	}
	if out.AlbumArtist != raw.AlbumArtist {
		cp.AlbumArtist = out.AlbumArtist
		cp.AlbumArtists = nil
	}
	return cp
}

func applyOutputToAlbumForPaths(pipeline *outputrule.Pipeline, album applemusic.Collection) applemusic.Collection {
	if !pipeline.AffectsPaths() {
		return album
	}
	raw := outputrule.OutputMetadata{
		Album:       album.Name,
		AlbumArtist: album.Artist,
		Genre:       firstGenre(album.GenreNames),
	}
	out := pipeline.ApplyOutputForPaths(raw)
	if out == raw {
		return album
	}
	cp := album
	if out.Album != raw.Album {
		cp.Name = out.Album
	}
	if out.AlbumArtist != raw.AlbumArtist {
		cp.Artist = out.AlbumArtist
		cp.Artists = nil
	}
	return cp
}

func libraryFoldersReferenceAlbumID(pattern string) bool {
	segments := strings.Split(pattern, "/")
	if len(segments) < 2 {
		return false
	}
	for _, seg := range segments[:len(segments)-1] {
		if pathformat.References(seg, "AlbumId") {
			return true
		}
	}
	return false
}

// preparePlacements applies output-stage path rules and automatic [AlbumId]
// folder collision disambiguation to every library placement in resolved.
// Callers must invoke the returned release function when the job finishes.
func (d *Downloader) preparePlacements(ctx context.Context, resolved *resolvedCollection) func() {
	if resolved == nil || len(resolved.Placements) == 0 {
		return func() {}
	}
	pipeline := d.activeRules
	if !pipeline.AffectsPaths() {
		return func() {}
	}

	type resolvedAlbumPath struct {
		album  applemusic.Collection
		suffix string
	}
	byAlbum := make(map[string]resolvedAlbumPath)
	var releases []func()

	needCollisionGuard := pipeline.AffectsAlbumPath() && !libraryFoldersReferenceAlbumID(d.cfg.Download.LibraryPathFormat)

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
			suffix := ""
			if needCollisionGuard && albumID != "" {
				var rel func()
				suffix, rel = d.resolveAlbumCollision(ctx, pathAlbum)
				releases = append(releases, rel)
			}
			cached = resolvedAlbumPath{album: pathAlbum, suffix: suffix}
			byAlbum[key] = cached
		}
		albumCopy := cached.album
		p.PathAlbum = &albumCopy
		p.AlbumFolderSuffix = cached.suffix
	}

	return func() {
		for _, fn := range releases {
			if fn != nil {
				fn()
			}
		}
	}
}

// resolveAlbumCollision checks whether candidateDir for album is already owned
// by a different Apple Music AlbumID (either in-flight in albumDirClaims or
// persisted in SQLite files). On collision—or when album already has tracked
// files inside the disambiguated folder—it returns " [<AlbumID>]" and acquires
// an in-memory claim on the chosen directory.
func (d *Downloader) resolveAlbumCollision(ctx context.Context, album applemusic.Collection) (string, func()) {
	candidateDir := libraryAlbumDirFor(d.cfg, album, "")
	suffix := " [" + album.ID + "]"
	disambigDir := libraryAlbumDirFor(d.cfg, album, suffix)
	candKey := normalizeAlbumDirKey(d.cfg.Download.DownloadsDir, candidateDir)
	disambigKey := normalizeAlbumDirKey(d.cfg.Download.DownloadsDir, disambigDir)

	if d.albumDirClaims == nil {
		d.albumDirClaims = newAlbumDirRegistry()
	}
	d.albumDirClaims.mu.Lock()
	defer d.albumDirClaims.mu.Unlock()

	collidedWith := ""
	if existing := d.albumDirClaims.claims[candKey]; existing != nil && existing.albumID != album.ID {
		collidedWith = existing.albumID
	}
	if collidedWith == "" && d.albumDirChecker != nil {
		owner, err := d.albumDirChecker.FindAlbumDirOwner(ctx, candidateDir, album.ID)
		if err != nil {
			logging.FromContext(ctx, d.logger).Warn("album folder collision lookup failed; continuing without disambiguation",
				"album_id", album.ID, "dir", candidateDir, "error", err)
		} else if owner != "" {
			collidedWith = owner
		}
	}
	if collidedWith != "" {
		logging.FromContext(ctx, d.logger).Info("album folder collision detected; appending album id",
			"album_id", album.ID, "colliding_album_id", collidedWith, "dir", disambigDir)
		return suffix, d.albumDirClaims.acquire(disambigKey, album.ID)
	}

	// Keep subsequent tracks of an already-disambiguated album in the same folder
	// even if the originally colliding album was later removed.
	if d.albumDirChecker != nil {
		if has, err := d.albumDirChecker.HasAlbumFilesInDir(ctx, album.ID, disambigDir); err == nil && has {
			return suffix, d.albumDirClaims.acquire(disambigKey, album.ID)
		}
	}
	return "", d.albumDirClaims.acquire(candKey, album.ID)
}

// tagRuleRuntime carries per-track runtime audio metadata passed into tags-stage
// processing rules.
type tagRuleRuntime struct {
	codec      string
	quality    string
	alacBroken string
	alacDamage *domain.ALACDamage
	bitDepth   int
	sampleRate int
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
		Raw:         raw,
		Transformed: transformed,
		ReleaseDate: firstNonEmpty(song.AlbumRelease, song.ReleaseDate),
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
	rawMeta := songOutputMetadata(song)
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

	titleSort := tagMeta.Title
	artistSort := tagMeta.Artist
	albumSort := tagMeta.Album
	albumArtistSort := tagMeta.AlbumArtist

	ts := outputrule.TagSet{
		Title:           tagMeta.Title,
		Artist:          artist,
		Album:           tagMeta.Album,
		AlbumArtist:     albumArtist,
		Composer:        song.ComposerName,
		Genre:           tagMeta.Genre,
		Date:            firstNonEmpty(song.AlbumRelease, song.ReleaseDate),
		Copyright:       song.Copyright,
		Publisher:       song.RecordLabel,
		TitleSort:       titleSort,
		ArtistSort:      artistSort,
		AlbumSort:       albumSort,
		AlbumArtistSort: albumArtistSort,
		ComposerSort:    song.ComposerName,
		Custom: map[string]string{
			"PERFORMER":   tagMeta.Artist,
			"RELEASETIME": song.ReleaseDate,
			"ISRC":        song.ISRC,
			"LABEL":       song.RecordLabel,
			"UPC":         song.UPC,
		},
	}
	if pipeline.AffectsTags() {
		pipeline.ApplyTags(&ts, buildTagRuleContext(rawMeta, tagMeta, song, rt))
	}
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
