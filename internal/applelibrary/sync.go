package applelibrary

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/limits"
	"amdl/internal/usertoken"
)

// Bounds of one pass. A list that reaches a page cap is a partial result for
// that list only: the rows read stay, nothing is removed for it, Run.Capped
// names it, and the pass goes on with the other lists.
const (
	incrementalDeadline = 2 * time.Minute
	fullDeadline        = 15 * time.Minute
	pageSize            = 100
	// headPages bounds the incremental newest-first read of songs or albums;
	// more new items than this hand the kind to a full read.
	headPages = 5
	// mismatchFullEvery is how often a total that disagrees with the cache
	// may trigger a full read of that kind from an incremental pass.
	mismatchFullEvery = time.Hour
	// staleTracksAfter is the age after which a full pass re-reads a
	// playlist's tracks even though its version did not change.
	staleTracksAfter = 7 * 24 * time.Hour
	// maxStaleRefresh bounds those safety-net re-reads per full pass.
	// playlistTrackWorkers and fullPageWorkers bound parallel page/playlist
	// workers so syncs finish quickly without flooding Apple's request gate.
	maxStaleRefresh      = 20
	playlistTrackWorkers = 4
	fullPageWorkers      = 4
	// playlistDeadlineReserve leaves time at the end of a pass so playlist
	// refreshes stop gracefully before hitting the pass deadline.
	playlistDeadlineReserve = 15 * time.Second
)

// maxTrackPages is the page cap of one playlist's track list; maxPages is the
// page cap of a full read per kind. Variables so tests can lower them.
var maxTrackPages = 50

var maxPages = map[applemusic.LibraryKind]int{
	applemusic.LibrarySongs: 300, applemusic.LibraryAlbums: 100,
	applemusic.LibraryArtists: 100, applemusic.LibraryPlaylists: 10,
	applemusic.LibraryMusicVideos: 50,
}

// passRun is the state of one pass while it runs.
type passRun struct {
	e          *Engine
	token      string
	storefront string
	mu         sync.Mutex
	run        *Run
	mode       string
}

// pass runs the claimed pass to the end, records it and frees the slot.
func (e *Engine) pass(ctx context.Context, credentials *usertoken.Pass) Run {
	defer e.passes.Done()
	ctx = limits.WithPriority(ctx, limits.BackgroundPriority)
	e.mu.Lock()
	cur := *e.running
	e.mu.Unlock()
	deadline := incrementalDeadline
	if cur.Mode == ModeFull {
		deadline = fullDeadline
	}
	ctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()

	run := &Run{ID: cur.ID, Mode: cur.Mode, Trigger: cur.Trigger, StartedAt: cur.StartedAt}
	ctx, release := credentials.Bind(ctx)
	defer release()
	p := &passRun{e: e, token: credentials.Initial(), run: run, mode: cur.Mode}
	err := p.sync(ctx)
	finished := e.now().UTC()
	run.FinishedAt = &finished
	run.OK = err == nil
	if err != nil {
		run.Error = err.Error()
	}
	e.mu.Lock()
	if !credentials.Current() {
		e.running = nil
		e.mu.Unlock()
		run.OK, run.Error = false, context.Canceled.Error()
		return *run
	}
	e.lastLogin = credentials.LoginContext().Done()
	if applemusic.IsUserTokenRejected(err) && credentials.Reject() {
		e.refused = sha256.Sum256([]byte(credentials.Value()))
		run.Error = UnavailableError{Reason: ReasonTokenRefused}.Error()
	} else {
		e.refused = [sha256.Size]byte{}
	}
	if run.OK && run.Mode == ModeFull {
		e.lastFullAt = &finished
	}
	copied := *run
	e.lastRun = &copied
	e.running = nil
	e.mu.Unlock()

	// Record a spent request's diagnostics, but never let a deleted or
	// replaced login recreate metadata after its rows have been removed.
	saveCtx, cancelSave := context.WithTimeout(credentials.LoginContext(), 10*time.Second)
	defer cancelSave()
	if raw, err := json.Marshal(copied); err == nil {
		if err := e.store.SetAppleLibraryMeta(saveCtx, e.account, metaLastRun, string(raw)); err != nil {
			e.logger.Warn("save apple library sync run", "error", err)
		}
	}
	if run.OK && run.Mode == ModeFull {
		if err := e.store.SetAppleLibraryMeta(saveCtx, e.account, metaLastFullAt, finished.Format(time.RFC3339Nano)); err != nil {
			e.logger.Warn("save apple library full sync time", "error", err)
		}
	}
	level := e.logger.Info
	if err != nil && !errors.Is(err, context.Canceled) {
		level = e.logger.Warn
	}
	level("apple library sync finished", "id", run.ID, "mode", run.Mode, "trigger", run.Trigger, "ok", run.OK,
		"requests", run.Requests, "added", run.Added, "removed", run.Removed, "changed", run.Changed, "error", run.Error)
	return copied
}

