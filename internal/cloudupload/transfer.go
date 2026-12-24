package cloudupload

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/db"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

type batchSongCatalog interface {
	SongsBatch(ctx context.Context, storefront string, ids []string) (map[string]applemusic.Song, error)
}

type batchISRCCatalog interface {
	SongsByISRCBatch(ctx context.Context, storefront string, isrcs []string) (map[string][]applemusic.Song, error)
}

func isCatalogNotFound(err error) bool {
	if applemusic.IsNotFound(err) {
		return true
	}
	msg := err.Error()
	return strings.HasPrefix(msg, "not found:") || strings.HasPrefix(msg, "album not found:")
}

func classifyTargetSong(song applemusic.Song) (id, reason string) {
	switch {
	case playable(song):
		return song.ID, "target_catalog_playable"
	case song.DurationInMillis <= 0 && song.EnhancedHLS == "":
		return "", "target_catalog_placeholder"
	default:
		return "", "target_catalog_unconfirmed"
	}
}

func playable(song applemusic.Song) bool {
	return song.ID != "" && !song.IsMusicVideo() && song.DurationInMillis > 0 && song.EnhancedHLS != "" && !strings.HasSuffix(song.EnhancedHLS, ".m4p")
}

// Equal evidence for distinct IDs must never depend on AMP result order.
func matchISRC(src applemusic.Song, candidates []applemusic.Song) (string, bool) {
	best, id, tie := -1, "", false
	for _, song := range candidates {
		if !playable(song) {
			continue
		}
		diff := song.DurationInMillis - src.DurationInMillis
		if src.DurationInMillis > 0 && (diff > 2000 || diff < -2000) {
			continue
		}
		score := 0
		if song.ContentRating == src.ContentRating {
			score += 4
		}
		if !song.IsCompilation {
			score += 2
		}
		if src.AlbumName != "" && strings.EqualFold(src.AlbumName, song.AlbumName) {
			score++
		}
		if score > best {
			best, id, tie = score, song.ID, false
		} else if score == best && id != song.ID {
			tie = true
		}
	}
	if tie {
		return "", true
	}
	return id, false
}

func (s *Service) target(ctx context.Context, sf string, src applemusic.Song) (string, string, error) {
	song, err := s.deps.Catalog.SongMetadata(ctx, sf, src.ID)
	reason := "target_catalog_missing"
	if err != nil {
		if !isCatalogNotFound(err) {
			return "", "", err
		}
	} else {
		id, r := classifyTargetSong(song)
		if id != "" {
			return id, r, nil
		}
		reason = r
	}
	if src.ISRC != "" {
		candidates, err := s.deps.Catalog.SongsByISRC(ctx, sf, src.ISRC)
		if err != nil && !applemusic.IsNotFound(err) {
			return "", "", err
		}
		id, ambiguous := matchISRC(src, candidates)
		if ambiguous {
			return "", "target_catalog_ambiguous", nil
		}
		if id != "" {
			return id, "target_catalog_isrc", nil
		}
	}
	return "", reason, nil
}

type resolvedTarget struct {
	id        string
	reason    string
	idChecked bool
}

