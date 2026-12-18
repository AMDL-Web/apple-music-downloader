package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Record list filters, as GET /library/{kind} takes them: a state, and a
// flag.
const (
	FilterComplete   = "complete"
	FilterFailed     = "failed"
	FilterGivenUp    = "given_up"
	FilterMissing    = "missing"
	FilterPaused     = "paused"
	appleMarkPages   = 10
	appleMarkPerPage = 500
	// applePage is a read of the Apple library list, the most the API
	// gives at once, and applePages the most reads of one list.
	applePage  = 200
	applePages = 50
	// AppleSyncPollEvery is how often the Library screen polls Apple library
	// sync status while a backend sync pass is running, and
	// AppleSyncIdlePollEvery is the slower cadence while Library is visible and
	// idle so scheduled syncs are picked up automatically.
	AppleSyncPollEvery     = 1500 * time.Millisecond
	AppleSyncIdlePollEvery = 15 * time.Second
)

// AppleKinds are the Apple library lists the Apple tab shows.
var AppleKinds = []string{"albums", "songs", "playlists"}

// Record is one row of a record list: an album or a playlist record.
type Record struct {
	Ref                 domain.ResourceRef
	Name, By            string
	ArtistID, ArtistURL string
	Artwork             domain.Artwork
	DurationMS          int
	VideoFile           *domain.VideoFileSpec
	// Storefront is the one its runs read it in, empty for the default
	// account's.
	Storefront  string
	ResolvedAt  bool
	Catalog     domain.CatalogState
	Paused      bool
	ActiveJobID string
	domain.Rollup
	WithheldCount int
	// WantedAll is false for an album record that wants only the tracks
	// added one by one; ReleaseTrackCount is the album's track count, 0
	// until it is read.
	WantedAll         bool
	ReleaseTrackCount int
	// ActivityAt is when one of its runs last changed, or when it was
	// added.
	ActivityAt time.Time
}

// Failed reports whether r is on the Failed tab, as the backend's failed,
// given_up and missing flags read: a track failed, was given up or is
// missing, or Apple does not list r (Catalog not ok). A download of r reads
// it again.
func (r Record) Failed() bool {
	return r.TracksFailed+r.TracksGivenUp+r.TracksMissing > 0 || (r.Catalog != "" && r.Catalog != domain.CatalogOK)
}

// TrackCount is the album's release track count where known, or its wanted
// tracks for a playlist or resolved whole-album record; 0 when unknown.
func (r Record) TrackCount() int {
	if r.ReleaseTrackCount > 0 {
		return r.ReleaseTrackCount
	}
	if r.Ref.Kind == domain.ResourcePlaylist || r.Ref.Kind == domain.ResourceMusicVideo || (r.WantedAll && r.ResolvedAt) {
		return r.TracksWanted
	}
	return 0
}

// Link is the record's Apple Music link.
func (r Record) Link() string {
	sf := r.Storefront
	if sf == "" {
		sf = "us"
	}
	return "https://music.apple.com/" + sf + "/" + string(r.Ref.Kind) + "/" + r.Ref.ID
}

// Mark is the record as a search hit's mark reads it.
func (r Record) Mark() *domain.ResourceMark {
	return &domain.ResourceMark{Kind: r.Ref.Kind, ID: r.Ref.ID, State: r.State, TracksDone: r.TracksDone, TracksWanted: r.TracksWanted,
		WithheldCount: r.WithheldCount, WantedAll: r.WantedAll, ActiveJobID: r.ActiveJobID, Paused: r.Paused, File: r.VideoFile}
}

// Library is the Library screen: the Apple Music account library the
// backend keeps a copy of.
type Library struct {
	// Videos is the local downloads shelf, independent of AppleAccount.
	Videos VideoLibrary
	// AppleKind is the Apple tab's list, one of AppleKinds.
	AppleKind   string
	Apple       client.AppleLibraryPage
	AppleStatus SearchStatus
	AppleErr    string
	// AppleLoadingMore is true while additional pages beyond the first are
	// still streaming in for the current kind.
	AppleLoadingMore bool
	// AppleReadSince is when the current readApple request started.
	AppleReadSince time.Time
	// AppleSync is the Apple library's sync status, one entry per account;
	// nil until read.
	AppleSync *client.AppleLibraryStatus
	// AppleAccount is the account whose copy the Apple tab shows: the
	// default's until the status names the accounts with their copy on.
	AppleAccount string
	// appleRead are the lists last read, by account and kind, which a
	// switch back to one shows at once while it is read again (showApple).
	appleRead map[string]client.AppleLibraryPage
	// appleSyncedCount tracks the latest item count read per account+kind so
	// sync status polls can trigger progressive list refreshes as rows land.
	appleSyncedCount map[string]int
	// autoSynced records account IDs for which the Library screen already
	// auto-triggered an initial sync when switching to an empty, never-synced copy.
	autoSynced map[string]bool
	// Kept are the catalog ids amdl has a record of, marking Apple's items.
	Kept map[string]bool
	// Marks are the records' marks as the last read of them had them, by
	// record: the Apple items' marks (Mark), under the feed's newer news.
	Marks map[domain.ResourceRef]*domain.ResourceMark
	// Added are the Apple items added here, by URL.
	Added map[string]domain.SubmitStatus
	// Bulk holds the open bulk-download preview/confirmation dialog state.
	Bulk AppleBulkDownload

	open         bool
	appleReading bool
	cancelRead   context.CancelFunc
	syncPolling  bool
	gen          int
	// songReadGen tracks per-album GET /library/albums/{id} generations so
	// out-of-order responses never regress a song's state.
	songReadGen map[string]int
	// songReading counts in-flight GET /library/albums/{id} reads per album ID
	// so a song whose run just finished keeps MarkActive until its new
	// SongState arrives instead of flashing Add for a frame.
	songReading map[string]int
	// inFlightSongMarks buffers song marks learned from resource_updated while
	// a readApple pass is in flight so that older read never overwrites them.
	inFlightSongMarks map[string]domain.ResourceMark
}

