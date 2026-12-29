package api

import (
	"cmp"
	"strings"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

func previewColors(c applemusic.ArtworkColors) domain.ArtworkColors {
	return domain.ArtworkColors{
		Bg:    strings.TrimSpace(c.BgColor),
		Text1: strings.TrimSpace(c.TextColor1),
		Text2: strings.TrimSpace(c.TextColor2),
		Text3: strings.TrimSpace(c.TextColor3),
		Text4: strings.TrimSpace(c.TextColor4),
	}
}

func (s *Server) rememberAlbumPreview(storefront, id string, album applemusic.Collection) {
	if s == nil || s.manager == nil || id == "" {
		return
	}
	s.manager.RememberPreview(jobs.JobMetadataTarget{
		Kind:       string(domain.ResourceAlbum),
		ID:         id,
		Storefront: storefront,
	}, jobs.JobMetadata{
		Storefront:        storefront,
		Title:             album.Name,
		ArtworkURL:        album.ArtworkURL,
		ArtistName:        album.Artist,
		ArtistID:          cmp.Or(album.ArtistID, applemusic.ArtistIDFromURL(album.ArtistURL)),
		ArtistURL:         album.ArtistURL,
		ReleaseDate:       album.ReleaseDate,
		Genre:             applemusic.PrimaryGenre(album.GenreNames),
		ContentRating:     album.ContentRating,
		ReleaseTrackCount: max(album.TrackCount, len(album.Tracks)),
		ArtworkColors:     previewColors(album.ArtworkColors),
	})
	for _, tr := range album.Tracks {
		if tr.IsMusicVideo() {
			s.rememberMusicVideoPreview(storefront, tr)
		}
	}
}

func (s *Server) rememberPlaylistPreview(storefront, id string, playlist applemusic.Collection) {
	if s == nil || s.manager == nil || id == "" {
		return
	}
	s.manager.RememberPreview(jobs.JobMetadataTarget{
		Kind:       string(domain.ResourcePlaylist),
		ID:         id,
		Storefront: storefront,
	}, jobs.JobMetadata{
		Storefront:    storefront,
		Title:         playlist.Name,
		ArtworkURL:    playlist.ArtworkURL,
		CuratorName:   playlist.Artist,
		ArtworkColors: previewColors(playlist.ArtworkColors),
	})
	for _, tr := range playlist.Tracks {
		if tr.IsMusicVideo() {
			s.rememberMusicVideoPreview(storefront, tr)
		} else {
			s.rememberSongAlbumPreview(storefront, tr)
		}
	}
}

func (s *Server) rememberMusicVideoPreview(storefront string, mv applemusic.Song) {
	if s == nil || s.manager == nil || mv.ID == "" {
		return
	}
	artURL, colors := mv.DisplayArtwork()
	s.manager.RememberPreview(jobs.JobMetadataTarget{
		Kind:       string(domain.ResourceMusicVideo),
		ID:         mv.ID,
		Storefront: storefront,
	}, jobs.JobMetadata{
		Storefront:    storefront,
		Title:         mv.Name,
		ArtworkURL:    artURL,
		ArtistName:    mv.ArtistName,
		ArtistID:      cmp.Or(mv.ArtistID, applemusic.ArtistIDFromURL(mv.ArtistURL)),
		ArtistURL:     mv.ArtistURL,
		AlbumName:     mv.AlbumName,
		ReleaseDate:   mv.ReleaseDate,
		Genre:         applemusic.PrimaryGenre(mv.GenreNames),
		DurationMS:    mv.DurationInMillis,
		ContentRating: mv.ContentRating,
		ArtworkColors: previewColors(colors),
	})
}

func (s *Server) rememberSongAlbumPreview(storefront string, song applemusic.Song) {
	if s == nil || s.manager == nil || song.AlbumID == "" || song.IsMusicVideo() {
		return
	}
	// A song download creates an album record run, so only the album's
	// authoritative title (never the song title) may prefill the job title.
	artURL, colors := song.DisplayArtwork()
	s.manager.RememberPreview(jobs.JobMetadataTarget{
		Kind:       string(domain.ResourceAlbum),
		ID:         song.AlbumID,
		Storefront: storefront,
	}, jobs.JobMetadata{
		Storefront:    storefront,
		Title:         song.AlbumName,
		ArtworkURL:    artURL,
		ArtistName:    cmp.Or(song.AlbumArtist, song.ArtistName),
		ReleaseDate:   cmp.Or(song.AlbumRelease, song.ReleaseDate),
		Genre:         applemusic.PrimaryGenre(song.GenreNames),
		ArtworkColors: previewColors(colors),
	})
}

func (s *Server) rememberStationPreview(storefront string, station applemusic.StationInfo) {
	if s == nil || s.manager == nil || station.ID == "" {
		return
	}
	s.manager.RememberPreview(jobs.JobMetadataTarget{
		Kind:       string(applemusic.TypeStation),
		ID:         station.ID,
		Storefront: storefront,
	}, jobs.JobMetadata{
		Storefront:    storefront,
		Title:         station.Name,
		ArtworkURL:    station.ArtworkURL,
		CuratorName:   applemusic.StationCuratorName,
		ArtworkColors: previewColors(station.ArtworkColors),
	})
}

func (s *Server) rememberRecognizedHitPreviews(storefront string, hits []*searchHit) {
	if s == nil || s.manager == nil {
		return
	}
	for _, h := range hits {
		if h == nil || h.AlbumID == "" || h.Type != applemusic.TypeSong {
			continue
		}
		s.manager.RememberPreview(jobs.JobMetadataTarget{
			Kind:       string(domain.ResourceAlbum),
			ID:         h.AlbumID,
			Storefront: storefront,
		}, jobs.JobMetadata{
			Storefront:  storefront,
			Title:       h.AlbumName,
			ArtworkURL:  h.ArtworkURL,
			ArtistName:  h.ArtistName,
			ReleaseDate: h.ReleaseDate,
			Genre:       h.Genre,
			ArtworkColors: domain.ArtworkColors{
				Bg:    h.ArtworkBgColor,
				Text1: h.ArtworkTextColor1,
				Text2: h.ArtworkTextColor2,
				Text3: h.ArtworkTextColor3,
				Text4: h.ArtworkTextColor4,
			},
		})
	}
}

func (s *Server) rememberAppleLibrarySongPreviews(items []domain.AppleLibraryItem) {
	if s == nil || s.manager == nil {
		return
	}
	for _, it := range items {
		if it.URL == "" || (it.AlbumName == "" && it.ArtworkURL == "") {
			continue
		}
		parsed, err := applemusic.ParseURL(it.URL, applemusic.AlbumTrackModeAlbum)
		if err != nil || parsed.Type != applemusic.TypeAlbum || parsed.ID == "" {
			continue
		}
		s.manager.RememberPreview(jobs.JobMetadataTarget{
			Kind:       string(domain.ResourceAlbum),
			ID:         parsed.ID,
			Storefront: parsed.Storefront,
		}, jobs.JobMetadata{
			Storefront:  parsed.Storefront,
			Title:       it.AlbumName,
			ArtworkURL:  it.ArtworkURL,
			ArtistName:  it.ArtistName,
			ReleaseDate: it.ReleaseDate,
			Genre:       it.Genre,
		})
	}
}
