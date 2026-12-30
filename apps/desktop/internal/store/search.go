package store

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
)

// Catalog search pages and marks hits as the web console's lib/search.js
// does: keep the page sizes in step. The console shows no playlists and no
// group alone.
const (
	// SearchMaxTerm is the longest term the backend searches (GET search).
	SearchMaxTerm = 200
	// SearchFirst is the hits per group of a new term, at least what the
	// overview shows of a group at its widest; SearchMore what a
	// group's next page adds; ArtistPage the albums per page of an artist.
	SearchFirst, SearchMore, ArtistPage = 6, 25, 25
	// searchDelay waits for typing to pause before a search starts.
	searchDelay = 300 * time.Millisecond
	// searchCacheMax bounds the answers kept, oldest dropped first.
	searchCacheMax = 30
)

// SearchGroups are the result groups in the order they are shown.
var SearchGroups = []string{"albums", "songs", "playlists", "artists", "music-videos"}

// SearchStatus is how far a search or an artist's first page has come.
type SearchStatus int

// Search statuses.
const (
	SearchIdle SearchStatus = iota
	SearchLoading
	SearchReady
	SearchFailed
)

// PageState is a further page being read, or the last one that failed.
type PageState int

// Page states.
const (
	PageIdle PageState = iota
	PageLoading
	PageFailed
)

// Search is the catalog search home shows for words in its field, and the
// artist opened from it.
type Search struct {
	// Term is the words searched; "" when idle.
	Term   string
	Status SearchStatus
	// Result is the answer for Term. While a new term loads it keeps the last
	// answer and Stale is set, so the list keeps its height until the new one
	// lands.
	Result  *client.SearchResult
	Stale   bool
	Err     string
	ErrKind ErrorKind
	// Sent is when the read of Term left, zero while typing pauses
	// (searchDelay): a view says it waits, or dims what it shows, only
	// once the read is slow from there.
	Sent time.Time
	// More is a group's next page while it loads or after it failed.
	More map[string]PageState
	// Focus is the group shown alone, page after page, or "" for the
	// overview, the first hits of every group. It stays as the words
	// change, and clearing the field drops it.
	Focus string
	// Overview is how many hits of a group the overview shows, as the view
	// lays it out for its width (SetOverview); a group without one shows
	// every hit read.
	Overview map[string]int
	// FocusedCount is how many hits of a focused group are rendered while more
	// pages are still available (SetFocusedCount), holding back a trailing
	// partial row until the next page arrives.
	FocusedCount map[string]int
	// Artist is the artist whose albums show instead of the hits.
	Artist ArtistPages
	// Region is the storefront the person chose to search, "" until they do;
	// the backend's default then answers (SearchRegion).
	Region string
	// Album is the album the album screen shows, opened from a hit.
	Album AlbumPage
	// Starting holds the hits whose download is being submitted, by HitKey,
	// with when each left.
	Starting map[string]time.Time

	want           string
	key            string
	gen            int
	pendingConnect bool
	ctx            context.Context
	cancel         context.CancelFunc
	cache          *lru[client.SearchResult]
	// sent maps a HitKey to the job a download from here started.
	sent map[string]string
	// gone holds the jobs deleted while the app watched.
	gone map[string]bool
	// songWatch holds the songs submitted from here, by HitKey, with when.
	songWatch map[string]time.Time
	// songReading counts the reads of the songs shown that are out.
	songReading int
	// emptyProbed remembers cached search keys whose type-scoped fallback probe
	// succeeded (e.g. music-videos omitted by Apple's multi-type search).
	emptyProbed *lru[struct{}]
}

// PendingConnect reports whether a query was entered while disconnected and is
// waiting to start on the next backend bind.
func (q *Search) PendingConnect() bool { return q.pendingConnect }

// ArtistPages is one artist, its non-empty native Apple Music shelves, and the
// pages of releases read so far for the selected Include shelf.
type ArtistPages struct {
	ID         string
	Storefront string
	Include    string
	// LoadedInclude records the shelf whose items currently populate Albums so
	// header counts and bulk CTAs stay aligned while another shelf is switching.
	LoadedInclude string
	PrimaryTotal  int
	Sections      []client.ArtistSection
	Status        SearchStatus
	Switching     bool
	Artist        client.SearchHit
	Albums        client.HitGroup
	Err           string
	ErrKind       ErrorKind
	More          PageState
	// ShownCount is how many releases of the open artist are currently rendered
	// while more pages remain (SetShownCount), holding back a trailing partial
	// row until the next page arrives.
	ShownCount int

	gen            int
	key            string
	pendingConnect bool
	pendingSwitch  bool
	cancel         context.CancelFunc
	readAt         time.Time
	cache          *lru[artistEntry]
}

