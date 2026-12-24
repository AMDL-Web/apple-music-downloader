package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
)

// samplePlaylist is a playlist as applemusic.Playlist maps Apple's answer:
// the curator as Artist, songs in the order the playlist lists them.
func samplePlaylist() *applemusic.Collection {
	return &applemusic.Collection{
		ID: "pl.f4d106fed2bd41149aaacabb233eb5eb", Type: applemusic.TypePlaylist, Name: "Today's Hits", Artist: "Apple Music",
		ArtworkURL: "https://is1.mzstatic.com/p/{w}x{h}bb.jpg", ArtworkColors: palette,
		URL: "https://music.apple.com/cn/playlist/todays-hits/pl.f4d106fed2bd41149aaacabb233eb5eb?l=en-US",
		Tracks: []applemusic.Song{
			{ID: "30", Name: "Later Song", ArtistName: "B", DiscNumber: 2, TrackNumber: 7, DurationInMillis: 181000,
				URL: "https://music.apple.com/cn/album/later-song/99?i=30"},
			{ID: "20", Name: "Earlier Song", ArtistName: "A", DiscNumber: 1, TrackNumber: 1, ContentRating: "explicit"},
		},
	}
}

// A playlist answers in the album's shape, its songs in the playlist's own
// order (not by their albums' disc and track), numbered from 1 on disc 1.
func TestPlaylistReturnsItsSongsInItsOwnOrder(t *testing.T) {
	t.Parallel()
	catalog := &fakeCatalog{t: t, playlist: samplePlaylist()}
	recorder := requestJSON(t, newLookupServer(t, catalog, nil), http.MethodGet, "/api/v1/playlists/pl.f4d106fed2bd41149aaacabb233eb5eb?storefront=CN", "")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	if want := []string{"playlist cn/pl.f4d106fed2bd41149aaacabb233eb5eb"}; !reflect.DeepEqual(catalog.calls, want) {
		t.Fatalf("catalog calls = %v, want %v", catalog.calls, want)
	}
	got := decodeBody(t, recorder.Body.Bytes())
	tracks, _ := got["tracks"].([]any)
	delete(got, "tracks")
	want := map[string]any{
		"storefront": "cn", "id": "pl.f4d106fed2bd41149aaacabb233eb5eb",
		"url":   "https://music.apple.com/cn/playlist/todays-hits/pl.f4d106fed2bd41149aaacabb233eb5eb",
		"title": "Today's Hits", "artist_name": "Apple Music",
		"artwork_url": "https://is1.mzstatic.com/p/{w}x{h}bb.jpg", "artwork_bg_color": "101010",
		"artwork_text_color1": "f1f1f1", "artwork_text_color2": "e2e2e2", "artwork_text_color3": "d3d3d3", "artwork_text_color4": "c4c4c4",
		"track_count": float64(2), "disc_count": float64(1),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("playlist = %v\nwant %v", got, want)
	}
	var order []string
	for _, tr := range tracks {
		m := tr.(map[string]any)
		order = append(order, fmt.Sprintf("%v.%v=%v", m["disc_number"], m["track_number"], m["id"]))
	}
	if want := []string{"1.1=30", "1.2=20"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("track order = %v, want %v", order, want)
	}
}

func TestPlaylistTracksCarryTheirOwnAlbumAndArtwork(t *testing.T) {
	t.Parallel()
	list := samplePlaylist()
	list.Tracks[0].AlbumName = "First album"
	list.Tracks[0].ArtworkURL = "song-cover"
	list.Tracks[0].ArtworkColors.BgColor = "445566"
	list.Tracks[1].AlbumArtworkURL = "second-cover"
	list.Tracks[1].AlbumArtworkColors.BgColor = "224466"
	r := newPlaylistResponse("jp", list.ID, *list)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var album client.Album
	if err := json.Unmarshal(b, &album); err != nil {
		t.Fatal(err)
	}
	if len(album.Tracks) != 2 || album.ArtworkURL != list.ArtworkURL {
		t.Fatalf("lost the collection: %+v", album)
	}
	first, second := album.Tracks[0], album.Tracks[1]
	if first.AlbumName != "First album" || first.ArtworkURL != "song-cover" || first.ArtworkBgColor != "445566" ||
		second.AlbumName != "" || second.ArtworkURL != "second-cover" || second.ArtworkBgColor != "224466" {
		t.Fatalf("wrong track metadata: %+v", album.Tracks)
	}
}

func TestLibraryPlaylistEndpointAndLookup(t *testing.T) {
	t.Parallel()
	tokens := usertoken.New()
	t.Cleanup(tokens.Close)
	if err := tokens.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := tokens.SetManual(tokens.DefaultAccount(), "test-mut-value-12345678901234567890", usertoken.ManualOverride); err != nil {
		t.Fatal(err)
	}
	catalog := &fakeCatalog{
		t: t,
		playlist: &applemusic.Collection{
			ID: "p.own1", Type: applemusic.TypePlaylist, Name: "1",
			ArtworkURL: "https://store-032.blobstore.apple.com/art/image?X-Amz-Signature=abc",
			Tracks: []applemusic.Song{
				{ID: "1407165116", Name: "Catalog Song", ArtistName: "Artist A", DurationInMillis: 165820},
				{ID: "i.gone1", Name: "7 Years", ArtistName: "Lukas Graham", Unavailable: true, DurationInMillis: 237000},
			},
		},
	}
	srv := newServer(t, Deps{Config: config.NewStore(config.Default()), Catalog: catalog, Tokens: tokens, AppleLibrary: &fakeAppleLibrary{}}).Routes()

	rec := requestJSON(t, srv, http.MethodGet, "/api/v1/playlists/p.own1?storefront=cn", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /playlists/p.own1 = %d, body %s", rec.Code, rec.Body.String())
	}
	var pl client.Album
	if err := json.Unmarshal(rec.Body.Bytes(), &pl); err != nil {
		t.Fatal(err)
	}
	if pl.ID != "p.own1" || pl.Title != "1" || len(pl.Tracks) != 2 {
		t.Fatalf("playlist = %+v", pl)
	}
	if pl.Tracks[0].ID != "1407165116" || pl.Tracks[0].URL == "" {
		t.Fatalf("track[0] = %+v", pl.Tracks[0])
	}
	if pl.Tracks[1].ID != "i.gone1" || pl.Tracks[1].URL != "" || pl.Tracks[1].State != domain.AudioUnavailable {
		t.Fatalf("track[1] = %+v, want unavailable with empty URL", pl.Tracks[1])
	}

	look := requestJSON(t, srv, http.MethodPost, "/api/v1/lookup", `{"url":"https://music.apple.com/cn/playlist/p.own1"}`)
	if look.Code != http.StatusOK {
		t.Fatalf("POST /lookup = %d, body %s", look.Code, look.Body.String())
	}
	body := decodeBody(t, look.Body.Bytes())
	if body["title"] != "1" || body["track_count"] != float64(2) {
		t.Fatalf("lookup body = %+v", body)
	}

	if got := appleLibraryMarkID("playlists", domain.AppleLibraryItem{ID: "p.own1"}); got != "p.own1" {
		t.Fatalf("appleLibraryMarkID(p.own1) = %q, want p.own1", got)
	}
}