func (p *passRun) recordRequest() int {
	p.mu.Lock()
	p.run.Requests++
	reqs := p.run.Requests
	p.mu.Unlock()
	return reqs
}

func (p *passRun) progress(kind string, pages int) {
	p.mu.Lock()
	reqs := p.run.Requests
	p.mu.Unlock()
	p.e.mu.Lock()
	if p.e.running != nil {
		p.e.running.Kind = kind
		p.e.running.PagesRead += pages
		p.e.running.Requests = reqs
	}
	p.e.mu.Unlock()
}

func (p *passRun) setPhase(phase string) {
	p.e.mu.Lock()
	if p.e.running != nil {
		p.e.running.Phase = phase
	}
	p.e.mu.Unlock()
}

func (p *passRun) recordKindTotal(kind applemusic.LibraryKind, total int) {
	if total < 0 {
		return
	}
	p.e.mu.Lock()
	if p.e.running != nil {
		if p.e.running.Totals == nil {
			p.e.running.Totals = map[string]int{}
		}
		p.e.running.Totals[string(kind)] = total
	}
	p.e.mu.Unlock()
}

func (p *passRun) recordKindRead(kind applemusic.LibraryKind, count int) {
	if count <= 0 {
		return
	}
	p.e.mu.Lock()
	if p.e.running != nil {
		if p.e.running.ItemsRead == nil {
			p.e.running.ItemsRead = map[string]int{}
		}
		p.e.running.ItemsRead[string(kind)] += count
	}
	p.e.mu.Unlock()
}

func (p *passRun) setPlaylistsTotal(total int) {
	p.e.mu.Lock()
	if p.e.running != nil {
		p.e.running.Phase = "playlist_tracks"
		p.e.running.PlaylistsTotal = total
		p.e.running.PlaylistsDone = 0
	}
	p.e.mu.Unlock()
}

func (p *passRun) recordPlaylistDone() {
	p.e.mu.Lock()
	if p.e.running != nil {
		p.e.running.PlaylistsDone++
	}
	p.e.mu.Unlock()
}