// AppleBulkDownload holds the preview and confirmation state for downloading
// all (or filtered) cached Apple Music library items of one kind.
type AppleBulkDownload struct {
	Open       bool
	Kind       string
	Account    string
	Q          string
	Loading    bool
	Submitting bool
	Err        string
	Preview    *client.AppleLibraryDownloadResponse
	gen        uint64
}

func (l *Library) reset() {
	*l = Library{AppleKind: AppleKinds[0], Kept: map[string]bool{}, Marks: map[domain.ResourceRef]*domain.ResourceMark{}, Added: map[string]domain.SubmitStatus{}}
}

// Open reports whether the Library screen follows the Apple library.
func (l *Library) Open() bool { return l.open }

// OpenLibrary reads the selected library list.
func (s *Store) OpenLibrary() {
	s.Library.open = true
	s.markDirty(DirtyLibrary)
	s.Library.refresh(s)
}

// CloseLibrary stops the Library screen from following its list.
func (s *Store) CloseLibrary() {
	if s.Library.open {
		s.Library.open = false
		s.Library.stopRead()
		s.markDirty(DirtyLibrary)
	}
}

// Kind identifies the displayed list without using the local video shelf
// as an Apple account kind or changing the selected account.
func (l *Library) Kind() string {
	if l.Videos.Selected {
		return "music-videos"
	}
	return l.AppleKind
}

// SetAppleKind switches the library list. Only account kinds read Apple.
func (s *Store) SetAppleKind(kind string) {
	l := &s.Library
	if l.Kind() == kind {
		return
	}
	l.Videos.Selected = kind == "music-videos"
	if l.Videos.Selected {
		if l.Videos.Query != "" {
			l.Videos.Query = ""
			l.Videos.clearResults()
		}
		s.markDirty(DirtyLibrary)
		l.refresh(s)
		return
	}
	l.AppleKind = kind
	l.showApple()
	s.markDirty(DirtyLibrary)
	l.refresh(s)
}

// AppleSyncing reports whether the shown account currently has a backend Apple
// library sync pass in flight.
func (l *Library) AppleSyncing() bool {
	st := l.AppleEntry()
	return st != nil && st.Current != nil
}

// rememberApple retains the published slice for this account and kind.
// A switch cancels pagination. The next visit can still mount the visible
// covers before the replacement read returns.
func (l *Library) rememberApple(key string, page client.AppleLibraryPage) {
	if l.appleRead == nil {
		l.appleRead = make(map[string]client.AppleLibraryPage)
	}
	l.appleRead[key] = page
}

// showApple shows the shown account's list of the shown kind as it was
// last read, or nothing while it was never read.
func (l *Library) showApple() {
	l.AppleLoadingMore = false
	if page, ok := l.appleRead[l.AppleAccount+"\x00"+l.AppleKind]; ok {
		l.Apple, l.AppleStatus, l.AppleErr = page, SearchReady, ""
		if n := len(page.Items); n > 0 && n < min(page.Total, applePage*applePages) {
			l.AppleStatus = SearchLoading
		}
		return
	}
	l.Apple, l.AppleStatus = client.AppleLibraryPage{}, SearchIdle
}

// AppleAccounts are the status entries of the accounts whose Apple library
// amdl copies, the default first.
func (l *Library) AppleAccounts() []client.AppleLibraryAccountStatus {
	if l.AppleSync == nil {
		return nil
	}
	var on []client.AppleLibraryAccountStatus
	for _, e := range l.AppleSync.Accounts {
		if e.Enabled {
			on = append(on, e)
		}
	}
	return on
}

// AppleEntry is the status entry of the account the Apple tab shows, or
// nil.
func (l *Library) AppleEntry() *client.AppleLibraryAccountStatus {
	if l.AppleSync == nil {
		return nil
	}
	for i, e := range l.AppleSync.Accounts {
		if e.AccountID == l.AppleAccount || (l.AppleAccount == "" && e.Default) {
			return &l.AppleSync.Accounts[i]
		}
	}
	return nil
}

// reconcileAccountStatus updates AppleSync, purges cached pages for accounts
// no longer listed in st, and switches/clears the active account when the
// previous selection was removed or replaced by an enabled account. It reports
// whether the selected account changed.
func (l *Library) reconcileAccountStatus(st client.AppleLibraryStatus) bool {
	present := make(map[string]bool, len(st.Accounts))
	for _, e := range st.Accounts {
		present[e.AccountID] = true
	}
	for k := range l.appleRead {
		if acct, _, ok := cutNull(k); ok && acct != "" && !present[acct] {
			delete(l.appleRead, k)
		}
	}
	for k := range l.appleSyncedCount {
		if acct, _, ok := cutNull(k); ok && acct != "" && !present[acct] {
			delete(l.appleSyncedCount, k)
		}
	}

	prev := l.AppleAccount
	l.AppleSync = &st
	next, removed := appleListAccount(st, prev)
	if removed {
		// The previously selected account was removed and no enabled account
		// replaced it: clear the stale selection and any displayed rows.
		l.AppleAccount = next
		l.Apple = client.AppleLibraryPage{}
		l.AppleLoadingMore = false
		return true
	}
	if next != prev {
		l.AppleAccount = next
		l.showApple()
		return true
	}
	return false
}

