package cloudupload

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

func (s *Service) libraryItems(ctx context.Context, src LibraryUploadSource) ([]JobItem, error) {
	kind := map[string]domain.ResourceKind{"albums": domain.ResourceAlbum, "playlists": domain.ResourcePlaylist}[src.Kind]
	if kind == "" || src.ID == "" {
		return nil, ErrInvalidRequest
	}
	files, err := s.deps.Store.ListFiles(ctx, kind, src.ID)
	if err != nil {
		return nil, err
	}
	var ids []string
	paths := map[string]string{}
	for _, f := range files {
		if f.AudioState == domain.AudioDone && f.Path != "" && paths[f.SongID] == "" {
			paths[f.SongID] = domain.ResolveStoredPath(s.deps.Store.DownloadsDir(), f.Path)
			ids = append(ids, f.SongID)
		}
	}
	if len(src.SongIDs) > 0 {
		ids = src.SongIDs
	}
	var items []JobItem
	for _, id := range ids {
		if paths[id] == "" {
			return nil, fmt.Errorf("%w: no completed file for %s", ErrInvalidRequest, id)
		}
		items = append(items, JobItem{SourceKind: "library_song", SourceRef: id, LocalPath: paths[id]})
	}
	return items, nil
}

func (s *Service) StartUpload(ctx context.Context, r UploadRequest) (JobDetail, error) {
	var j JobDetail
	a, err := s.account(ctx, r.AccountID)
	if err != nil {
		return j, err
	}
	if (len(r.Paths) == 0) == (r.Library == nil) || r.Quality != "" && r.Quality != QualityVerbatim {
		return j, ErrInvalidRequest
	}
	j.AccountID, j.TargetStorefront, j.Kind = r.AccountID, a.Region, JobKindUploadFiles
	j.Options = JobOptions{Quality: QualityVerbatim, AllowDuplicate: r.AllowDuplicate, StrictMP4Padding: r.StrictMP4Padding}
	if r.Library != nil {
		j.Kind = JobKindUploadLibrary
		j.Items, err = s.libraryItems(ctx, *r.Library)
		if err != nil {
			return JobDetail{}, err
		}
	} else {
		for _, path := range r.Paths {
			j.Items = append(j.Items, JobItem{SourceKind: "local_file", SourceRef: path, LocalPath: path})
		}
	}
	if len(j.Items) == 0 {
		return JobDetail{}, ErrInvalidRequest
	}
	if len(r.ItemMetadata) > 0 && len(r.ItemMetadata) != len(j.Items) {
		return JobDetail{}, ErrInvalidRequest
	}
	for k := range j.Items {
		i := &j.Items[k]
		if err := validateFile(i.LocalPath, r.StrictMP4Padding); err != nil {
			return JobDetail{}, err
		}
		switch {
		case k < len(r.DisplayNames) && strings.TrimSpace(r.DisplayNames[k]) != "":
			i.Title = strings.TrimSpace(r.DisplayNames[k])
		case len(j.Items) == 1 && strings.TrimSpace(r.DisplayName) != "":
			i.Title = strings.TrimSpace(r.DisplayName)
		default:
			i.Title = filepath.Base(i.LocalPath)
		}
	}
	if title := strings.TrimSpace(r.JobTitle); title != "" {
		j.Title = title
	} else {
		j.Title = j.Items[0].Title
	}
	return s.enqueue(ctx, j, jobInput{
		Metadata:        r.Metadata,
		ItemMetadata:    r.ItemMetadata,
		ArtworkPath:     r.ArtworkPath,
		ArtworkFallback: r.ArtworkFallback,
		Cleanup:         r.CleanupPathsAfterDone,
	})
}

func readLimited(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, ErrInvalidRequest
	}
	if info.Size() > maxBytes {
		return nil, ErrFileTooLarge
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, info.Size()+1)
	n, err := io.ReadFull(f, buf)
	if n > int(info.Size()) || int64(n) > maxBytes {
		return nil, ErrFileTooLarge
	}
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

func override[T any](dst *T, value *T) {
	if value != nil {
		*dst = *value
	}
}

