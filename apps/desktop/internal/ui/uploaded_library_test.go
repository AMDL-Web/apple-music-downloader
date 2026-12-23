package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestUploadedSongsAndLibraryAlbumsPlayableAndDownloadable(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := demoApp(t)
	a.ensureSignals()
	a.Player = NewPlayback()
	a.Player.Available.Set(true)
	a.Player.Play = func([]listening.Track, listening.Start) {}
	a.Player.Send = func(string, float64) {}

	upSong := domain.AppleLibraryItem{
		Kind: "songs", ID: "i.up1", Name: "My Upload", ArtistName: "Indie",
		URL: "https://music.apple.com/jp/song/i.up1", Uploaded: true, DurationMS: 16000,
	}
	withdrawnSong := domain.AppleLibraryItem{
		Kind: "songs", ID: "i.gone1", Name: "Withdrawn", ArtistName: "Indie",
		Uploaded: false, DurationMS: 16000,
	}

	if !a.canPlaySong(appleSongHit(upSong)) {
		t.Fatal("uploaded library song must be playable")
	}
	if a.canPlaySong(appleSongHit(withdrawnSong)) {
		t.Fatal("withdrawn non-uploaded library song must NOT be playable")
	}

	libAlbum := domain.AppleLibraryItem{
		Kind: "albums", ID: "l.alb1", Name: "My Uploads", ArtistName: "Indie",
		URL: "https://music.apple.com/jp/album/l.alb1", TrackCount: 3,
	}
	emptyAlbum := domain.AppleLibraryItem{
		Kind: "albums", ID: "l.empty", Name: "Empty", TrackCount: 0,
	}
	if !appleAlbumOpenable(libAlbum) {
		t.Fatal("non-empty library-only album must be openable")
	}
	if appleAlbumOpenable(emptyAlbum) {
		t.Fatal("empty library-only album must NOT be openable")
	}
	h, from := a.applePage("albums", libAlbum)
	if h.ID != "l.alb1" || from.LibraryAlbum != "l.alb1" {
		t.Fatalf("applePage = (%+v, %+v)", h, from)
	}
	if !isPlayableAlbumTrack(client.AlbumTrack{ID: "i.up1", URL: "https://music.apple.com/jp/song/i.up1"}) {
		t.Fatal("uploaded track on album/playlist page must be playable")
	}
	if isPlayableAlbumTrack(client.AlbumTrack{ID: "i.gone1", URL: ""}) {
		t.Fatal("withdrawn track without URL on album/playlist page must NOT be playable")
	}
}