func cutNull(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

// appleSyncRunID returns the last completed run's ID for entry, or "".
func appleSyncRunID(e *client.AppleLibraryAccountStatus) string {
	if e == nil || e.LastSync == nil {
		return ""
	}
	return e.LastSync.ID
}

// appleAccountOf is the account the Apple tab shows of st when it showed
// was: was while its copy is on, else the default's, else the first with
// its copy on, else was.
func appleAccountOf(st client.AppleLibraryStatus, was string) string {
	first := ""
	for _, e := range st.Accounts {
		if !e.Enabled {
			continue
		}
		if e.AccountID == was {
			return was
		}
		if first == "" {
			first = e.AccountID
		}
	}
	for _, e := range st.Accounts {
		if e.Enabled && e.Default {
			return e.AccountID
		}
	}
	if first != "" {
		return first
	}
	return was
}

// SetAppleAccount shows the Apple library of account id.
func (s *Store) SetAppleAccount(id string) {
	l := &s.Library
	if l.AppleAccount == id {
		return
	}
	l.AppleAccount = id
	l.showApple()
	s.markDirty(DirtyLibrary)
	l.refresh(s)
}

// Mark is the mark of the record of the Apple item with catalog id, as
// the last read of the records had it; nil when none had one. A hit
// carrying it reads the feed's newer news over it (HitMark).
func (l *Library) Mark(kind domain.ResourceKind, catalogID string) *domain.ResourceMark {
	return l.Marks[domain.ResourceRef{Kind: kind, ID: catalogID}]
}

// recordMoved notes that amdl keeps record ref, marking its Apple item.
func (l *Library) recordMoved(ref domain.ResourceRef) {
	l.Kept[ref.ID] = true
	if ref.Kind == domain.ResourceMusicVideo {
		l.Videos.Stale = true
	}
}

// AppleSongMark is how an Apple Music library song stands in amdl's records:
// MarkDone / MarkActive / MarkPaused from its latest mark, holding MarkActive
// while a record's run just ended and the album's updated track states are
// still in flight.
func (s *Store) AppleSongMark(it domain.AppleLibraryItem) MarkState {
	r := s.Latest(it.Resource)
	mark, _ := MarkOf(r, true, 0)
	if mark != MarkNone {
		return mark
	}
	if r != nil && s.Library.songReading[r.ID] > 0 {
		switch r.SongState {
		case domain.AudioPending, domain.AudioRunning:
			return MarkActive
		}
	}
	return MarkNone
}

func (l *Library) shouldRefreshAppleSongs() bool {
	if l.open && l.AppleKind == "songs" && (len(l.Apple.Items) > 0 || l.appleReading) {
		return true
	}
	if len(l.Added) == 0 {
		return false
	}
	if l.AppleKind == "songs" {
		for _, it := range l.Apple.Items {
			if it.URL != "" {
				if _, ok := l.Added[it.URL]; ok {
					return true
				}
			}
		}
	}
	for key, page := range l.appleRead {
		_, kind, ok := cutNull(key)
		if !ok || kind != "songs" {
			continue
		}
		for _, it := range page.Items {
			if it.URL != "" {
				if _, ok := l.Added[it.URL]; ok {
					return true
				}
			}
		}
	}
	return false
}

// appleSongsMoved reads an album record's per-track main-slot states when an
// album record moves and Apple library songs are shown or have pending adds,
// so Library -> Songs rows transition from Adding / In queue to In library
// without leaving the screen.
func (s *Store) appleSongsMoved(ref domain.ResourceRef) {
	if ref.Kind != domain.ResourceAlbum || s.client == nil {
		return
	}
	l := &s.Library
	if !l.shouldRefreshAppleSongs() {
		return
	}
	if l.songReadGen == nil {
		l.songReadGen = map[string]int{}
	}
	if l.songReading == nil {
		l.songReading = map[string]int{}
	}
	l.songReadGen[ref.ID]++
	l.songReading[ref.ID]++
	gen, c, ctx := l.songReadGen[ref.ID], s.client, s.ctx
	go func() {
		files, err := c.RecordFiles(ctx, ref)
		s.postIf(ctx, func() {
			s.applyAppleSongStates(ref, gen, files.SongStates, err)
		})
	}()
}

func (l *Library) hasSongForAlbum(albumID string) bool {
	if l.AppleKind == "songs" {
		for _, it := range l.Apple.Items {
			if it.Resource != nil && it.Resource.Kind == domain.ResourceAlbum && it.Resource.ID == albumID {
				return true
			}
		}
	}
	return false
}

func (s *Store) applyAppleSongStates(ref domain.ResourceRef, gen int, states map[string]domain.AudioState, err error) {
	l := &s.Library
	if n := l.songReading[ref.ID]; n > 1 {
		l.songReading[ref.ID] = n - 1
	} else {
		delete(l.songReading, ref.ID)
	}
	if err != nil || l.songReadGen[ref.ID] != gen || s.Records.gone[ref] {
		if l.songReading[ref.ID] == 0 && l.hasSongForAlbum(ref.ID) {
			s.markDirty(DirtyLibrary)
		}
		return
	}
	base, ok := s.Records.marks[ref]
	if !ok {
		if l.songReading[ref.ID] == 0 && l.hasSongForAlbum(ref.ID) {
			s.markDirty(DirtyLibrary)
		}
		return
	}
	if l.appleReading {
		if l.inFlightSongMarks == nil {
			l.inFlightSongMarks = map[string]domain.ResourceMark{}
		}
		for songID, state := range states {
			m := base
			m.SongState = state
			if prev, had := l.inFlightSongMarks[songID]; had && prev.ID != ref.ID && prev.SongState == domain.AudioDone && state != domain.AudioDone {
				continue
			}
			l.inFlightSongMarks[songID] = m
		}
	}
	changed := false
	if l.AppleKind == "songs" {
		if next, ok := s.patchAppleSongItems(l.Apple.Items, ref, base, states); ok {
			l.Apple.Items = next
			changed = true
		}
	}
	for key, page := range l.appleRead {
		_, kind, ok := cutNull(key)
		if !ok || kind != "songs" {
			continue
		}
		if next, patched := s.patchAppleSongItems(page.Items, ref, base, states); patched {
			page.Items = next
			l.appleRead[key] = page
			changed = true
		}
	}
	if changed || (l.songReading[ref.ID] == 0 && l.hasSongForAlbum(ref.ID)) {
		s.markDirty(DirtyLibrary)
	}
}

func (s *Store) patchAppleSongItems(items []domain.AppleLibraryItem, ref domain.ResourceRef, base domain.ResourceMark, states map[string]domain.AudioState) ([]domain.AppleLibraryItem, bool) {
	var out []domain.AppleLibraryItem
	changed := false
	for i, it := range items {
		if it.CatalogID == "" {
			continue
		}
		state, matched := states[it.CatalogID]
		var nextRes *domain.ResourceMark
		update := false
		if matched {
			if it.Resource != nil && it.Resource.ID != ref.ID && it.Resource.SongState == domain.AudioDone && state != domain.AudioDone {
				continue
			}
			m := base
			m.SongState = state
			if it.Resource == nil || *it.Resource != m {
				nextRes = &m
				update = true
			}
			if s.pruneAppleAdded(it.URL, &m) {
				changed = true
			}
		} else if it.Resource != nil && it.Resource.Kind == ref.Kind && it.Resource.ID == ref.ID {
			nextRes = nil
			update = true
			if s.pruneAppleAdded(it.URL, nil) {
				changed = true
			}
		}
		if update {
			if out == nil {
				out = slices.Clone(items)
			}
			out[i].Resource = nextRes
			changed = true
		}
	}
	if out == nil {
		return items, changed
	}
	return out, changed
}

func (s *Store) pruneAppleAdded(url string, res *domain.ResourceMark) bool {
	if url == "" {
		return false
	}
	st, sent := s.Library.Added[url]
	if !sent || st == "" {
		return false
	}
	if res == nil {
		delete(s.Library.Added, url)
		return true
	}
	mark, _ := MarkOf(s.Latest(res), true, 0)
	if mark != MarkNone ||
		res.SongState == domain.AudioFailed ||
		res.SongState == domain.AudioGivenUp ||
		res.SongState == domain.AudioMissing {
		delete(s.Library.Added, url)
		return true
	}
	return false
}

func (s *Store) mergeInFlightSongMarks(items []domain.AppleLibraryItem) {
	l := &s.Library
	if len(l.inFlightSongMarks) == 0 {
		return
	}
	for i, it := range items {
		if it.CatalogID == "" {
			continue
		}
		m, ok := l.inFlightSongMarks[it.CatalogID]
		if !ok {
			continue
		}
		ref := domain.ResourceRef{Kind: m.Kind, ID: m.ID}
		if s.Records.gone[ref] {
			continue
		}
		if fresh, has := s.Records.marks[ref]; has {
			song := m.SongState
			m = fresh
			m.SongState = song
		}
		if it.Resource != nil && it.Resource.ID != m.ID && it.Resource.SongState == domain.AudioDone && m.SongState != domain.AudioDone {
			continue
		}
		cp := m
		items[i].Resource = &cp
	}
}

// recordForgotten drops stale song marks and Added entries tied to a deleted
// record so Library tiles and song rows return cleanly to Add.
func (l *Library) recordForgotten(ref domain.ResourceRef) {
	if ref.Kind == domain.ResourceMusicVideo {
		l.Videos.Stale = true
	}
	if ref.Kind == domain.ResourceAlbum {
		if l.songReadGen != nil {
			l.songReadGen[ref.ID]++
		}
		delete(l.songReading, ref.ID)
		for songID, m := range l.inFlightSongMarks {
			if m.Kind == ref.Kind && m.ID == ref.ID {
				delete(l.inFlightSongMarks, songID)
			}
		}
	}
	drop := func(kind string, items []domain.AppleLibraryItem) []domain.AppleLibraryItem {
		var out []domain.AppleLibraryItem
		for i, it := range items {
			matched := false
			switch kind {
			case "songs":
				matched = it.Resource != nil && it.Resource.Kind == ref.Kind && it.Resource.ID == ref.ID
			case "albums":
				matched = ref.Kind == domain.ResourceAlbum && it.CatalogID == ref.ID
			case "playlists":
				matched = ref.Kind == domain.ResourcePlaylist && it.CatalogID == ref.ID
			}
			if !matched {
				continue
			}
			if it.URL != "" {
				if st, sent := l.Added[it.URL]; sent && st != "" {
					delete(l.Added, it.URL)
				}
			}
			if it.Resource != nil {
				if out == nil {
					out = slices.Clone(items)
				}
				out[i].Resource = nil
			}
		}
		if out != nil {
			return out
		}
		return items
	}
	l.Apple.Items = drop(l.AppleKind, l.Apple.Items)
	for key, page := range l.appleRead {
		_, kind, ok := cutNull(key)
		if !ok {
			continue
		}
		page.Items = drop(kind, page.Items)
		l.appleRead[key] = page
	}
}

// refresh reads the selected list again, keeping what it shows until the
// answer.
func (l *Library) refresh(s *Store) {
	if !l.open || s.client == nil {
		return
	}
	l.gen++
	if l.Videos.Selected {
		l.readVideos(s, 0)
		return
	}
	l.readApple(s, l.gen)
}

// readRecords reads a page of the records of kind.
func readRecords(ctx context.Context, c *client.Client, kind domain.ResourceKind, q client.RecordQuery) ([]Record, int, error) {
	switch kind {
	case domain.ResourcePlaylist:
		page, err := c.LibraryPlaylists(ctx, q)
		rows := make([]Record, len(page.Items))
		for i, p := range page.Items {
			rows[i] = playlistRecord(p)
		}
		return rows, page.Total, err
	case domain.ResourceMusicVideo:
		page, err := c.LibraryMusicVideos(ctx, q)
		rows := make([]Record, len(page.Items))
		for i, mv := range page.Items {
			rows[i] = musicVideoRecord(mv)
		}
		return rows, page.Total, err
	default:
		page, err := c.LibraryAlbums(ctx, q)
		rows := make([]Record, len(page.Items))
		for i, a := range page.Items {
			rows[i] = albumRecord(a)
		}
		return rows, page.Total, err
	}
}

func albumRecord(a client.AlbumRecord) Record {
	return Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: a.ID}, Name: a.Name, By: a.ArtistName, ArtistID: a.ArtistID, ArtistURL: a.ArtistURL, Artwork: a.Artwork,
		Storefront: cmp.Or(a.PinnedStorefront, a.StorefrontRead), ResolvedAt: a.ResolvedAt != nil, Catalog: a.CatalogState, Paused: a.Paused, ActiveJobID: a.ActiveJobID,
		Rollup: a.Rollup, WithheldCount: a.WithheldCount, WantedAll: a.WantedAll, ReleaseTrackCount: a.ReleaseTrackCount, ActivityAt: a.ActivityAt}
}