func applyMetadata(m *cloudlibrary.UploadMetadata, o *MetadataOverride) {
	if o == nil {
		return
	}
	override(&m.Title, o.Title)
	override(&m.Artist, o.Artist)
	override(&m.Album, o.Album)
	override(&m.AlbumArtist, o.AlbumArtist)
	override(&m.Composer, o.Composer)
	override(&m.Genre, o.Genre)
	override(&m.Comment, o.Comment)
	override(&m.Year, o.Year)
	override(&m.TrackNumber, o.TrackNumber)
	override(&m.TrackCount, o.TrackCount)
	override(&m.DiscNumber, o.DiscNumber)
	override(&m.DiscCount, o.DiscCount)
	override(&m.Compilation, o.Compilation)
}

func isStaleCloudJobErr(err error) bool {
	return errors.Is(err, db.ErrJobNotFound) || errors.Is(err, db.ErrCloudJobAccountMismatch)
}

// The claimant is fixed for a run. AccountID follows the job row, while a
// client is usable only for the account whose lock and credentials it holds.
type uploadRun struct {
	*Service
	*JobDetail
	claimant string
	bound    string
	client   CloudClient
	unlock   func()
	delta    cloudlibrary.TrackDelta
}

func (r *uploadRun) checkpoint(ctx context.Context, i *JobItem, status ItemStatus) error {
	i.Status, i.UpdatedAt = status, time.Now().UTC()
	owner, err := r.deps.Store.SaveCloudItemResolved(context.WithoutCancel(ctx), r.claimant, *i)
	if err != nil {
		return err
	}
	r.AccountID = owner
	r.invalidate()
	return nil
}

func (r *uploadRun) bind(ctx context.Context) error {
	if r.client != nil && r.bound == r.AccountID {
		return nil
	}
	if r.unlock != nil {
		r.unlock()
		r.unlock, r.client = nil, nil
	}
	unlock, err := r.lock(ctx, r.AccountID)
	if err != nil {
		return err
	}
	cl, rev, err := r.Service.client(ctx, r.AccountID)
	if err == nil && r.Kind == JobKindTransfer {
		_, err = r.token(ctx, r.AccountID)
	}
	// A replacement still owns the same library. Never confirm an item
	// against cached tracks from the old client.
	delta := cloudlibrary.TrackDelta{IsDelta: true}
	if err == nil && r.bound == "" {
		delta, err = r.reconcile(ctx, cl, r.AccountID, rev)
	}
	if err != nil {
		unlock()
		return err
	}
	r.bound, r.client, r.unlock, r.delta = r.AccountID, cl, unlock, delta
	return nil
}

func (s *Service) execute(ctx context.Context, j *JobDetail, in jobInput) error {
	if j.Kind == JobKindTransfer && len(in.Songs) != len(j.Items) {
		return ErrInvalidRequest
	}
	r := uploadRun{Service: s, JobDetail: j, claimant: j.AccountID}
	if err := r.bind(ctx); err != nil {
		return err
	}
	defer func() {
		if r.unlock != nil {
			r.unlock()
		}
	}()
	var first error
	changed := false
	defer func() {
		if changed {
			s.refresh(ctx, j.AccountID)
		}
	}()
	for k := range j.Items {
		if err := ctx.Err(); err != nil {
			return err
		}
		i := &j.Items[k]
		if i.Status == ItemCompleted || i.Status == ItemSkipped {
			continue
		}
		i.Error = ""
		status := ItemChecking
		if i.Status == ItemUploadedUnconfirmed || i.Status == ItemCleanupFailed {
			status = i.Status
		}
		if err := r.checkpoint(ctx, i, status); err != nil {
			changed = changed && !isStaleCloudJobErr(err)
			return err
		}
		if err := r.bind(ctx); err != nil {
			return err
		}
		err := r.process(ctx, i, in)
		status = ItemCompleted
		if err != nil {
			if isStaleCloudJobErr(err) {
				changed = false
				return err
			}
			if r.client == nil { // Rebinding failed before upload. Stop the entire batch.
				return err
			}
			i.Error = err.Error()
			if first == nil {
				first = err
			}
			status = ItemFailed
			switch {
			case i.Status == ItemUploadedUnconfirmed || i.Status == ItemCleanupFailed:
				status = i.Status
				changed = true
			case ctx.Err() != nil:
				status = ItemCancelled
			}
		} else if i.Outcome != OutcomeReusedExisting {
			changed = true
		}
		if err = r.checkpoint(ctx, i, status); err != nil {
			if isStaleCloudJobErr(err) {
				changed = false
			}
			return err
		}
	}
	if first != nil {
		return first
	}
	if j.ResolvedPlaylistID != "" || j.Options.CreatePlaylistName != "" {
		if err := r.bind(ctx); err != nil {
			return err
		}
		changed = true
		return s.appendPlaylist(ctx, j)
	}
	return nil
}

