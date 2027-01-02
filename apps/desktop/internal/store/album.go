package store

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// AlbumPage is the album or playlist the album screen shows: the hit it
// was opened from, which draws the header at once, then its songs.
type AlbumPage struct {
	ID string
	// Hit is the search hit the page opened from: its mark and its download
	// are the tile's.
	Hit client.SearchHit
	// Storefront is the one the hit's link names; the album is read in it.
	Storefront string
	// From is where its songs are read: the catalog, or the Apple library
	// copy for a playlist opened from the Library.
	From   PageSource
	Status SearchStatus
	Album  client.Album
	Err    string

	// Run is what a finished record lacks while no run of it is in the
	// store, read once from the backend (WatchRun).
	Run    PageRun
	runGen uint64

	gen            int
	pendingConnect bool
	cancel         context.CancelFunc
	key            string
	cache          *lru[albumEntry]
	// items are the tracks of jobs the feed does not hold, read once.
	items map[string][]domain.JobItem
	read  map[string]bool
}

// PageRun is the size and the time of a finished record's last run: the
// record keeps the bytes of its files, and only its run knows how long it
// took. Key names the record and its done tracks the figures were asked for,
// OK is set once they came, and Took is zero when no run is left to ask.
type PageRun struct {
	Key           string
	Size          int64
	Took          time.Duration
	Storefront    string
	MainFiles     []client.RecordMainFile
	AllFiles      []client.RecordFileSlot
	ALACDamage    map[string]client.RecordFileDamage
	CodecFallback map[string]*domain.CodecFallback
	OK            bool
}

type albumEntry struct {
	album  client.Album
	readAt time.Time
}

const albumFreshFor = 2 * time.Minute

func newAlbumPage() AlbumPage {
	return AlbumPage{cache: newLRU[albumEntry](searchCacheMax), items: map[string][]domain.JobItem{}, read: map[string]bool{}}
}

// PageSource is where the album screen reads its songs: the catalog, the
// zero value; Playlist, a playlist of Account's Apple library copy; or
// LibraryAlbum, a library-only album (l.*) of Account's Apple library copy.
// Version is Apple's optional playParams.versionHash when present.
type PageSource struct{ Playlist, LibraryAlbum, Account, Version string }

// OpenAlbum shows h, an album or playlist hit, on the album screen and
// reads its songs from the catalog, from the cache when they were read
// before.
func (s *Store) OpenAlbum(h client.SearchHit) { s.OpenAlbumFrom(h, PageSource{}) }

// OpenAlbumFrom is OpenAlbum reading the songs from from.
func (s *Store) OpenAlbumFrom(h client.SearchHit, from PageSource) {
	if from.LibraryAlbum == "" && from.Playlist == "" && ampapi.IsLibraryAlbumID(h.ID) {
		from.LibraryAlbum = h.ID
	}
	p := &s.Search.Album
	sf := s.PlaybackStorefront(h.URL, from.Account)
	key := s.albumCacheKey(h, sf, from)
	same := p.ID == h.ID && p.key == key && p.From == from
	e, cached := p.cache.get(key)
	age := s.now().Sub(e.readAt)
	if same && p.cancel != nil {
		// An overlapping foreground open joins the read already in flight.
		// Once the old tracks age out it must also stop showing them.
		if cached && age >= 2*albumFreshFor {
			p.Status, p.Album = SearchLoading, client.Album{}
			p.cache.drop(key)
		}
		p.Hit = h
		s.markDirty(DirtyAlbum)
		return
	}
	p.stopRead()
	if !same {
		p.Run = PageRun{}
	}
	p.ID, p.Hit, p.Storefront, p.From, p.key, p.Album, p.Err = h.ID, h, sf, from, key, client.Album{}, ""
	s.markDirty(DirtyAlbum)
	if cached {
		// Only a successful catalog album pinned to its own storefront
		// can remain visible for one more interval during a refresh.
		revalidate := age >= albumFreshFor && age < 2*albumFreshFor &&
			sf != "" && from.Playlist == "" && from.LibraryAlbum == "" && p.Kind() == domain.ResourceAlbum && len(e.album.Tracks) > 0
		if age < albumFreshFor || revalidate {
			p.Status, p.Album = SearchReady, e.album
			if p.Hit.Resource == nil {
				p.Hit.Resource = e.album.Resource
			}
			if revalidate {
				s.readAlbum(true)
			}
			return
		}
		p.cache.drop(key)
	}
	s.readAlbum(false)
}