func playlistRecord(p client.PlaylistRecord) Record {
	return Record{Ref: domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: p.ID}, Name: p.Name, By: p.CuratorName, Artwork: p.Artwork,
		Storefront: cmp.Or(p.PinnedStorefront, p.StorefrontRead), ResolvedAt: p.ResolvedAt != nil, Catalog: p.CatalogState, Paused: p.Paused, ActiveJobID: p.ActiveJobID,
		Rollup: p.Rollup, WantedAll: true, ActivityAt: p.ActivityAt}
}

func musicVideoRecord(mv client.MusicVideoRecord) Record {
	return Record{Ref: domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: mv.ID}, Name: mv.Name, By: mv.ArtistName, ArtistID: mv.ArtistID, ArtistURL: mv.ArtistURL, Artwork: mv.Artwork,
		DurationMS: mv.DurationMS, VideoFile: mv.File,
		Storefront: cmp.Or(mv.PinnedStorefront, mv.StorefrontRead), ResolvedAt: mv.ResolvedAt != nil, Catalog: mv.CatalogState, Paused: mv.Paused, ActiveJobID: mv.ActiveJobID,
		Rollup: mv.Rollup, WantedAll: true, ActivityAt: mv.ActivityAt}
}

func (l *Library) stopRead() {
	if l.cancelRead != nil {
		l.cancelRead()
		l.cancelRead = nil
	}
	l.appleReading = false
	l.AppleLoadingMore = false
}

