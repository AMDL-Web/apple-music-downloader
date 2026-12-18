package applemusic

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestChartMusicVideoIDs(t *testing.T) {
	t.Parallel()
	client := newTestClient(t, enUS, func(r *http.Request) *http.Response {
		q := r.URL.Query()
		if r.URL.Path != "/v1/catalog/jp/charts" || q.Get("types") != "music-videos" ||
			q.Get("limit") != "100" || q.Get("chart") != "most-played" {
			t.Errorf("unexpected chart URL: %s", r.URL)
		}
		return jsonResponse(http.StatusOK, `{"results":{"music-videos":[{"data":[
			{"id":"23","attributes":{"has4K":false}}, null,
			{"id":"11"},
			{"id":"12","attributes":{"has4K":true,"contentRating":"explicit"}},
			{"id":"13","attributes":{"has4K":true,"contentRating":"clean"}},
			{"id":"14","attributes":{"has4K":true}}
		]}],"songs":[{"data":[{"id":"99"}]}]}}`)
	})
	for want4K, want := range map[bool][]string{
		true:  {"13", "14", "11"},
		false: {"23", "11", "13", "14"},
	} {
		got, err := client.ChartMusicVideoIDs(t.Context(), "jp", want4K)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("4K=%v: chart = %v, err = %v", want4K, got, err)
		}
	}
}

func TestCatalogMusicVideoParsesAndCaches(t *testing.T) {
	t.Parallel()
	cfg := enUS
	client := NewCatalogClient(cfg, nil, withDeveloperTokenProvider(func(context.Context, bool) (string, time.Time, error) {
		return testWebToken, time.Now().Add(time.Hour), nil
	}))

	var hits atomic.Int32
	client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		hits.Add(1)
		if req.URL.Path == "/v1/catalog/jp/music-videos/404" {
			resp := jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
			resp.Request = req
			return resp, nil
		}
		if req.URL.Path != "/v1/catalog/jp/music-videos/1558533900" {
			t.Errorf("unexpected path: %s", req.URL.Path)
			resp := jsonResponse(http.StatusNotFound, `{"errors":[{"status":"404"}]}`)
			resp.Request = req
			return resp, nil
		}
		if got := req.URL.Query().Get("include"); got != "albums,artists" {
			t.Errorf("include query = %q, want albums,artists", got)
		}
		resp := jsonResponse(http.StatusOK, `{
			"data": [{
				"id": "1558533900",
				"type": "music-videos",
				"attributes": {
					"name": "Never Gonna Give You Up",
					"artistName": "Rick Astley",
					"albumName": "Whenever You Need Somebody",
					"genreNames": ["Pop", "Music"],
					"releaseDate": "1987-07-27",
					"trackNumber": 1,
					"durationInMillis": 213000,
					"isrc": "GBARL9300135",
					"contentRating": "clean",
					"url": "https://music.apple.com/jp/music-video/never-gonna-give-you-up/1558533900",
					"artwork": {
						"url": "https://is1-ssl.mzstatic.com/mv/{w}x{h}bb.jpg",
						"bgColor": "112233",
						"textColor1": "ffffff"
					}
				},
				"relationships": {
					"artists": {
						"data": [{
							"id": "669771",
							"attributes": {
								"name": "Rick Astley",
								"url": "https://music.apple.com/jp/artist/rick-astley/669771",
								"artwork": {"url": "https://is1-ssl.mzstatic.com/artist/{w}x{h}bb.jpg"}
							}
						}]
					},
					"albums": {
						"data": [{
							"id": "1440890980",
							"attributes": {
								"name": "Whenever You Need Somebody",
								"artistName": "Rick Astley",
								"artwork": {"url": "https://is1-ssl.mzstatic.com/album/{w}x{h}bb.jpg"}
							}
						}]
					}
				}
			}]
		}`)
		resp.Request = req
		return resp, nil
	})

	mv, err := client.MusicVideo(t.Context(), "jp", "1558533900")
	if err != nil {
		t.Fatalf("MusicVideo: %v", err)
	}
	if mv.ID != "1558533900" || mv.Name != "Never Gonna Give You Up" || mv.ArtistName != "Rick Astley" ||
		mv.ArtistID != "669771" || mv.AlbumID != "1440890980" || mv.PrimaryGenre != "Pop" ||
		mv.ISRC != "GBARL9300135" || mv.DurationInMillis != 213000 || mv.ArtworkColors.BgColor != "112233" {
		t.Fatalf("unexpected music video metadata: %+v", mv)
	}
	if _, err := client.MusicVideo(t.Context(), "jp", "1558533900"); err != nil {
		t.Fatalf("cached MusicVideo: %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("HTTP hits = %d, want 1 (cached)", got)
	}
	if _, err := client.MusicVideo(t.Context(), "jp", "404"); !IsNotFound(err) {
		t.Fatalf("404 MusicVideo err = %v, want IsNotFound", err)
	}
}
