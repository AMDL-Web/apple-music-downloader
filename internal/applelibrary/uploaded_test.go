package applelibrary

import (
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

func TestPassRunLinksUploadedSongsAndLibraryAlbums(t *testing.T) {
	t.Parallel()
	p := &passRun{storefront: "jp"}

	upSong := p.item(applemusic.LibrarySongs, applemusic.LibraryItem{
		ID: "i.up1", Name: "My Upload", Uploaded: true,
	})
	if !upSong.Uploaded || upSong.URL != "https://music.apple.com/jp/song/i.up1" {
		t.Fatalf("uploaded song = %+v", upSong)
	}

	withdrawnSong := p.item(applemusic.LibrarySongs, applemusic.LibraryItem{
		ID: "i.gone1", Name: "Withdrawn", Uploaded: false,
	})
	if withdrawnSong.Uploaded || withdrawnSong.URL != "" {
		t.Fatalf("withdrawn song = %+v, want empty URL", withdrawnSong)
	}

	libAlbum := p.item(applemusic.LibraryAlbums, applemusic.LibraryItem{
		ID: "l.alb1", Name: "My Uploads", TrackCount: 3,
	})
	if libAlbum.URL != "https://music.apple.com/jp/album/l.alb1" {
		t.Fatalf("library album URL = %q", libAlbum.URL)
	}

	emptyAlbum := p.item(applemusic.LibraryAlbums, applemusic.LibraryItem{
		ID: "l.empty", Name: "Empty", TrackCount: 0,
	})
	if emptyAlbum.URL != "" {
		t.Fatalf("empty library album URL = %q, want empty", emptyAlbum.URL)
	}

	libPlaylist := p.item(applemusic.LibraryPlaylists, applemusic.LibraryItem{
		ID: "p.own1", Name: "1", CanEdit: true, CanDelete: true,
	})
	if libPlaylist.URL != "https://music.apple.com/jp/playlist/p.own1" {
		t.Fatalf("library playlist URL = %q", libPlaylist.URL)
	}

	cached := domain.AppleLibraryItem{Kind: "playlists", ID: "p.own1", Name: "1"}
	fillLibraryPlaylistURL(&cached, "cn")
	if cached.URL != "https://music.apple.com/cn/playlist/p.own1" {
		t.Fatalf("fillLibraryPlaylistURL = %q", cached.URL)
	}
}