// DisplayInclude returns the shelf whose releases are currently shown in Albums.
// While Switching to another shelf, this stays on LoadedInclude so counts and
// bulk download labels match the visible cards until the new shelf lands.
func (a *ArtistPages) DisplayInclude() string {
	if a.Switching && a.LoadedInclude != "" {
		return a.LoadedInclude
	}
	return a.Include
}

const artistFreshFor = 15 * time.Minute

type artistEntry struct {
	client.ArtistAlbums
	readAt time.Time
	whole  bool
	gen    int
}

func (s *Search) reset() {
	*s = Search{
		cache:       newLRU[client.SearchResult](searchCacheMax),
		emptyProbed: newLRU[struct{}](searchCacheMax),
		sent:        map[string]string{},
		gone:        map[string]bool{},
		Starting:    map[string]time.Time{},
	}
	s.Artist.cache = newLRU[artistEntry](searchCacheMax)
	s.Album = newAlbumPage()
}

// SearchTerm is what the field's text searches for: its words joined by
// single spaces. It is "" when the text holds a link, which previews instead,
// and when it runs past SearchMaxTerm characters (tooLong).
func SearchTerm(text string, hasLinks bool) (term string, tooLong bool) {
	if hasLinks {
		return "", false
	}
	term = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(term) > SearchMaxTerm {
		return "", true
	}
	return term, false
}

// HitKey is the key a hit is tracked by: its type and id, as a job of it is.
func HitKey(h client.SearchHit) string { return h.Type + ":" + h.ID }

// stopReads invalidates posted callbacks as well as aborting all requests
// for the previous query, including paging and background refreshes.
func (q *Search) stopReads() {
	q.gen++
	if q.cancel != nil {
		q.cancel()
		q.ctx, q.cancel = nil, nil
	}
	q.songReading = 0
}

// Cached answers can start a new generation with just a group read.
func (s *Store) searchContext() context.Context {
	q := &s.Search
	if q.ctx == nil {
		q.ctx, q.cancel = context.WithCancel(s.ctx)
	}
	return q.ctx
}

// WantSearch asks for term's hits. A new term starts once typing pauses,
// a cached answer comes back at once, and "" clears the search.
func (s *Store) WantSearch(term string) { s.wantSearch(term, false) }

// SearchNow commits a selected completion without the typing pause.
func (s *Store) SearchNow(term string) { s.wantSearch(term, true) }

func (s *Store) wantSearch(term string, immediate bool) {
	q := &s.Search
	if term == q.want && !(immediate && q.Status == SearchLoading && q.Sent.IsZero()) {
		s.followSearchOwner()
		return
	}
	q.want = term
	q.stopReads()
	// A new term shows its own hits, not the artist opened from the last.
	s.OpenArtist("")
	if term == "" {
		*q = Search{Region: q.Region, cache: q.cache, emptyProbed: q.emptyProbed, sent: q.sent, gone: q.gone, songWatch: q.songWatch, Starting: q.Starting, Artist: q.Artist, Album: q.Album, want: term, gen: q.gen}
		s.markDirty(DirtySearch)
		return
	}
	if s.showCachedSearch(term) {
		q.pendingConnect = false
		return
	}
	if s.client == nil {
		q.pendingConnect = true
		q.Term, q.Status, q.Result, q.Stale, q.Err, q.ErrKind, q.More = term, SearchFailed, nil, false, locales.StoreNotConnected(), ErrKindUnreachable, nil
		s.markDirty(DirtySearch)
		return
	}
	q.pendingConnect = false
	if immediate {
		s.startSearch(term)
		return
	}
	// The list keeps its height while typing pauses.
	q.Term, q.Status, q.Stale, q.Err, q.ErrKind, q.More, q.Sent = term, SearchLoading, q.Result != nil, "", ErrKindUnknown, nil, time.Time{}
	s.markDirty(DirtySearch)
	gen, ctx, epoch := q.gen, s.searchContext(), s.dbEpoch
	s.after(searchDelay, func() {
		s.postEpoch(ctx, epoch, func() {
			if s.Search.gen == gen {
				s.startSearch(term)
			}
		})
	})
}

// RetrySearch searches the current term again after an error.
func (s *Store) RetrySearch() {
	if q := &s.Search; q.Status == SearchFailed && q.Term != "" {
		q.stopReads()
		s.startSearch(q.Term)
	}
}

func (s *Store) startSearch(term string) {
	q := &s.Search
	q.key = s.searchKey(term)
	q.Term, q.Status, q.Stale, q.Err, q.ErrKind, q.More, q.Sent = term, SearchLoading, q.Result != nil, "", ErrKindUnknown, nil, s.now()
	s.markDirty(DirtySearch)
	if s.client == nil {
		q.pendingConnect = true
		q.Status, q.Stale, q.Err, q.ErrKind = SearchFailed, false, locales.StoreNotConnected(), ErrKindUnreachable
		return
	}
	q.pendingConnect = false
	c, ctx, epoch, gen, storefront := s.client, s.searchContext(), s.dbEpoch, q.gen, s.searchStorefrontFor(term)
	go func() {
		r, err := c.Search(ctx, client.SearchQuery{Term: term, Storefront: storefront, Limit: SearchFirst})
		s.postEpoch(ctx, epoch, func() { s.applySearch(gen, term, r, err) })
	}()
}