// PlaybackStorefront uses the library account when an item has no catalog link.
func (s *Store) PlaybackStorefront(url, id string) string {
	if sf := LinkStorefront(url); sf != "" {
		return sf
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	for _, a := range s.Server.Accounts {
		if strings.EqualFold(a.ID, id) {
			if r := strings.ToLower(strings.TrimSpace(a.Region)); r != "" {
				return r
			}
		}
	}
	if s.Library.AppleSync != nil {
		for _, a := range s.Library.AppleSync.Accounts {
			if strings.EqualFold(a.AccountID, id) {
				if r := strings.ToLower(strings.TrimSpace(a.Region)); r != "" {
					return r
				}
			}
		}
	}
	return ""
}

// BrowseOwner returns the active account/region scope serving catalog reads
// in storefront sf (or the default account when sf is empty).
func (s *Store) BrowseOwner(sf string) string {
	return s.browseOwner(strings.ToLower(strings.TrimSpace(sf)))
}

// AccountsKnown reports whether the backend account list has been loaded.
func (s *Store) AccountsKnown() bool {
	return s.Server.Accounts != nil || s.Library.AppleSync != nil
}

// AccountUsable reports whether account id is currently present and enabled on
// the connected backend. When no account catalog has been loaded yet, it
// returns true so early startup states and minimal fixtures are not blocked.
func (s *Store) AccountUsable(id string) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		return true
	}
	if len(s.Server.Accounts) > 0 {
		for _, a := range s.Server.Accounts {
			if strings.EqualFold(a.ID, id) {
				return a.Enabled && a.State != client.AccountMissing
			}
		}
		return false
	}
	if s.Server.Accounts != nil {
		return false
	}
	if s.Library.AppleSync != nil && len(s.Library.AppleSync.Accounts) > 0 {
		for _, a := range s.Library.AppleSync.Accounts {
			if strings.EqualFold(a.AccountID, id) {
				return a.Enabled
			}
		}
		return false
	}
	return true
}

func (p *AlbumPage) stopRead() {
	p.gen++
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
}

// CloseAlbum leaves the album the album screen showed, for the page of a
// download that is not an album's.
func (s *Store) CloseAlbum() {
	p := &s.Search.Album
	p.stopRead()
	p.key = ""
	p.ID, p.Hit, p.Storefront, p.From, p.Status, p.Album, p.Err = "", client.SearchHit{}, "", PageSource{}, SearchIdle, client.Album{}, ""
	p.Run = PageRun{}
	s.markDirty(DirtyAlbum)
}

// PageKind is the kind of record a hit the album screen opens stands for.
func PageKind(h client.SearchHit) domain.ResourceKind {
	if h.Type == "playlist" {
		return domain.ResourcePlaylist
	}
	return domain.ResourceAlbum
}

// Kind is the kind of record the page shows.
func (p *AlbumPage) Kind() domain.ResourceKind { return PageKind(p.Hit) }

// AlbumJob is the run of record (kind, id) the album screen shows: a queued
// or running one, else the latest completed or failed run; "" for none.
func (s *Store) AlbumJob(kind domain.ResourceKind, id string) string {
	done := ""
	for _, j := range s.Jobs {
		if j.ResourceKind != kind || j.ResourceID != id {
			continue
		}
		switch j.Status {
		case domain.JobQueued, domain.JobRunning:
			return j.ID
		case domain.JobCompleted, domain.JobFailed:
			if done == "" {
				done = j.ID
			}
		}
	}
	if m := s.RecordMark(kind, id); m != nil && m.ActiveJobID != "" {
		return m.ActiveJobID
	}
	return done
}