// A removed account may have no enabled replacement. Use the same fallback
// for the list as reconcileAccountStatus uses for the selection.
func appleListAccount(st client.AppleLibraryStatus, current string) (id string, removed bool) {
	id = appleAccountOf(st, current)
	if id == "" {
		return "", false
	}
	for _, a := range st.Accounts {
		if a.AccountID == id {
			return id, false
		}
	}
	if len(st.Accounts) > 0 {
		return st.Accounts[0].AccountID, true
	}
	return "", true
}

// readApple reads the Apple tab's list, its sync status and the ids of
// every record, which mark the items amdl keeps. Status is posted as soon as
// it arrives so an active sync shows immediately, and multi-page lists stream
// progressively batch by batch instead of stalling until the final page.
func (l *Library) readApple(s *Store, gen int) {
	l.stopRead()
	c, kind, account := s.client, l.AppleKind, l.AppleAccount
	ctx, cancel := context.WithCancel(s.ctx)
	l.cancelRead = cancel
	l.appleReading = true
	l.inFlightSongMarks = nil
	l.AppleReadSince = s.now()
	if l.AppleStatus != SearchReady {
		l.AppleLoadingMore = len(l.Apple.Items) > 0 && len(l.Apple.Items) < l.Apple.Total
		l.AppleStatus, l.AppleErr = SearchLoading, ""
	}
	s.markDirty(DirtyLibrary)
	go func() {
		var albums, plists, mvs []Record
		var wg sync.WaitGroup
		wg.Go(func() { albums = readAllRecords(ctx, c, domain.ResourceAlbum) })
		wg.Go(func() { plists = readAllRecords(ctx, c, domain.ResourcePlaylist) })
		wg.Go(func() { mvs = readAllRecords(ctx, c, domain.ResourceMusicVideo) })

		publish := func(id string, part client.AppleLibraryPage) {
			s.postIf(ctx, func() {
				// Keep the larger displayed list until the full refresh arrives.
				if l.gen != gen || l.AppleAccount != id || l.AppleKind != kind || len(part.Items) < len(l.Apple.Items) {
					return
				}
				if kind == "songs" {
					s.mergeInFlightSongMarks(part.Items)
				}
				l.Apple = part
				l.rememberApple(id+"\x00"+kind, part)
				l.AppleErr = ""
				l.AppleLoadingMore = len(part.Items) < part.Total
				if !l.AppleLoadingMore {
					l.AppleStatus = SearchReady
				}
				s.markDirty(DirtyLibrary)
			})
		}

		// Only speculate on the first local page, and only for an explicit
		// account. Hold further pagination until status confirms the selection.
		var page client.AppleLibraryPage
		var err error
		firstCtx, stopFirst := context.WithCancel(ctx)
		var first sync.WaitGroup
		if account != "" {
			id := account
			first.Go(func() {
				page, err = c.AppleLibrary(firstCtx, kind, client.AppleLibraryQuery{Limit: applePage, Account: id})
				if err == nil && len(page.Items) > 0 {
					partial := page
					partial.Items = slices.Clone(page.Items)
					publish(id, partial)
				}
			})
		}
		st, stErr := c.AppleLibraryStatus(ctx)
		resolved := account
		if stErr == nil {
			resolved, _ = appleListAccount(st, account)
			if resolved != account {
				stopFirst()
			}
			s.postIf(ctx, func() {
				if l.gen != gen {
					return
				}
				l.reconcileAccountStatus(st)
				s.markDirty(DirtyLibrary)
			})
		}
		first.Wait()
		stopFirst()
		if stErr != nil && account == "" {
			err = stErr // Never guess an identity on the first read.
		} else if ctx.Err() == nil && (account == "" || resolved != account) {
			account = resolved
			page, err = c.AppleLibrary(ctx, kind, client.AppleLibraryQuery{Limit: applePage, Account: account})
			if err == nil && len(page.Items) > 0 && len(page.Items) < page.Total {
				partial := page
				partial.Items = slices.Clone(page.Items)
				publish(account, partial)
			}
		}
		if err == nil && ctx.Err() == nil {
			page, err = readAppleRemaining(ctx, c, kind, account, page, func(part client.AppleLibraryPage) { publish(account, part) })
		}
		wg.Wait()

		kept := make(map[string]bool, len(albums)+len(plists)+len(mvs))
		marks := make(map[domain.ResourceRef]*domain.ResourceMark, len(albums)+len(plists)+len(mvs))
		for _, r := range albums {
			kept[r.Ref.ID] = true
			marks[r.Ref] = r.Mark()
		}
		for _, r := range plists {
			kept[r.Ref.ID] = true
			marks[r.Ref] = r.Mark()
		}
		for _, r := range mvs {
			kept[r.Ref.ID] = true
			marks[r.Ref] = r.Mark()
		}
		s.postIf(ctx, func() {
			if l.gen != gen {
				return
			}
			l.stopRead()
			if l.AppleAccount != account || l.AppleKind != kind {
				// A newer status poll changed accounts during the read.
				l.refresh(s)
				return
			}
			// A record the store learned of while the read was out may be
			// newer than the read's lists: the read never takes its keep away.
			for ref := range s.Records.marks {
				kept[ref.ID] = true
			}
			l.Kept, l.Marks = kept, marks
			if err != nil {
				l.inFlightSongMarks = nil
				l.Apple = client.AppleLibraryPage{}
				l.AppleStatus, l.AppleErr = SearchFailed, Reason(err)
				s.markDirty(DirtyLibrary)
				return
			}
			if kind == "songs" {
				s.mergeInFlightSongMarks(page.Items)
				for _, it := range page.Items {
					if it.Resource != nil {
						s.pruneAppleAdded(it.URL, it.Resource)
					}
				}
			}
			l.inFlightSongMarks = nil
			l.AppleStatus, l.AppleErr, l.Apple = SearchReady, "", page
			s.markDirty(DirtyLibrary)
			key := account + "\x00" + kind
			l.rememberApple(key, page)
			if l.appleSyncedCount == nil {
				l.appleSyncedCount = map[string]int{}
			}
			l.appleSyncedCount[key] = max(page.Total, len(page.Items))
			if stErr == nil && len(page.Items) == 0 && page.SyncedAt == nil {
				s.maybeAutoSyncApple()
			}
		})
	}()
}

