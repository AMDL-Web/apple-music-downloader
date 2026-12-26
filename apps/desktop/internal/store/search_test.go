package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// These follow the web console's apps/console/jstest/search.test.mjs.

func hit(typ, id string) client.SearchHit {
	return client.SearchHit{Type: typ, ID: id, Name: typ + " " + id, URL: "https://music.apple.com/cn/" + typ + "/x/" + id}
}

func group(next int, hits ...client.SearchHit) *client.HitGroup {
	return &client.HitGroup{Items: hits, NextOffset: next}
}

func ids(hits []client.SearchHit) string {
	var out []string
	for _, h := range hits {
		out = append(out, h.ID)
	}
	return strings.Join(out, ",")
}

// offlineClient gives the store a client whose context has ended, so a
// search it starts posts nothing back: the test drives the answers itself.
func offlineClient(t *testing.T, s *Store) {
	t.Helper()
	c, err := client.New("http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.client, s.ctx = c, ctx
}

func TestSearchTermOnlyWithoutALink(t *testing.T) {
	t.Parallel()
	if term, _ := SearchTerm("  yoru \n shika  ", false); term != "yoru shika" {
		t.Errorf("term = %q", term)
	}
	if term, _ := SearchTerm("yorushika https://music.apple.com/cn/album/1", true); term != "" {
		t.Errorf("a link previews instead, term = %q", term)
	}
	if term, long := SearchTerm(strings.Repeat("あ", SearchMaxTerm), false); term == "" || long {
		t.Error("200 characters should search")
	}
	if term, long := SearchTerm(strings.Repeat("あ", SearchMaxTerm+1), false); term != "" || !long {
		t.Error("201 characters should be too long")
	}
}

func TestSearchPageAppendsEachHitOnce(t *testing.T) {
	t.Parallel()
	g := appendPage(group(5, hit("song", "1"), hit("song", "2")), group(0, hit("song", "2"), hit("song", "3")))
	if ids(g.Items) != "1,2,3" || g.NextOffset != 0 {
		t.Errorf("page = %s next %d", ids(g.Items), g.NextOffset)
	}
}

func TestSearchNewTermKeepsTheLastAnswerUntilItsOwnLands(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.WantSearch("yorushika")
	first := s.Search.gen
	s.applySearch(first, "yorushika", client.SearchResult{Term: "yorushika", Songs: group(0, hit("song", "1"))}, nil)
	s.WantSearch("yoasobi")
	q := &s.Search
	if q.Status != SearchLoading || !q.Stale || q.Result == nil || ids(q.ShownHits()) != "1" {
		t.Fatalf("while loading: status %v stale %v hits %s", q.Status, q.Stale, ids(q.ShownHits()))
	}
	// The old term's late answer never replaces the new one.
	s.applySearch(first, "yorushika", client.SearchResult{Songs: group(0, hit("song", "9"))}, nil)
	if q.Status != SearchLoading {
		t.Fatalf("a late answer landed: status %v", q.Status)
	}
	s.applySearch(q.gen, "yoasobi", client.SearchResult{Songs: group(0, hit("song", "2"))}, nil)
	if q.Status != SearchReady || q.Stale || ids(q.ShownHits()) != "2" {
		t.Fatalf("after its answer: status %v stale %v hits %s", q.Status, q.Stale, ids(q.ShownHits()))
	}
	// Back to the first term: its answer comes back at once.
	s.WantSearch("yorushika")
	if q.Status != SearchReady || ids(q.ShownHits()) != "1" {
		t.Errorf("cached term: status %v hits %s", q.Status, ids(q.ShownHits()))
	}
	s.WantSearch("")
	if q.Status != SearchIdle || q.Result != nil {
		t.Errorf("cleared: status %v result %v", q.Status, q.Result)
	}
}

func TestSearchErrorIsNotCached(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.WantSearch("x")
	q := &s.Search
	s.applySearch(q.gen, "x", client.SearchResult{}, errors.New("upstream_timeout"))
	if q.Status != SearchFailed || q.Err != "upstream_timeout" {
		t.Fatalf("status %v err %q", q.Status, q.Err)
	}
	if _, ok := q.cache.get(s.searchKey("x")); ok {
		t.Error("an error was cached")
	}
	s.RetrySearch()
	if q.Status != SearchLoading {
		t.Errorf("retry: status %v", q.Status)
	}
}

func TestSearchMoreAppendsToOneGroup(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.WantSearch("t")
	q := &s.Search
	s.applySearch(q.gen, "t", client.SearchResult{Songs: group(5, hit("song", "1")), Albums: group(0, hit("album", "a"))}, nil)
	s.MoreSearch("songs")
	if q.More["songs"] != PageLoading {
		t.Fatalf("more state %v", q.More["songs"])
	}
	s.applyMore(q.gen, "t", "songs", nil, errors.New("boom"))
	if q.More["songs"] != PageFailed || ids(q.ShownHits()) != "a,1" {
		t.Fatalf("a failed page: state %v hits %s", q.More["songs"], ids(q.ShownHits()))
	}
	s.applyMore(q.gen, "t", "songs", group(0, hit("song", "1"), hit("song", "2")), nil)
	if ids(q.ShownHits()) != "a,1,2" || q.Result.Songs.NextOffset != 0 {
		t.Errorf("hits %s next %d", ids(q.ShownHits()), q.Result.Songs.NextOffset)
	}
	if r, _ := q.cache.get(s.searchKey("t")); ids(r.Songs.Items) != "1,2" {
		t.Error("the cache missed the new page")
	}
}

func TestArtistPagesOpenPageOnAndCache(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	a := &s.Search.Artist
	s.OpenArtist("7")
	if a.Status != SearchLoading {
		t.Fatalf("status %v", a.Status)
	}
	s.applyArtist(a.gen, "7", "", domain.ArtistIncludeAll, client.ArtistAlbums{Artist: hit("artist", "7"), Albums: *group(25, hit("album", "a"))}, nil, false)
	s.MoreArtist()
	s.applyArtist(a.gen, "7", "", domain.ArtistIncludeAll, client.ArtistAlbums{Albums: *group(0, hit("album", "b"))}, nil, true)
	if a.Status != SearchReady || ids(s.Search.ShownHits()) != "a,b" || a.Artist.ID != "7" {
		t.Fatalf("status %v albums %s artist %q", a.Status, ids(s.Search.ShownHits()), a.Artist.ID)
	}
	s.OpenArtist("")
	s.OpenArtist("7")
	if a.Status != SearchReady || ids(a.Albums.Items) != "a,b" {
		t.Errorf("cached artist: status %v albums %s", a.Status, ids(a.Albums.Items))
	}
	s.OpenArtist("8")
	s.applyArtist(a.gen, "8", "", domain.ArtistIncludeAll, client.ArtistAlbums{}, errors.New("upstream_error"), false)
	if a.Status != SearchFailed {
		t.Errorf("failed artist: status %v", a.Status)
	}
}

func TestOpenArtistHitPreservesMetadataDuringLoad(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	artist := hit("artist", "42")
	artist.Name = "Utada"
	artist.Genre = "J-Pop"
	artist.ArtworkURL = "https://example.com/{w}x{h}.jpg"
	artist.ArtworkBgColor = "3a2614"

	s.OpenArtistHit(artist)
	a := &s.Search.Artist
	if a.Status != SearchLoading || a.Artist.Name != "Utada" || a.Artist.ArtworkBgColor != "3a2614" {
		t.Fatalf("during load: status=%v artist=%+v", a.Status, a.Artist)
	}
	s.applyArtist(a.gen, "42", "", domain.ArtistIncludeAll, client.ArtistAlbums{}, errors.New("upstream_error"), false)
	if a.Status != SearchFailed || a.Artist.Name != "Utada" {
		t.Fatalf("after fail: status=%v artist=%+v", a.Status, a.Artist)
	}
	s.RetryArtist()
	if a.Status != SearchLoading || a.Artist.Name != "Utada" {
		t.Fatalf("after retry: status=%v artist=%+v", a.Status, a.Artist)
	}
	// A response lacking artist artwork or colors preserves the hit's metadata.
	s.applyArtist(a.gen, "42", "", domain.ArtistIncludeAll, client.ArtistAlbums{
		Artist: client.SearchHit{Type: "artist", ID: "42", Name: "Utada Hikaru", ArtworkURL: artist.ArtworkURL},
		Albums: *group(0, hit("album", "a1")),
	}, nil, false)
	if a.Status != SearchReady || a.Artist.Name != "Utada Hikaru" || a.Artist.ArtworkURL != artist.ArtworkURL || a.Artist.ArtworkBgColor != artist.ArtworkBgColor {
		t.Fatalf("after ready: status=%v artist=%+v", a.Status, a.Artist)
	}
}

func TestHitMarkReadsTheRecordWithTheNewestNews(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	h := hit("album", "1")
	h.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1", ActiveJobID: "j", State: domain.RecordPartial, TracksDone: 3, TracksWanted: 9}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{{ID: "j", Status: domain.JobRunning}}})
	if m, id := s.HitMark(h); m != MarkActive || id != "j" {
		t.Fatalf("record's run: mark %v %q", m, id)
	}
	// Once the feed ends the run, the hit's record stands as it was read.
	s.upsert(domain.Job{ID: "j", Status: domain.JobCompleted})
	if m, _ := s.HitMark(h); m != MarkPartial {
		t.Errorf("run ended: mark %v", m)
	}
	feed := func(r map[string]any) {
		s.applyMessage(domain.DownloadFeedMessage{Type: "resource_updated", ResourceKind: domain.ResourceAlbum, ResourceID: "1", Resource: r})
	}
	feed(map[string]any{"state": "complete", "tracks_done": 9, "tracks_wanted": 9, "wanted_all": true})
	if m, _ := s.HitMark(h); m != MarkDone {
		t.Errorf("record complete: mark %v", m)
	}
	feed(map[string]any{"state": "partial", "tracks_done": 3, "tracks_wanted": 9, "paused": true})
	if m, _ := s.HitMark(h); m != MarkPaused {
		t.Errorf("record paused: mark %v", m)
	}
	// A song reads its own track: done, or waiting with its album.
	song := hit("song", "s")
	song.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1", SongState: domain.AudioDone}
	if m, _ := s.HitMark(song); m != MarkDone {
		t.Errorf("song done: mark %v", m)
	}
	song.Resource.SongState = domain.AudioPending
	if m, _ := s.HitMark(song); m != MarkPaused {
		t.Errorf("song waiting in a paused album: mark %v", m)
	}
	song.Resource.SongState = domain.AudioUnavailable
	if m, _ := s.HitMark(song); m != MarkNone {
		t.Errorf("song not offered: mark %v", m)
	}
	// An album found without a record reads the one the feed names.
	fresh := hit("album", "2")
	if m, _ := s.HitMark(fresh); m != MarkNone {
		t.Errorf("no record: mark %v", m)
	}
	s.applyMessage(domain.DownloadFeedMessage{Type: "resource_updated", ResourceKind: domain.ResourceAlbum, ResourceID: "2",
		Resource: map[string]any{"state": "complete", "tracks_done": 5, "tracks_wanted": 5, "wanted_all": true}})
	if m, _ := s.HitMark(fresh); m != MarkDone {
		t.Errorf("record added by the feed: mark %v", m)
	}
	// A run started from the search wins while it is queued or running.
	s.Search.sent[HitKey(h)] = "k"
	s.upsert(domain.Job{ID: "k", Status: domain.JobQueued})
	if m, id := s.HitMark(h); m != MarkActive || id != "k" {
		t.Errorf("sent job: mark %v %q", m, id)
	}
	s.remove("k")
	if m, _ := s.HitMark(h); m != MarkPaused {
		t.Errorf("deleted job: mark %v", m)
	}
}

// A record removed elsewhere (the CLI, another window) is no longer shown:
// the feed's resource_deleted drops its mark, and a hit read before it
// marks nothing until the record comes back.
func TestHitMarkForgetsARecordRemovedElsewhere(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	h := hit("album", "1")
	h.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1", State: domain.RecordComplete, TracksDone: 2, TracksWanted: 2, WantedAll: true}
	if m, _ := s.HitMark(h); m != MarkDone {
		t.Fatalf("before: mark %v", m)
	}
	s.applyMessage(domain.DownloadFeedMessage{Type: "resource_deleted", ResourceKind: domain.ResourceAlbum, ResourceID: "1"})
	if m, _ := s.HitMark(h); m != MarkNone {
		t.Errorf("record removed: mark %v, want none", m)
	}
	if r := s.RecordMark(domain.ResourceAlbum, "1"); r != nil {
		t.Errorf("record removed: the store keeps %+v", r)
	}
	s.applyMessage(domain.DownloadFeedMessage{Type: "resource_updated", ResourceKind: domain.ResourceAlbum, ResourceID: "1",
		Resource: map[string]any{"state": "none", "tracks_done": 0, "tracks_wanted": 2, "paused": true}})
	if m, _ := s.HitMark(h); m != MarkPaused {
		t.Errorf("record added again: mark %v, want the feed's", m)
	}
}

func TestArtistCacheFollowsMembershipOwnerAndIgnoresLatePages(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.Server.Accounts = accountsIn("jp")
	a := &s.Search.Artist
	s.OpenArtist("7")
	s.applyArtist(a.gen, "7", "", domain.ArtistIncludeAll, client.ArtistAlbums{Albums: *group(25, hit("album", "original"))}, nil, false)
	s.MoreArtist()
	oldGen := a.gen
	s.Server.Accounts[0].ID = "another"
	s.OpenArtist("7")
	s.applyArtist(oldGen, "7", "", domain.ArtistIncludeAll, client.ArtistAlbums{Albums: *group(0, hit("album", "late"))}, nil, true)
	if a.Status != SearchLoading || len(a.Albums.Items) > 0 {
		t.Fatalf("old account's shelf survived the switch: %s", ids(a.Albums.Items))
	}
	s.OpenArtist("")
	s.OpenArtist("7")
	if a.Status != SearchLoading {
		t.Fatal("late page populated the new owner's cache")
	}
}

func TestArtistCacheRevalidatesOnlyWholeShelves(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/artists/7/albums", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"artist":{"id":"7"},"albums":{"items":[{"id":"v%d"}]}}`, n.Add(1))
	})
	s, settle := live(t, mux)
	now := time.Unix(1_800_000_000, 0)
	s.SetClock(func() time.Time { return now })
	a := &s.Search.Artist
	open := func() { s.OpenArtistIn(hit("artist", "7"), "jp") }
	open()
	settle(func() bool { return a.Status == SearchReady })
	s.OpenArtist("")
	now = now.Add(artistFreshFor)
	for range 5 {
		open()
		if a.Status != SearchReady || ids(a.Albums.Items) != "v1" {
			t.Fatalf("lost whole shelf during refresh: %v %s", a.Status, ids(a.Albums.Items))
		}
	}
	settle(func() bool { return ids(a.Albums.Items) == "v2" })
	if n.Load() != 2 {
		t.Fatalf("repeated artist reads: %d", n.Load())
	}
	s.applyArtist(a.gen, "7", "jp", domain.ArtistIncludeAll, client.ArtistAlbums{Albums: *group(0, hit("album", "another-page"))}, nil, true)
	s.OpenArtist("")
	now = now.Add(artistFreshFor)
	open()
	if a.Status != SearchLoading || len(a.Albums.Items) > 0 {
		t.Fatalf("reopened an old multi-page shelf: %s", ids(a.Albums.Items))
	}
}