func (s *Store) followSearchOwner() {
	if s.AccountChanging() {
		return
	}
	q := &s.Search
	// Let an anonymous startup read finish so publicFirstPage can adopt it.
	// A request already bound to an account must stop as soon as it moves.
	ownedRead := q.Status == SearchLoading && !strings.HasPrefix(q.key, "\x00")
	if q.key != "" && (q.Status == SearchReady || ownedRead) {
		s.restartMovedSearch(q.Term)
	}
	a := &q.Artist
	if a.Status == SearchReady && a.key != "" && a.key != s.artistCacheKey(a.ID, a.Include, a.Storefront) {
		s.openShelf(a.ID, a.Storefront, a.Include, a.Artist, a.Switching)
	}
}

// restartMovedSearch prevents an old account's membership marks from
// following a page into a new account's cache, even within one storefront.
func (s *Store) restartMovedSearch(term string) bool {
	q := &s.Search
	if q.key == s.searchKey(term) {
		return false
	}
	q.stopReads()
	q.Result = nil
	if !s.showCachedSearch(term) {
		s.startSearch(term)
	}
	return true
}

// applySearch takes the answer of the search started at gen, unless the
// field has moved on since.
func (s *Store) applySearch(gen int, term string, r client.SearchResult, err error) {
	q := &s.Search
	if q.gen != gen {
		return
	}
	if err == nil && publicFirstPage(q.key, r.Storefront, cmp.Or(SearchTermStorefront(term), s.SearchRegion()), r.Songs, r.Albums, r.Artists, r.Playlists, r.MusicVideos) {
		q.key = s.searchKey(term)
	}
	if s.restartMovedSearch(term) {
		return
	}
	if err != nil {
		q.Status, q.Result, q.Stale, q.Err, q.ErrKind = SearchFailed, nil, false, Reason(err), ClassifyError(err)
		s.markDirty(DirtySearch)
		return
	}
	q.cache.put(q.key, r)
	if q.emptyProbed != nil {
		q.emptyProbed.drop(emptyProbeKey(q.key, "music-videos"))
	}
	q.Status, q.Result, q.Stale, q.Err, q.ErrKind = SearchReady, &r, false, "", ErrKindUnknown
	s.markDirty(DirtySearch)
	s.ensureMusicVideos()
}

// MoreSearch reads group's next page and adds it after the hits shown.
func (s *Store) MoreSearch(group string) {
	q := &s.Search
	if q.Status != SearchReady || q.Stale || q.pendingConnect || q.Result == nil || q.More[group] == PageLoading {
		return
	}
	g := hitGroup(q.Result, group)
	// A failed type-scoped first page has no cursor to retry.
	if group == "music-videos" && q.More[group] == PageFailed && (g == nil || len(g.Items) == 0 && g.NextOffset == 0) {
		delete(q.More, group)
		if q.emptyProbed != nil {
			q.emptyProbed.drop(emptyProbeKey(q.key, group))
		}
		s.ensureMusicVideos()
		return
	}
	if g == nil || g.NextOffset == 0 || s.client == nil || s.restartMovedSearch(q.Term) {
		return
	}
	if q.More == nil {
		q.More = map[string]PageState{}
	}
	q.More[group] = PageLoading
	s.markDirty(DirtySearch)
	c, ctx, epoch, gen, term, offset, storefront := s.client, s.searchContext(), s.dbEpoch, q.gen, q.Term, g.NextOffset, s.searchStorefrontFor(q.Term)
	go func() {
		r, err := c.Search(ctx, client.SearchQuery{Term: term, Storefront: storefront, Types: []string{group}, Offset: offset, Limit: SearchMore})
		s.postEpoch(ctx, epoch, func() { s.applyMore(gen, term, group, hitGroup(&r, group), err) })
	}()
}

func (s *Store) applyMore(gen int, term, group string, page *client.HitGroup, err error) {
	q := &s.Search
	if q.gen != gen || q.Result == nil || s.restartMovedSearch(term) {
		return
	}
	if err != nil {
		q.More[group] = PageFailed
		s.markDirty(DirtySearch)
		return
	}
	delete(q.More, group)
	next := *q.Result
	merged := appendPage(hitGroup(&next, group), page)
	switch group {
	case "songs":
		next.Songs = merged
	case "albums":
		next.Albums = merged
	case "playlists":
		next.Playlists = merged
	case "artists":
		next.Artists = merged
	case "music-videos":
		next.MusicVideos = merged
	}
	q.Result = &next
	q.cache.put(q.key, next)
	if group == "music-videos" {
		if q.emptyProbed == nil {
			q.emptyProbed = newLRU[struct{}](searchCacheMax)
		}
		q.emptyProbed.put(emptyProbeKey(q.key, group), struct{}{})
	}
	s.markDirty(DirtySearch)
}