// JobAlbum is the album or playlist a run is of, as a hit the album screen
// opens: what the job holds stands for it until it is read, and its record
// marks it. false for a run of anything else.
func (s *Store) JobAlbum(j *Job) (client.SearchHit, bool) {
	typ := "album"
	switch {
	case j == nil || j.ResourceID == "":
		return client.SearchHit{}, false
	case j.ResourceKind == domain.ResourcePlaylist:
		typ = "playlist"
	case j.ResourceKind != domain.ResourceAlbum:
		return client.SearchHit{}, false
	}
	id, kind := j.ResourceID, j.ResourceKind
	h := client.SearchHit{Type: typ, ID: id, Name: j.Title, URL: j.Input, ArtistName: j.ArtistName, ArtistID: ampapi.ArtistIDFromURL(j.ArtistURL), ArtworkURL: j.ArtworkURL,
		ArtworkBgColor: j.ArtworkBgColor, ArtworkTextColor1: j.ArtworkTextColor1, ArtworkTextColor2: j.ArtworkTextColor2,
		ArtworkTextColor3: j.ArtworkTextColor3, ArtworkTextColor4: j.ArtworkTextColor4, TrackCount: j.TotalItems}
	if kind == domain.ResourceAlbum {
		h.TrackCount = s.ReleaseTrackCount(kind, id)
		if p := j.AlbumProgress; p != nil && p.ReleaseTrackCount > 0 {
			h.TrackCount = p.ReleaseTrackCount
		}
		// A run may have been submitted from a track link.
		sf := cmp.Or(j.Storefront, LinkStorefront(j.Input))
		if sf != "" {
			h.URL = Record{Ref: domain.ResourceRef{Kind: kind, ID: id}, Storefront: sf}.Link()
		}
	}
	if j.Status == domain.JobQueued || j.Status == domain.JobRunning {
		h.Resource = s.RecordMark(kind, id)
		if h.Resource == nil {
			h.Resource = &domain.ResourceMark{Kind: kind, ID: id, ActiveJobID: j.ID}
		}
	}
	return h, true
}

// albumMoved reads record ref's album or playlist again where the record
// changed: the open page at once, so its songs' states follow, a cached one
// when it opens next. While an active job of ref is held locally, the open
// page already reads every track's live state from the job's items, so the
// catalog refetch waits until the run settles instead of firing on every track.
func (s *Store) albumMoved(ref domain.ResourceRef) {
	p := &s.Search.Album
	id := ref.ID
	p.cache.dropIf(func(k string) bool { return albumKeyOf(k) == id })
	if p.ID != id || p.Kind() != ref.Kind || p.Status != SearchReady || s.client == nil {
		return
	}
	p.stopRead()
	if m, ok := s.Records.marks[ref]; ok && m.ActiveJobID != "" {
		if j := s.byID[m.ActiveJobID]; j != nil && !j.Status.IsTerminal() {
			return
		}
	}
	s.readAlbum(true)
}

// RetryAlbum reads the album again after an error or interrupted load.
func (s *Store) RetryAlbum() {
	if p := &s.Search.Album; (p.Status == SearchFailed || p.Status == SearchIdle) && p.ID != "" {
		p.stopRead()
		s.readAlbum(false)
	}
}

func (s *Store) readAlbum(background bool) {
	p := &s.Search.Album
	if p.key == "" {
		p.key = s.albumCacheKey(p.Hit, p.Storefront, p.From)
	}
	if !background {
		p.Status, p.Err = SearchLoading, ""
		s.markDirty(DirtyAlbum)
	}
	if s.client == nil {
		if !background {
			p.pendingConnect = true
			p.Status, p.Err = SearchFailed, locales.StoreNotConnected()
		}
		return
	}
	p.pendingConnect = false
	ctx, cancel := context.WithCancel(s.ctx)
	p.cancel = cancel
	read, epoch, gen, id, storefront := s.pageRead(p), s.dbEpoch, p.gen, p.ID, p.Storefront
	go func() {
		a, err := read(ctx, id, storefront)
		s.postEpoch(ctx, epoch, func() { s.applyAlbum(gen, id, a, err) })
	}()
}

