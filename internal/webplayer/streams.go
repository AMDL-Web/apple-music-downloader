package webplayer

import (
	"context"
	"net/http"

	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"
)

// Streams returns the concrete playable online audio streams advertised by
// Apple Music for songID without fetching media playlists or FairPlay keys.
func (s *Service) Streams(ctx context.Context, songID string) ([]stereo.Stream, error) {
	songID = normalizeSongID(songID)
	if songID == "" {
		return nil, ErrInvalidSongID
	}
	owner, err := s.selectAccount()
	if err != nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusServiceUnavailable, Err: err}
	}
	if owner == nil {
		return nil, &ResolveError{Category: "account", Status: http.StatusForbidden}
	}

	streams, err := playback.ResolveStereoStreams(ctx, s.audioHints(owner, songID), owner.streamOptions(songID))
	if err != nil {
		return nil, classifyOnlineError(err)
	}
	return streams, nil
}