// resolveTargets probes target storefront availability for every playable-source
// candidate track using a 3-tier batch pipeline while preserving identical
// per-track classification semantics to target():
//  1. Album transfers fetch the target album once to resolve shared track IDs
//     (and identify in-album placeholders) in a single HTTP request.
//  2. Remaining unchecked track IDs are queried in bulk via SongsBatch (or
//     deduplicated SongMetadata fallback).
//  3. Remaining unresolved tracks with an ISRC are queried in bulk via
//     SongsByISRCBatch (chunked at Apple's 25-ISRC limit, or deduplicated
//     SongsByISRC fallback) and disambiguated with matchISRC.
func (s *Service) resolveTargets(ctx context.Context, srcURL applemusic.ParsedURL, targetSF string, tracks []applemusic.Song) ([]resolvedTarget, error) {
	results := make([]resolvedTarget, len(tracks))
	active := make([]int, 0, len(tracks))
	for idx, song := range tracks {
		if song.ID == "" || song.IsMusicVideo() {
			continue
		}
		results[idx].reason = "target_catalog_missing"
		active = append(active, idx)
	}
	if len(active) == 0 {
		return results, nil
	}
	if len(active) == 1 && srcURL.Type == applemusic.TypeSong {
		idx := active[0]
		id, reason, err := s.target(ctx, targetSF, tracks[idx])
		if err != nil {
			return nil, err
		}
		results[idx] = resolvedTarget{id: id, reason: reason, idChecked: true}
		return results, nil
	}

	// Tier 1: Album-level 1-shot lookup in target storefront.
	if srcURL.Type == applemusic.TypeAlbum && srcURL.ID != "" {
		targetAlbum, err := s.deps.Catalog.Album(ctx, targetSF, srcURL.ID)
		if err != nil {
			if !isCatalogNotFound(err) {
				return nil, err
			}
		} else {
			byID := make(map[string]applemusic.Song, len(targetAlbum.Tracks))
			for _, tr := range targetAlbum.Tracks {
				if tr.ID != "" {
					byID[tr.ID] = tr
				}
			}
			for _, idx := range active {
				if ts, ok := byID[tracks[idx].ID]; ok {
					id, reason := classifyTargetSong(ts)
					results[idx] = resolvedTarget{id: id, reason: reason, idChecked: true}
				}
			}
		}
	}

	// Tier 2: Batch song ID lookup for any tracks not yet checked via Tier 1.
	var uncheckedIDs []string
	seenID := make(map[string]struct{})
	for _, idx := range active {
		if results[idx].idChecked {
			continue
		}
		id := tracks[idx].ID
		if _, dup := seenID[id]; dup {
			continue
		}
		seenID[id] = struct{}{}
		uncheckedIDs = append(uncheckedIDs, id)
	}
	if len(uncheckedIDs) > 0 {
		var found map[string]applemusic.Song
		if batcher, ok := s.deps.Catalog.(batchSongCatalog); ok {
			var err error
			found, err = batcher.SongsBatch(ctx, targetSF, uncheckedIDs)
			if err != nil {
				return nil, err
			}
		} else {
			found = make(map[string]applemusic.Song, len(uncheckedIDs))
			for _, id := range uncheckedIDs {
				song, err := s.deps.Catalog.SongMetadata(ctx, targetSF, id)
				if err != nil {
					if !isCatalogNotFound(err) {
						return nil, err
					}
					continue
				}
				found[id] = song
			}
		}
		for _, idx := range active {
			if results[idx].idChecked {
				continue
			}
			results[idx].idChecked = true
			if ts, ok := found[tracks[idx].ID]; ok {
				id, reason := classifyTargetSong(ts)
				results[idx].id = id
				results[idx].reason = reason
			} else {
				results[idx].reason = "target_catalog_missing"
			}
		}
	}

	// Tier 3: Batch ISRC fallback for tracks still unresolved after ID checks.
	var (
		validISRCs []string
		seenISRC   = make(map[string]struct{})
		rawISRCs   []string
		seenRaw    = make(map[string]struct{})
	)
	for _, idx := range active {
		if results[idx].id != "" || tracks[idx].ISRC == "" {
			continue
		}
		if code, ok := ampapi.NormalizeISRC(tracks[idx].ISRC); ok {
			if _, dup := seenISRC[code]; !dup {
				seenISRC[code] = struct{}{}
				validISRCs = append(validISRCs, code)
			}
		} else {
			raw := tracks[idx].ISRC
			if _, dup := seenRaw[raw]; !dup {
				seenRaw[raw] = struct{}{}
				rawISRCs = append(rawISRCs, raw)
			}
		}
	}

	var isrcCandidates map[string][]applemusic.Song
	if len(validISRCs) > 0 {
		if batcher, ok := s.deps.Catalog.(batchISRCCatalog); ok {
			var err error
			isrcCandidates, err = batcher.SongsByISRCBatch(ctx, targetSF, validISRCs)
			if err != nil {
				return nil, err
			}
		} else {
			isrcCandidates = make(map[string][]applemusic.Song, len(validISRCs))
			for _, code := range validISRCs {
				songs, err := s.deps.Catalog.SongsByISRC(ctx, targetSF, code)
				if err != nil && !applemusic.IsNotFound(err) {
					return nil, err
				}
				isrcCandidates[code] = songs
			}
		}
	}

	var rawCandidates map[string][]applemusic.Song
	if len(rawISRCs) > 0 {
		rawCandidates = make(map[string][]applemusic.Song, len(rawISRCs))
		for _, raw := range rawISRCs {
			songs, err := s.deps.Catalog.SongsByISRC(ctx, targetSF, raw)
			if err != nil && !applemusic.IsNotFound(err) {
				return nil, err
			}
			rawCandidates[raw] = songs
		}
	}

	for _, idx := range active {
		if results[idx].id != "" || tracks[idx].ISRC == "" {
			continue
		}
		var candidates []applemusic.Song
		if code, ok := ampapi.NormalizeISRC(tracks[idx].ISRC); ok {
			candidates = isrcCandidates[code]
		} else {
			candidates = rawCandidates[tracks[idx].ISRC]
		}
		id, ambiguous := matchISRC(tracks[idx], candidates)
		if ambiguous {
			results[idx].id = ""
			results[idx].reason = "target_catalog_ambiguous"
		} else if id != "" {
			results[idx].id = id
			results[idx].reason = "target_catalog_isrc"
		}
	}
	return results, nil
}