// hitGroup is r's group of that name, or nil.
func hitGroup(r *client.SearchResult, group string) *client.HitGroup {
	if r == nil {
		return nil
	}
	switch group {
	case "songs":
		return r.Songs
	case "albums":
		return r.Albums
	case "playlists":
		return r.Playlists
	case "artists":
		return r.Artists
	case "music-videos":
		return r.MusicVideos
	}
	return nil
}

// HitGroup is r's group of that name, or nil.
func HitGroup(r *client.SearchResult, group string) *client.HitGroup { return hitGroup(r, group) }

// NoHits is whether r is an answer with no hit in any group.
func NoHits(r *client.SearchResult) bool {
	if r == nil {
		return false
	}
	for _, g := range SearchGroups {
		if hg := hitGroup(r, g); hg != nil && len(hg.Items) > 0 {
			return false
		}
	}
	return true
}

// FocusGroup shows group alone, its pages following as they are read;
// "" shows every group again.
func (s *Store) FocusGroup(group string) {
	if s.Search.Focus != group {
		s.Search.Focus = group
		s.markDirty(DirtySearch)
	}
	s.ensureMusicVideos()
}

func emptyProbeKey(searchKey, group string) string { return searchKey + "\x00" + group }

// Apple can omit videos from mixed results. Probe in the background only
// when the overview has other hits or the person explicitly chose videos.
func (s *Store) ensureMusicVideos() {
	const group = "music-videos"
	q := &s.Search
	if q.Status != SearchReady || q.Result == nil || s.client == nil || q.More[group] != PageIdle {
		return
	}
	if q.Focus != group && (q.Focus != "" || NoHits(q.Result)) {
		return
	}
	if _, isISRC := StandaloneISRC(q.Term); isISRC {
		return
	}
	if g := hitGroup(q.Result, group); g != nil && (len(g.Items) > 0 || g.NextOffset > 0) {
		return
	}
	if q.emptyProbed != nil {
		if _, ok := q.emptyProbed.get(emptyProbeKey(q.key, group)); ok {
			return
		}
	}
	if s.restartMovedSearch(q.Term) {
		return
	}
	if q.More == nil {
		q.More = map[string]PageState{}
	}
	q.More[group] = PageLoading
	s.markDirty(DirtySearch)
	c, ctx, epoch, gen, term, storefront := s.client, s.searchContext(), s.dbEpoch, q.gen, q.Term, s.searchStorefrontFor(q.Term)
	go func() {
		r, err := c.Search(ctx, client.SearchQuery{Term: term, Storefront: storefront, Types: []string{group}, Limit: SearchMore})
		s.postEpoch(ctx, epoch, func() { s.applyMore(gen, term, group, hitGroup(&r, group), err) })
	}()
}

// appendPage is g with page's hits after its own, each id once, and page's
// next offset.
func appendPage(g, page *client.HitGroup) *client.HitGroup {
	out := &client.HitGroup{}
	seen := map[string]bool{}
	for _, gg := range []*client.HitGroup{g, page} {
		if gg == nil {
			continue
		}
		for _, h := range gg.Items {
			if !seen[h.ID] {
				seen[h.ID] = true
				out.Items = append(out.Items, h)
			}
		}
	}
	if page != nil {
		out.NextOffset = page.NextOffset
	}
	return out
}

// SetOverview records that the overview shows n hits of group.
func (q *Search) SetOverview(group string, n int) {
	if q.Overview == nil {
		q.Overview = map[string]int{}
	}
	q.Overview[group] = n
}

// SetFocusedCount records how many hits of focused group are currently shown
// (0 means all loaded hits).
func (q *Search) SetFocusedCount(group string, n int) {
	if q.FocusedCount == nil {
		if n <= 0 {
			return
		}
		q.FocusedCount = map[string]int{}
	}
	if n <= 0 {
		delete(q.FocusedCount, group)
		return
	}
	q.FocusedCount[group] = n
}

// SetShownCount records how many releases of the open artist are currently
// shown (0 means all loaded releases).
func (a *ArtistPages) SetShownCount(n int) {
	if n <= 0 {
		a.ShownCount = 0
		return
	}
	a.ShownCount = n
}