func confirm(ctx context.Context, cl CloudClient, d cloudlibrary.TrackDelta, i *JobItem) error {
	lookup := func(tracks []cloudlibrary.TrackItem) bool {
		for _, t := range tracks {
			if t.CloudID == i.CloudID && t.UniversalID != "" {
				i.UniversalID, i.Outcome = t.UniversalID, OutcomeUploaded
				return true
			}
		}
		return false
	}
	if lookup(d.Tracks) {
		return nil
	}
	if d.IsDelta {
		all, _, err := cl.ListTracks(ctx)
		if err != nil {
			return err
		}
		if lookup(all) {
			return nil
		}
	}
	return fmt.Errorf("cloud track %d still awaiting confirmation", i.CloudID)
}

func (r *uploadRun) process(ctx context.Context, i *JobItem, in jobInput) error {
	s, j := r.Service, r.JobDetail
	if i.Status == ItemUploadedUnconfirmed {
		return confirm(ctx, r.client, r.delta, i)
	}
	if i.Status == ItemCleanupFailed {
		if _, err := r.client.DeleteTracks(ctx, []uint32{i.CloudID}, cloudlibrary.DeleteEverywhere); err != nil {
			return err
		}
		i.CloudID = 0
		if err := r.checkpoint(ctx, i, ItemChecking); err != nil {
			return err
		}
	}
	if i.TargetCatalogID != "" {
		tok, err := s.token(ctx, j.AccountID)
		if err != nil {
			return err
		}
		i.UniversalID, err = s.deps.Catalog.AddToLibrary(ctx, tok, "songs", i.TargetCatalogID)
		if err == nil {
			i.Outcome = OutcomeCatalogAdded
		}
		return err
	}
	var audio []byte
	var err error
	path := i.LocalPath
	if j.Kind != JobKindTransfer {
		audio, err = readLimited(path, MaxUploadFileBytes)
		if err != nil {
			return err
		}
		i.DedupeKey = fmt.Sprintf("file:%x", sha256.Sum256(audio))
	}
	if !j.Options.AllowDuplicate {
		hit, ok, err := s.deps.Store.CloudJobUpload(ctx, j.ID, r.claimant, i.DedupeKey)
		if err != nil {
			return err
		}
		if ok {
			i.CloudID, i.UniversalID, i.Outcome = hit.CloudID, hit.UniversalID, OutcomeReusedExisting
			i.Title, i.AlbumName, i.ArtistName, i.Format, i.Codec = hit.Title, hit.AlbumName, hit.ArtistName, hit.Format, hit.Codec
			return nil
		}
	}
	var song applemusic.Song
	if j.Kind == JobKindTransfer {
		song = in.Songs[i.Position-1]
		if err := r.checkpoint(ctx, i, ItemDownloading); err != nil {
			return err
		}
		var cleanup func()
		path, cleanup, err = s.acquire(ctx, j, i, song)
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil {
			return err
		}
		audio, err = readLimited(path, MaxUploadFileBytes)
		if err != nil {
			return err
		}
	}
	req, err := probeAudio(path, audio, j.Options.StrictMP4Padding)
	if err != nil {
		return err
	}
	m := &req.Metadata
	i.Codec = map[uint32]string{cloudlibrary.CodecAAC: "aac", cloudlibrary.CodecALAC: "alac", cloudlibrary.CodecMP3: "mp3", cloudlibrary.CodecFLAC: "flac"}[m.AudioCodec]
	if j.Kind == JobKindTransfer {
		if i.Codec != codec(j.Options.Quality) {
			return ErrUnsupportedFormat
		}
		m.Title, m.Artist, m.Album, m.AlbumArtist = song.Name, song.ArtistName, song.AlbumName, song.AlbumArtist
		m.TrackNumber, m.TrackCount, m.DiscNumber, m.DiscCount = song.TrackNumber, song.TrackCount, song.DiscNumber, song.DiscCount
		m.Genre, m.Composer, m.Year, m.Compilation = song.PrimaryGenre, song.ComposerName, year(song.ReleaseDate), song.IsCompilation
		if url := cmp.Or(song.ArtworkURL, song.AlbumArtworkURL, j.ArtworkURL); url != "" && len(req.Artwork) == 0 {
			req.Artwork, err = s.deps.Catalog.FetchCover(ctx, []string{url}, "jpg", "1200x1200")
			if err != nil {
				return err
			}
		}
	}
	applyMetadata(m, in.Metadata)
	if idx := i.Position - 1; idx >= 0 && idx < len(in.ItemMetadata) {
		applyMetadata(m, in.ItemMetadata[idx])
	}
	if in.ArtworkPath != "" && (!in.ArtworkFallback || len(req.Artwork) == 0) {
		req.Artwork, err = readLimited(in.ArtworkPath, MaxUploadArtworkBytes)
		if err != nil {
			return err
		}
	}
	req.Artwork, err = normalizeArtwork(req.Artwork)
	if err != nil {
		return err
	}
	if strings.TrimSpace(m.Title) == "" {
		return fmt.Errorf("%w: missing title tag or metadata override", ErrInvalidRequest)
	}
	i.Title, i.ArtistName, i.AlbumName, i.DurationMS, i.Format = m.Title, m.Artist, m.Album, m.DurationMS, string(m.Format)
	if err = r.checkpoint(ctx, i, ItemUploading); err != nil {
		return err
	}
	if err = r.bind(ctx); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	result, err := r.client.Upload(ctx, req)
	if err != nil {
		var partial *cloudlibrary.PartialUploadError
		if errors.As(err, &partial) {
			switch {
			case partial.AudioUploaded:
				i.Status, i.CloudID, i.UploadedBytes = ItemUploadedUnconfirmed, partial.CloudID, len(audio)
			case !partial.CleanedUp:
				i.Status, i.CloudID = ItemCleanupFailed, partial.CloudID
			}
		}
		return err
	}
	i.CloudID, i.UniversalID, i.UploadedBytes, i.Outcome = result.CloudID, result.UniversalID, result.UploadedBytes, OutcomeUploaded
	return nil
}