func codec(q QualityMode) string {
	if q == QualityLosslessALAC {
		return "alac"
	}
	return "aac"
}

func catalogKey(sf, id string, q QualityMode) string { return "song:" + sf + ":" + id + ":" + codec(q) }

// LocalSongPath is the read-only path shared by dry runs and the local bridge.
func LocalSongPath(ctx context.Context, store *db.Store, id, codec string) (string, error) {
	files, err := store.CompletedSongFiles(ctx, id)
	if err != nil {
		return "", err
	}
	for _, f := range files {
		if f.Codec != codec {
			continue
		}
		info, err := os.Stat(f.Path)
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return f.Path, nil
		}
		if err != nil && !os.IsNotExist(err) {
			return "", err
		}
	}
	return "", nil
}

func (s *Service) source(ctx context.Context, url applemusic.ParsedURL, account string) (applemusic.Collection, error) {
	cat := s.deps.Catalog
	switch url.Type {
	case applemusic.TypeSong:
		song, err := cat.SongMetadata(ctx, url.Storefront, url.ID)
		return applemusic.Collection{Name: song.Name, Artist: song.ArtistName, ArtworkURL: song.ArtworkURL, Tracks: []applemusic.Song{song}}, err
	case applemusic.TypeAlbum:
		return cat.Album(ctx, url.Storefront, url.ID)
	case applemusic.TypePlaylist:
		if applemusic.IsLibraryPlaylistID(url.ID) {
			reader, ok := cat.(interface {
				LibraryPlaylist(ctx context.Context, mediaUserToken, libraryPlaylistID string) (applemusic.Collection, error)
			})
			if !ok {
				return applemusic.Collection{}, ErrInvalidRequest
			}
			if account == "" {
				return applemusic.Collection{}, ErrNoSourceAccount
			}
			tok, err := s.token(ctx, account)
			if err != nil {
				return applemusic.Collection{}, err
			}
			return reader.LibraryPlaylist(ctx, tok, url.ID)
		}
		var tok string
		if strings.HasPrefix(url.ID, "pl.u-") && account != "" {
			if t, err := s.token(ctx, account); err == nil {
				tok = t
			}
		}
		return cat.Playlist(ctx, url.Storefront, url.ID, tok)
	default:
		return applemusic.Collection{}, ErrInvalidRequest
	}
}