// ShownHits are the hits in the order the rows show them and the arrow keys
// move through: the open artist's albums, else the focused group's hits,
// else the overview's of every group.
func (q *Search) ShownHits() []client.SearchHit {
	if q.Artist.ID != "" {
		items := q.Artist.Albums.Items
		if n := q.Artist.ShownCount; n > 0 && n < len(items) {
			return items[:n]
		}
		return items
	}
	if q.Result == nil {
		return nil
	}
	if q.Focus != "" {
		if hg := hitGroup(q.Result, q.Focus); hg != nil {
			if n := q.FocusedCount[q.Focus]; n > 0 && n < len(hg.Items) {
				return hg.Items[:n]
			}
			return hg.Items
		}
		return nil
	}
	var out []client.SearchHit
	for _, g := range SearchGroups {
		if hg := hitGroup(q.Result, g); hg != nil {
			items := hg.Items
			if n, ok := q.Overview[g]; ok && n < len(items) {
				items = items[:n]
			}
			out = append(out, items...)
		}
	}
	return out
}

// OpenArtist shows the artist's albums instead of the hits; "" goes back.
func (s *Store) OpenArtist(id string) { s.openArtist(id, client.SearchHit{}, "") }

// OpenArtistHit shows hit's albums instead of the hits, keeping hit's
// metadata on the header while the albums load.
func (s *Store) OpenArtistHit(h client.SearchHit) { s.OpenArtistIn(h, "") }

// OpenArtistIn opens hit's artist page directly by catalog ID in storefront
// ("" uses the active search storefront), keeping hit's metadata while albums load.
func (s *Store) OpenArtistIn(h client.SearchHit, storefront string) {
	if h.ID == "" {
		s.OpenArtist("")
		return
	}
	s.openArtist(h.ID, h, storefront)
}

func (s *Store) artistCacheKey(id, include, storefront string) string {
	if include == "" {
		include = domain.ArtistIncludeAll
	}
	sf := strings.ToLower(strings.TrimSpace(storefront))
	if sf == "" {
		sf = s.SearchRegion()
	}
	return s.browseOwner(sf) + "\x00" + sf + "\x00" + id + "\x00" + include
}

func (a *ArtistPages) stopRead() {
	a.gen++
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
}

func (s *Store) openArtist(id string, h client.SearchHit, storefront string) {
	a := &s.Search.Artist
	storefront = strings.ToLower(strings.TrimSpace(storefront))
	if id == "" {
		a.stopRead()
		*a = ArtistPages{cache: a.cache, gen: a.gen}
		s.markDirty(DirtyArtist)
		return
	}
	include := domain.ArtistIncludeAll
	if id == a.ID && storefront == a.Storefront && a.key == s.artistCacheKey(id, a.Include, storefront) {
		if a.Artist.ID == "" && h.ID != "" {
			a.Artist = h
			s.markDirty(DirtyArtist)
		}
		if a.cancel != nil || a.Status != SearchReady || s.now().Sub(a.readAt) < artistFreshFor {
			return
		}
		include = a.Include
		h = a.Artist
	}
	s.openShelf(id, storefront, include, h, false)
}

// SelectArtistInclude switches the open artist's active Apple Music shelf
// ("all", "albums", "singles", "live", "compilations", "appears_on"), keeping
// the artist header and shelf pills visible while another shelf loads.
func (s *Store) SelectArtistInclude(include string) {
	a := &s.Search.Artist
	if a.ID == "" {
		return
	}
	include = cmp.Or(include, domain.ArtistIncludeAll)
	sameOwner := a.key == s.artistCacheKey(a.ID, a.Include, a.Storefront)
	if sameOwner && include == a.Include && (a.cancel != nil || a.Status == SearchReady && s.now().Sub(a.readAt) < artistFreshFor) {
		return
	}
	s.openShelf(a.ID, a.Storefront, include, a.Artist, a.Status == SearchReady && a.Include != include)
}

// Only a complete, non-empty shelf fetched in one read can be revalidated
// in place. An expired, partial snapshot starts over when reopened.
func (s *Store) openShelf(id, storefront, include string, h client.SearchHit, switching bool) {
	a := &s.Search.Artist
	sameArtist := id != "" && id == a.ID && storefront == a.Storefront
	if sameArtist && switching {
		// Advance gen so stale UI callbacks do not overwrite the active shelf,
		// without cancelling the in-flight HTTP request for the same artist so
		// rapid shelf toggles never abort the backend's shared discography fill.
		a.gen++
		a.cancel = nil
	} else {
		a.stopRead()
	}
	if id == a.ID && a.key != s.artistCacheKey(a.ID, a.Include, a.Storefront) {
		// The selected shelf stays pending across an account change, but
		// its previous rows and membership cannot follow it.
		h.InAppleLibrary = nil
		a.Albums, a.PrimaryTotal, a.Sections, a.LoadedInclude = client.HitGroup{}, 0, nil, ""
	}
	key := s.artistCacheKey(id, include, storefront)
	if e, ok := a.cache.get(key); ok {
		age := s.now().Sub(e.readAt)
		if age < artistFreshFor || e.whole && age < 2*artistFreshFor {
			artist := e.Artist
			if artist.ID == "" {
				artist = h
			}
			a.key, a.readAt = key, e.readAt
			a.ID, a.Storefront, a.Include, a.LoadedInclude, a.PrimaryTotal, a.Sections = id, storefront, include, include, e.PrimaryTotal, e.Sections
			a.Status, a.Switching, a.Artist, a.Albums, a.Err, a.ErrKind, a.More, a.ShownCount = SearchReady, false, artist, e.Albums, "", ErrKindUnknown, PageIdle, 0
			s.markDirty(DirtyArtist)
			if age >= artistFreshFor && s.client != nil {
				s.readArtistPage(0)
			}
			return
		}
		a.cache.drop(key)
	}
	s.firstArtistPage(id, storefront, include, h, switching)
}