// ReadPlaybackPage reads the same tracks as opening a collection, without
// replacing the visible page, its pending read or its navigation history.
func (s *Store) ReadPlaybackPage(h client.SearchHit, from PageSource, done func(*AlbumPage, error)) context.CancelFunc {
	if s.client == nil {
		s.setNotice(locales.StoreNotConnected(), true)
		return nil
	}
	p := &AlbumPage{ID: h.ID, Hit: h, Storefront: s.PlaybackStorefront(h.URL, from.Account), From: from}
	read, epoch := s.pageRead(p), s.dbEpoch
	ctx, cancel := context.WithCancel(s.ctx)
	go func() {
		album, err := read(ctx, p.ID, p.Storefront)
		s.postIf(ctx, func() {
			defer cancel()
			if s.dbEpoch != epoch {
				album.Resource = nil
				p.Hit.Resource = nil
			}
			if err == nil {
				p.Album, p.Status = album, SearchReady
			}
			done(p, err)
		})
	}()
	return cancel
}

// PlaybackError reports an unsuccessful start before a queue is available.
func (s *Store) PlaybackError(message string) { s.setNotice(message, true) }

// pageRead is the read of the page's songs: the album's, the playlist's,
// a library-only album's, or a playlist's in the Apple library copy.
func (s *Store) pageRead(p *AlbumPage) func(ctx context.Context, id, storefront string) (client.Album, error) {
	if from := p.From; from.Playlist != "" {
		c, h := s.client, p.Hit
		return func(ctx context.Context, _, _ string) (client.Album, error) {
			t, err := c.AppleLibraryPlaylistTracks(ctx, from.Playlist, from.Account)
			return libraryAlbum(h, t), err
		}
	}
	if from := p.From; from.LibraryAlbum != "" {
		c := s.client
		return func(ctx context.Context, _, _ string) (client.Album, error) {
			return c.AppleLibraryAlbum(ctx, from.LibraryAlbum, from.Account)
		}
	}
	if p.Kind() == domain.ResourcePlaylist {
		return s.client.Playlist
	}
	return s.client.Album
}

// libraryAlbum is a library playlist's tracks as the album screen shows a
// playlist: h's name, curator and cover over the tracks in their order,
// each the catalog song or uploaded library song it is, or unavailable when
// the track has neither a catalog counterpart nor an uploaded asset.
func libraryAlbum(h client.SearchHit, t client.AppleLibraryTracks) client.Album {
	a := client.Album{ID: h.ID, URL: h.URL, Title: h.Name, ArtistName: h.ArtistName, ArtworkURL: h.ArtworkURL, TrackCount: len(t.Items)}
	if len(t.Items) > 0 {
		a.DiscCount = 1
	}
	for i, it := range t.Items {
		track := client.AlbumTrack{ID: cmp.Or(it.CatalogID, it.SongID), URL: it.URL, DiscNumber: 1, TrackNumber: i + 1,
			Name: it.Name, ArtistName: it.ArtistName, AlbumName: it.AlbumName, ArtworkURL: it.ArtworkURL, DurationMS: it.DurationMS}
		if it.CatalogID == "" && !it.Uploaded {
			track.URL = ""
		}
		a.Tracks = append(a.Tracks, track)
	}
	return a
}