func TestSearchDoesNotCacheAnOldOwnersAnswer(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.Server.Accounts = accountsIn("jp")
	s.WantSearch("t")
	s.startSearch("t")
	q := &s.Search
	s.Server.Accounts[0].ID = "another"
	s.applySearch(q.gen, "t", client.SearchResult{Albums: group(0, hit("album", "old"))}, nil)
	if q.Status != SearchLoading || q.Result != nil || s.showCachedSearch("t") {
		t.Fatalf("late search result reused by another account: %v", q.Result)
	}
}

func TestArtistStartupCanAdoptOnlyUnmarkedCatalogResults(t *testing.T) {
	t.Parallel()
	for _, personal := range []bool{false, true} {
		s, _ := newTestStore(t)
		offlineClient(t, s)
		a := &s.Search.Artist
		s.OpenArtistIn(hit("artist", "7"), "us")
		s.Server.Accounts = accountsIn("us")
		h := hit("album", "1")
		if personal {
			h.InAppleLibrary = new(true)
		}
		s.applyArtist(a.gen, "7", "us", domain.ArtistIncludeAll, client.ArtistAlbums{Storefront: "us", Albums: *group(0, h)}, nil, false)
		if personal && a.Status != SearchLoading || !personal && a.Status != SearchReady {
			t.Fatalf("personal=%v, status=%v", personal, a.Status)
		}
	}
}

