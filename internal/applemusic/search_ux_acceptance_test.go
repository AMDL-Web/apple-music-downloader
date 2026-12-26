package applemusic

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestSearchUXMappedQueryAndResourceMapResolution verifies that catalog search
// uses Apple's normalized resource map with pruned artist/album fields and
// lyric highlight extensions, while preserving pagination cursors, audio
// traits, and mapped artist/album relationships.
func TestSearchUXMappedQueryAndResourceMapResolution(t *testing.T) {
	t.Parallel()
	var gotURL *url.URL
	client := newTestClient(t, zhCN, func(req *http.Request) *http.Response {
		cp := *req.URL
		gotURL = &cp
		return jsonResponse(http.StatusOK, `{
			"results": {
				"songs": {
					"next": "/v1/catalog/jp/search?offset=6&term=sawagashii&types=songs",
					"data": [
						{
							"id": "1490256995",
							"type": "songs",
							"meta": {
								"snippets": [
									{"kind": "lyric", "text": "<mark>騒がしい日々</mark>に笑えない君に"}
								]
							}
						}
					]
				},
				"albums": {
					"data": [{"id": "1542705554", "type": "albums"}]
				},
				"artists": {
					"data": [{"id": "1490256993", "type": "artists"}]
				}
			},
			"resources": {
				"songs": {
					"1490256995": {
						"id": "1490256995",
						"type": "songs",
						"attributes": {
							"name": "夜に駆ける",
							"artistName": "YOASOBI",
							"albumName": "THE BOOK",
							"durationInMillis": 261013,
							"audioTraits": ["lossless", "lossy-stereo"],
							"url": "https://music.apple.com/jp/album/yoru-ni-kakeru/1542705554?i=1490256995",
							"artwork": {"url": "https://is1-ssl.mzstatic.com/a/{w}x{h}bb.jpg", "bgColor": "f45873"}
						},
						"relationships": {
							"albums": {"data": [{"id": "1542705554", "type": "albums"}]},
							"artists": {"data": [{"id": "1490256993", "type": "artists"}]}
						}
					}
				},
				"albums": {
					"1542705554": {
						"id": "1542705554",
						"type": "albums",
						"attributes": {
							"name": "THE BOOK",
							"artistName": "YOASOBI",
							"releaseDate": "2021-01-06",
							"trackCount": 9,
							"audioTraits": ["lossless", "lossy-stereo"],
							"url": "https://music.apple.com/jp/album/the-book/1542705554",
							"artwork": {"url": "https://is1-ssl.mzstatic.com/b/{w}x{h}bb.jpg", "bgColor": "f45873"}
						},
						"relationships": {
							"artists": {"data": [{"id": "1490256993", "type": "artists"}]}
						}
					}
				},
				"artists": {
					"1490256993": {
						"id": "1490256993",
						"type": "artists",
						"attributes": {
							"name": "YOASOBI",
							"genreNames": ["J-Pop"],
							"url": "https://music.apple.com/jp/artist/yoasobi/1490256993",
							"artwork": {"url": "https://is1-ssl.mzstatic.com/c/{w}x{h}bb.jpg", "bgColor": "111111"}
						}
					}
				}
			}
		}`)
	})

	res, err := client.Search(context.Background(), "jp", "騒がしい日々", SearchTypes, 6, 0, "")
	if err != nil {
		t.Fatalf("Search failed: %v", err)
	}
	if gotURL == nil {
		t.Fatal("upstream request was not issued")
	}
	q := gotURL.Query()
	if q.Get("format[resources]") != "map" {
		t.Errorf("format[resources] = %q, want map (query=%s)", q.Get("format[resources]"), gotURL.RawQuery)
	}
	if q.Get("omit[resource]") != "autos" {
		t.Errorf("omit[resource] = %q, want autos", q.Get("omit[resource]"))
	}
	if q.Get("fields[artists]") == "" || q.Get("fields[albums]") == "" {
		t.Errorf("expected pruned fields[artists]=%q and fields[albums]=%q", q.Get("fields[artists]"), q.Get("fields[albums]"))
	}
	withTokens := strings.Split(q.Get("with"), ",")
	if !slices.Contains(withTokens, "lyricHighlights") || !slices.Contains(withTokens, "lyrics") {
		t.Errorf("with = %q, want lyricHighlights and lyrics", q.Get("with"))
	}

	if len(res.Songs) != 1 || len(res.Albums) != 1 || len(res.Artists) != 1 {
		t.Fatalf("hits = %d songs, %d albums, %d artists; want 1/1/1", len(res.Songs), len(res.Albums), len(res.Artists))
	}
	s := res.Songs[0]
	if s.ID != "1490256995" || s.Name != "夜に駆ける" || s.AlbumID != "1542705554" || s.ArtistID != "1490256993" {
		t.Errorf("mapped song metadata/relationships lost: %+v", s)
	}
	if !reflect.DeepEqual(s.ArtistCredits, []ArtistCredit{{ID: "1490256993", Name: "YOASOBI"}}) {
		t.Errorf("song artist credits = %+v", s.ArtistCredits)
	}
	if !reflect.DeepEqual(s.AudioTraits, []string{"lossless", "lossy-stereo"}) {
		t.Errorf("song audio traits = %v", s.AudioTraits)
	}
	al := res.Albums[0]
	if al.ID != "1542705554" || al.ArtistID != "1490256993" || al.TrackCount != 9 {
		t.Errorf("mapped album metadata/relationships lost: %+v", al)
	}
	if res.NextOffset[SearchSongs] != 6 {
		t.Errorf("songs NextOffset = %d, want 6", res.NextOffset[SearchSongs])
	}
}
