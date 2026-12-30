package store

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"amdl/internal/client"
)

func accountsIn(regions ...string) []client.Account {
	var out []client.Account
	for i, r := range regions {
		out = append(out, client.Account{ID: "a" + r, Region: r, Position: i, Default: i == 0, Enabled: true, State: client.AccountActive})
	}
	return out
}

// requestsTo gives the store a client over a backend that records the
// query of each request it gets, and answers with an empty object. The
// answers are never applied: the reads run on their own goroutines, and the
// test, standing in for the UI thread, only looks at what was asked.
func requestsTo(t *testing.T, s *Store) <-chan string {
	t.Helper()
	got := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.URL.Path + "?" + r.URL.RawQuery
		_, _ = w.Write([]byte(`{}`))
	}))
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); srv.Close() })
	s.client, s.ctx, s.post = c, ctx, func(func()) {}
	return got
}

func nextRequest(t *testing.T, got <-chan string) string {
	t.Helper()
	select {
	case r := <-got:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no request reached the backend")
		return ""
	}
}

func TestSearchRegionsAreTheLoggedInAccountsRegionsDefaultFirst(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	if r := s.SearchRegions(); len(r) != 0 || s.SearchRegion() != "" {
		t.Errorf("no accounts: %v %q", r, s.SearchRegion())
	}
	s.Server.Accounts = []client.Account{
		{ID: "b", Region: "JP", Enabled: true, State: client.AccountActive},
		{ID: "c", Region: "gb", Enabled: true, State: client.AccountMissing},
		{ID: "d", Region: "jp", Enabled: true, State: client.AccountActive},
		{ID: "e", Region: "", Enabled: true, State: client.AccountActive},
		{ID: "f", Region: "fr", Enabled: false, State: client.AccountActive},
		{ID: "a", Region: "us", Default: true, Enabled: true, State: client.AccountActive},
	}
	if got := s.SearchRegions(); !slices.Equal(got, []string{"us", "jp"}) {
		t.Errorf("regions = %v, want the default's us then jp once", got)
	}
	if s.SearchRegion() != "us" {
		t.Errorf("shown %q before a choice, want the default account's", s.SearchRegion())
	}
	s.Search.Region = "gb"
	if s.SearchRegion() != "us" || s.searchStorefront() != "" {
		t.Errorf("a region no account serves chosen: %q, sends %q", s.SearchRegion(), s.searchStorefront())
	}

	// Remote wrapper regions appear after local accounts, deduplicated & sorted.
	s.Server.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: true, Regions: []string{"jp", "gb", "cn", "au", "us"}}
	if got := s.SearchRegions(); !slices.Equal(got, []string{"us", "jp", "au", "cn", "gb"}) {
		t.Errorf("with wrapper regions = %v, want [us jp au cn gb]", got)
	}
	if s.SearchRegion() != "gb" || s.searchStorefront() != "gb" {
		t.Errorf("gb now served by wrapper: shown %q sends %q", s.SearchRegion(), s.searchStorefront())
	}

	// With no local accounts, backend DefaultStorefront comes first among wrapper regions.
	s.Server.Accounts = nil
	s.Search.Region = ""
	s.Server.System = &client.SystemInfo{DefaultStorefront: "cn"}
	if got := s.SearchRegions(); !slices.Equal(got, []string{"cn", "au", "gb", "jp", "us"}) {
		t.Errorf("remote-only regions = %v, want [cn au gb jp us]", got)
	}
}

