package webplayer

import (
	"context"
	"net/http"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"

	"amdl/internal/playerrpc"
)

// Streams returns the concrete playable online audio streams advertised by
// Apple Music for req.SongID without fetching media playlists or FairPlay keys.
func (s *Service) Streams(ctx context.Context, req playerrpc.SongRequest) ([]stereo.Stream, error) {
	songID := normalizeSongID(req.SongID)
	if songID == "" {
		return nil, ErrInvalidSongID
	}
	owner, storefront, err := s.selectAccount(ctx, req.Account, req.Storefront)
	if err != nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}
	if ampapi.IsLibrarySongID(songID) {
		info, err := owner.binding.UploadAsset(ctx, songID)
		if err != nil {
			return nil, classifyOnlineError(err)
		}
		br := info.BitRate
		if br <= 0 {
			br = 256000
		}
		codec := "aac"
		switch info.FileExtension {
		case "flac":
			codec = "flac"
		case "mp3":
			codec = "mp3"
		}
		return []stereo.Stream{{
			Slot:       "high",
			Codec:      codec,
			Quality:    "high",
			SampleRate: info.SampleRate,
			BitRate:    br,
		}}, nil
	}

	streams, err := playback.ResolveStreams(ctx, s.audioHints(storefront, songID), owner.binding.StreamOptions(songID, owner.httpClient))
	if err != nil {
		return nil, classifyOnlineError(err)
	}
	return streams, nil
}
