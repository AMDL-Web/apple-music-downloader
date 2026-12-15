package db

import (
	"strconv"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestRefreshTrackWrites(t *testing.T) {
	t.Parallel()
	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s, ctx, stamp := openStore(t), t.Context(), now()
			const n = 1000
			album := AlbumRead{Album: domain.Album{ID: "r", ReleaseTrackCount: n}}
			playlist := PlaylistRead{Playlist: domain.Playlist{ID: "r"}}
			for i := range n {
				id := strconv.Itoa(i + 1)
				album.Tracks = append(album.Tracks, domain.Track{SongID: id, Name: "Song " + id})
				playlist.Tracks = append(playlist.Tracks, domain.PlaylistTrack{SongID: id, Name: "Song " + id})
			}
			if kind == domain.ResourceAlbum {
				_, err := s.AddAlbum(ctx, AlbumAdd{ID: "r", WantedAll: true, Source: domain.SourceManual, Now: stamp})
				must(t, err)
			} else {
				_, err := s.AddPlaylist(ctx, PlaylistAdd{ID: "r", Source: domain.SourceManual, Now: stamp})
				must(t, err)
			}
			refresh := func() {
				t.Helper()
				stamp = stamp.Add(time.Minute)
				if kind == domain.ResourceAlbum {
					album.Now = stamp
					must(t, s.ApplyAlbumRead(ctx, album))
				} else {
					playlist.Now = stamp
					must(t, s.ApplyPlaylistRead(ctx, playlist))
				}
			}
			refresh() // Populate every main slot first; no new files below.
			// total_changes() is connection-local. Store.db has one writer;
			// every refresh also updates the parent metadata and rollup once.
			total := func() int {
				t.Helper()
				var count int
				must(t, s.db.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&count))
				return count
			}
			check := func(name string, want int) {
				t.Helper()
				before := total()
				refresh()
				changes := total() - before
				t.Logf("%s: total_changes delta=%d, track writes=%d", name, changes, changes-2)
				if changes-2 != want {
					t.Errorf("%s: got %d track writes, want %d", name, changes-2, want)
				}
				assertRollupsConsistent(t, s)
			}
			check("unchanged", 0)
			album.Tracks[500].ISRC = "test"
			playlist.Tracks[500].HasLyrics = true
			check("one field", 1)
			album.Tracks[0], album.Tracks[1] = album.Tracks[1], album.Tracks[0]
			playlist.Tracks[0], playlist.Tracks[1] = playlist.Tracks[1], playlist.Tracks[0]
			check("swap", 2)
			album.Tracks, playlist.Tracks = album.Tracks[:n-1], playlist.Tracks[:n-1]
			check("drop", 1)
			check("still absent", 0)
			album.Tracks, playlist.Tracks = album.Tracks[:n], playlist.Tracks[:n]
			check("rejoin", 1)
			check("unchanged again", 0)
		})
	}
}

func TestRefreshRepeatedSongKeepsLastOccurrence(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	_, err := s.AddPlaylist(ctx, PlaylistAdd{ID: "p", Source: domain.SourceManual, Now: stamp})
	must(t, err)
	read := PlaylistRead{Playlist: domain.Playlist{ID: "p"}, Now: stamp, Tracks: []domain.PlaylistTrack{
		{SongID: "1", Name: "first", Position: 12}, {SongID: "2"}, {SongID: "1", Name: "last", Availability: domain.Unavailable},
	}}
	for range 2 {
		must(t, s.ApplyPlaylistRead(ctx, read))
		tracks, err := s.ListPlaylistTracks(ctx, "p")
		must(t, err)
		if len(tracks) != 2 || tracks[1].Name != "last" || tracks[1].Position != 3 || tracks[1].Availability != domain.Unavailable {
			t.Fatalf("duplicate resolution: %+v", tracks)
		}
		files, err := s.ListFiles(ctx, domain.ResourcePlaylist, "p")
		must(t, err)
		if len(files) != 1 || files[0].SongID != "2" {
			t.Fatalf("slot for superseded occurrence: %+v", files)
		}
	}
}