func TestSearchSendsTheRegionChosenAndRerunsTheWords(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.Server.Accounts = accountsIn("us", "jp")
	got := requestsTo(t, s)
	s.WantSearch("yorushika")
	s.Search.gen++ // the typing pause is not what this tests
	s.startSearch("yorushika")
	if r := nextRequest(t, got); r != "/api/v1/search?limit=6&term=yorushika" {
		t.Errorf("before a choice the backend's default answers: %s", r)
	}
	s.SetSearchRegion("jp")
	if r := nextRequest(t, got); r != "/api/v1/search?limit=6&storefront=jp&term=yorushika" {
		t.Errorf("after choosing jp: %s", r)
	}
	if s.Search.Status != SearchLoading {
		t.Errorf("status %v, want the new answer loading", s.Search.Status)
	}
	// The choice outlives clearing the field.
	s.WantSearch("")
	if s.SearchRegion() != "jp" {
		t.Errorf("clearing the field dropped the region: %q", s.SearchRegion())
	}
}

func TestSearchKeepsEachRegionsAnswer(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.Server.Accounts = accountsIn("us", "jp")
	offlineClient(t, s)
	s.WantSearch("t")
	q := &s.Search
	s.applySearch(q.gen, "t", client.SearchResult{Songs: group(0, hit("song", "us1"))}, nil)
	s.SetSearchRegion("jp")
	// SWR region switch: keep the previous result mounted as Stale while the
	// new storefront loads so results slide cleanly without flashing skeletons,
	// while blocking pagination against stale results.
	if q.Status != SearchLoading || q.Result == nil || !q.Stale {
		t.Fatalf("pending JP search: status=%v hasResult=%v stale=%v, want loading+stale previous result", q.Status, q.Result != nil, q.Stale)
	}
	s.MoreSearch("songs")
	if q.More["songs"] == PageLoading {
		t.Fatal("MoreSearch must not paginate stale results during region switch")
	}
	s.applySearch(q.gen, "t", client.SearchResult{Songs: group(0, hit("song", "jp1"))}, nil)
	if ids(q.ShownHits()) != "jp1" || q.Stale {
		t.Fatalf("jp shows %s (stale=%v)", ids(q.ShownHits()), q.Stale)
	}
	s.SetSearchRegion("us")
	if q.Status != SearchReady || q.Stale || ids(q.ShownHits()) != "us1" {
		t.Errorf("back to us: status %v stale %v hits %s, want its own answer from the cache", q.Status, q.Stale, ids(q.ShownHits()))
	}
}

func TestSearchRegionRapidSwitchFailureEmptyAndSameRegionAccountIsolation(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.Server.Accounts = accountsIn("us", "jp")
	offlineClient(t, s)
	s.WantSearch("t")
	q := &s.Search
	s.applySearch(q.gen, "t", client.SearchResult{Songs: group(0, hit("song", "us1"))}, nil)

	// Rapid US -> JP (uncached, stale) -> US (cached) cancels JP and restores US cleanly.
	s.SetSearchRegion("jp")
	jpGen := q.gen
	s.SetSearchRegion("us")
	if q.Status != SearchReady || q.Stale || ids(q.ShownHits()) != "us1" {
		t.Fatalf("rapid US->JP->US: status=%v stale=%v hits=%s", q.Status, q.Stale, ids(q.ShownHits()))
	}
	// Late JP reply from superseded gen is ignored.
	s.applySearch(jpGen, "t", client.SearchResult{Songs: group(0, hit("song", "jp-late"))}, nil)
	if ids(q.ShownHits()) != "us1" {
		t.Fatalf("late superseded JP reply clobbered US hits: %s", ids(q.ShownHits()))
	}

	// Failure on uncached region clears stale and transitions to SearchFailed.
	s.SetSearchRegion("jp")
	s.applySearch(q.gen, "t", client.SearchResult{}, http.ErrHandlerTimeout)
	if q.Status != SearchFailed || q.Stale || q.Result != nil {
		t.Fatalf("failed region switch: status=%v stale=%v result=%v", q.Status, q.Stale, q.Result)
	}

	// Empty result on region switch clears stale cleanly.
	s.SetSearchRegion("us")
	s.SetSearchRegion("jp")
	s.applySearch(q.gen, "t", client.SearchResult{}, nil)
	if q.Status != SearchReady || q.Stale || !NoHits(q.Result) {
		t.Fatalf("empty region switch: status=%v stale=%v noHits=%v", q.Status, q.Stale, NoHits(q.Result))
	}

	// Same-region account switch (restartMovedSearch) still drops old account results immediately.
	s.SetSearchRegion("us")
	s.Server.Accounts = []client.Account{
		{ID: "a-us-2", Region: "us", Default: true, Enabled: true, State: client.AccountActive},
		{ID: "a-jp", Region: "jp", Enabled: true, State: client.AccountActive},
	}
	if !s.restartMovedSearch("t") {
		t.Fatal("expected restartMovedSearch to fire on same-region account change")
	}
	if q.Result != nil || q.Stale {
		t.Fatalf("same-region account switch must drop previous account hits immediately: result=%v stale=%v", q.Result != nil, q.Stale)
	}
}