func (s *Service) plan(ctx context.Context, r TransferRequest, start bool) (TransferPreview, []applemusic.Song, error) {
	p := TransferPreview{AccountID: r.AccountID, SourceURL: r.URL, Warnings: []string{}, Items: []TransferPreviewItem{}, Quality: cmp.Or(r.Quality, QualityStrictAAC), LocalCopy: cmp.Or(r.LocalCopy, LocalCopyTempOnly), CatalogPolicy: cmp.Or(r.CatalogPolicy, CatalogPreferTarget)}
	target, err := s.account(ctx, r.AccountID)
	if err != nil {
		return p, nil, err
	}
	url, err := applemusic.ParseURL(r.URL, applemusic.AlbumTrackModeSong)
	if err != nil || !applemusic.ValidStorefront(url.Storefront) || !applemusic.ValidStorefront(target.Region) ||
		p.Quality != QualityStrictAAC && p.Quality != QualityLosslessALAC ||
		p.LocalCopy != LocalCopyTempOnly && p.LocalCopy != LocalCopyKeepLocal ||
		p.CatalogPolicy != CatalogPreferTarget && p.CatalogPolicy != CatalogForceUpload ||
		r.TargetPlaylistID != "" && r.CreatePlaylistName != "" {
		return p, nil, ErrInvalidRequest
	}
	p.TargetStorefront, p.SourceStorefront = target.Region, url.Storefront
	accounts, err := s.deps.Accounts.List(ctx)
	if err != nil {
		return p, nil, err
	}
	for _, a := range accounts {
		if active(a) && a.Region == url.Storefront {
			p.SourceAccountID = a.ID
			break
		}
	}
	if p.SourceAccountID == "" {
		if start {
			return p, nil, ErrNoSourceAccount
		}
		p.Warnings = append(p.Warnings, fmt.Sprintf("No active account serves source storefront %s. Transfer cannot start.", url.Storefront))
	}
	if p.Quality == QualityLosslessALAC {
		p.Warnings = append(p.Warnings, "Direct lossless ALAC upload is unofficial and may be incompatible with Apple Music clients.")
	}
	if start {
		if _, err := s.token(ctx, r.AccountID); err != nil {
			return p, nil, err
		}
	}
	collection, err := s.source(ctx, url, p.SourceAccountID)
	if err != nil {
		return p, nil, err
	}
	p.Title, p.ArtistName, p.ArtworkURL = collection.Name, collection.Artist, collection.ArtworkURL
	var targets []resolvedTarget
	if p.CatalogPolicy == CatalogPreferTarget {
		targets, err = s.resolveTargets(ctx, url, p.TargetStorefront, collection.Tracks)
		if err != nil {
			return p, nil, err
		}
	}
	for idx, song := range collection.Tracks {
		i := TransferPreviewItem{Position: idx + 1, SongID: song.ID, ISRC: song.ISRC, Title: song.Name, ArtistName: song.ArtistName, AlbumName: song.AlbumName, DurationMS: song.DurationInMillis, Reason: "force_upload"}
		switch {
		case song.ID == "" || song.IsMusicVideo():
			i.PlannedAction, i.Reason = "unavailable", "unsupported_source"
		default:
			if p.CatalogPolicy == CatalogPreferTarget {
				i.TargetCatalogID, i.Reason = targets[idx].id, targets[idx].reason
			}
			switch {
			case i.TargetCatalogID != "":
				i.PlannedAction = "catalog_add"
			case song.DurationInMillis <= 0 && song.EnhancedHLS == "":
				i.PlannedAction, i.Reason = "unavailable", "source_unavailable"
			default:
				i.PlannedAction = "upload"
				if !r.AllowDuplicate && !start {
					hit, ok, err := s.deps.Store.CloudUpload(ctx, p.AccountID, catalogKey(p.SourceStorefront, song.ID, p.Quality))
					if err != nil {
						return p, nil, err
					}
					if ok {
						i.PlannedAction, i.Reason, i.ExistingCloudID, i.ExistingUniversalID = "reuse_existing", "ledger_match", hit.CloudID, hit.UniversalID
					}
				}
				if p.LocalCopy == LocalCopyKeepLocal && i.PlannedAction == "upload" {
					i.LocalPath, err = LocalSongPath(ctx, s.deps.Store, song.ID, codec(p.Quality))
					if err != nil {
						return p, nil, err
					}
					if i.LocalPath != "" {
						p.Summary.LocalReuse++
					}
				}
			}
		}
		p.Summary.Total++
		switch i.PlannedAction {
		case "catalog_add":
			p.Summary.CatalogAdd++
		case "upload":
			p.Summary.Upload++
		case "reuse_existing":
			p.Summary.ReuseExisting++
		case "unavailable":
			p.Summary.Unavailable++
		}
		p.Items = append(p.Items, i)
	}
	return p, collection.Tracks, nil
}

func (s *Service) PreviewTransfer(ctx context.Context, r TransferRequest) (TransferPreview, error) {
	p, _, err := s.plan(ctx, r, false)
	return p, err
}

func (s *Service) StartTransfer(ctx context.Context, r TransferRequest) (JobDetail, error) {
	p, songs, err := s.plan(ctx, r, true)
	if err != nil {
		return JobDetail{}, err
	}
	opts := JobOptions{Quality: p.Quality, LocalCopy: p.LocalCopy, CatalogPolicy: p.CatalogPolicy, AllowDuplicate: r.AllowDuplicate, TargetPlaylistID: r.TargetPlaylistID, CreatePlaylistName: r.CreatePlaylistName}
	j := JobDetail{JobSummary: JobSummary{Kind: JobKindTransfer, AccountID: p.AccountID, TargetStorefront: p.TargetStorefront, SourceURL: r.URL, SourceStorefront: p.SourceStorefront, Title: p.Title, ArtistName: p.ArtistName, ArtworkURL: p.ArtworkURL, Options: opts, ResolvedPlaylistID: r.TargetPlaylistID}}
	for _, plan := range p.Items {
		i := JobItem{SourceKind: "catalog_song", SourceRef: plan.SongID, SourceStorefront: p.SourceStorefront, ISRC: plan.ISRC, Title: plan.Title, ArtistName: plan.ArtistName, AlbumName: plan.AlbumName, DurationMS: plan.DurationMS, Reason: plan.Reason, TargetCatalogID: plan.TargetCatalogID, DedupeKey: catalogKey(p.SourceStorefront, plan.SongID, p.Quality)}
		if plan.PlannedAction == "unavailable" {
			i.Status, i.Outcome = ItemSkipped, OutcomeSkipped
		}
		j.Items = append(j.Items, i)
	}
	return s.enqueue(ctx, j, jobInput{Songs: songs})
}