// An unpinned page follows the backend's default account. Keep its
// tracks separate from explicit catalog links and private library copies.
func (s *Store) albumCacheKey(h client.SearchHit, sf string, from PageSource) string {
	if from.Playlist != "" {
		ver := strings.ReplaceAll(from.Version, "\x00", "")
		return "library:" + cmp.Or(from.Account, s.browseOwner("")) + ":" + ver + ":" + albumKey("", from.Playlist)
	}
	if from.LibraryAlbum != "" {
		return "library-album:" + cmp.Or(from.Account, s.browseOwner("")) + ":" + albumKey("", from.LibraryAlbum)
	}
	scope := sf
	if sf == "" {
		scope = "default:" + s.browseOwner("")
	}
	return string(PageKind(h)) + ":" + albumKey(scope, h.ID)
}

// applyAlbum takes the album read at gen, unless another one opened since.
func (s *Store) applyAlbum(gen int, id string, a client.Album, err error) {
	p := &s.Search.Album
	if p.gen != gen || p.ID != id {
		return
	}
	if p.cancel != nil {
		p.cancel()
		p.cancel = nil
	}
	if p.key != s.albumCacheKey(p.Hit, p.Storefront, p.From) {
		if p.From.Playlist != "" || p.From.LibraryAlbum != "" {
			s.CloseAlbum()
		} else {
			s.OpenAlbumFrom(p.Hit, p.From)
		}
		return
	}
	if err != nil {
		if p.Status == SearchReady {
			return
		}
		p.Status, p.Err = SearchFailed, err.Error()
		s.markDirty(DirtyAlbum)
		return
	}
	p.cache.put(p.key, albumEntry{a, s.now()})
	p.Status, p.Album = SearchReady, a
	if p.Hit.Resource == nil && a.Resource != nil {
		p.Hit.Resource = a.Resource
	}
	s.markDirty(DirtyAlbum)
}

// JobItems are the tracks of job id: the store's live copy while the feed
// holds the job, else the ones read once for the album screen. nil until
// they arrive.
func (s *Store) JobItems(id string) []domain.JobItem {
	if id == "" {
		return nil
	}
	if j := s.byID[id]; j != nil {
		s.WantTracks(j)
		return j.Items
	}
	p := &s.Search.Album
	if !p.read[id] && s.client != nil {
		p.read[id] = true
		c, ctx, epoch := s.client, s.ctx, s.dbEpoch
		go func() {
			d, err := c.Download(ctx, id)
			s.postEpoch(ctx, epoch, func() {
				// The marks leave the tracks unmarked rather than show an error.
				if err == nil {
					s.Search.Album.items[id] = d.Items
					s.markDirty(DirtyAlbum)
				}
			})
		}()
	}
	return p.items[id]
}

// JobItem returns the single track itemID of job jobID and its index in
// JobItems(jobID). Live jobs resolve in O(1) via store.Job's itemIdx map;
// cached album-screen items fall back to scanning p.items[jobID] without
// changing fetch behavior.
func (s *Store) JobItem(jobID, itemID string) (domain.JobItem, int, bool) {
	if jobID == "" || itemID == "" {
		return domain.JobItem{}, -1, false
	}
	if j := s.byID[jobID]; j != nil {
		s.WantTracks(j)
		j.ensureHotSynced()
		if idx, ok := j.itemIdx[itemID]; ok {
			if idx >= 0 && idx < len(j.Items) && j.Items[idx].ID == itemID {
				return j.Items[idx], idx, true
			}
			j.rebuildHot()
			if idx, ok := j.itemIdx[itemID]; ok && idx >= 0 && idx < len(j.Items) && j.Items[idx].ID == itemID {
				return j.Items[idx], idx, true
			}
		}
		return domain.JobItem{}, -1, false
	}
	items := s.JobItems(jobID)
	for i := range items {
		if items[i].ID == itemID {
			return items[i], i, true
		}
	}
	return domain.JobItem{}, -1, false
}

// TrackHit is the hit that downloads track alone, as a song found by search
// would.
func TrackHit(t client.AlbumTrack) client.SearchHit {
	typ := "song"
	if t.Kind == "music-video" {
		typ = "music-video"
	}
	return client.SearchHit{Type: typ, ID: t.ID, Name: t.Name, URL: t.URL, ArtistName: t.ArtistName, DurationMS: t.DurationMS}
}