// maybeAutoSyncApple silently triggers an initial full sync once when the user
// views an enabled, available account whose library has never synced yet, so
// switching to a newly added account starts populating immediately instead of
// showing an empty screen until manually clicked.
func (s *Store) maybeAutoSyncApple() {
	l := &s.Library
	if s.client == nil {
		return
	}
	e := l.AppleEntry()
	if e == nil || !e.Enabled || !e.Available || e.Current != nil || e.LastFullSyncAt != nil || e.LastSync != nil {
		return
	}
	for _, n := range e.Counts {
		if n > 0 {
			return
		}
	}
	id := e.AccountID
	if l.autoSynced == nil {
		l.autoSynced = map[string]bool{}
	}
	if l.autoSynced[id] {
		return
	}
	l.autoSynced[id] = true
	c, ctx := s.client, s.ctx
	go func() {
		st, err := c.SyncAppleLibrary(ctx, "full", id)
		s.postIf(ctx, func() {
			if err != nil {
				var apiErr *client.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "apple_library_sync_running" {
					s.PollAppleSync()
				}
				return
			}
			if l.AppleSync != nil {
				for i := range l.AppleSync.Accounts {
					if l.AppleSync.Accounts[i].AccountID == st.AccountID {
						l.AppleSync.Accounts[i] = st
						s.markDirty(DirtyLibrary)
					}
				}
			} else {
				s.PollAppleSync()
			}
		})
	}()
}

// readAllRecords reads up to appleMarkPages of records of kind, fetching
// remaining pages after page 0 concurrently in batches of 4.
func readAllRecords(ctx context.Context, c *client.Client, kind domain.ResourceKind) []Record {
	first, total, err := readRecords(ctx, c, kind, client.RecordQuery{Limit: appleMarkPerPage, Offset: 0})
	if err != nil || len(first) == 0 || len(first) >= total {
		return first
	}
	step := len(first)
	pages := min(appleMarkPages, (total+step-1)/step)
	out := make([]Record, 0, min(total, pages*step))
	out = append(out, first...)
	for base := 1; base < pages; base += 4 {
		end := min(pages, base+4)
		batch := make([][]Record, end-base)
		errs := make([]error, end-base)
		var wg sync.WaitGroup
		for p := base; p < end; p++ {
			wg.Add(1)
			go func(p, idx int) {
				defer wg.Done()
				rows, _, rerr := readRecords(ctx, c, kind, client.RecordQuery{Limit: appleMarkPerPage, Offset: p * step})
				batch[idx], errs[idx] = rows, rerr
			}(p, p-base)
		}
		wg.Wait()
		for i, rows := range batch {
			out = append(out, rows...)
			if errs[i] != nil {
				return out
			}
		}
	}
	return out
}