// RetryArtist reads the artist's current shelf again after an error or interrupted load.
func (s *Store) RetryArtist() {
	if a := &s.Search.Artist; (a.Status == SearchFailed || a.Status == SearchIdle) && a.ID != "" {
		a.stopRead()
		include := a.Include
		if include == "" {
			include = domain.ArtistIncludeAll
		}
		s.firstArtistPage(a.ID, a.Storefront, include, a.Artist, false)
	}
}

func (s *Store) firstArtistPage(id, storefront, include string, h client.SearchHit, switching bool) {
	a := &s.Search.Artist
	if include == "" {
		include = domain.ArtistIncludeAll
	}
	a.key = s.artistCacheKey(id, include, storefront)
	a.ID, a.Storefront, a.Include, a.Artist, a.Err, a.ErrKind, a.More = id, storefront, include, h, "", ErrKindUnknown, PageIdle
	if switching {
		a.Switching = true
	} else {
		a.LoadedInclude = ""
		a.Status, a.Switching, a.PrimaryTotal, a.Sections, a.Albums, a.ShownCount = SearchLoading, false, 0, nil, client.HitGroup{}, 0
	}
	s.markDirty(DirtyArtist)
	if s.client == nil {
		a.pendingConnect = true
		a.pendingSwitch = switching
		a.Status, a.Switching, a.Err, a.ErrKind = SearchFailed, false, locales.StoreNotConnected(), ErrKindUnreachable
		return
	}
	a.pendingConnect = false
	a.pendingSwitch = false
	s.readArtistPage(0)
}

// MoreArtist reads the artist's next page of releases for the selected shelf.
func (s *Store) MoreArtist() {
	a := &s.Search.Artist
	if a.Status != SearchReady || a.Switching || a.pendingConnect || a.Albums.NextOffset == 0 || a.More == PageLoading || s.client == nil {
		return
	}
	if a.key != s.artistCacheKey(a.ID, a.Include, a.Storefront) {
		s.openShelf(a.ID, a.Storefront, a.Include, client.SearchHit{}, false)
		return
	}
	a.More = PageLoading
	s.markDirty(DirtyArtist)
	s.readArtistPage(a.Albums.NextOffset)
}

func (s *Store) readArtistPage(offset int) {
	a := &s.Search.Artist
	c, epoch, gen, id, storefront, include, reqKey := s.client, s.dbEpoch, a.gen, a.ID, a.Storefront, a.Include, a.key
	reqRegion := cmp.Or(storefront, s.SearchRegion())
	sf := cmp.Or(storefront, s.searchStorefront())
	ctx, cancel := context.WithCancel(s.ctx)
	a.cancel = cancel
	go func() {
		r, err := c.ArtistAlbums(ctx, id, client.PageQuery{Storefront: sf, Include: include, Limit: ArtistPage, Offset: offset})
		s.postEpoch(ctx, epoch, func() { s.applyArtistWith(gen, id, storefront, include, reqKey, reqRegion, r, err, offset > 0) })
	}()
}

func stripHitGroupResources(g *client.HitGroup) {
	if g == nil {
		return
	}
	for i := range g.Items {
		g.Items[i].Resource = nil
	}
}

func stripSearchResultResources(r *client.SearchResult) {
	if r == nil {
		return
	}
	stripHitGroupResources(r.Songs)
	stripHitGroupResources(r.Albums)
	stripHitGroupResources(r.Playlists)
	stripHitGroupResources(r.Artists)
	stripHitGroupResources(r.MusicVideos)
}

func (a *ArtistPages) putArtistCache(key string, gen int, entry artistEntry) {
	if a.cache == nil || key == "" {
		return
	}
	if prev, ok := a.cache.items[key]; ok && gen < prev.gen {
		return
	}
	entry.gen = gen
	a.cache.put(key, entry)
}

// applyArtist takes a page of the artist opened at gen; more adds it to the
// albums shown instead of replacing them.
func (s *Store) applyArtist(gen int, id, storefront, include string, r client.ArtistAlbums, err error, more bool) {
	reqKey := s.Search.Artist.key
	if reqKey == "" {
		reqKey = s.artistCacheKey(id, include, storefront)
	}
	s.applyArtistWith(gen, id, storefront, include, reqKey, cmp.Or(storefront, s.SearchRegion()), r, err, more)
}