func (p *passRun) sync(ctx context.Context) error {
	p.setPhase("connecting")
	sf, err := p.e.apple.AccountStorefront(ctx, p.token)
	p.recordRequest()
	if err != nil {
		return err
	}
	p.storefront = sf
	p.setPhase("lists")

	// Sync all four library kinds concurrently; each kind writes disjoint rows
	// (keyed by kind) and shares Apple's process-wide RequestGate at background
	// priority.
	syncCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error
	recordErr := func(err error) {
		errMu.Lock()
		if firstErr == nil {
			firstErr = err
			cancel(err)
		}
		errMu.Unlock()
	}
	for _, kind := range applemusic.LibraryKinds {
		wg.Go(func() {
			if err := p.syncKind(syncCtx, kind); err != nil {
				recordErr(fmt.Errorf("%s: %w", kind, err))
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if err := p.refreshTracks(ctx); err != nil {
		return err
	}
	p.mu.Lock()
	sort.Strings(p.run.Capped)
	p.mu.Unlock()
	return nil
}

func (p *passRun) syncKind(ctx context.Context, kind applemusic.LibraryKind) error {
	st := p.e.kindState(ctx, string(kind))
	switch {
	case p.mode == ModeFull || st.FullAt == nil:
		return p.fullKind(ctx, kind)
	case kind == applemusic.LibraryPlaylists:
		// The whole list is a page or two and shows creations, renames,
		// deletions and version changes at once.
		return p.fullKind(ctx, kind)
	case kind == applemusic.LibraryArtists:
		return p.artistsTotal(ctx, st)
	default:
		return p.headKind(ctx, kind, st)
	}
}

func (p *passRun) read(ctx context.Context, kind applemusic.LibraryKind, offset, limit int) (applemusic.LibraryPage, error) {
	page, err := p.e.apple.LibraryItems(ctx, p.token, kind, true, offset, limit)
	p.recordRequest()
	p.progress(string(kind), 1)
	return page, err
}

func (p *passRun) mapPageItems(kind applemusic.LibraryKind, page applemusic.LibraryPage, startTotal, offset int) []domain.AppleLibraryItem {
	items := make([]domain.AppleLibraryItem, 0, len(page.Items))
	for i, raw := range page.Items {
		it := p.item(kind, raw)
		switch kind {
		case applemusic.LibrarySongs, applemusic.LibraryAlbums, applemusic.LibraryMusicVideos:
			// Newest first: the first item of the first page gets the highest
			// number.
			it.AddOrder = int64(startTotal - offset - i)
		case applemusic.LibraryPlaylists:
			it.AddOrder = playlistOrder(it)
		}
		items = append(items, it)
	}
	return items
}

// fullKind reads every page of kind and removes the rows it did not see,
// when the read was complete and consistent. Page 0 learns meta.total so the
// remaining pages can be fetched concurrently while preserving the exact
// minTotal == maxTotal consistency guard before any unseen row is deleted.
func (p *passRun) fullKind(ctx context.Context, kind applemusic.LibraryKind) error {
	pageCap := maxPages[kind]
	if pageCap <= 0 {
		return nil
	}
	page0, err := p.read(ctx, kind, 0, pageSize)
	if err != nil {
		return err
	}
	startTotal := page0.Total
	p.recordKindTotal(kind, startTotal)
	minTotal, maxTotal, endTotal := startTotal, startTotal, startTotal
	if err := p.upsert(ctx, kind, p.mapPageItems(kind, page0, startTotal, 0), true); err != nil {
		return err
	}
	p.recordKindRead(kind, len(page0.Items))
	pagesRead := 1
	offset := len(page0.Items)
	complete := !page0.HasMore || len(page0.Items) == 0

	if !complete && pagesRead < pageCap && startTotal > len(page0.Items) && len(page0.Items) > 0 {
		step := len(page0.Items)
		var planned []int
		for off := step; off < startTotal && len(planned) < pageCap-pagesRead; off += step {
			planned = append(planned, off)
		}
		if len(planned) > 0 {
			workers := min(fullPageWorkers, len(planned))
			jobs := make(chan int, len(planned))
			for _, off := range planned {
				jobs <- off
			}
			close(jobs)

			fetchCtx, cancel := context.WithCancelCause(ctx)
			defer cancel(nil)
			var (
				wg         sync.WaitGroup
				stateMu    sync.Mutex
				firstErr   error
				tailOffset = -1
				tailLen    int
				tailMore   bool
			)
			for range workers {
				wg.Go(func() {
					for off := range jobs {
						if fetchCtx.Err() != nil {
							return
						}
						page, err := p.read(fetchCtx, kind, off, pageSize)
						if err != nil {
							if applemusic.IsNotFound(err) {
								// The library shrank mid-sync past off; mark
								// totals inconsistent so unseen rows are not
								// deleted without failing the entire pass.
								stateMu.Lock()
								minTotal = -1
								if off > tailOffset {
									tailOffset = off
									tailLen = 0
									tailMore = false
								}
								stateMu.Unlock()
								return
							}
							stateMu.Lock()
							if firstErr == nil {
								firstErr = err
								cancel(err)
							}
							stateMu.Unlock()
							return
						}
						if err := p.upsert(fetchCtx, kind, p.mapPageItems(kind, page, startTotal, off), true); err != nil {
							stateMu.Lock()
							if firstErr == nil {
								firstErr = err
								cancel(err)
							}
							stateMu.Unlock()
							return
						}
						p.recordKindRead(kind, len(page.Items))
						stateMu.Lock()
						if page.Total < minTotal {
							minTotal = page.Total
						}
						if page.Total > maxTotal {
							maxTotal = page.Total
						}
						if off > tailOffset {
							tailOffset = off
							tailLen = len(page.Items)
							tailMore = page.HasMore
							endTotal = page.Total
						}
						stateMu.Unlock()
					}
				})
			}
			wg.Wait()
			if firstErr != nil {
				return firstErr
			}
			pagesRead += len(planned)
			if tailOffset >= 0 {
				offset = tailOffset + tailLen
				if !tailMore || tailLen == 0 {
					complete = true
				}
			}
		}
	}

	// Sequential tail handles either endpoints that omit meta.total or a
	// library that grew slightly while reading.
	for !complete && pagesRead < pageCap {
		page, err := p.read(ctx, kind, offset, pageSize)
		if err != nil {
			return err
		}
		pagesRead++
		if page.Total < minTotal {
			minTotal = page.Total
		}
		if page.Total > maxTotal {
			maxTotal = page.Total
		}
		endTotal = page.Total
		if err := p.upsert(ctx, kind, p.mapPageItems(kind, page, startTotal, offset), true); err != nil {
			return err
		}
		p.recordKindRead(kind, len(page.Items))
		offset += len(page.Items)
		if !page.HasMore || len(page.Items) == 0 {
			complete = true
			break
		}
	}

	switch {
	case !complete:
		// Without every page there is no telling a removed row from one past
		// the cap, so nothing is removed.
		p.capped(string(kind), "the rest of the list is not cached", "kind", kind, "pages", pageCap, "apple_total", endTotal)
	case minTotal == maxTotal && minTotal == startTotal:
		p.uncapped(string(kind))
		removed, err := p.e.store.DeleteAppleLibraryUnseen(ctx, p.e.account, string(kind), p.run.ID)
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.run.Removed += int(removed)
		p.mu.Unlock()
	default:
		p.uncapped(string(kind))
		p.e.logger.Info("apple library changed during the read; removals wait for the next full sync",
			"kind", kind, "total_before", startTotal, "total_min", minTotal, "total_max", maxTotal, "total_after", endTotal)
	}
	now := p.e.now().UTC()
	return p.e.saveKindState(ctx, string(kind), kindState{Total: endTotal, FullAt: &now, Capped: !complete})
}

// capped records that a page cap cut list short in this pass and warns the
// first time it does, until the list is read whole again.
func (p *passRun) capped(list, consequence string, attrs ...any) {
	p.mu.Lock()
	p.run.Capped = append(p.run.Capped, list)
	p.mu.Unlock()
	p.e.mu.Lock()
	first := !p.e.capNoted[list]
	p.e.capNoted[list] = true
	p.e.mu.Unlock()
	if first {
		p.e.logger.Warn("apple library: page cap reached; "+consequence, attrs...)
	}
}

// uncapped forgets that list was capped, so a later cap warns again.
func (p *passRun) uncapped(list string) {
	p.e.mu.Lock()
	delete(p.e.capNoted, list)
	p.e.mu.Unlock()
}

// headKind reads songs or albums newest-first until an id already cached and
// stores what is new; a total that still disagrees with the cache afterwards
// means something was removed and hands the kind to a full read.
func (p *passRun) headKind(ctx context.Context, kind applemusic.LibraryKind, st kindState) error {
	var added []domain.AppleLibraryItem
	total, offset := 0, 0
	foundKnown := false
	for pages := 0; pages < headPages && !foundKnown; pages++ {
		limit := pageSize
		if pages == 0 {
			// Most passes find nothing new; a short first page keeps them cheap.
			limit = 25
		}
		page, err := p.read(ctx, kind, offset, limit)
		if err != nil {
			return err
		}
		total = page.Total
		p.recordKindTotal(kind, total)
		ids := make([]string, len(page.Items))
		for i, raw := range page.Items {
			ids[i] = raw.ID
		}
		known, err := p.e.store.AppleLibraryKnownIDs(ctx, p.e.account, string(kind), ids)
		if err != nil {
			return err
		}
		for _, raw := range page.Items {
			if known[raw.ID] {
				foundKnown = true
				break
			}
			added = append(added, p.item(kind, raw))
		}
		offset += len(page.Items)
		if !page.HasMore || len(page.Items) == 0 {
			foundKnown = true
		}
	}
	if !foundKnown {
		return p.fullKind(ctx, kind)
	}
	if len(added) > 0 {
		top, err := p.e.store.AppleLibraryMaxOrder(ctx, p.e.account, string(kind))
		if err != nil {
			return err
		}
		for i := range added {
			added[i].AddOrder = top + int64(len(added)-i)
		}
		if err := p.upsert(ctx, kind, added, true); err != nil {
			return err
		}
		p.recordKindRead(kind, len(added))
	}
	return p.reconcileTotal(ctx, kind, st, total)
}

// artistsTotal reads only the artist total: Apple gives artists no add order.
func (p *passRun) artistsTotal(ctx context.Context, st kindState) error {
	page, err := p.read(ctx, applemusic.LibraryArtists, 0, 1)
	if err != nil {
		return err
	}
	p.recordKindTotal(applemusic.LibraryArtists, page.Total)
	return p.reconcileTotal(ctx, applemusic.LibraryArtists, st, page.Total)
}

func (p *passRun) reconcileTotal(ctx context.Context, kind applemusic.LibraryKind, st kindState, total int) error {
	counts, err := p.e.store.AppleLibraryCounts(ctx, p.e.account)
	if err != nil {
		return err
	}
	if counts[string(kind)] == total {
		return nil
	}
	if st.Capped {
		// The cache is short of Apple's total by design; a full read would
		// only hit the cap again.
		return nil
	}
	if st.FullAt != nil && p.e.now().Sub(*st.FullAt) < mismatchFullEvery {
		return nil
	}
	p.e.logger.Info("apple library total differs from the cache; reading the kind in full",
		"kind", kind, "apple_total", total, "cached", counts[string(kind)])
	return p.fullKind(ctx, kind)
}

func (p *passRun) upsert(ctx context.Context, kind applemusic.LibraryKind, items []domain.AppleLibraryItem, setOrder bool) error {
	res, err := p.e.store.UpsertAppleLibraryItems(ctx, p.e.account, string(kind), items, p.run.ID, setOrder)
	p.mu.Lock()
	p.run.Added += res.Added
	p.run.Changed += res.Changed
	p.mu.Unlock()
	return err
}

// refreshTracks re-reads the track lists of playlists whose version changed
// since their tracks were read, and on a full pass also the stalest lists,
// using bounded concurrent workers and stopping gracefully if the pass
// deadline approaches.
func (p *passRun) refreshTracks(ctx context.Context) error {
	states, err := p.e.store.AppleLibraryPlaylistStates(ctx, p.e.account)
	if err != nil {
		return err
	}
	var changed, stale []db.AppleLibraryPlaylistState
	cutoff := p.e.now().Add(-staleTracksAfter).UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
	for _, st := range states {
		switch {
		case st.TracksReadAt == "" || st.Version != st.TracksVersion:
			changed = append(changed, st)
		case p.mode == ModeFull && st.TracksReadAt < cutoff:
			stale = append(stale, st)
		}
	}
	sort.Slice(stale, func(i, j int) bool { return stale[i].TracksReadAt < stale[j].TracksReadAt })
	todo := append(changed, stale[:min(len(stale), maxStaleRefresh)]...)
	if len(todo) == 0 {
		return nil
	}
	p.setPlaylistsTotal(len(todo))

	deadline, hasDeadline := ctx.Deadline()
	workers := min(playlistTrackWorkers, len(todo))
	queue := make(chan db.AppleLibraryPlaylistState, len(todo))
	for _, st := range todo {
		queue <- st
	}
	close(queue)

	trackCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		wg       sync.WaitGroup
		errMu    sync.Mutex
		firstErr error
		deferred int
	)
	for range workers {
		wg.Go(func() {
			for st := range queue {
				if trackCtx.Err() != nil {
					return
				}
				if hasDeadline && time.Until(deadline) < playlistDeadlineReserve {
					errMu.Lock()
					deferred++
					errMu.Unlock()
					continue
				}
				if err := p.playlistTracks(trackCtx, st); err != nil {
					if applemusic.IsNotFound(err) {
						// Deleted since the list was read; the next list read drops it.
						p.recordPlaylistDone()
						continue
					}
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel(err)
					}
					errMu.Unlock()
					return
				}
				p.recordPlaylistDone()
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if deferred > 0 {
		p.e.logger.Info("apple library: pass deadline approached; remaining playlists follow next pass",
			"deferred", deferred, "total", len(todo))
	}
	return nil
}

func (p *passRun) playlistTracks(ctx context.Context, st db.AppleLibraryPlaylistState) error {
	var tracks []domain.AppleLibraryTrack
	offset := 0
	list := "playlist_tracks:" + st.ID
	capped := false
	for pages := 0; ; pages++ {
		if pages == maxTrackPages {
			// Keep the first tracks; the list is read again when the playlist
			// changes, not at every pass.
			p.capped(list, "the first tracks are cached, the rest are not", "playlist", st.ID, "pages", maxTrackPages)
			capped = true
			break
		}
		page, err := p.e.apple.LibraryPlaylistTracks(ctx, p.token, st.ID, offset, pageSize)
		p.recordRequest()
		p.progress("playlist_tracks", 1)
		if err != nil {
			return err
		}
		for _, raw := range page.Items {
			tracks = append(tracks, domain.AppleLibraryTrack{
				Position: len(tracks), SongID: raw.ID, CatalogID: raw.CatalogID, URL: p.link(applemusic.LibrarySongs, raw),
				Name: raw.Name, ArtistName: raw.ArtistName, AlbumName: raw.AlbumName, DurationMS: raw.DurationMS,
				ArtworkURL: raw.ArtworkURL, Uploaded: raw.Uploaded,
			})
		}
		offset += len(page.Items)
		if !page.HasMore || len(page.Items) == 0 {
			break
		}
	}
	if !capped {
		p.uncapped(list)
	}
	return p.e.store.ReplaceAppleLibraryPlaylistTracks(ctx, p.e.account, st.ID, st.Version, tracks)
}

// item maps an Apple library entry to a cache row.
func (p *passRun) item(kind applemusic.LibraryKind, raw applemusic.LibraryItem) domain.AppleLibraryItem {
	it := domain.AppleLibraryItem{
		Kind: string(kind), ID: raw.ID, CatalogID: raw.CatalogID, URL: p.link(kind, raw), Name: raw.Name,
		ArtistName: raw.ArtistName, AlbumName: raw.AlbumName, ArtworkURL: raw.ArtworkURL, Genre: raw.Genre,
		ReleaseDate: raw.ReleaseDate, TrackCount: raw.TrackCount, DurationMS: raw.DurationMS,
		TrackNumber: raw.TrackNumber, DiscNumber: raw.DiscNumber, DateAdded: raw.DateAdded,
		Uploaded: raw.Uploaded,
	}
	if kind == applemusic.LibraryPlaylists {
		it.Description, it.LastModified, it.VersionHash = raw.Description, raw.LastModified, raw.VersionHash
		it.PlaylistKind = playlistKind(raw)
		it.ArtistName = ""
	}
	if kind == applemusic.LibrarySongs {
		it.DateAdded = ""
	}
	return it
}

// link is the music.apple.com link a download of the item takes: the catalog
// link when paired, a library-song link for user-uploaded iCloud songs (i.*),
// a library-album link for non-empty library-only albums (l.*), or a
// library-playlist link for library-only playlists (p.*). Items with no
// playable/downloadable counterpart (withdrawn tracks, empty library-only
// albums) return "".
func (p *passRun) link(kind applemusic.LibraryKind, raw applemusic.LibraryItem) string {
	if raw.CatalogID == "" {
		if p.storefront == "" {
			return ""
		}
		switch kind {
		case applemusic.LibrarySongs:
			if raw.Uploaded && applemusic.IsLibrarySongID(raw.ID) {
				return fmt.Sprintf("https://music.apple.com/%s/song/%s", p.storefront, url.PathEscape(raw.ID))
			}
		case applemusic.LibraryAlbums:
			if applemusic.IsLibraryAlbumID(raw.ID) && raw.TrackCount > 0 {
				return fmt.Sprintf("https://music.apple.com/%s/album/%s", p.storefront, url.PathEscape(raw.ID))
			}
		case applemusic.LibraryPlaylists:
			if applemusic.IsLibraryPlaylistID(raw.ID) {
				return fmt.Sprintf("https://music.apple.com/%s/playlist/%s", p.storefront, url.PathEscape(raw.ID))
			}
		}
		return ""
	}
	if raw.CatalogURL != "" {
		if u, err := url.Parse(raw.CatalogURL); err == nil && u.Host == "music.apple.com" {
			u.RawQuery, u.Fragment = "", ""
			return u.String()
		}
	}
	segment := map[applemusic.LibraryKind]string{
		applemusic.LibrarySongs: "song", applemusic.LibraryAlbums: "album",
		applemusic.LibraryPlaylists: "playlist", applemusic.LibraryArtists: "artist",
		applemusic.LibraryMusicVideos: "music-video",
	}[kind]
	return fmt.Sprintf("https://music.apple.com/%s/%s/%s", p.storefront, segment, url.PathEscape(raw.CatalogID))
}

// playlistKind classifies a library playlist: favorites (Favorite Songs, which
// cannot be deleted and has no catalog id), own, replay, shared (someone
// else's pl.u- playlist) or editorial.
func playlistKind(raw applemusic.LibraryItem) string {
	switch {
	case !raw.CanDelete && raw.CatalogID == "":
		return "favorites"
	case raw.CanEdit:
		return "own"
	case strings.HasPrefix(raw.CatalogID, "pl.rp-"):
		return "replay"
	case strings.HasPrefix(raw.CatalogID, "pl.u-"):
		return "shared"
	case strings.HasPrefix(raw.CatalogID, "pl."):
		return "editorial"
	}
	return "own"
}

// playlistOrder sorts playlists by when they were added. Apple reports
// 1970-01-01 as dateAdded of most own playlists, so lastModifiedDate stands in
// for a date before 1971.
func playlistOrder(it domain.AppleLibraryItem) int64 {
	for _, v := range []string{it.DateAdded, it.LastModified} {
		if t, err := time.Parse(time.RFC3339, v); err == nil && t.Year() > 1970 {
			return t.Unix()
		}
	}
	return 0
}
