package listening

import (
	"context"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/playback/stereo"

	"amdl/apps/desktop/internal/playerstate"
	"amdl/internal/playerrpc"
)

// RemoteSongCredits fills missing links without replacing known catalog IDs.
func RemoteSongCredits(parent context.Context, player playerrpc.Service, t Track) Track {
	if !ampapi.IsCatalogID(t.ID) {
		return t
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	cr, err := player.SongCredits(ctx, t.Storefront, t.ID)
	if err != nil {
		return t
	}
	if !ampapi.IsCatalogID(t.ArtistID) && ampapi.IsCatalogID(cr.ArtistID) {
		t.ArtistID = cr.ArtistID
	}
	if len(t.ArtistCredits) == 0 && len(cr.ArtistCredits) > 0 {
		t.ArtistCredits = cr.ArtistCredits
	}
	if !ampapi.IsCatalogID(t.AlbumID) && ampapi.IsCatalogID(cr.AlbumID) {
		t.AlbumID = cr.AlbumID
	}
	if t.Artist == "" {
		t.Artist = cr.ArtistName
	}
	if t.Album == "" {
		t.Album = cr.AlbumName
	}
	return t
}

// RemoteSongMotion leaves the still cover in place on a failed lookup.
func RemoteSongMotion(parent context.Context, player playerrpc.Service, storefront, id string) string {
	if !ampapi.IsCatalogID(id) {
		return ""
	}
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	master, err := player.SongMotion(ctx, storefront, id)
	if err != nil {
		return ""
	}
	return master
}

// RemoteSongLyrics fetches lyrics for t via the remote player RPC.
func RemoteSongLyrics(parent context.Context, player playerrpc.Service, t Track, language string) ([]Line, error) {
	if !ampapi.IsCatalogID(t.ID) {
		return nil, nil
	}
	target := normalizeTarget(t.Account, t.Storefront)
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	return player.Lyrics(ctx, playerrpc.LyricsRequest{
		SongID: t.ID, Account: target.account, Storefront: target.storefront, Language: language,
	})
}

// RemoteStreams maps the shared SDK renditions to the host's picker entries.
func RemoteStreams(parent context.Context, player playerrpc.Service, t Track) ([]playerstate.TrackStream, error) {
	if !ampapi.IsCatalogID(t.ID) {
		return nil, nil
	}
	target := normalizeTarget(t.Account, t.Storefront)
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	opts, err := player.Streams(ctx, playerrpc.SongRequest{
		SongID: t.ID, Account: target.account, Storefront: target.storefront,
	})
	if err != nil {
		return nil, err
	}
	out := make([]playerstate.TrackStream, 0, len(opts))
	for _, o := range opts {
		out = append(out, onlineTrackStream(o))
	}
	return out, nil
}

func onlineTrackStream(o stereo.Stream) playerstate.TrackStream {
	return playerstate.TrackStream{
		Slot: o.Slot, Codec: o.Codec, Quality: o.Quality, AudioGroup: o.AudioGroup,
		BitDepth: o.BitDepth, SampleRate: o.SampleRate, BitRate: o.BitRate,
	}
}