func (s *Store) applyArtistWith(gen int, id, storefront, include, reqKey, reqRegion string, r client.ArtistAlbums, err error, more bool) {
	a := &s.Search.Artist
	if a.gen != gen || a.ID != id {
		// If the user rapidly switched shelves on the same artist, still cache
		// the completed shelf response ONLY under its original account/region
		// key captured at request dispatch so late responses never pollute a
		// newly switched account's cache or overwrite newer reads for that key.
		if !more && err == nil && reqKey != "" && a.cache != nil {
			r.Include = include
			a.putArtistCache(reqKey, gen, artistEntry{
				ArtistAlbums: r,
				readAt:       s.now(),
				whole:        r.Albums.NextOffset == 0 && len(r.Albums.Items) > 0,
			})
		}
		return
	}
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	if !more && err == nil && r.Artist.InAppleLibrary == nil && a.Artist.InAppleLibrary == nil &&
		publicFirstPage(reqKey, r.Storefront, reqRegion, &r.Albums) {
		a.key = s.artistCacheKey(id, include, storefront)
	}
	if a.key != s.artistCacheKey(id, include, storefront) {
		if !more && err == nil && reqKey != "" {
			r.Include = include
			a.putArtistCache(reqKey, gen, artistEntry{
				ArtistAlbums: r,
				readAt:       s.now(),
				whole:        r.Albums.NextOffset == 0 && len(r.Albums.Items) > 0,
			})
		}
		s.openShelf(id, storefront, include, a.Artist, a.Switching)
		return
	}
	switch {
	case err != nil && more:
		a.More = PageFailed
		s.markDirty(DirtyArtist)
		return
	case err != nil && a.Status == SearchReady && !a.Switching:
		// A failed background refresh leaves the original expiry intact.
		return
	case err != nil:
		a.Status, a.Switching, a.Err, a.ErrKind = SearchFailed, false, Reason(err), ClassifyError(err)
		s.markDirty(DirtyArtist)
		return
	case more:
		a.Albums, a.More = *appendPage(&a.Albums, &r.Albums), PageIdle
	default:
		a.readAt = s.now()
		artist := r.Artist
		if artist.ID == "" && a.Artist.ID != "" {
			artist = a.Artist
		} else {
			if artist.ArtworkURL == "" {
				artist.ArtworkURL = a.Artist.ArtworkURL
			}
			if artist.ArtworkBgColor == "" && a.Artist.ArtworkBgColor != "" {
				artist.ArtworkBgColor = a.Artist.ArtworkBgColor
				artist.ArtworkTextColor1 = a.Artist.ArtworkTextColor1
				artist.ArtworkTextColor2 = a.Artist.ArtworkTextColor2
				artist.ArtworkTextColor3 = a.Artist.ArtworkTextColor3
				artist.ArtworkTextColor4 = a.Artist.ArtworkTextColor4
			}
		}
		if !a.Switching || len(r.Sections) > 0 {
			a.Sections = r.Sections
		}
		if !a.Switching || r.PrimaryTotal > 0 || len(r.Sections) > 0 {
			a.PrimaryTotal = r.PrimaryTotal
		}
		a.LoadedInclude = include
		a.Status, a.Switching, a.Artist, a.Albums, a.Err, a.ErrKind, a.ShownCount = SearchReady, false, artist, *appendPage(nil, &r.Albums), "", ErrKindUnknown, 0
	}
	s.markDirty(DirtyArtist)
	r.Artist, r.Include, r.PrimaryTotal, r.Sections, r.Albums = a.Artist, include, a.PrimaryTotal, a.Sections, a.Albums
	a.putArtistCache(a.key, gen, artistEntry{ArtistAlbums: r, readAt: a.readAt, whole: !more && a.Albums.NextOffset == 0 && len(a.Albums.Items) > 0})
}

// MarkState is how a hit stands in amdl's records.
type MarkState int

// Mark states.
const (
	MarkNone MarkState = iota
	// MarkActive: a run of the hit's record is queued or running.
	MarkActive
	// MarkDone: every wanted track of the record is downloaded, or a
	// song's own track is.
	MarkDone
	// MarkPartial: some of the record's wanted tracks are downloaded, or
	// all of them where the album record wants only some of its tracks.
	MarkPartial
	// MarkPaused: the record is paused with tracks still to download.
	MarkPaused
)

