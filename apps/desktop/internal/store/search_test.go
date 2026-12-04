package store

import (
	"context"
	"errors"
	"strings"
	"testing"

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
	g := appendPage(group(5, hit("song", "1"), hit("song", "2")), group(0, hit("song", "2"), hit("song", "3")))
	if ids(g.Items) != "1,2,3" || g.NextOffset != 0 {
		t.Errorf("page = %s next %d", ids(g.Items), g.NextOffset)
	}
}

func TestSearchNewTermKeepsTheLastAnswerUntilItsOwnLands(t *testing.T) {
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
	feed(map[string]any{"state": "complete", "tracks_done": 9, "tracks_wanted": 9})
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
		Resource: map[string]any{"state": "complete", "tracks_done": 5, "tracks_wanted": 5}})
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
	s, _ := newTestStore(t)
	h := hit("album", "1")
	h.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "1", State: domain.RecordComplete, TracksDone: 2, TracksWanted: 2}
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

func TestSearchFocusStaysWhileTheWordsChangeAndEndsWithThem(t *testing.T) {
	s, _ := newTestStore(t)
	offlineClient(t, s)
	s.WantSearch("one last k")
	s.FocusGroup("playlists")
	s.WantSearch("one last kiss")
	if s.Search.Focus != "playlists" {
		t.Errorf("editing the words left the focus on %q", s.Search.Focus)
	}
	s.WantSearch("")
	if s.Search.Focus != "" {
		t.Errorf("clearing the field left the focus on %q", s.Search.Focus)
	}
}

func TestNoHitsMeansEveryGroupIsEmpty(t *testing.T) {
	if NoHits(nil) {
		t.Error("no answer yet is not an empty answer")
	}
	if !NoHits(&client.SearchResult{Songs: group(0), Playlists: group(0)}) {
		t.Error("groups without hits")
	}
	if NoHits(&client.SearchResult{Songs: group(0), Artists: group(0, hit("artist", "1"))}) {
		t.Error("one group has a hit")
	}
}