func TestArtistShelfSwitchWaitsForTheCurrentAccount(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	a := &s.Search.Artist
	s.OpenArtist("7")
	artist := hit("artist", "7")
	artist.InAppleLibrary = new(true)
	s.applyArtist(a.gen, "7", "", domain.ArtistIncludeAll, client.ArtistAlbums{Artist: artist, Albums: *group(0, hit("album", "old"))}, nil, false)
	s.Server.Accounts = accountsIn("jp")
	s.SelectArtistInclude(domain.ArtistIncludeSingles)
	if !a.Switching || a.Artist.InAppleLibrary != nil || len(a.Albums.Items) != 0 {
		t.Fatal("shelf change completed before the first account-bound answer or leaked old marks")
	}
	s.Server.Accounts[0].ID = "another"
	s.applyArtist(a.gen, "7", "", domain.ArtistIncludeSingles, client.ArtistAlbums{Albums: *group(0, hit("album", "late"))}, nil, false)
	if !a.Switching || len(a.Albums.Items) != 0 {
		t.Fatal("a superseded reply ended the transition")
	}
	s.applyArtist(a.gen, "7", "", domain.ArtistIncludeSingles, client.ArtistAlbums{Albums: *group(0, hit("album", "current"))}, nil, false)
	if a.Switching || ids(a.Albums.Items) != "current" {
		t.Fatalf("current shelf: %v %s", a.Switching, ids(a.Albums.Items))
	}
}