func TestArtistAndAlbumPagesReadInTheRegionOfTheSearch(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.Server.Accounts = accountsIn("us", "jp")
	got := requestsTo(t, s)
	s.SetSearchRegion("jp")
	s.OpenArtist("7")
	if r := nextRequest(t, got); r != "/api/v1/artists/7/albums?limit=25&storefront=jp" {
		t.Errorf("artist: %s", r)
	}
	s.SetSearchRegion("us")
	if s.Search.Artist.ID != "" {
		t.Errorf("the artist of jp stays open under us: %q", s.Search.Artist.ID)
	}
	h := hit("album", "42")
	h.URL = "https://music.apple.com/jp/album/x/42"
	s.OpenAlbum(h)
	if r := nextRequest(t, got); r != "/api/v1/albums/42?storefront=jp" {
		t.Errorf("album: %s", r)
	}
}

func TestLinkStorefront(t *testing.T) {
	t.Parallel()
	for link, want := range map[string]string{
		"https://music.apple.com/jp/album/x/42": "jp",
		"https://music.apple.com/US/song/1":     "us",
		"https://music.apple.com/album/x/42":    "",
		"https://example.com/jp/album/42":       "",
		"":                                      "",
	} {
		if got := LinkStorefront(link); got != want {
			t.Errorf("LinkStorefront(%q) = %q, want %q", link, got, want)
		}
	}
}

func TestSearchISRCStorefrontPrecedenceAndRegionSwitch(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.Server.Accounts = accountsIn("us", "jp")
	got := requestsTo(t, s)

	// Explicitly choose "us" region, then search an ISRC pinned to "jp":
	// storefront must be "jp" so it never conflicts with the chosen region.
	s.SetSearchRegion("us")
	s.WantSearch("isrc:jp:JPP302300157")
	s.Search.gen++
	s.startSearch("isrc:jp:JPP302300157")
	if r := nextRequest(t, got); r != "/api/v1/search?limit=6&storefront=jp&term=isrc%3Ajp%3AJPP302300157" {
		t.Fatalf("storefront-pinned ISRC sent %s, want storefront=jp", r)
	}

	// Changing region while a storefront-pinned ISRC is active should not re-query it.
	s.SetSearchRegion("jp")
	select {
	case unexpected := <-got:
		t.Fatalf("unexpected re-search for storefront-pinned ISRC: %s", unexpected)
	default:
	}

	// A bare ISRC (no storefront) follows the chosen region and re-runs on switch.
	s.WantSearch("isrc:USUM71703861")
	s.Search.gen++
	s.startSearch("isrc:USUM71703861")
	if r := nextRequest(t, got); r != "/api/v1/search?limit=6&storefront=jp&term=isrc%3AUSUM71703861" {
		t.Fatalf("bare ISRC under jp sent %s", r)
	}
	s.SetSearchRegion("us")
	if r := nextRequest(t, got); r != "/api/v1/search?limit=6&storefront=us&term=isrc%3AUSUM71703861" {
		t.Fatalf("bare ISRC after switching to us sent %s", r)
	}
}