func (s *Service) acquire(ctx context.Context, j *JobDetail, i *JobItem, song applemusic.Song) (string, func(), error) {
	c := codec(j.Options.Quality)
	if j.Options.LocalCopy == LocalCopyKeepLocal && s.deps.LocalLibrary != nil {
		r, err := s.deps.LocalLibrary.EnsureLocalSong(ctx, LocalSongRequest{Storefront: j.SourceStorefront, Song: song, Codec: c})
		if err != nil {
			return "", nil, err
		}
		if !r.FallbackTempOnly {
			i.LocalPath = r.Path
			return r.Path, nil, nil
		}
		reason := cmp.Or(r.FallbackReason, "fallback_temp_only")
		if !strings.Contains(i.Reason, reason) {
			i.Reason += "; " + reason
		}
	}
	if s.deps.Media == nil {
		return "", nil, ErrAccountUnavailable
	}
	root := ""
	if s.deps.TempDir != nil {
		root = s.deps.TempDir()
	}
	dir, err := os.MkdirTemp(root, "cloud-song-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		if err := os.RemoveAll(dir); err != nil {
			s.deps.Logger.Warn("remove cloud temp directory", "err", err)
		}
	}
	r, err := s.deps.Media.FetchSongToDir(ctx, FetchSongRequest{Storefront: j.SourceStorefront, Song: song, Codec: c, Dir: dir})
	return r.Path, cleanup, err
}