func TestVisibleSearchFollowsSameRegionAccountChanges(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.Server.Accounts = accountsIn("jp")
	s.WantSearch("t")
	q := &s.Search
	h := hit("album", "1")
	h.InAppleLibrary = new(true)
	gen := q.gen
	s.applySearch(gen, "t", client.SearchResult{Storefront: "jp", Albums: group(0, h)}, nil)
	s.WantSearch("t")
	if q.Status != SearchReady || q.Result == nil || q.gen != gen {
		t.Fatal("an unchanged frame restarted the search")
	}
	s.Server.Accounts[0].ID = "another"
	s.WantSearch("t")
	s.WantSearch("t")
	if q.Status != SearchLoading || q.Result != nil || q.gen != gen+1 {
		t.Fatalf("owner change left status=%v result=%v generation=%d", q.Status, q.Result, q.gen)
	}
}

func TestAccountPollRefreshesVisibleSearchAndArtistWithoutTyping(t *testing.T) {
	t.Parallel()
	var searches, shelves atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/accounts", func(w http.ResponseWriter, r *http.Request) {
		accounts := accountsIn("jp")
		accounts[0].ID = "next"
		testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: accounts})
	})
	mux.HandleFunc("/api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("types") == "" {
			searches.Add(1)
		}
		testkit.Reply(w, http.StatusOK, client.SearchResult{Storefront: "jp", Albums: group(0, hit("album", "new"))})
	})
	mux.HandleFunc("/api/v1/artists/7/albums", func(w http.ResponseWriter, r *http.Request) {
		shelves.Add(1)
		testkit.Reply(w, http.StatusOK, client.ArtistAlbums{Storefront: "jp", Albums: *group(0, hit("album", "new"))})
	})
	s, settle := live(t, mux)
	s.Server.Accounts = accountsIn("jp")
	old := hit("album", "old")
	old.InAppleLibrary = new(true)
	q := &s.Search
	q.cache.put(s.searchKey("t"), client.SearchResult{Storefront: "jp", Albums: group(0, old)})
	s.WantSearch("t")
	q.Artist.cache.put(s.artistCacheKey("7", domain.ArtistIncludeAll, "jp"), artistEntry{
		ArtistAlbums: client.ArtistAlbums{Storefront: "jp", Albums: *group(0, old)}, readAt: s.now(),
	})
	s.OpenArtist("7")
	s.WatchAccounts()
	settle(func() bool { return !s.accountsReading && q.Status == SearchReady && q.Artist.Status == SearchReady })
	if ids(q.Result.Albums.Items) != "new" || ids(q.Artist.Albums.Items) != "new" || searches.Load() != 1 || shelves.Load() != 1 {
		t.Fatalf("after poll: search=%s (%d reads) shelf=%s (%d reads)", ids(q.Result.Albums.Items), searches.Load(), ids(q.Artist.Albums.Items), shelves.Load())
	}
}

