package store

import (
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
	if r.Ref.Kind == domain.ResourcePlaylist || (r.WantedAll && r.ResolvedAt) {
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
		WithheldCount: r.WithheldCount, WantedAll: r.WantedAll, ActiveJobID: r.ActiveJobID, Paused: r.Paused}
}

// Library is the Library screen: the Apple Music account library the
// backend keeps a copy of.
type Library struct {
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
	syncPolling  bool
	gen          int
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

// OpenLibrary reads the Apple library list.
func (s *Store) OpenLibrary() {
	s.Library.open = true
	s.markDirty(DirtyLibrary)
	s.Library.refresh(s)
}

// CloseLibrary stops the Library screen from following the Apple library.
func (s *Store) CloseLibrary() {
	if s.Library.open {
		s.Library.open = false
		s.markDirty(DirtyLibrary)
	}
}

// SetAppleKind shows the Apple library's list of kind.
func (s *Store) SetAppleKind(kind string) {
	l := &s.Library
	if l.AppleKind == kind {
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

// showApple shows the shown account's list of the shown kind as it was
// last read, or nothing while it was never read.
func (l *Library) showApple() {
	l.AppleLoadingMore = false
	if page, ok := l.appleRead[l.AppleAccount+"\x00"+l.AppleKind]; ok {
		l.Apple, l.AppleStatus, l.AppleErr = page, SearchReady, ""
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
	next := appleAccountOf(st, prev)
	if next != "" && !present[next] {
		// The previously selected account was removed and no enabled account
		// replaced it: clear the stale selection and any displayed rows.
		next = ""
		if len(st.Accounts) > 0 {
			next = st.Accounts[0].AccountID
		}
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
func (l *Library) recordMoved(ref domain.ResourceRef) { l.Kept[ref.ID] = true }

// refresh reads the Apple list again, keeping what it shows until the
// answer.
func (l *Library) refresh(s *Store) {
	if !l.open || s.client == nil {
		return
	}
	l.gen++
	l.readApple(s, l.gen)
}

// readRecords reads a page of the records of kind.
func readRecords(ctx context.Context, c *client.Client, kind domain.ResourceKind, q client.RecordQuery) ([]Record, int, error) {
	if kind == domain.ResourcePlaylist {
		page, err := c.LibraryPlaylists(ctx, q)
		rows := make([]Record, len(page.Items))
		for i, p := range page.Items {
			rows[i] = playlistRecord(p)
		}
		return rows, page.Total, err
	}
	page, err := c.LibraryAlbums(ctx, q)
	rows := make([]Record, len(page.Items))
	for i, a := range page.Items {
		rows[i] = albumRecord(a)
	}
	return rows, page.Total, err
}

func albumRecord(a client.AlbumRecord) Record {
	return Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: a.ID}, Name: a.Name, By: a.ArtistName, ArtistID: a.ArtistID, ArtistURL: a.ArtistURL, Artwork: a.Artwork,
		Storefront: a.PinnedStorefront, ResolvedAt: a.ResolvedAt != nil, Catalog: a.CatalogState, Paused: a.Paused, ActiveJobID: a.ActiveJobID,
		Rollup: a.Rollup, WithheldCount: a.WithheldCount, WantedAll: a.WantedAll, ReleaseTrackCount: a.ReleaseTrackCount, ActivityAt: a.ActivityAt}
}

func playlistRecord(p client.PlaylistRecord) Record {
	return Record{Ref: domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: p.ID}, Name: p.Name, By: p.CuratorName, Artwork: p.Artwork,
		Storefront: p.PinnedStorefront, ResolvedAt: p.ResolvedAt != nil, Catalog: p.CatalogState, Paused: p.Paused, ActiveJobID: p.ActiveJobID,
		Rollup: p.Rollup, WantedAll: true, ActivityAt: p.ActivityAt}
}

// readApple reads the Apple tab's list, its sync status and the ids of
// every record, which mark the items amdl keeps. Status is posted as soon as
// it arrives so an active sync shows immediately, and multi-page lists stream
// progressively batch by batch instead of stalling until the final page.
func (l *Library) readApple(s *Store, gen int) {
	c, ctx, kind, account := s.client, s.ctx, l.AppleKind, l.AppleAccount
	l.appleReading = true
	l.AppleLoadingMore = false
	l.AppleReadSince = s.now()
	if l.AppleStatus != SearchReady {
		l.AppleStatus, l.AppleErr = SearchLoading, ""
	}
	s.markDirty(DirtyLibrary)
	go func() {
		st, stErr := c.AppleLibraryStatus(ctx)
		if stErr == nil {
			resolved := appleAccountOf(st, account)
			present := false
			for _, e := range st.Accounts {
				if e.AccountID == resolved {
					present = true
					break
				}
			}
			if resolved != "" && !present {
				resolved = ""
				if len(st.Accounts) > 0 {
					resolved = st.Accounts[0].AccountID
				}
			}
			account = resolved
			statusCopy := st
			s.postIf(ctx, func() {
				if l.gen != gen {
					return
				}
				l.reconcileAccountStatus(statusCopy)
				s.markDirty(DirtyLibrary)
			})
		}
		var (
			page   client.AppleLibraryPage
			err    error
			albums []Record
			plists []Record
			wg     sync.WaitGroup
		)
		wg.Add(3)
		go func() {
			defer wg.Done()
			page, err = readAppleList(ctx, c, kind, account, func(partial client.AppleLibraryPage) {
				s.postIf(ctx, func() {
					if l.gen != gen || l.AppleAccount != account {
						return
					}
					// Never shrink an already-populated list during a background refresh.
					if len(partial.Items) >= len(l.Apple.Items) {
						l.Apple = partial
						l.AppleErr = ""
						l.AppleLoadingMore = len(partial.Items) < partial.Total
						s.markDirty(DirtyLibrary)
					}
				})
			})
		}()
		go func() {
			defer wg.Done()
			albums = readAllRecords(ctx, c, domain.ResourceAlbum)
		}()
		go func() {
			defer wg.Done()
			plists = readAllRecords(ctx, c, domain.ResourcePlaylist)
		}()
		wg.Wait()

		kept := make(map[string]bool, len(albums)+len(plists))
		marks := make(map[domain.ResourceRef]*domain.ResourceMark, len(albums)+len(plists))
		for _, r := range albums {
			kept[r.Ref.ID] = true
			marks[r.Ref] = r.Mark()
		}
		for _, r := range plists {
			kept[r.Ref.ID] = true
			marks[r.Ref] = r.Mark()
		}
		s.postIf(ctx, func() {
			if l.gen != gen {
				return
			}
			l.appleReading = false
			l.AppleLoadingMore = false
			if stErr == nil {
				l.reconcileAccountStatus(st)
			} else if l.AppleAccount != account {
				l.AppleAccount = account
			}
			// A record the store learned of while the read was out may be
			// newer than the read's lists: the read never takes its keep away.
			for ref := range s.Records.marks {
				kept[ref.ID] = true
			}
			l.Kept, l.Marks = kept, marks
			if err != nil {
				l.Apple = client.AppleLibraryPage{}
				l.AppleStatus, l.AppleErr = SearchFailed, Reason(err)
				s.markDirty(DirtyLibrary)
				return
			}
			l.AppleStatus, l.AppleErr, l.Apple = SearchReady, "", page
			s.markDirty(DirtyLibrary)
			key := account + "\x00" + kind
			if l.appleRead == nil {
				l.appleRead = map[string]client.AppleLibraryPage{}
			}
			l.appleRead[key] = page
			if l.appleSyncedCount == nil {
				l.appleSyncedCount = map[string]int{}
			}
			l.appleSyncedCount[key] = max(page.Total, len(page.Items))
			if len(page.Items) == 0 && page.SyncedAt == nil {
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

// readAppleList reads all of the Apple library's list of kind, up to
// applePages of them, fetching remaining pages concurrently in batches of 4
// while preserving strict offset order and delivering partial progress via
// onPartial as page 0 and each batch complete.
func readAppleList(ctx context.Context, c *client.Client, kind, account string, onPartial func(client.AppleLibraryPage)) (client.AppleLibraryPage, error) {
	page, err := c.AppleLibrary(ctx, kind, client.AppleLibraryQuery{Limit: applePage, Account: account})
	if err != nil || len(page.Items) == 0 || len(page.Items) >= page.Total {
		return page, err
	}
	if onPartial != nil {
		partial := page
		partial.Items = slices.Clone(page.Items)
		onPartial(partial)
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
	if !l.open || s.client == nil || l.syncPolling {
		return
	}
	c, ctx := s.client, s.ctx
	l.syncPolling = true
	go func() {
		st, err := c.AppleLibraryStatus(ctx)
		s.postIf(ctx, func() {
			l.syncPolling = false
			if err != nil {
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

			if !l.open || l.appleReading {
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