// readAppleRemaining reads all of the Apple library's list of kind, up to
// applePages of them, fetching remaining pages concurrently in batches of 4
// while preserving strict offset order and delivering partial progress via
// onPartial as each further batch completes.
func readAppleRemaining(ctx context.Context, c *client.Client, kind, account string, page client.AppleLibraryPage, onPartial func(client.AppleLibraryPage)) (client.AppleLibraryPage, error) {
	if len(page.Items) == 0 || len(page.Items) >= page.Total {
		return page, nil
	}
	step := len(page.Items)
	pages := min(applePages, (page.Total+step-1)/step)
	items := make([]domain.AppleLibraryItem, len(page.Items), min(page.Total, pages*step))
	copy(items, page.Items)
	for base := 1; base < pages; base += 4 {
		end := min(pages, base+4)
		batch := make([]client.AppleLibraryPage, end-base)
		errs := make([]error, end-base)
		var wg sync.WaitGroup
		for p := base; p < end; p++ {
			wg.Add(1)
			go func(p, idx int) {
				defer wg.Done()
				more, rerr := c.AppleLibrary(ctx, kind, client.AppleLibraryQuery{Limit: applePage, Offset: p * step, Account: account})
				batch[idx], errs[idx] = more, rerr
			}(p, p-base)
		}
		wg.Wait()
		for i, more := range batch {
			if errs[i] != nil {
				page.Items = items
				return page, errs[i]
			}
			if len(more.Items) == 0 {
				page.Items = items
				return page, nil
			}
			items = append(items, more.Items...)
		}
		if len(items) >= page.Total {
			break
		}
		if onPartial != nil && end < pages {
			partial := page
			partial.Items = slices.Clone(items)
			onPartial(partial)
		}
	}
	page.Items = items
	return page, nil
}

// PollAppleSync refreshes Apple library sync status while the Library screen is
// open and triggers a progressive list refresh whenever a running sync writes
// new items for the current kind or finishes.
func (s *Store) PollAppleSync() {
	l := &s.Library
	if !l.open || l.Videos.Selected || s.client == nil || l.syncPolling {
		return
	}
	c, ctx, gen := s.client, s.ctx, l.gen
	l.syncPolling = true
	go func() {
		st, err := c.AppleLibraryStatus(ctx)
		s.postIf(ctx, func() {
			l.syncPolling = false
			if err != nil || l.gen != gen {
				return
			}
			prevEntry := l.AppleEntry()
			wasSyncing := prevEntry != nil && prevEntry.Current != nil
			prevRunID := appleSyncRunID(prevEntry)

			acctChanged := l.reconcileAccountStatus(st)
			s.markDirty(DirtyLibrary)
			curEntry := l.AppleEntry()
			nowSyncing := curEntry != nil && curEntry.Current != nil
			curRunID := appleSyncRunID(curEntry)

			if !l.open || (l.appleReading && !acctChanged) {
				return
			}
			if acctChanged {
				l.refresh(s)
				return
			}
			if curEntry == nil {
				return
			}
			key := l.AppleAccount + "\x00" + l.AppleKind
			serverCount := curEntry.Counts[l.AppleKind]
			lastCount := max(l.appleSyncedCount[key], len(l.Apple.Items))
			completedNewRun := curRunID != "" && curRunID != prevRunID
			if serverCount > lastCount || (wasSyncing && !nowSyncing) || completedNewRun {
				l.refresh(s)
			}
		})
	}()
}

// SyncApple asks the backend to read the shown account's Apple library
// again. If a sync is already running, it attaches to the active sync status
// instead of surfacing an error toast.
func (s *Store) SyncApple() {
	c, ctx, account := s.client, s.ctx, s.Library.AppleAccount
	if c == nil {
		return
	}
	go func() {
		st, err := c.SyncAppleLibrary(ctx, "", account)
		s.postIf(ctx, func() {
			if err != nil {
				var apiErr *client.APIError
				if errors.As(err, &apiErr) && apiErr.Code == "apple_library_sync_running" {
					s.setNotice(locales.StoreSyncAlreadyRunning(), false)
					s.PollAppleSync()
					return
				}
				s.setNotice(Reason(err), true)
				return
			}
			l := &s.Library
			if l.AppleSync != nil && st.AccountID != "" {
				for i := range l.AppleSync.Accounts {
					if l.AppleSync.Accounts[i].AccountID == st.AccountID {
						l.AppleSync.Accounts[i] = st
						s.markDirty(DirtyLibrary)
					}
				}
			} else {
				s.PollAppleSync()
			}
			s.setNotice(locales.StoreSyncingLibrary(), false)
		})
	}()
}

// PreviewAppleBulkDownload opens the bulk-download confirmation sheet and
// runs a dry-run against POST /api/v1/apple-library/download to count eligible
// and skipped items before queueing anything.
func (s *Store) PreviewAppleBulkDownload(kind, account, q string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	b := &s.Library.Bulk
	b.gen++
	gen := b.gen
	b.Open = true
	b.Kind = kind
	b.Account = account
	b.Q = q
	b.Loading = true
	b.Submitting = false
	b.Err = ""
	b.Preview = nil
	s.markDirty(DirtyLibrary)
	req := client.AppleLibraryDownloadRequest{
		Kind:    kind,
		Account: account,
		Q:       q,
		Preview: true,
	}
	go func() {
		res, err := c.DownloadAppleLibrary(ctx, req)
		s.postIf(ctx, func() {
			if b.gen != gen || !b.Open {
				return
			}
			b.Loading = false
			if err != nil {
				b.Err = Reason(err)
				s.markDirty(DirtyLibrary)
				return
			}
			b.Preview = &res
			s.markDirty(DirtyLibrary)
		})
	}()
}

