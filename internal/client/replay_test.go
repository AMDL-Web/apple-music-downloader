package client

import (
	"context"
	"net/http"
	"testing"
)

func TestReplayClientCallsSpecRoutes(t *testing.T) {
	t.Parallel()
	var got []string
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/replay/index":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","items":[{"id":"year-2026","period":"year","year":2026,"name":"Replay 2026","default":true}],"years":[2026],"has_all_time":true,"first_year":2026,"default_period_id":"year-2026","latest_year":2026,"is_end_of_year":false}`))
		case "/api/v1/replay/years/2026/months":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","year":2026,"latest_year":2026,"is_end_of_year":false,"default_month":3,"months":[{"id":"month-2026-3","year":2026,"month":3,"name":"March","listen_time_in_minutes":500,"unique_song_count":100,"unique_artist_count":40,"unique_album_count":20,"unique_genre_count":5,"unique_playlist_count":3,"unique_station_count":1,"top_song_count":15}]}`))
		case "/api/v1/replay/years/2026/abridged":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","year":2026,"months":[{"id":"month-2026-3","year":2026,"month":3,"listen_time_in_minutes":500,"unique_artist_count":40,"top_songs":[{"id":"s1","type":"songs","name":"Song 1"}],"top_artists":[{"id":"ar1","type":"artists","name":"Aimer","fallback_artwork_url":"https://cdn/a1.jpg"}],"top_albums":[{"id":"al1","type":"albums","name":"Album 1"}]}]}`))
		case "/api/v1/replay/periods/year-2026":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","id":"year-2026","period":"year","year":2026,"listen_time_in_minutes":12000,"unique_song_count":300,"unique_artist_count":90,"unique_album_count":50,"unique_genre_count":8,"unique_playlist_count":4,"unique_station_count":2,"top_song_count":100,"achieved_milestone_count":3,"playlist":{"id":"pl.rp-a700f16AklzR","name":"Replay 2026","playlist_type":"replay"}}`))
		case "/api/v1/replay/periods/year-2026/views/top-songs":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","period_id":"year-2026","name":"top-songs","count":50,"items":[{"rank":1,"play_count":42,"item":{"id":"s1","type":"songs","name":"Song 1"}}],"next":"/v1/me/music-summaries/year-2026/view/top-songs?offset=10"}`))
		case "/api/v1/replay/years/2026/milestones":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","year":2026,"milestones":[{"id":"ms-1","kind":"total-minutes-listened","status":"achieved","value":"5000","top_artists":[],"top_songs":[],"top_albums":[]}]}`))
		case "/api/v1/replay/periods/year-2026/share-asset":
			_, _ = w.Write([]byte(`{"account_id":"a1","storefront":"cn","period_id":"year-2026","template_url":"https://cdn/{w}x{h}.{f}","url":"https://cdn/1080x1920.png","format":"png","width":1080,"height":1920}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"route_not_found","message":"nope"}}`))
		}
	}))
	ctx := context.Background()

	idx, err := c.ReplayIndex(ctx, "a1", true)
	if err != nil || idx.DefaultPeriodID != "year-2026" || !idx.HasAllTime {
		t.Fatalf("ReplayIndex = %+v, %v", idx, err)
	}
	months, err := c.ReplayMonths(ctx, 2026, "a1", false)
	if err != nil || len(months.Months) != 1 || months.DefaultMonth != 3 {
		t.Fatalf("ReplayMonths = %+v, %v", months, err)
	}
	ab, err := c.ReplayMonthsAbridged(ctx, 2026, "a1", false)
	if err != nil || len(ab.Months) != 1 || ab.Months[0].TopArtists[0].FallbackArtworkURL != "https://cdn/a1.jpg" {
		t.Fatalf("ReplayMonthsAbridged = %+v, %v", ab, err)
	}
	period, err := c.ReplayPeriod(ctx, "year-2026", "a1", true)
	if err != nil || period.Playlist == nil || period.Playlist.ID != "pl.rp-a700f16AklzR" {
		t.Fatalf("ReplayPeriod = %+v, %v", period, err)
	}
	vp, err := c.ReplayViewPage(ctx, "year-2026", "top-songs", ReplayViewQuery{Account: "a1", Limit: 50, Offset: 10})
	if err != nil || vp.Count != 50 || len(vp.Items) != 1 {
		t.Fatalf("ReplayViewPage = %+v, %v", vp, err)
	}
	ms, err := c.ReplayMilestones(ctx, 2026, "a1", false)
	if err != nil || len(ms.Milestones) != 1 || ms.Milestones[0].ID != "ms-1" {
		t.Fatalf("ReplayMilestones = %+v, %v", ms, err)
	}
	sa, err := c.ReplayShareAsset(ctx, "year-2026", ReplayShareAssetQuery{
		Account: "a1", AssetKind: "yearly-summary", ColorTheme: "dark", Scheme: "1",
	})
	if err != nil || sa.Width != 1080 || sa.Height != 1920 {
		t.Fatalf("ReplayShareAsset = %+v, %v", sa, err)
	}

	want := []string{
		"GET /api/v1/replay/index?account=a1&refresh=1",
		"GET /api/v1/replay/years/2026/months?account=a1",
		"GET /api/v1/replay/years/2026/abridged?account=a1",
		"GET /api/v1/replay/periods/year-2026?account=a1&refresh=1",
		"GET /api/v1/replay/periods/year-2026/views/top-songs?account=a1&limit=50&offset=10",
		"GET /api/v1/replay/years/2026/milestones?account=a1",
		"GET /api/v1/replay/periods/year-2026/share-asset?account=a1&asset_kind=yearly-summary&color_theme=dark&scheme=1",
	}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("requests = %q\nwant = %q", got, want)
		}
	}
}