// TrackMark is how track stands: through the page's run of its album,
// whose tracks are items, while albumMark says that run is queued or
// running, else its main slot's state in the album's record, else a
// download of the song alone started here. item is the run's track, nil
// when it has none.
func (s *Store) TrackMark(t client.AlbumTrack, albumMark MarkState, items []domain.JobItem) (mark MarkState, item *domain.JobItem) {
	for i := range items {
		if items[i].AdamID == t.ID {
			item = &items[i]
			break
		}
	}
	return s.TrackMarkWith(t, albumMark, item)
}

// TrackMarkWith is TrackMark when the caller has already resolved the
// matching JobItem by AdamID in O(1).
func (s *Store) TrackMarkWith(t client.AlbumTrack, albumMark MarkState, item *domain.JobItem) (MarkState, *domain.JobItem) {
	if item != nil {
		switch item.Status {
		case domain.ItemCompleted, domain.ItemSkipped:
			return MarkDone, item
		case domain.ItemFailed, domain.ItemCancelled, domain.ItemUnavailable:
		default:
			if albumMark == MarkActive {
				return MarkActive, item
			}
		}
	}
	if t.State == domain.AudioDone {
		return MarkDone, item
	}
	m, _ := s.HitMark(TrackHit(t))
	return m, item
}

// runWait bounds the reads of a record's size and last run.
const runWait = 15 * time.Second

// invalidateAlbumRun forces the next WatchRun to re-read persisted record
// files (ALACDamage, CodecFallback, Size, Storefront) while keeping the
// currently displayed figures visible until fresh data arrives, and fences
// out any older in-flight WatchRun read.
func (s *Store) invalidateAlbumRun() {
	p := &s.Search.Album
	if p.ID == "" || p.Run.Key == "" {
		return
	}
	p.runGen++
	p.Run.Key = ""
	s.markDirty(DirtyAlbum)
}

// WatchRun reads the size and the time of the page's record while want: a
// finished record with no run in the store. It asks once for each state of
// the record, and keeps the figures it has until the new ones come.
func (s *Store) WatchRun(want bool) {
	p := &s.Search.Album
	if !want || p.ID == "" || s.client == nil {
		return
	}
	ref := domain.ResourceRef{Kind: p.Kind(), ID: p.ID}
	key := string(ref.Kind) + ":" + ref.ID
	if m := s.HitRecord(p.Hit); m != nil {
		key += ":" + strconv.Itoa(m.TracksDone)
	}
	if j := s.Detail(); j != nil {
		key += ":" + j.ID + ":" + string(j.Status)
	}
	if p.runGen > 0 {
		key += ":r" + strconv.FormatUint(p.runGen, 10)
	}
	if p.Run.Key == key {
		return
	}
	p.Run.Key, p.Run.OK = key, false
	s.markDirty(DirtyAlbum)
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	go func() {
		ctx2, cancel := context.WithTimeout(ctx, runWait)
		defer cancel()
		files, err := c.RecordFiles(ctx2, ref)
		var took time.Duration
		if err == nil {
			l, lerr := c.Downloads(ctx2, client.ListQuery{Limit: 1, Status: []domain.JobStatus{domain.JobCompleted}, Resource: ref, Sort: "updated_at"})
			if lerr == nil && len(l.Downloads) > 0 {
				if j := l.Downloads[0]; j.StartedAt != nil && j.FinishedAt != nil {
					took = j.FinishedAt.Sub(*j.StartedAt)
				}
			}
		}
		s.postEpoch(ctx, epoch, func() {
			if q := &s.Search.Album; q.Run.Key == key && err == nil {
				q.Run = PageRun{Key: key, Size: files.Size, Took: took, Storefront: files.Storefront, MainFiles: files.MainFiles, AllFiles: files.Files, ALACDamage: files.ALACDamage, CodecFallback: files.CodecFallback, OK: true}
				s.markDirty(DirtyAlbum)
			}
		})
	}()
}