// ConfirmAppleBulkDownload submits the previewed bulk library download.
func (s *Store) ConfirmAppleBulkDownload() {
	c, ctx := s.client, s.ctx
	b := &s.Library.Bulk
	if c == nil || !b.Open || b.Loading || b.Submitting || b.Preview == nil || b.Preview.Eligible == 0 {
		return
	}
	gen := b.gen
	b.Submitting = true
	b.Err = ""
	s.markDirty(DirtyLibrary)
	req := client.AppleLibraryDownloadRequest{
		Kind:    b.Kind,
		Account: b.Account,
		Q:       b.Q,
		Preview: false,
	}
	go func() {
		res, err := c.DownloadAppleLibrary(ctx, req)
		s.postIf(ctx, func() {
			if err != nil {
				if b.gen == gen {
					b.Submitting = false
					b.Err = Reason(err)
					s.markDirty(DirtyLibrary)
				} else {
					s.setNotice(Reason(err), true)
				}
				return
			}
			if res.Queued == 0 && res.Failed > 0 {
				msg := locales.StoreLibraryBulkFailed(res.Failed)
				if b.gen == gen {
					b.Submitting = false
					b.Err = msg
					s.markDirty(DirtyLibrary)
				} else {
					s.setNotice(msg, true)
				}
				return
			}
			if b.gen == gen {
				b.Submitting = false
				b.Open = false
				b.Preview = nil
				b.Err = ""
				s.markDirty(DirtyLibrary)
			}
			switch {
			case res.Queued == 0:
				s.setNotice(locales.StoreLibraryBulkNone(), false)
			case res.Failed > 0:
				s.setNotice(locales.StoreLibraryBulkQueuedFailed(bulkKindCount(res.Kind, res.Queued), res.Failed), true)
			default:
				s.setNotice(locales.StoreLibraryBulkQueued(bulkKindCount(res.Kind, res.Queued)), false)
			}
			s.Library.refresh(s)
		})
	}()
}

// CloseAppleBulkDownload dismisses the bulk-download dialog and ignores any
// in-flight preview response.
func (s *Store) CloseAppleBulkDownload() {
	b := &s.Library.Bulk
	b.gen++
	b.Open = false
	b.Loading = false
	b.Submitting = false
	b.Err = ""
	b.Preview = nil
	s.markDirty(DirtyLibrary)
}

func bulkKindCount(kind string, n int) string {
	switch kind {
	case "songs":
		return locales.CountSongs(n)
	case "playlists":
		return locales.CountPlaylists(n)
	default:
		return locales.CountAlbums(n)
	}
}

// AddApple adds an Apple library item amdl has no record of.
func (s *Store) AddApple(url, name string) {
	l := &s.Library
	if _, on := l.Added[url]; on {
		return
	}
	l.Added[url] = ""
	s.markDirty(DirtyLibrary)
	s.submit([]string{url}, nil, client.SubmitOptions{}, func(res domain.BatchSubmitResponse, err error) {
		delete(l.Added, url)
		s.markDirty(DirtyLibrary)
		switch {
		case err != nil && res.Rejected == 0:
			s.setNotice(err.Error(), true)
		case len(res.Results) == 0:
		case res.Results[0].Error != nil:
			s.setNotice(res.Results[0].Error.Message, true)
		default:
			l.Added[url] = res.Results[0].Status
			if l.AppleKind == "songs" {
				for _, it := range l.Apple.Items {
					if it.URL == url && it.Resource != nil {
						s.pruneAppleAdded(url, it.Resource)
						break
					}
				}
			}
			s.setNotice(submitNotice(res.Results[0], name), false)
		}
	})
}

// DownloadRecord queues record ref's run, resuming it.
func (s *Store) DownloadRecord(ref domain.ResourceRef, name string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	go func() {
		a, err := c.DownloadRecord(ctx, ref.Kind, ref.ID, "", false)
		s.postIf(ctx, func() {
			switch {
			case err != nil:
				s.setNotice(err.Error(), true)
			case a.Job != nil:
				s.upsert(*a.Job)
				s.setNotice(locales.StoreDownloadingItem(name), false)
			default:
				s.setNotice(runAnswerNotice(a), false)
			}
			s.recordsChanged()
		})
	}()
}

// RemoveRecord removes record ref from amdl; its files stay.
func (s *Store) RemoveRecord(ref domain.ResourceRef, name string) {
	ctx := s.ctx
	s.recordAction(ref, func(c *client.Client) error {
		err := c.DeleteRecord(ctx, ref.Kind, ref.ID)
		if err == nil {
			s.postIf(ctx, func() { s.forgetRecord(ref) })
		}
		return err
	}, locales.StoreRemovedItem(name))
}

// ResetFlagged downloads again every slot in the state flag names (failed,
// given_up or missing) across the library.
func (s *Store) ResetFlagged(flag string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	go func() {
		n, skipped, err := c.ResetLibrary(ctx, "audio", nil, []string{flag})
		s.postIf(ctx, func() {
			switch {
			case err != nil:
				s.setNotice(err.Error(), true)
			case skipped > 0:
				s.setNotice(locales.StoreRecordsResetSkipped(locales.CountRecords(n), locales.CountRecords(skipped)), false)
			default:
				s.setNotice(locales.StoreRecordsReset(locales.CountRecords(n)), false)
			}
			s.recordsChanged()
		})
	}()
}

// RetryAdd reads a failed add again; DropAdd forgets it.
func (s *Store) RetryAdd(id int64) {
	s.pendingAction(func(c *client.Client) error { return c.RetryPending(s.ctx, id) }, locales.StoreAddingAgain())
}

// DropAdd forgets a failed add.
func (s *Store) DropAdd(id int64) {
	s.pendingAction(func(c *client.Client) error { return c.DeletePending(s.ctx, id) }, "")
}

func (s *Store) pendingAction(act func(*client.Client) error, done string) {
	s.recordAction(domain.ResourceRef{}, act, done)
}