// HitMark is how h stands, and through which run while one is queued or
// running: a run this app started for it while the feed has it queued or
// running, or a song's that completed, else the hit's record with the
// newest news (MarkOf).
func (s *Store) HitMark(h client.SearchHit) (MarkState, string) {
	q := &s.Search
	if id := q.sent[HitKey(h)]; id != "" && !q.gone[id] {
		if j := s.byID[id]; j != nil {
			switch {
			case j.Status == domain.JobQueued || j.Status == domain.JobRunning:
				return MarkActive, id
			// The record's counts cannot say which song a run finished.
			case j.Status == domain.JobCompleted && h.Type == "song":
				return MarkDone, id
			}
		}
	}
	r := s.HitRecord(h)
	tracks := h.TrackCount
	if r != nil && r.Kind == domain.ResourceAlbum {
		if rel := s.ReleaseTrackCount(r.Kind, r.ID); rel > tracks {
			tracks = rel
		}
	}
	m, job := MarkOf(r, h.Type == "song", tracks)
	if m == MarkNone && s.songInFlight(h) {
		return MarkActive, ""
	}
	return m, job
}

// SubmitHit downloads exactly h under overrides (nil: the backend's
// settings).
func (s *Store) SubmitHit(h client.SearchHit, overrides *config.DownloadOverrides) {
	s.SubmitHitWith(h, overrides, "")
}

// SubmitHitWith is SubmitHit with an artist link's include (one of the
// domain.ArtistInclude values; "" for the default): which of the artist's
// releases the download adds.
func (s *Store) SubmitHitWith(h client.SearchHit, overrides *config.DownloadOverrides, include string) {
	key := HitKey(h)
	q := &s.Search
	if _, on := q.Starting[key]; on {
		return
	}
	q.Starting[key] = s.now()
	s.markDirty(DirtySearch)
	if h.Type == "song" {
		s.watchSong(h)
	}
	if h.Type == "music-video" && h.ID != "" {
		s.BeginVideoPreviewDownload(h.ID)
	}
	s.submit([]string{h.URL}, overrides, client.SubmitOptions{Include: include}, func(res domain.BatchSubmitResponse, err error) {
		delete(q.Starting, key)
		s.markDirty(DirtySearch)
		promoted := false
		for _, r := range res.Results {
			if r.Job != nil {
				q.sent[key] = r.Job.ID
				delete(q.gone, r.Job.ID)
				promoted = true
			}
		}
		if h.Type == "music-video" && h.ID != "" && (!promoted || err != nil) {
			s.clearVideoPreviewPromoting(h.ID)
		}
		switch {
		case err != nil && res.Rejected == 0:
			s.setNoticeErr(Reason(err), ClassifyError(err))
		case len(res.Results) == 0:
		case res.Results[0].Error != nil:
			itemErr := &client.APIError{Code: res.Results[0].Error.Code, Message: res.Results[0].Error.Message}
			s.setNoticeErr(FriendlyDownloadError(res.Results[0].Error.Message), ClassifyError(itemErr))
		default:
			s.setNoticeFormat(submitNoticeFormat(res.Results[0], h.Name), NoticeOK)
		}
	})
}

func submitNoticeFormat(r domain.SubmitResult, name string) func() string {
	return func() string { return submitNotice(r, name) }
}

// submitNotice is what a taken link says: started, waiting for a catalog
// read, already downloaded, or waiting for room or its retry.
func submitNotice(r domain.SubmitResult, name string) string {
	switch {
	case r.Status == domain.SubmitAlreadyDownloaded:
		return locales.StoreItemAlreadyInLibrary(name)
	case r.Status == domain.SubmitPending:
		return locales.StoreAddingItem(name)
	case r.Job == nil:
		return locales.StoreItemWaitsToDownload(name)
	}
	return locales.StoreDownloadingItem(name)
}

// lru is a small most-recently-used cache.
type lru[V any] struct {
	max   int
	order []string
	items map[string]V
}

func newLRU[V any](max int) *lru[V] { return &lru[V]{max: max, items: map[string]V{}} }

func (c *lru[V]) get(k string) (V, bool) {
	if c == nil {
		var zero V
		return zero, false
	}
	v, ok := c.items[k]
	if ok {
		c.touch(k)
	}
	return v, ok
}

func (c *lru[V]) drop(k string) {
	if c == nil {
		return
	}
	if _, ok := c.items[k]; ok {
		delete(c.items, k)
		c.order = slices.DeleteFunc(c.order, func(x string) bool { return x == k })
	}
}

func (c *lru[V]) dropIf(match func(k string) bool) {
	if c == nil {
		return
	}
	for _, k := range slices.Clone(c.order) {
		if match(k) {
			c.drop(k)
		}
	}
}

func (c *lru[V]) put(k string, v V) {
	if c == nil {
		return
	}
	c.items[k] = v
	c.touch(k)
	for len(c.order) > c.max {
		delete(c.items, c.order[0])
		c.order = c.order[1:]
	}
}

func (c *lru[V]) touch(k string) {
	for i, o := range c.order {
		if o == k {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
	c.order = append(c.order, k)
}