// refreshDetailForRecord reloads the currently viewed terminal job detail when
// it belongs to (kind, id), so in-place repairs update cached JobItem.ALACDamage
// immediately without requiring the user to leave and reopen the album page.
func (s *Store) refreshDetailForRecord(kind domain.ResourceKind, id string) {
	if s.client == nil || kind == "" || id == "" {
		return
	}
	j := s.Detail()
	if j == nil || !j.Status.IsTerminal() || j.ResourceKind != kind || j.ResourceID != id {
		return
	}
	jobID, c, ctx, epoch := j.ID, s.client, s.ctx, s.dbEpoch
	go func() {
		ctx2, cancel := context.WithTimeout(ctx, runWait)
		defer cancel()
		d, err := c.Download(ctx2, jobID)
		if err != nil {
			return
		}
		s.postEpoch(ctx, epoch, func() {
			if cur := s.byID[jobID]; cur != nil && cur.Status.IsTerminal() {
				s.applyDetail(jobID, d)
				if jobID == s.DetailID && s.followers[jobID] == nil {
					s.follow(cur, true)
				}
			}
		})
	}()
}

// ALACRepairNotice displays a transient toast notice for on-demand ALAC repair.
func (s *Store) ALACRepairNotice(text string, failed bool) { s.setNotice(text, failed) }

// ALACRepairNoticeKind displays a transient toast notice with explicit semantic kind.
func (s *Store) ALACRepairNoticeKind(text string, kind NoticeKind) { s.setNoticeKind(text, kind) }

const optimisticALACRepairActivityID = math.MaxInt64

func (s *Store) setOptimisticALACRepairActivity(kind domain.ResourceKind, id string, show bool) {
	j := s.Detail()
	if j == nil || j.ResourceKind != kind || j.ResourceID != id {
		return
	}
	removed := false
	for i := 0; i < len(j.Activity); i++ {
		if j.Activity[i].id == optimisticALACRepairActivityID {
			j.Activity = slices.Delete(j.Activity, i, i+1)
			removed = true
			i--
		}
	}
	if show {
		j.logActivity(Activity{
			At:   s.now(),
			Text: locales.AlacRepairStarting(),
			Kind: ActivityInfo,
			id:   optimisticALACRepairActivityID,
		})
		s.markDirty(DirtyActivity)
		return
	}
	if removed {
		s.markDirty(DirtyActivity)
	}
}

// RepairRecordALAC requests remote v2 lossless repair for damaged ALAC tracks
// of the given album/playlist (or one track when songID is non-empty), then
// forces a fresh RecordFiles read and terminal job detail reload so the album
// page and its Activity Log update in place.
func (s *Store) RepairRecordALAC(kind domain.ResourceKind, id, songID string, done func(client.RecordALACRepairResult, error)) {
	if s.client == nil || kind == "" || id == "" {
		if done != nil {
			done(client.RecordALACRepairResult{}, nil)
		}
		return
	}
	s.setOptimisticALACRepairActivity(kind, id, true)
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	go func() {
		ctx2, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		res, err := c.RepairRecordALAC(ctx2, kind, id, songID)
		s.postIf(ctx, func() {
			s.setOptimisticALACRepairActivity(kind, id, false)
			if s.dbEpoch != epoch {
				if done != nil {
					if err == nil {
						err = errors.New(locales.StoreNotConnected())
					}
					done(client.RecordALACRepairResult{}, err)
				}
				return
			}
			if err == nil {
				if p := &s.Search.Album; p.ID == id && p.Kind() == kind {
					p.runGen++
					p.Run.Key = ""
					s.markDirty(DirtyAlbum)
					s.WatchRun(true)
				}
			}
			s.refreshDetailForRecord(kind, id)
			if done != nil {
				done(res, err)
			}
		})
	}()
}