func TestCachedSearchMusicVideosProbe(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	probes := map[string]int{}
	raceGate, raceStarted := make(chan struct{}), make(chan struct{})
	var closeRace sync.Once
	releaseRace := func() { closeRace.Do(func() { close(raceGate) }) }
	defer releaseRace()

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/search" {
			http.NotFound(w, r)
			return
		}
		term, types, sf := r.URL.Query().Get("term"), r.URL.Query().Get("types"), r.URL.Query().Get("storefront")
		if types == "" {
			testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, Storefront: sf, Albums: group(0, hit("album", "alb-"+term))})
			return
		}
		mu.Lock()
		probes[sf+"|"+term+"|"+types]++
		attempt := probes[sf+"|"+term+"|"+types]
		mu.Unlock()
		switch {
		case term == "flaky" && attempt == 1:
			http.Error(w, "upstream_timeout", http.StatusBadGateway)
		case term == "race" && attempt == 1:
			close(raceStarted)
			<-raceGate
			testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: group(0, hit("music-video", "mv-stale"))})
		case term == "race":
			testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: group(0, hit("music-video", "mv-fresh"))})
		case term == "empty":
			testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: &client.HitGroup{Items: []client.SearchHit{}}})
		default:
			testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: group(0, hit("music-video", "mv-"+term+sf))})
		}
	}))
	s.Server.Accounts = accountsIn("us", "jp")
	q := &s.Search
	count := func(sf, term, typ string) int { mu.Lock(); defer mu.Unlock(); return probes[sf+"|"+term+"|"+typ] }
	ready := func(term string) {
		s.WantSearch(term)
		settle(func() bool { return q.Term == term && q.Status == SearchReady })
	}

	// Non-MV tab skips probe; cached MV probes once and skips probed empty/hit entries.
	s.FocusGroup("albums")
	ready("foo")
	ready("empty")
	s.WantSearch("foo")
	if q.More["albums"] != PageIdle || count("", "foo", "albums") != 0 || count("", "foo", "music-videos") != 0 {
		t.Fatalf("non-MV cached tab probed: %v", q.More)
	}
	s.WantSearch("empty")
	s.FocusGroup("music-videos")
	settle(func() bool { return q.More["music-videos"] == PageIdle && count("", "empty", "music-videos") == 1 })
	s.WantSearch("foo")
	if q.More["music-videos"] != PageLoading {
		t.Fatalf("cached WantSearch on music-videos did not start probe: %v", q.More)
	}
	settle(func() bool { return q.More["music-videos"] == PageIdle && ids(q.ShownHits()) == "mv-foo" })
	s.WantSearch("empty")
	s.WantSearch("foo")
	if count("", "empty", "music-videos") != 1 || count("", "foo", "music-videos") != 1 {
		t.Fatalf("redundant cached MV probes: empty=%d foo=%d", count("", "empty", "music-videos"), count("", "foo", "music-videos"))
	}

	// Region switch cache hit on music-videos probes restored storefront.
	s.FocusGroup("albums")
	s.SetSearchRegion("us")
	ready("reg")
	s.SetSearchRegion("jp")
	settle(func() bool { return q.Term == "reg" && q.Status == SearchReady })
	s.FocusGroup("music-videos")
	settle(func() bool { return q.More["music-videos"] == PageIdle && count("jp", "reg", "music-videos") == 1 })
	s.SetSearchRegion("us")
	if q.More["music-videos"] != PageLoading {
		t.Fatalf("cached SetSearchRegion on music-videos did not start probe: %v", q.More)
	}
	settle(func() bool { return q.More["music-videos"] == PageIdle && ids(q.ShownHits()) == "mv-regus" })

	// Failed probe stays PageFailed across tab switch, recovers on retry; stale probe dropped; ISRC skips.
	s.FocusGroup("")
	ready("flaky")
	settle(func() bool { return q.More["music-videos"] == PageFailed })
	if q.Status != SearchReady || q.Err != "" || ids(q.ShownHits()) != "alb-flaky" {
		t.Fatalf("failed probe disturbed overview: %+v", q)
	}
	s.FocusGroup("albums")
	s.FocusGroup("music-videos")
	if q.More["music-videos"] != PageFailed || count("us", "flaky", "music-videos") != 1 {
		t.Fatalf("tab switch hammered failed probe: more=%v count=%d", q.More, count("us", "flaky", "music-videos"))
	}
	s.MoreSearch("music-videos")
	settle(func() bool { return q.More["music-videos"] == PageIdle && ids(q.ShownHits()) == "mv-flakyus" })

	s.FocusGroup("albums")
	ready("race")
	s.FocusGroup("")
	staleGen := q.gen
	select {
	case <-raceStarted:
	case <-time.After(testkit.Stall):

		t.Fatal("music video probe request never arrived")
	}
	s.WantSearch("empty")
	s.FocusGroup("music-videos")
	s.WantSearch("race")
	settle(func() bool { return q.More["music-videos"] == PageIdle && ids(q.ShownHits()) == "mv-fresh" })
	releaseRace()
	s.applyMore(staleGen, "race", "music-videos", group(0, hit("music-video", "mv-stale")), nil)
	if ids(q.ShownHits()) != "mv-fresh" {
		t.Fatalf("stale probe overwrote fresh: %s", ids(q.ShownHits()))
	}
	ready("isrc:USUM71703861")
	if count("us", "isrc:USUM71703861", "music-videos") != 0 {
		t.Fatalf("ISRC unexpectedly probed music-videos")
	}
}

func TestSearchCancelsPreviousOwnersReads(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"", "songs", "music-videos"} {
		t.Run("types="+typ, func(t *testing.T) {
			t.Parallel()
			started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			defer close(release)
			var held atomic.Bool
			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/search" {
					http.NotFound(w, r)
					return
				}
				if r.URL.Query().Get("types") == typ && held.CompareAndSwap(false, true) {
					close(started)
					select {
					case <-r.Context().Done():
						close(canceled)
					case <-release:
					}
					return
				}
				testkit.Reply(w, http.StatusOK, client.SearchResult{Term: "t", Songs: group(6, hit("song", "1"))})
			}))
			s.Server.Accounts = accountsIn("jp")
			s.WantSearch("t")
			settle(func() bool { return !s.Search.Sent.IsZero() })
			if typ != "" {
				settle(func() bool { return s.Search.Status == SearchReady })
				if typ == "songs" {
					s.MoreSearch("songs")
				}
			}
			testkit.Await(t, started)
			s.Server.Accounts[0].ID = "another"
			s.followSearchOwner()
			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatal("old account request still in flight")
			}
			settle(func() bool { return s.Search.Status == SearchReady })
		})
	}
}
