package store

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// queuePage is how many items one read of a queue stream asks for.
const queuePage = 100

// failedFlags are the record flags the Failed tab lists: a record with any
// of them.
var failedFlags = []string{FilterFailed, FilterGivenUp, FilterMissing}

// pausedStates are the incomplete record states listed in the Active tab's
// Paused section (a completed record with a stale paused bit stays in Done).
var pausedStates = []string{FilterNone, FilterPartial}

// The streams the queue merges below Up next: amdl's album, playlist and
// music-video records, and the runs of no record (stations, the 1.x history).
const (
	streamAlbums = iota
	streamPlaylists
	streamMusicVideos
	streamStations
	streamCount
)

func recordStreamIndex(kind domain.ResourceKind) int {
	switch kind {
	case domain.ResourcePlaylist:
		return streamPlaylists
	case domain.ResourceMusicVideo:
		return streamMusicVideos
	default:
		return streamAlbums
	}
}

// QueueRow is one row of the queue below Up next: a record, or a run of no
// record.
type QueueRow struct {
	Record *Record
	Run    *Job
}

// Key tells rows apart across reads.
func (r QueueRow) Key() string {
	if r.Record != nil {
		return string(r.Record.Ref.Kind) + ":" + r.Record.Ref.ID
	}
	return "run:" + r.Run.ID
}

// streamKey uniquely identifies a row within its dedicated queueStream without
// allocating a composite string: each record stream holds a single ResourceKind
// (keyed by Ref.ID) and streamStations holds runs (keyed by Run.ID).
func (r QueueRow) streamKey() string {
	if r.Record != nil {
		return r.Record.Ref.ID
	}
	return r.Run.ID
}

// at is the row's place in the order: a record's last activity, a run's
// last update, as the backend orders them.
func (r QueueRow) at() time.Time {
	if r.Record != nil {
		return r.Record.ActivityAt
	}
	return r.Run.UpdatedAt
}

// queueStream is one list a tab reads a page at a time, newest activity
// first.
type queueStream struct {
	items []QueueRow
	index map[string]int
	total int
	// want is how many items a fresh read keeps: the pages read so far.
	want int
}

// ended reports whether the stream holds all its items.
func (st *queueStream) ended() bool { return len(st.items) >= st.total }

// last is the activity of the stream's oldest item read.
func (st *queueStream) last() time.Time {
	if len(st.items) == 0 {
		return time.Time{}
	}
	return st.items[len(st.items)-1].at()
}

func (st *queueStream) sort() {
	sort.SliceStable(st.items, func(a, b int) bool { return st.items[a].at().After(st.items[b].at()) })
}

func (st *queueStream) rebuildIndex() {
	if len(st.items) == 0 {
		clear(st.index)
		return
	}
	if st.index == nil {
		st.index = make(map[string]int, len(st.items))
	} else {
		clear(st.index)
	}
	for i, r := range st.items {
		st.index[r.streamKey()] = i
	}
}

func (st *queueStream) removeAt(at int) {
	key := st.items[at].streamKey()
	copy(st.items[at:], st.items[at+1:])
	st.items[len(st.items)-1] = QueueRow{}
	st.items = st.items[:len(st.items)-1]
	delete(st.index, key)
	for k := at; k < len(st.items); k++ {
		st.index[st.items[k].streamKey()] = k
	}
}

func (st *queueStream) insertAt(dst int, row QueueRow) {
	st.items = append(st.items, QueueRow{})
	copy(st.items[dst+1:], st.items[dst:])
	st.items[dst] = row
	if st.index == nil {
		st.index = make(map[string]int, len(st.items))
	}
	for k := dst; k < len(st.items); k++ {
		st.index[st.items[k].streamKey()] = k
	}
}

// insertSorted inserts row into the descending-sorted stream using binary
// search and in-place shifting. When beforeEqual is true, row is placed before
// existing equal-timestamp rows (matching prepend + sort.SliceStable); when
// false, row is placed after existing equal-timestamp rows (matching append +
// sort.SliceStable).
func (st *queueStream) insertSorted(row QueueRow, beforeEqual bool) {
	at := row.at()
	var dst int
	if beforeEqual {
		dst = sort.Search(len(st.items), func(k int) bool { return !st.items[k].at().After(at) })
	} else {
		dst = sort.Search(len(st.items), func(k int) bool { return st.items[k].at().Before(at) })
	}
	st.insertAt(dst, row)
}

// repositionAt moves st.items[at] to its exact sort.SliceStable position after
// its timestamp changed, shifting only the affected range and updating
// st.index. Returns true if the element's index changed.
func (st *queueStream) repositionAt(at int) bool {
	row := st.items[at]
	rowAt := row.at()
	switch {
	case at > 0 && rowAt.After(st.items[at-1].at()):
		// Moving earlier (toward index 0): stay after existing items with equal timestamp.
		dst := sort.Search(at, func(k int) bool { return st.items[k].at().Before(rowAt) })
		if dst == at {
			return false
		}
		copy(st.items[dst+1:at+1], st.items[dst:at])
		st.items[dst] = row
		for k := dst; k <= at; k++ {
			st.index[st.items[k].streamKey()] = k
		}
		return true
	case at+1 < len(st.items) && st.items[at+1].at().After(rowAt):
		// Moving later (toward end): stay before existing items with equal timestamp.
		off := sort.Search(len(st.items)-at-1, func(k int) bool { return !st.items[at+1+k].at().After(rowAt) })
		dst := at + off
		if dst == at {
			return false
		}
		copy(st.items[at:dst], st.items[at+1:dst+1])
		st.items[dst] = row
		for k := at; k <= dst; k++ {
			st.index[st.items[k].streamKey()] = k
		}
		return true
	default:
		return false
	}
}

// tabList is what one tab lists below Up next, as last read.
type tabList struct {
	streams [streamCount]queueStream
	// read is set once a read landed; stale once the records changed in a
	// way the list may not show, so the tab reads again when shown.
	read, stale bool
	Status      SearchStatus
	Err         string
	// More is the next page being read, or the last that failed.
	More       PageState
	moreGen    uint64
	moreStream int
	// views count the fresh reads of each stream that landed, so a next
	// page read before one is dropped.
	views [streamCount]int
	// busy is set while a read is out, again when another was asked for
	// meanwhile.
	busy, again bool
	readGen     uint64
	minReadGen  uint64
}

func (l *tabList) cancelMoreLoading() bool {
	if l.More != PageLoading {
		return false
	}
	l.More = PageIdle
	l.moreGen++
	return true
}

// QueueList is what the queue lists below Up next, per tab: amdl's records
// and the runs of no record, newest activity first, read a page at a time
// and kept across reads; the counts of its tabs; the library summary the
// disk check bar reads; and the adds the backend could not read.
type QueueList struct {
	tabs [TabFailed + 1]tabList
	// Summary is nil until read.
	Summary *client.LibrarySummary
	// Adds are the adds the backend could not read ("Couldn't add").
	Adds []domain.PendingAdd
	// paused, done, failed, history, stationTerm and pendingWaiting track the
	// counts used by the queue tabs and the Clear menu; counted once read.
	paused         int
	done, failed   int
	history        int
	stationTerm    int
	pendingWaiting int
	counted        bool
	countBusy      bool
	countAgain     bool
	countGen       uint64
	minCountGen    uint64
	// countsIn is set once the first read of the counts landed or failed.
	countsIn bool
	// ClearQueueGen increments whenever ClearQueue removes queued/running runs
	// so the queue view can clamp/reset its scroll offset cleanly.
	ClearQueueGen uint64
	open          bool
	byRef         map[domain.ResourceRef]*Record
	byRefValid    bool
}

func (q *QueueList) reset() { *q = QueueList{} }

// Open reports whether OpenQueue / SeedQueue has activated queue tracking.
func (q *QueueList) Open() bool { return q.open }

// List is how tab t's list stands.
func (q *QueueList) List(t Tab) *tabList { return &q.tabs[t] }

// OpenQueue follows the queue's lists: it reads the counts and the shown
// tab, and the other tabs once, so a tab shows at once when chosen.
func (s *Store) OpenQueue(shown Tab) {
	q := &s.Queue
	if q.open || s.client == nil {
		return
	}
	q.open = true
	q.count(s)
	for t := TabAll; t <= TabFailed; t++ {
		if !q.tabs[t].read || q.tabs[t].stale || t == shown {
			q.readTab(s, t)
		}
	}
}

// ShowQueueTab reads tab t again when it may be behind, keeping what it
// shows until the answer.
func (s *Store) ShowQueueTab(t Tab) {
	q := &s.Queue
	if q.open && (!q.tabs[t].read || q.tabs[t].stale) {
		q.readTab(s, t)
	}
}

// PausedCount returns the number of paused incomplete records shown in the
// Active tab's Paused section, excluding any record that currently has a live
// run in Up next.
func (s *Store) PausedCount() int {
	if s.Queue.counted {
		livePaused := 0
		for _, j := range s.Jobs {
			if j.ResourceID != "" && !j.Status.IsTerminal() {
				ref := domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
				if r := s.Queue.Find(ref); r != nil && pausedOf(*r) {
					livePaused++
				}
			}
		}
		return max(0, s.Queue.paused-livePaused)
	}
	rows, _ := s.QueueRows(TabActive)
	return len(rows)
}

// QueueCount is the count of the queue's tab t: the queued, running, and
// paused incomplete items on Active, or the rows of Done or Failed with the
// failed adds.
func (s *Store) QueueCount(t Tab) int {
	switch t {
	case TabActive:
		return s.Count(TabActive) + s.PausedCount()
	case TabDone:
		return s.Queue.done
	case TabFailed:
		return s.Queue.failed
	}
	return 0
}

// ClearCounts summarizes how many items each Clear menu action currently covers.
type ClearCounts struct {
	Queued, Running, Pending int
	Done, Failed, History    int
}

// activeRecordRuns returns how many active (queued or running) runs belong to
// library records rather than record-less station runs, which are not included
// in LibrarySummary or stationTerm.
func (s *Store) activeRecordRuns(active int) int {
	stations := 0
	for _, j := range s.Jobs {
		if j.ResourceID == "" && (j.Status == domain.JobQueued || j.Status == domain.JobRunning) {
			stations++
		}
	}
	return max(0, active-stations)
}

// QueueClearCounts returns the counts driving the Queue screen's Clear menu.
func (s *Store) QueueClearCounts() ClearCounts {
	queued := s.Counts.Queued
	running := s.Counts.Running
	if s.Counts.Total == 0 {
		for _, j := range s.Jobs {
			switch j.Status {
			case domain.JobQueued:
				queued++
			case domain.JobRunning:
				running++
			}
		}
	}
	history := s.Queue.history
	if s.Queue.Summary != nil {
		// Recompute against live active record runs and paused incomplete
		// records (which backend ClearDownloads(all) preserves) so the Clear
		// menu label stays exact without waiting for the next count read.
		activeRecords := s.activeRecordRuns(queued + running)
		history = max(0, s.Queue.Summary.Albums.Total+s.Queue.Summary.Playlists.Total+s.Queue.Summary.MusicVideos.Total+s.Queue.stationTerm+len(s.Queue.Adds)-activeRecords-s.PausedCount())
	}
	return ClearCounts{
		Queued:  queued,
		Running: running,
		Pending: s.Queue.pendingWaiting,
		Done:    s.Queue.done,
		Failed:  s.Queue.failed,
		History: max(history, max(s.Queue.done, s.Queue.failed)),
	}
}

// ClearQueue asks the backend to clear queued downloads (and running ones when
// includeRunning is true), then refreshes queue counts and lists.
func (s *Store) ClearQueue(includeRunning bool) {
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return
	}
	go func() {
		res, err := c.ClearQueue(ctx, client.ClearQueueRequest{IncludeRunning: includeRunning})
		s.postEpoch(ctx, epoch, func() {
			if err != nil {
				s.setNotice(err.Error(), true)
				return
			}
			total := res.CancelledRuns + res.RemovedPending
			if total == 0 {
				total = res.RemovedRecords + res.PausedRecords
			}
			if total == 0 {
				s.setNotice(locales.StoreNothingToClear(), false)
			} else {
				s.Queue.ClearQueueGen++
				s.markDirty(DirtyQueue)
				s.setNotice(locales.StoreClearedQueue(total), false)
			}
			s.recordsChanged()
		})
	}()
}

// ClearHistory asks the backend to remove non-active download history matching
// scope ("completed", "failed" or "all"), then refreshes queue counts and lists.
func (s *Store) ClearHistory(scope string) {
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return
	}
	go func() {
		res, err := c.ClearDownloads(ctx, scope)
		s.postEpoch(ctx, epoch, func() {
			if err != nil {
				s.setNotice(err.Error(), true)
				return
			}
			removed := res.RemovedRecords + res.RemovedRuns + res.RemovedPending
			switch {
			case removed == 0:
				s.setNotice(locales.StoreNothingToClear(), false)
			case res.SkippedActive > 0:
				s.setNotice(locales.StoreClearedRecordsSkipped(removed, res.SkippedActive), false)
			default:
				s.setNotice(locales.StoreClearedRecords(removed), false)
			}
			if removed > 0 && res.SkippedActive == 0 {
				s.applyClearedHistory(scope)
			}
			s.recordsChanged()
		})
	}()
}

// applyClearedHistory reconciles local jobs, queue rows, record marks and tab
// counts synchronously in the same UI frame as ClearHistory's response toast so
// the screen never displays stale hero/wall/rows while waiting for SSE or
// follow-up HTTP refreshes, and never flashes intermediate states. Only called
// when SkippedActive == 0 so hook-protected or finalizing terminal downloads
// retained by the server are left to authoritative SSE tombstones.
func (s *Store) applyClearedHistory(scope string) {
	q := &s.Queue
	recordMatchesScope := func(r *Record) bool {
		if r == nil || s.LiveRun(r) != nil {
			return false
		}
		switch scope {
		case "completed":
			return r.State == domain.RecordComplete
		case "failed":
			return failedOf(*r)
		case "all":
			return !pausedOf(*r)
		default:
			return false
		}
	}
	runMatchesScope := func(j *Job) bool {
		if j == nil || !j.Status.IsTerminal() {
			return false
		}
		if j.ResourceID != "" {
			ref := domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
			if r := q.Find(ref); r != nil {
				return recordMatchesScope(r)
			}
			if m, ok := s.Records.marks[ref]; ok && m.ActiveJobID != "" {
				if live := s.byID[m.ActiveJobID]; live != nil && !live.Status.IsTerminal() {
					return false
				}
			}
		}
		switch scope {
		case "completed":
			return j.Status == domain.JobCompleted
		case "failed":
			return j.Status == domain.JobFailed
		case "all":
			return true
		default:
			return false
		}
	}

	// Collect cleared record refs first before pruning tabs/jobs.
	clearedRefs := map[domain.ResourceRef]bool{}
	for t := TabAll; t <= TabFailed; t++ {
		for i := range q.tabs[t].streams[:streamStations] {
			for _, row := range q.tabs[t].streams[i].items {
				if recordMatchesScope(row.Record) {
					clearedRefs[row.Record.Ref] = true
				}
			}
		}
	}

	// Prune matching terminal jobs from the live feed snapshot.
	keptJobs := s.Jobs[:0]
	for _, j := range s.Jobs {
		drop := runMatchesScope(j)
		if !drop && j.ResourceID != "" {
			ref := domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
			if clearedRefs[ref] && j.Status.IsTerminal() {
				drop = true
			}
		}
		if !drop {
			keptJobs = append(keptJobs, j)
			continue
		}
		delete(s.byID, j.ID)
		s.batch.forget(j.ID)
		s.Search.gone[j.ID] = true
		delete(s.Selection, j.ID)
		delete(s.notified, j.ID)
		if cancel := s.followers[j.ID]; cancel != nil {
			cancel()
			delete(s.followers, j.ID)
			delete(s.histories, j.ID)
		}
		if s.DetailID == j.ID {
			s.DetailID = ""
		}
		switch j.Status {
		case domain.JobCompleted:
			s.Counts.Completed = max(0, s.Counts.Completed-1)
		case domain.JobFailed:
			s.Counts.Failed = max(0, s.Counts.Failed-1)
		case domain.JobCancelled:
			s.Counts.Cancelled = max(0, s.Counts.Cancelled-1)
		}
		s.Counts.Total = max(0, s.Counts.Total-1)
	}
	s.Jobs = keptJobs

	// Prune matching rows from every loaded queue tab.
	for t := TabAll; t <= TabFailed; t++ {
		for i := range q.tabs[t].streams {
			st := &q.tabs[t].streams[i]
			kept := st.items[:0]
			dropped := 0
			for _, row := range st.items {
				drop := false
				if row.Record != nil {
					drop = clearedRefs[row.Record.Ref] || recordMatchesScope(row.Record)
				} else if row.Run != nil {
					drop = runMatchesScope(row.Run)
				}
				if drop {
					dropped++
					continue
				}
				kept = append(kept, row)
			}
			clear(st.items[len(kept):])
			st.items = kept
			if dropped > 0 {
				st.rebuildIndex()
			}
			if (scope == "all" && t != TabActive) || (scope == "completed" && t == TabDone) || (scope == "failed" && t == TabFailed) {
				st.total = len(st.items)
			} else {
				st.total = max(len(st.items), st.total-dropped)
			}
		}
	}

	// Forget removed record marks and library entries.
	for ref := range clearedRefs {
		delete(s.Records.marks, ref)
		s.Records.gone[ref] = true
		delete(s.Library.Kept, ref.ID)
		delete(s.Library.Marks, ref)
		s.Library.recordForgotten(ref)
		s.markRecordDirty(ref)
		if ref.Kind == domain.ResourceAlbum || ref.Kind == domain.ResourcePlaylist {
			s.albumMoved(ref)
		}
		s.songsMoved(ref)
	}

	if scope == "failed" || scope == "all" {
		q.Adds = q.Adds[:0]
	}
	// Clear cached summary so QueueClearCounts immediately reflects the pruned
	// counts instead of keeping stale pre-clear totals until LibrarySummary lands.
	q.Summary = nil
	switch scope {
	case "all":
		q.done, q.failed, q.history, q.stationTerm = 0, 0, 0, 0
		s.batch.clearDone()
	case "completed":
		q.history = max(0, q.history-q.done)
		q.done = 0
		s.batch.clearDone()
	case "failed":
		q.history = max(0, q.history-q.failed)
		q.failed = 0
		paused := 0
		for i := range q.tabs[TabActive].streams[:streamStations] {
			paused += q.tabs[TabActive].streams[i].total
		}
		q.paused = paused
	}
	s.batch.resetIfIdle(s.Count(TabActive))
	s.dirty.AllJobs = true
	s.markDirty(DirtyJobs | DirtyJobStatus | DirtyQueue | DirtyRecords | DirtySummary | DirtyLibrary)
	s.bumpJobs()
	s.bumpQueue()
}

// SetCounts sets the counts of Done and Failed as a read would; tests use
// it.
func (q *QueueList) SetCounts(done, failed int) {
	q.done, q.failed, q.history, q.counted = done, failed, done+failed, true
}

// Counting reports whether a read of the counts is out.
func (q *QueueList) Counting() bool { return q.countBusy }

// Ready reports whether the queue has what its first frame shows: the
// counts and every tab's list, read or failed, for the tab shown is not
// known and the reads land in any order. A queue that follows no backend is
// ready.
func (q *QueueList) Ready() bool {
	if !q.open {
		return true
	}
	for t := TabAll; t <= TabFailed; t++ {
		if s := q.tabs[t].Status; s == SearchIdle || s == SearchLoading {
			return false
		}
	}
	return q.countsIn
}

// noteLoaded sets Loaded once the snapshot and the queue's first reads are
// in; it stays set.
func (s *Store) noteLoaded() {
	was := s.Loaded
	s.Loaded = s.Loaded || (s.snapshotIn && s.Queue.Ready())
	if !was && s.Loaded {
		s.markDirty(DirtyJobs | DirtyJobStatus | DirtyQueue | DirtySummary)
	}
}

// QueueRows are the rows tab t lists after Up next, newest activity first:
// as far as every stream not read to its end goes, so a row read later
// never lands above one shown. more reports whether a next page waits.
// On All, a record whose run is queued or running is in Up next instead,
// and so is a station's run under way.
func (s *Store) QueueRows(t Tab) (rows []QueueRow, more bool) {
	if ce := &s.queueRowsCache[t]; ce.valid && ce.jobsVer == s.jobsVer && ce.queueVer == s.tabQueueVer[t] {
		return ce.rows, ce.more
	}
	l := &s.Queue.tabs[t]
	var edge time.Time
	for i := range l.streams {
		st := &l.streams[i]
		if !st.ended() {
			more = true
			if at := st.last(); at.After(edge) {
				edge = at
			}
		}
	}

	var end [streamCount]int
	totalCap := 0
	for i := range l.streams {
		items := l.streams[i].items
		if edge.IsZero() {
			end[i] = len(items)
		} else {
			end[i] = sort.Search(len(items), func(k int) bool { return items[k].at().Before(edge) })
		}
		totalCap += end[i]
	}

	// If a live station run in s.byID has a newer/different UpdatedAt than the
	// stream snapshot that breaks descending order within streamStations, sort
	// only the eligible station rows so the four-way merge stays exact.
	var stationRows []QueueRow
	useStationBuf := false
	if n := end[streamStations]; n > 0 && len(s.byID) > 0 {
		items := l.streams[streamStations].items[:n]
		var prevAt time.Time
		hasPrev := false
		for _, r := range items {
			if live := s.byID[r.Run.ID]; live != nil {
				r.Run = live
			}
			if t == TabAll && !r.Run.Status.IsTerminal() {
				continue
			}
			at := r.at()
			if hasPrev && at.After(prevAt) {
				useStationBuf = true
				break
			}
			prevAt, hasPrev = at, true
		}
		if useStationBuf {
			stationRows = make([]QueueRow, 0, n)
			for _, r := range items {
				if live := s.byID[r.Run.ID]; live != nil {
					r.Run = live
				}
				if t == TabAll && !r.Run.Status.IsTerminal() {
					continue
				}
				stationRows = append(stationRows, r)
			}
			sort.SliceStable(stationRows, func(a, b int) bool { return stationRows[a].at().After(stationRows[b].at()) })
		}
	}

	if totalCap > 0 {
		rows = make([]QueueRow, 0, totalCap)
		var pos [streamCount]int
		var head [streamCount]QueueRow
		var has [streamCount]bool
		advance := func(i int) {
			if i == streamStations && useStationBuf {
				if pos[i] < len(stationRows) {
					head[i] = stationRows[pos[i]]
					pos[i]++
					has[i] = true
				} else {
					has[i] = false
				}
				return
			}
			items := l.streams[i].items
			limit := end[i]
			for pos[i] < limit {
				r := items[pos[i]]
				pos[i]++
				if r.Run != nil {
					if t == TabActive {
						continue
					}
					if live := s.byID[r.Run.ID]; live != nil {
						r.Run = live
					}
					if t == TabAll && !r.Run.Status.IsTerminal() {
						continue
					}
				} else if t == TabActive && (!pausedOf(*r.Record) || s.LiveRun(r.Record) != nil) {
					continue
				} else if t == TabAll && s.LiveRun(r.Record) != nil {
					continue
				}
				head[i] = r
				has[i] = true
				return
			}
			has[i] = false
		}
		for i := range streamCount {
			advance(i)
		}
		for {
			best := -1
			var bestAt time.Time
			for i := range streamCount {
				if !has[i] {
					continue
				}
				at := head[i].at()
				if best < 0 || at.After(bestAt) {
					best = i
					bestAt = at
				}
			}
			if best < 0 {
				break
			}
			rows = append(rows, head[best])
			advance(best)
		}
	}

	s.queueRowsCache[t] = queueRowsCacheEntry{jobsVer: s.jobsVer, queueVer: s.tabQueueVer[t], rows: rows, more: more, valid: true}
	return rows, more
}

// Find is record ref as a tab's list last read it, or nil.
func (q *QueueList) Find(ref domain.ResourceRef) *Record {
	if !q.byRefValid {
		if q.byRef == nil {
			q.byRef = map[domain.ResourceRef]*Record{}
		} else {
			clear(q.byRef)
		}
		for t := range q.tabs {
			for i := range q.tabs[t].streams[:streamStations] {
				for _, r := range q.tabs[t].streams[i].items {
					if r.Record == nil {
						continue
					}
					if _, exists := q.byRef[r.Record.Ref]; !exists {
						q.byRef[r.Record.Ref] = r.Record
					}
				}
			}
		}
		q.byRefValid = true
	}
	return q.byRef[ref]
}

// FindRun is run id as a tab's station stream last read it, or nil. This
// resolves older paginated station downloads that are no longer in the 200-job
// live feed snapshot.
func (q *QueueList) FindRun(id string) *Job {
	for t := range q.tabs {
		st := &q.tabs[t].streams[streamStations]
		if at, ok := st.index[id]; ok {
			return st.items[at].Run
		}
	}
	return nil
}

// LiveRun is the queued or running run of record r the store holds, or
// nil: by the record's newest mark, which a download or reset sets before
// the feed sends the record, with a fallback scan of live jobs by ResourceRef
// so stale marks during SSE drops never duplicate a row in Up next and Earlier.
func (s *Store) LiveRun(r *Record) *Job {
	if r == nil {
		return nil
	}
	if m, ok := s.Records.marks[r.Ref]; ok && m.ActiveJobID != "" {
		if j := s.byID[m.ActiveJobID]; j != nil && !j.Status.IsTerminal() {
			return j
		}
	}
	if r.ActiveJobID != "" {
		if j := s.byID[r.ActiveJobID]; j != nil && !j.Status.IsTerminal() {
			return j
		}
	}
	if r.Ref.Kind != "" && r.Ref.ID != "" {
		for _, j := range s.Jobs {
			if !j.Status.IsTerminal() && j.ResourceKind == r.Ref.Kind && j.ResourceID == r.Ref.ID {
				return j
			}
		}
	}
	return nil
}

// LastRun is the newest run of record ref the store holds, or nil.
func (s *Store) LastRun(ref domain.ResourceRef) *Job {
	for _, j := range s.Jobs {
		if j.ResourceKind == ref.Kind && j.ResourceID == ref.ID {
			return j
		}
	}
	return nil
}

func recordJobID(ref domain.ResourceRef) string {
	return "record:" + string(ref.Kind) + ":" + ref.ID
}

func videoRecordJobID(id string) string {
	return recordJobID(domain.ResourceRef{Kind: domain.ResourceMusicVideo, ID: id})
}

func videoPreviewJobID(id string) string {
	return "preview:music-video:" + id
}

// BeginVideoPreviewDownload marks an open catalog MV preview as actively
// awaiting promotion after an explicit Download click by the user.
func (s *Store) BeginVideoPreviewDownload(id string) {
	if id == "" {
		return
	}
	if j := s.byID[videoPreviewJobID(id)]; j != nil && j.PreviewOnly {
		j.PreviewPromoting = true
	}
}

func (s *Store) clearVideoPreviewPromoting(id string) {
	if id == "" {
		return
	}
	if j := s.byID[videoPreviewJobID(id)]; j != nil && j.PreviewOnly {
		j.PreviewPromoting = false
	}
}

// OpenVideoPreview stores a synthetic catalog preview *Job in s.byID (outside
// s.Jobs) so clicking an un-downloaded music video card opens the full-bleed
// preview detail screen with online playback and an explicit Download button
// without starting a download silently.
func (s *Store) OpenVideoPreview(h client.SearchHit) *Job {
	return s.OpenVideoPreviewFor(h, "")
}

// OpenVideoPreviewFor is OpenVideoPreview scoped to an optional Apple Library
// account (for example when opening a Library MV card while two accounts share
// the same storefront).
func (s *Store) OpenVideoPreviewFor(h client.SearchHit, account string) *Job {
	if h.ID == "" {
		return nil
	}
	account = strings.TrimSpace(account)
	synID := videoPreviewJobID(h.ID)
	sf := cmp.Or(LinkStorefront(h.URL), s.PlaybackStorefront(h.URL, account), s.SearchRegion())
	link := h.URL
	if link == "" {
		link = "https://music.apple.com/" + cmp.Or(sf, "us") + "/music-video/" + h.ID
	}
	var artistURL string
	if h.ArtistID != "" {
		artistURL = "https://music.apple.com/" + cmp.Or(sf, "us") + "/artist/" + h.ArtistID
	}
	j := &Job{
		Job: domain.Job{
			ID:                synID,
			Input:             link,
			Type:              "music-video",
			Storefront:        sf,
			Title:             h.Name,
			ArtistName:        h.ArtistName,
			ArtistURL:         artistURL,
			ReleaseDate:       h.ReleaseDate,
			Genre:             h.Genre,
			ArtworkURL:        h.ArtworkURL,
			ArtworkBgColor:    h.ArtworkBgColor,
			ArtworkTextColor1: h.ArtworkTextColor1,
			ArtworkTextColor2: h.ArtworkTextColor2,
			ArtworkTextColor3: h.ArtworkTextColor3,
			ArtworkTextColor4: h.ArtworkTextColor4,
			ResourceKind:      domain.ResourceMusicVideo,
			ResourceID:        h.ID,
		},
		Items: []domain.JobItem{{
			ID:         "item:" + synID,
			JobID:      synID,
			AdamID:     h.ID,
			Kind:       "music-video",
			Index:      1,
			Title:      h.Name,
			Artist:     h.ArtistName,
			Album:      h.AlbumName,
			DurationMS: h.DurationMS,
			ArtworkURL: h.ArtworkURL,
			Slot:       domain.SlotMain,
			OwnerKind:  domain.ResourceMusicVideo,
			OwnerID:    h.ID,
		}},
		RecordOnly:     true,
		PreviewOnly:    true,
		PreviewAccount: account,
		PreviewDBEpoch: s.dbEpoch,
	}
	// The submit may still be in flight when returning to this preview.
	// Only the live store knows if it failed while the page was closed.
	if prev := s.byID[synID]; prev != nil && prev.PreviewPromoting &&
		prev.PreviewDBEpoch == s.dbEpoch && prev.PreviewAccount == account && prev.Storefront == sf {
		j.PreviewPromoting = true
	}
	s.byID[synID] = j
	s.markDirty(DirtyJobs | DirtyJobStatus)
	return j
}

// LoadVideoPreview resolves catalog metadata for a music-video preview route
// via POST /api/v1/lookup without creating a download job or mutating s.byID
// until the caller accepts the result. Returns false without invoking then if
// the store has no connected client yet.
func (s *Store) LoadVideoPreview(storefront, id string, then func(hit client.SearchHit, found bool)) bool {
	id = strings.TrimSpace(id)
	if id == "" {
		if then != nil {
			then(client.SearchHit{}, false)
		}
		return true
	}
	if s.client == nil || s.ctx == nil {
		return false
	}
	sf := strings.ToLower(strings.TrimSpace(storefront))
	lookupSF := cmp.Or(sf, strings.ToLower(strings.TrimSpace(s.SearchRegion())), "us")
	link := "https://music.apple.com/" + lookupSF + "/music-video/" + id
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	go func() {
		lk, err := c.Lookup(ctx, link)
		s.post(func() {
			if ctx.Err() != nil || s.dbEpoch != epoch {
				if then != nil {
					s.runObserved(func() { then(client.SearchHit{}, false) })
				}
				return
			}
			s.runObserved(func() {
				if err != nil || lk.Type != "music-video" || strings.TrimSpace(lk.ID) == "" {
					if then != nil {
						then(client.SearchHit{}, false)
					}
					return
				}
				resolvedSF := cmp.Or(strings.ToLower(strings.TrimSpace(lk.Storefront)), LinkStorefront(lk.Input), sf, strings.ToLower(strings.TrimSpace(s.SearchRegion())))
				hitURL := strings.TrimSpace(lk.Input)
				if hitURL == "" || (resolvedSF != "" && LinkStorefront(hitURL) != resolvedSF) {
					hitURL = "https://music.apple.com/" + cmp.Or(resolvedSF, "us") + "/music-video/" + lk.ID
				}
				hit := client.SearchHit{
					Type:              "music-video",
					ID:                lk.ID,
					Name:              lk.Title,
					ArtistName:        lk.ArtistName,
					ArtistID:          cmp.Or(lk.ArtistID, ampapi.ArtistIDFromURL(lk.ArtistURL)),
					AlbumName:         lk.AlbumName,
					URL:               hitURL,
					ArtworkURL:        lk.ArtworkURL,
					ArtworkBgColor:    lk.ArtworkBgColor,
					ArtworkTextColor1: lk.ArtworkTextColor1,
					ArtworkTextColor2: lk.ArtworkTextColor2,
					ArtworkTextColor3: lk.ArtworkTextColor3,
					ArtworkTextColor4: lk.ArtworkTextColor4,
					ReleaseDate:       lk.ReleaseDate,
					Genre:             lk.Genre,
					DurationMS:        lk.DurationMS,
					ContentRating:     lk.ContentRating,
					Resource:          lk.Resource,
				}
				if then != nil {
					then(hit, true)
				}
			})
		})
	}()
	return true
}

func recordMatchesCachedRun(r *Record, j *Job) bool {
	if r == nil || j == nil {
		return false
	}
	if !j.Status.IsTerminal() {
		return true
	}
	switch {
	case pausedOf(*r):
		return j.Status == domain.JobCancelled
	case r.TracksFailed+r.TracksGivenUp > 0:
		return j.Status == domain.JobFailed
	}
	return true
}

// openRecordJob stores a synthetic RecordOnly *Job in s.byID (outside s.Jobs)
// so any record whose run history was cleared or has not started yet can still
// open a full job detail page with actions and album/playlist jump-to link.
func (s *Store) openRecordJob(r *Record, mvDetail *client.MusicVideoDetail) *Job {
	if r.Ref.Kind == domain.ResourceMusicVideo {
		return s.openVideoRecordJob(r, mvDetail)
	}
	synID := recordJobID(r.Ref)
	typ := "album"
	if r.Ref.Kind == domain.ResourcePlaylist {
		typ = "playlist"
	}
	jobStatus := domain.JobFailed
	switch {
	case pausedOf(*r):
		jobStatus = domain.JobCancelled
	case r.TracksFailed+r.TracksGivenUp > 0 || (r.Catalog != "" && r.Catalog != domain.CatalogOK):
		jobStatus = domain.JobFailed
	case r.State == domain.RecordComplete || r.TracksMissing > 0 || (r.TracksDone > 0 && r.TracksDone >= r.TracksWanted):
		jobStatus = domain.JobCompleted
	}
	total := max(r.TracksWanted, r.TracksDone)
	if total == 0 && r.ReleaseTrackCount > 0 && r.WantedAll {
		total = r.ReleaseTrackCount
	}
	failed := r.TracksFailed + r.TracksGivenUp
	var cancelled int
	if jobStatus == domain.JobCancelled && total > r.TracksDone+failed {
		cancelled = total - r.TracksDone - failed
	}
	title := r.Name
	if title == "" {
		title = locales.RecordNotReadYetID(r.Ref.ID)
	}
	j := &Job{
		Job: domain.Job{
			ID:                synID,
			Input:             r.Link(),
			Type:              typ,
			Storefront:        r.Storefront,
			Title:             title,
			ArtistName:        r.By,
			ArtistURL:         r.ArtistURL,
			ArtworkURL:        r.Artwork.URL,
			ArtworkBgColor:    r.Artwork.Colors.Bg,
			ArtworkTextColor1: r.Artwork.Colors.Text1,
			ArtworkTextColor2: r.Artwork.Colors.Text2,
			ArtworkTextColor3: r.Artwork.Colors.Text3,
			ArtworkTextColor4: r.Artwork.Colors.Text4,
			Status:            jobStatus,
			TotalItems:        total,
			CompletedItems:    r.TracksDone,
			FailedItems:       failed,
			CancelledItems:    cancelled,
			ResourceKind:      r.Ref.Kind,
			ResourceID:        r.Ref.ID,
		},
		RecordOnly: true,
	}
	j.saveTerminalCounts(j.Job)
	j.recompute(s.now())
	s.byID[synID] = j
	s.markDirty(DirtyJobs | DirtyJobStatus)
	return j
}

// openVideoRecordJob stores a synthetic RecordOnly *Job in s.byID (outside
// s.Jobs) so a music-video record whose run history was cleared can still open
// its full detail page with file specs, playback, redownload/retry, and remove.
func (s *Store) openVideoRecordJob(r *Record, detail *client.MusicVideoDetail) *Job {
	synID := videoRecordJobID(r.Ref.ID)
	sf := r.Storefront
	title, artist, artistURL, albumName, releaseDate, genre := r.Name, r.By, r.ArtistURL, "", "", ""
	art := r.Artwork
	dur := r.DurationMS
	state, paused := r.State, r.Paused
	tracksFailed, tracksGivenUp, tracksMissing := r.TracksFailed, r.TracksGivenUp, r.TracksMissing
	var slot *client.MusicVideoFileSlot
	var vspec *domain.VideoFileSpec
	if r.VideoFile != nil {
		cp := *r.VideoFile
		vspec = &cp
	}
	if detail != nil {
		sf = cmp.Or(detail.PinnedStorefront, detail.StorefrontRead, sf)
		title = cmp.Or(detail.Name, title)
		artist = cmp.Or(detail.ArtistName, artist)
		artistURL = cmp.Or(detail.ArtistURL, artistURL)
		albumName = detail.AlbumName
		releaseDate = detail.ReleaseDate
		genre = detail.Genre
		if detail.Artwork.URL != "" {
			art = detail.Artwork
		}
		if detail.DurationMS > 0 {
			dur = detail.DurationMS
		}
		state, paused = detail.State, detail.Paused
		tracksFailed, tracksGivenUp, tracksMissing = detail.TracksFailed, detail.TracksGivenUp, detail.TracksMissing
		if detail.File != nil {
			cp := *detail.File
			vspec = &cp
		}
		if len(detail.Tracks) > 0 {
			for i := range detail.Tracks[0].Files {
				if detail.Tracks[0].Files[i].Slot == domain.SlotMain {
					slot = &detail.Tracks[0].Files[i]
					break
				}
			}
		}
	}

	jobStatus := domain.JobCompleted
	itemStatus := domain.ItemCompleted
	var itemErr, outPath, codec, qualityLabel string
	var fileSize int64
	if vspec != nil {
		codec, qualityLabel, fileSize = vspec.Codec, vspec.QualityLabel, vspec.FileSize
	}
	if slot != nil {
		outPath = slot.Path
		codec = cmp.Or(slot.Codec, codec)
		qualityLabel = cmp.Or(slot.QualityLabel, qualityLabel)
		if slot.FileSize > 0 {
			fileSize = slot.FileSize
		}
		itemErr = slot.LastError
	}
	switch {
	case state == domain.RecordComplete || (slot != nil && slot.AudioState == domain.AudioDone) || tracksMissing > 0:
		jobStatus = domain.JobCompleted
		if tracksMissing > 0 || (slot != nil && slot.AudioState == domain.AudioMissing) {
			itemStatus = domain.ItemFailed
		} else {
			itemStatus = domain.ItemCompleted
		}
	case tracksFailed+tracksGivenUp > 0 || (slot != nil && (slot.AudioState == domain.AudioFailed || slot.AudioState == domain.AudioGivenUp)):
		jobStatus = domain.JobFailed
		itemStatus = domain.ItemFailed
	case paused:
		jobStatus = domain.JobCancelled
		itemStatus = domain.ItemCancelled
	default:
		jobStatus = domain.JobFailed
		itemStatus = domain.ItemFailed
	}

	if vspec == nil && jobStatus == domain.JobCompleted && tracksMissing == 0 && (codec != "" || qualityLabel != "" || fileSize > 0) {
		vspec = &domain.VideoFileSpec{Codec: codec, QualityLabel: qualityLabel, FileSize: fileSize, LastJobID: synID}
	} else if vspec != nil {
		vspec.LastJobID = synID
	}

	link := r.Link()
	if sf != "" {
		link = "https://music.apple.com/" + sf + "/music-video/" + r.Ref.ID
	}
	j := &Job{
		Job: domain.Job{
			ID:                synID,
			Input:             link,
			Type:              "music-video",
			Storefront:        sf,
			Title:             title,
			ArtistName:        artist,
			ArtistURL:         artistURL,
			ReleaseDate:       releaseDate,
			Genre:             genre,
			ArtworkURL:        art.URL,
			ArtworkBgColor:    art.Colors.Bg,
			ArtworkTextColor1: art.Colors.Text1,
			ArtworkTextColor2: art.Colors.Text2,
			ArtworkTextColor3: art.Colors.Text3,
			ArtworkTextColor4: art.Colors.Text4,
			Status:            jobStatus,
			TotalItems:        1,
			Error:             itemErr,
			ResourceKind:      domain.ResourceMusicVideo,
			ResourceID:        r.Ref.ID,
		},
		Items: []domain.JobItem{{
			ID:           "item:" + synID,
			JobID:        synID,
			AdamID:       r.Ref.ID,
			Kind:         "music-video",
			Index:        1,
			Title:        title,
			Artist:       artist,
			Album:        albumName,
			DurationMS:   dur,
			ArtworkURL:   art.URL,
			Status:       itemStatus,
			Codec:        codec,
			QualityLabel: qualityLabel,
			FileSize:     fileSize,
			OutputPath:   outPath,
			Error:        itemErr,
			Slot:         domain.SlotMain,
			OwnerKind:    domain.ResourceMusicVideo,
			OwnerID:      r.Ref.ID,
		}},
		VideoFile:  vspec,
		RecordOnly: true,
	}
	if itemStatus == domain.ItemCompleted {
		j.CompletedItems = 1
	} else if itemStatus == domain.ItemFailed {
		j.FailedItems = 1
	} else if itemStatus == domain.ItemCancelled {
		j.CancelledItems = 1
	}
	j.recompute(s.now())
	s.byID[synID] = j
	s.markDirty(DirtyJobs | DirtyJobStatus)
	return j
}

// LoadVideoRun is a compatibility alias for LoadRecordRun.
func (s *Store) LoadVideoRun(r *Record, done func(*Job)) {
	s.LoadRecordRun(r, done)
}

// LoadRecordRun follows a record's exact active or saved run even when the
// mark arrived before its job snapshot. When run history has been cleared
// (zero runs left on the server or offline), it falls back to opening a
// record-backed synthetic Job Detail view for albums, playlists, and videos.
func (s *Store) LoadRecordRun(r *Record, done func(*Job)) {
	if r == nil {
		return
	}
	if live := s.LiveRun(r); live != nil {
		if done != nil {
			done(live)
		}
		return
	}
	ref, id := r.Ref, r.ActiveJobID
	if id == "" && r.VideoFile != nil {
		id = r.VideoFile.LastJobID
	}
	if id != "" && s.isJobDeleted(id) {
		id = ""
	}
	j := s.Job(id)
	if id == "" {
		j = s.LastRun(ref)
	}
	if j != nil && recordMatchesCachedRun(r, j) {
		if done != nil {
			done(j)
		}
		return
	}
	if j != nil && id != "" {
		// Cached explicit ID (such as a stale ActiveJobID or older VideoFile.LastJobID)
		// no longer matches the record's current state; query the latest run instead.
		id = ""
	}
	if ref.Kind == "" || ref.ID == "" {
		return
	}
	if s.client == nil {
		if done != nil {
			done(s.openRecordJob(r, nil))
		}
		return
	}
	c, ctx, epoch, startedSnapSeq := s.client, s.ctx, s.dbEpoch, s.snapshotSeq
	recCopy := *r
	finishFallback := func(detail *client.MusicVideoDetail) {
		if done == nil {
			return
		}
		if !s.Records.gone[ref] {
			done(s.openRecordJob(&recCopy, detail))
			return
		}
		done(nil)
	}
	go func() {
		if id != "" {
			d, err := c.Download(ctx, id)
			if err == nil {
				if recordMatchesCachedRun(&recCopy, &Job{Job: d.Job}) {
					s.postIf(ctx, func() {
						if s.dbEpoch != epoch {
							if done != nil {
								done(nil)
							}
							return
						}
						s.applyDetailFrom(id, d, startedSnapSeq)
						if got := s.Job(id); got != nil && recordMatchesCachedRun(&recCopy, got) {
							if done != nil {
								done(got)
							}
							return
						}
						finishFallback(nil)
					})
					return
				}
			} else {
				var apiErr *client.APIError
				if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotFound {
					s.postIf(ctx, func() {
						if s.dbEpoch != epoch {
							if done != nil {
								done(nil)
							}
							return
						}
						s.setNotice(Reason(err), true)
						if done != nil {
							done(nil)
						}
					})
					return
				}
			}
		}
		l, err := c.Downloads(ctx, client.ListQuery{Resource: ref, Sort: "updated_at", Limit: 1})
		if err == nil && len(l.Downloads) > 0 {
			s.postIf(ctx, func() {
				if s.dbEpoch != epoch {
					if done != nil {
						done(nil)
					}
					return
				}
				dj := l.Downloads[0]
				if s.byID[dj.ID] == nil && s.completeSnapshotSeq > startedSnapSeq {
					finishFallback(nil)
					return
				}
				candidate := &Job{Job: dj}
				if existing := s.byID[dj.ID]; existing != nil && isStaleNonTerminalUpdate(existing.Job, dj) {
					candidate = existing
				}
				if !recordMatchesCachedRun(&recCopy, candidate) {
					finishFallback(nil)
					return
				}
				if got := s.upsertWith(dj, false); got != nil && recordMatchesCachedRun(&recCopy, got) {
					if done != nil {
						done(got)
					}
					return
				}
				finishFallback(nil)
			})
			return
		}
		if err != nil {
			s.postIf(ctx, func() {
				if s.dbEpoch != epoch {
					if done != nil {
						done(nil)
					}
					return
				}
				s.setNotice(Reason(err), true)
				if done != nil {
					done(nil)
				}
			})
			return
		}
		if ref.Kind != domain.ResourceMusicVideo {
			s.postIf(ctx, func() {
				if s.dbEpoch != epoch {
					if done != nil {
						done(nil)
					}
					return
				}
				finishFallback(nil)
			})
			return
		}
		detail, detailErr := c.LibraryMusicVideo(ctx, ref.ID)
		s.postIf(ctx, func() {
			if s.dbEpoch != epoch {
				if done != nil {
					done(nil)
				}
				return
			}
			if detailErr != nil {
				finishFallback(nil)
				return
			}
			finishFallback(&detail)
		})
	}()
}

// LoadRun opens a paginated queue entry by ID even if it has fallen out of
// the recent feed snapshot. Forget a stale row only on a confirmed 404.
func (s *Store) LoadRun(id string, done func(*Job)) {
	finish := func(j *Job, err error) {
		if err != nil && j == nil {
			var apiErr *client.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
				s.remove(id)
			}
			s.setNotice(Reason(err), true)
		}
		if done != nil {
			done(j)
		}
	}
	if !s.loadJob(id, finish) {
		var j *Job
		if run := s.Queue.FindRun(id); run != nil {
			j = s.upsertWith(run.Job, true)
		}
		finish(j, nil)
	}
}

// MoreQueue reads the next page of tab t's stream whose last item read is
// the newest, the one that holds the list's end back.
func (s *Store) MoreQueue(t Tab) {
	q := &s.Queue
	l := &q.tabs[t]
	if s.client == nil || !l.read || l.More == PageLoading {
		return
	}
	pick := -1
	for i := range l.streams {
		st := &l.streams[i]
		if !st.ended() && (pick < 0 || st.last().After(l.streams[pick].last())) {
			pick = i
		}
	}
	if pick < 0 {
		return
	}
	st := &l.streams[pick]
	offset := len(st.items)
	l.moreGen++
	mgen := l.moreGen
	l.moreStream = pick
	l.More, st.want = PageLoading, offset+queuePage
	s.markDirty(DirtyQueue)
	c, ctx, epoch, view := s.client, s.ctx, s.dbEpoch, l.views[pick]
	go func() {
		items, total, err := readStream(ctx, c, pick, t, offset, queuePage)
		s.postEpoch(ctx, epoch, func() {
			if dropped := 0; err == nil {
				if pick == streamStations {
					var filtered []QueueRow
					filtered, dropped = s.filterDeletedStationRows(items)
					if dropped > 0 {
						items = filtered
						total = max(len(l.streams[pick].items)+len(filtered), total-dropped)
					}
				} else {
					var filtered []QueueRow
					filtered, dropped = s.filterFreshTabRecords(t, items)
					if dropped > 0 {
						items = filtered
						total = max(len(l.streams[pick].items)+len(filtered), total-dropped)
					}
				}
				prevLen := len(l.streams[pick].items)
				applied, dirty := l.applyMore(mgen, view, pick, offset, items, total, err)
				if !applied {
					if dirty {
						s.markDirty(DirtyQueue)
					}
					return
				}
				if dropped > 0 {
					q.count(s)
				}
				if t == TabAll && pick != streamStations && len(l.streams[pick].items) >= prevLen {
					for _, row := range l.streams[pick].items[prevLen:] {
						if row.Record == nil {
							continue
						}
						if pick == streamAlbums {
							s.noteReleaseTrackCount(row.Record)
						}
						if s.Records.staleMarks[row.Record.Ref] {
							s.putMark(*row.Record.Mark())
						}
					}
					if len(s.Records.staleMarks) > 0 && !l.stale && l.read && l.readGen >= l.minReadGen && len(l.streams[pick].items) >= l.streams[pick].total {
						s.pruneStaleMarksForCompletedStream(pick)
					}
				}
				s.bumpQueueTab(t, true)
				return
			}
			applied, dirty := l.applyMore(mgen, view, pick, offset, items, total, err)
			if !applied {
				if dirty {
					s.markDirty(DirtyQueue)
				}
				return
			}
			s.bumpQueueTab(t, true)
		})
	}()
}

// applyMore adds a next page read at offset of stream i, unless a fresh
// read of it landed meanwhile. It reports whether the page was merged into
// stream i and whether visible pagination state changed.
func (l *tabList) applyMore(mgen uint64, view, i, offset int, items []QueueRow, total int, err error) (applied, dirty bool) {
	if mgen != l.moreGen {
		return false, false
	}
	if view != l.views[i] {
		if l.More == PageLoading {
			l.More = PageIdle
			l.moreGen++
			return false, true
		}
		return false, false
	}
	st := &l.streams[i]
	if err != nil {
		l.More, st.want = PageFailed, len(st.items)
		return false, true
	}
	l.More = PageIdle
	if len(st.items) != offset {
		return false, true
	}
	if len(st.items) > 0 && len(st.index) != len(st.items) {
		st.rebuildIndex()
	}
	if st.index == nil && len(items) > 0 {
		st.index = make(map[string]int, len(st.items)+len(items))
	}
	added := 0
	for _, r := range items {
		k := r.streamKey()
		if _, exists := st.index[k]; !exists {
			st.index[k] = len(st.items)
			st.items = append(st.items, r)
			added++
		}
	}
	st.total = total
	if added == 0 {
		// The list ended early: no further page is asked for.
		st.total = len(st.items)
	}
	return true, true
}

// readTab reads tab t's streams again, as many items of each as it shows,
// keeping what it shows until the answer. A read asked for while one is
// out follows it.
func (q *QueueList) readTab(s *Store, t Tab) {
	l := &q.tabs[t]
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return
	}
	if l.busy {
		l.again = true
		return
	}
	l.busy, l.stale = true, false
	l.readGen++
	gen := l.readGen
	if !l.read {
		l.Status, l.Err = SearchLoading, ""
		s.markDirty(DirtyQueue)
	}
	var want [streamCount]int
	for i := range want {
		want[i] = max(l.streams[i].want, queuePage)
	}
	go func() {
		var streams [streamCount]queueStream
		var errs [streamCount]error
		var wg sync.WaitGroup
		for i := range streams {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				streams[idx], errs[idx] = readStreamPages(ctx, c, idx, t, want[idx])
			}(i)
		}
		wg.Wait()
		var err error
		for _, e := range errs {
			if e != nil {
				err = e
				break
			}
		}
		s.postEpoch(ctx, epoch, func() {
			l.busy = false
			if gen < l.minReadGen {
				// Pre-recovery / superseded read: do not overwrite newer state
				// with stale data; immediately run the queued fresh read instead.
				if l.again {
					l.again = false
					q.readTab(s, t)
				}
				return
			}
			switch {
			case err != nil && !l.read:
				l.Status, l.Err = SearchFailed, Reason(err)
				s.markDirty(DirtyQueue)
			case err != nil:
				// What the tab shows stays; the next change reads again.
				l.stale = true
				s.markDirty(DirtyQueue)
			default:
				for i := range streams {
					if want[i] < l.streams[i].want {
						// A next page read meanwhile asks for more than this
						// read holds: the stream stays as it is, read again.
						l.again = true
						continue
					}
					if i == streamStations {
						filtered, dropped := s.filterDeletedStationRows(streams[i].items)
						if dropped > 0 {
							streams[i].items = filtered
							streams[i].total = max(len(filtered), streams[i].total-dropped)
							streams[i].rebuildIndex()
						}
					} else {
						filtered, dropped := s.filterFreshTabRecords(t, streams[i].items)
						if dropped > 0 {
							streams[i].items = filtered
							streams[i].total = max(len(filtered), streams[i].total-dropped)
							streams[i].rebuildIndex()
						}
					}
					l.streams[i] = streams[i]
					l.views[i]++
					if l.More == PageLoading && l.moreStream == i {
						l.cancelMoreLoading()
					}
					if i != streamStations {
						for _, row := range streams[i].items {
							if row.Record == nil {
								continue
							}
							if i == streamAlbums {
								s.noteReleaseTrackCount(row.Record)
							}
							if s.Records.staleMarks[row.Record.Ref] {
								s.putMark(*row.Record.Mark())
							}
						}
					}
				}
				if t == TabAll && len(s.Records.staleMarks) > 0 {
					// Only prune pre-recovery staleMarks whose stream has been
					// completely read (len >= total). Partial page 1 reads
					// (len < total) preserve page 2+ marks until paged or
					// refreshed by SSE.
					pruned := false
					for ref := range s.Records.staleMarks {
						idx := recordStreamIndex(ref.Kind)
						if idx < 0 || idx >= streamStations {
							delete(s.Records.staleMarks, ref)
							continue
						}
						if len(l.streams[idx].items) < l.streams[idx].total {
							continue
						}
						delete(s.Records.marks, ref)
						delete(s.Records.releaseTracks, ref)
						s.Records.gone[ref] = true
						s.markRecordDirty(ref)
						delete(s.Records.staleMarks, ref)
						pruned = true
					}
					if pruned {
						s.markDirty(DirtyLibrary)
					}
				}
				l.read, l.Status, l.Err = true, SearchReady, ""
				s.bumpQueueTab(t, true)
			}
			s.noteLoaded()
			if l.again {
				l.again = false
				q.readTab(s, t)
			}
		})
	}()
}

// SeedQueue fills every tab's list as its reads would, from records and
// the runs the store holds that have no record, read to their ends, with
// the counts: tests seed a store without a backend with it.
func (s *Store) SeedQueue(records []Record) {
	q := &s.Queue
	q.countGen++
	q.minCountGen = q.countGen + 1
	clear(s.Records.staleMarks)
	clear(s.Records.gone)
	q.open, q.counted, q.countsIn, q.paused, q.done, q.failed, q.history, q.stationTerm, q.pendingWaiting = true, true, true, 0, 0, 0, 0, 0, 0
	for t := TabAll; t <= TabFailed; t++ {
		l := &q.tabs[t]
		nextGen := max(l.readGen, l.minReadGen) + 1
		views := l.views
		for i := range views {
			views[i]++
		}
		*l = tabList{
			read:       true,
			Status:     SearchReady,
			busy:       l.busy,
			again:      l.again,
			readGen:    nextGen,
			minReadGen: nextGen + 1,
			moreGen:    l.moreGen + 1,
			views:      views,
		}
		for _, r := range records {
			s.noteReleaseTrackCount(&r)
			if recordOnTab(r, t) {
				rec := r
				i := recordStreamIndex(r.Ref.Kind)
				l.streams[i].items = append(l.streams[i].items, QueueRow{Record: &rec})
			}
		}
		if t != TabActive {
			for _, j := range s.Jobs {
				if j.ResourceID == "" && (t == TabAll || runOnTab(j, t)) {
					l.streams[streamStations].items = append(l.streams[streamStations].items, QueueRow{Run: j})
					if t == TabAll && (j.Status == domain.JobCompleted || j.Status == domain.JobFailed) {
						q.stationTerm++
					}
				}
			}
		}
		for i := range l.streams {
			st := &l.streams[i]
			st.sort()
			st.rebuildIndex()
			st.total = len(st.items)
			if t == TabAll {
				q.history += st.total
			}
			if t == TabActive {
				q.paused += st.total
			}
			if t == TabDone {
				q.done += st.total
			}
			if t == TabFailed {
				q.failed += st.total
			}
		}
	}
	q.history = max(0, q.history-s.Count(TabActive)-q.paused)
	s.bumpQueue()
}

// RetryQueue reads tab t again after its first read failed.
func (s *Store) RetryQueue(t Tab) { s.Queue.readTab(s, t) }

// readStreamPages reads the first want items of stream i of tab t, all of
// them when it holds fewer.
func readStreamPages(ctx context.Context, c *client.Client, i int, t Tab, want int) (queueStream, error) {
	st := queueStream{want: want}
	for len(st.items) < want {
		items, total, err := readStream(ctx, c, i, t, len(st.items), min(queuePage, want-len(st.items)))
		if err != nil {
			return st, err
		}
		st.items, st.total = append(st.items, items...), total
		if len(items) == 0 || len(st.items) >= total {
			st.total = len(st.items)
			break
		}
	}
	st.rebuildIndex()
	return st, nil
}

// readStream reads limit items of stream i of tab t from offset, and how
// many the stream holds.
func readStream(ctx context.Context, c *client.Client, i int, t Tab, offset, limit int) ([]QueueRow, int, error) {
	if i == streamStations {
		if t == TabActive {
			return nil, 0, nil
		}
		q := client.ListQuery{NoRecord: true, Sort: "updated_at", Offset: offset, Limit: limit}
		switch t {
		case TabDone:
			q.Status = []domain.JobStatus{domain.JobCompleted}
		case TabFailed:
			q.Status = []domain.JobStatus{domain.JobFailed}
		}
		l, err := c.Downloads(ctx, q)
		var rows []QueueRow
		for _, dj := range l.Downloads {
			// A run of a record is the record's row.
			if dj.ResourceID != "" {
				continue
			}
			j := &Job{Job: dj}
			j.recompute(time.Now())
			rows = append(rows, QueueRow{Run: j})
		}
		return rows, l.Total, err
	}
	kind := domain.ResourceAlbum
	switch i {
	case streamPlaylists:
		kind = domain.ResourcePlaylist
	case streamMusicVideos:
		kind = domain.ResourceMusicVideo
	}
	q := client.RecordQuery{Sort: "activity", Offset: offset, Limit: limit}
	switch t {
	case TabActive:
		q.State = pausedStates
		q.Flag = []string{FilterPaused}
	case TabDone:
		q.State = []string{FilterComplete}
	case TabFailed:
		q.Flag = failedFlags
	}
	recs, total, err := readRecords(ctx, c, kind, q)
	rows := make([]QueueRow, len(recs))
	for k := range recs {
		rows[k] = QueueRow{Record: &recs[k]}
	}
	return rows, total, err
}

// count reads the counts of the Done and Failed tabs, the library summary
// and the failed adds. One asked for while one is out follows it.
func (q *QueueList) count(s *Store) {
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return
	}
	if q.countBusy {
		q.countAgain = true
		return
	}
	q.countBusy = true
	q.countGen++
	gen := q.countGen
	s.markDirty(DirtyQueue)
	go func() {
		var (
			sum      client.LibrarySummary
			sumErr   error
			adds     []domain.PendingAdd
			addsErr  error
			failedA  int
			failedP  int
			failedMV int
			errA     error
			errP     error
			errMV    error
			pausedA  int
			pausedP  int
			pausedMV int
			errPA    error
			errPP    error
			errPMV   error
			doneSt   int
			failSt   int
			errDone  error
			errFail  error
			wg       sync.WaitGroup
		)
		wg.Add(10)
		go func() { defer wg.Done(); sum, sumErr = c.LibrarySummary(ctx) }()
		go func() { defer wg.Done(); adds, addsErr = c.PendingAdds(ctx) }()
		go func() {
			defer wg.Done()
			_, failedA, errA = readRecords(ctx, c, domain.ResourceAlbum, client.RecordQuery{Flag: failedFlags, Limit: 1})
		}()
		go func() {
			defer wg.Done()
			_, failedP, errP = readRecords(ctx, c, domain.ResourcePlaylist, client.RecordQuery{Flag: failedFlags, Limit: 1})
		}()
		go func() {
			defer wg.Done()
			_, failedMV, errMV = readRecords(ctx, c, domain.ResourceMusicVideo, client.RecordQuery{Flag: failedFlags, Limit: 1})
		}()
		go func() {
			defer wg.Done()
			_, pausedA, errPA = readRecords(ctx, c, domain.ResourceAlbum, client.RecordQuery{State: pausedStates, Flag: []string{FilterPaused}, Limit: 1})
		}()
		go func() {
			defer wg.Done()
			_, pausedP, errPP = readRecords(ctx, c, domain.ResourcePlaylist, client.RecordQuery{State: pausedStates, Flag: []string{FilterPaused}, Limit: 1})
		}()
		go func() {
			defer wg.Done()
			_, pausedMV, errPMV = readRecords(ctx, c, domain.ResourceMusicVideo, client.RecordQuery{State: pausedStates, Flag: []string{FilterPaused}, Limit: 1})
		}()
		go func() {
			defer wg.Done()
			l, err := c.Downloads(ctx, client.ListQuery{NoRecord: true, Status: []domain.JobStatus{domain.JobCompleted}, Limit: 1})
			doneSt, errDone = l.Total, err
		}()
		go func() {
			defer wg.Done()
			l, err := c.Downloads(ctx, client.ListQuery{NoRecord: true, Status: []domain.JobStatus{domain.JobFailed}, Limit: 1})
			failSt, errFail = l.Total, err
		}()
		wg.Wait()
		failed := failedA + failedP + failedMV
		paused := pausedA + pausedP + pausedMV
		failedErr := firstErr(errA, firstErr(errP, firstErr(errMV, firstErr(errPA, firstErr(errPP, firstErr(errPMV, firstErr(errDone, errFail)))))))
		termSt := doneSt + failSt
		s.postEpoch(ctx, epoch, func() {
			q.countBusy, q.countsIn = false, true
			if gen < q.minCountGen {
				if q.countAgain {
					q.countAgain = false
					q.count(s)
				}
				return
			}
			s.noteLoaded()
			if sumErr == nil {
				q.Summary = &sum
			}
			if addsErr == nil {
				q.Adds = q.Adds[:0]
				q.pendingWaiting = 0
				for _, p := range adds {
					switch p.State {
					case domain.PendingAddFailed:
						q.Adds = append(q.Adds, p)
					case domain.PendingAddPending:
						q.pendingWaiting++
					}
				}
			}
			if sumErr == nil && addsErr == nil && failedErr == nil {
				q.paused = paused
				q.done = sum.Albums.States[domain.RecordComplete] + sum.Playlists.States[domain.RecordComplete] + sum.MusicVideos.States[domain.RecordComplete] + doneSt
				q.failed = failed + failSt + len(q.Adds)
				q.stationTerm = termSt
				q.history = max(0, sum.Albums.Total+sum.Playlists.Total+sum.MusicVideos.Total+termSt+len(q.Adds)-s.activeRecordRuns(s.Count(TabActive))-paused)
				q.counted = true
			}
			if q.countAgain {
				q.countAgain = false
				q.count(s)
			}
			s.markDirty(DirtyQueue)
		})
	}()
}

func firstErr(was, err error) error {
	if was != nil {
		return was
	}
	return err
}

// reconcileRecordsAfterSnapshot refreshes open queue lists, counts, library
// marks, and any stale pre-recovery resource marks after FollowFeed recovers
// via a full download snapshot (which skips intermediate resource_updated SSE
// events). Generation floors prevent pre-recovery in-flight reads from
// overwriting newer state.
func (s *Store) pruneStaleMarksForCompletedStream(streamIdx int) {
	pruned := false
	for ref := range s.Records.staleMarks {
		if recordStreamIndex(ref.Kind) != streamIdx {
			continue
		}
		delete(s.Records.marks, ref)
		delete(s.Records.releaseTracks, ref)
		s.Records.gone[ref] = true
		s.markRecordDirty(ref)
		delete(s.Records.staleMarks, ref)
		pruned = true
	}
	if pruned {
		s.markDirty(DirtyLibrary)
	}
}

func (s *Store) markRefStale(ref domain.ResourceRef) {
	if ref.Kind == "" || ref.ID == "" {
		return
	}
	if s.Records.staleMarks == nil {
		s.Records.staleMarks = map[domain.ResourceRef]bool{}
	}
	s.Records.staleMarks[ref] = true
}

func (s *Store) markHitGroupStale(g *client.HitGroup) {
	if g == nil {
		return
	}
	for _, h := range g.Items {
		if h.Resource != nil {
			s.markRefStale(domain.ResourceRef{Kind: h.Resource.Kind, ID: h.Resource.ID})
		}
	}
}

func (s *Store) markSearchResultStale(r *client.SearchResult) {
	if r == nil {
		return
	}
	s.markHitGroupStale(r.Songs)
	s.markHitGroupStale(r.Albums)
	s.markHitGroupStale(r.Playlists)
	s.markHitGroupStale(r.Artists)
	s.markHitGroupStale(r.MusicVideos)
}

func (s *Store) reconcileRecordsAfterSnapshot() {
	if s.Records.staleMarks == nil {
		s.Records.staleMarks = map[domain.ResourceRef]bool{}
	}
	for ref, m := range s.Records.marks {
		s.Records.staleMarks[ref] = true
		if m.ActiveJobID != "" {
			if j := s.byID[m.ActiveJobID]; j == nil || j.Status.IsTerminal() {
				m.ActiveJobID = ""
				s.Records.marks[ref] = m
				s.markRecordDirty(ref)
			}
		}
	}
	// Collect every pre-recovery record known to the client across queue tabs,
	// Library, cached search/artist/album responses, and Omni link previews so
	// cold-start records deleted while disconnected also transition to gone
	// once the authoritative post-recovery stream finishes.
	q := &s.Queue
	for _, t := range []Tab{TabAll, TabActive, TabDone, TabFailed} {
		for i := range streamStations {
			for _, row := range q.tabs[t].streams[i].items {
				if row.Record != nil {
					s.markRefStale(row.Record.Ref)
				}
			}
		}
	}
	for ref := range s.Library.Marks {
		s.markRefStale(ref)
	}
	for _, it := range s.Library.Apple.Items {
		if it.Resource != nil {
			s.markRefStale(domain.ResourceRef{Kind: it.Resource.Kind, ID: it.Resource.ID})
		}
	}
	s.markSearchResultStale(s.Search.Result)
	if s.Search.cache != nil {
		for _, res := range s.Search.cache.items {
			r := res
			s.markSearchResultStale(&r)
		}
	}
	s.markHitGroupStale(&s.Search.Artist.Albums)
	if s.Search.Artist.cache != nil {
		for _, ent := range s.Search.Artist.cache.items {
			g := ent.Albums
			s.markHitGroupStale(&g)
		}
	}
	if s.Search.Album.Hit.Resource != nil {
		r := s.Search.Album.Hit.Resource
		s.markRefStale(domain.ResourceRef{Kind: r.Kind, ID: r.ID})
	}
	if s.Search.Album.Album.Resource != nil {
		r := s.Search.Album.Album.Resource
		s.markRefStale(domain.ResourceRef{Kind: r.Kind, ID: r.ID})
	}
	if s.Search.Album.cache != nil {
		for _, ent := range s.Search.Album.cache.items {
			if ent.album.Resource != nil {
				r := ent.album.Resource
				s.markRefStale(domain.ResourceRef{Kind: r.Kind, ID: r.ID})
			}
		}
	}
	for _, l := range s.Omni.Links {
		if l != nil && l.Lookup.Resource != nil {
			r := l.Lookup.Resource
			s.markRefStale(domain.ResourceRef{Kind: r.Kind, ID: r.ID})
		}
	}
	for _, l := range s.Omni.cache {
		if l != nil && l.Lookup.Resource != nil {
			r := l.Lookup.Resource
			s.markRefStale(domain.ResourceRef{Kind: r.Kind, ID: r.ID})
		}
	}

	if !q.open {
		s.OpenQueue(TabAll)
	} else {
		q.minCountGen = q.countGen + 1
		q.count(s)
		for _, t := range []Tab{TabAll, TabActive, TabDone, TabFailed} {
			l := &q.tabs[t]
			for i := range l.views {
				l.views[i]++
			}
			l.cancelMoreLoading()
			l.minReadGen = l.readGen + 1
			l.stale = true
			q.readTab(s, t)
		}
	}
	s.Library.markGen++
	s.Library.refresh(s)
	s.markDirty(DirtyQueue | DirtyLibrary)
}

// recordsChanged reads again what shows amdl's records: the queue's lists
// and counts, and the Library's marks.
func (s *Store) recordsChanged() {
	q := &s.Queue
	for t := range q.tabs {
		q.tabs[t].stale = q.tabs[t].read
	}
	if q.open {
		q.minCountGen = q.countGen + 1
		q.count(s)
		for _, t := range []Tab{TabAll, TabActive, TabDone, TabFailed} {
			l := &q.tabs[t]
			for i := range l.views {
				l.views[i]++
			}
			l.cancelMoreLoading()
			if l.read {
				l.minReadGen = l.readGen + 1
				q.readTab(s, t)
			}
		}
	}
	s.Library.markGen++
	s.Library.refresh(s)
}

// recordFeed puts a record the feed sent into every tab's list that reads
// it: in its new place when shown, out of a tab it left, into one it
// joined when its activity is within what the tab shows. A change of tab
// reads the counts again.
func (q *QueueList) recordFeed(s *Store, r Record) {
	if !q.open {
		return
	}
	i := recordStreamIndex(r.Ref.Kind)
	key := r.Ref.ID
	moved := false
	seen := false
	anyStructural := false
	for t := TabAll; t <= TabFailed; t++ {
		l := &q.tabs[t]
		if !l.read {
			continue
		}
		st := &l.streams[i]
		at, ok := st.index[key]
		if ok {
			seen = true
		}
		belongs := recordOnTab(r, t)
		switch {
		case ok && belongs:
			was := *st.items[at].Record
			*st.items[at].Record = r
			atChanged := !r.ActivityAt.Equal(was.ActivityAt)
			if atChanged {
				st.repositionAt(at)
				s.bumpQueueTab(t, false)
				anyStructural = true
			}
			moved = moved || was.State != r.State || was.Paused != r.Paused || failedOf(was) != failedOf(r)
		case ok:
			st.removeAt(at)
			st.total = max(0, st.total-1)
			l.views[i]++
			if l.More == PageLoading && l.moreStream == i {
				l.cancelMoreLoading()
			}
			if t == TabActive {
				q.paused = max(0, q.paused-1)
			} else if t == TabDone {
				q.done = max(0, q.done-1)
			} else if t == TabFailed {
				q.failed = max(0, q.failed-1)
			}
			moved = true
			s.bumpQueueTab(t, true)
			anyStructural = true
		case belongs && (st.ended() || !r.ActivityAt.Before(st.last())):
			rec := r
			st.insertSorted(QueueRow{Record: &rec}, false)
			st.total++
			l.views[i]++
			if l.More == PageLoading && l.moreStream == i {
				l.cancelMoreLoading()
			}
			if t == TabActive {
				q.paused++
			} else if t == TabDone {
				q.done++
			} else if t == TabFailed {
				q.failed++
			}
			moved = true
			s.bumpQueueTab(t, true)
			anyStructural = true
		}
	}
	if !anyStructural {
		s.markDirty(DirtyQueue)
	}
	if moved || !seen {
		q.count(s)
	}
}

// runFeed puts a run of no record the feed sent into every tab's list, as
// recordFeed does a record, and drops a deleted one (gone).
func (q *QueueList) runFeed(s *Store, j *Job, gone bool) {
	q.runFeedWith(s, j, gone, false, time.Time{})
}

func (q *QueueList) runFeedWith(s *Store, j *Job, gone, hadPrev bool, prevUpdatedAt time.Time) {
	if !q.open || j.ResourceID != "" {
		return
	}
	key := j.ID
	moved := false
	anyStructural := false
	for t := TabAll; t <= TabFailed; t++ {
		l := &q.tabs[t]
		if t == TabActive || !l.read {
			continue
		}
		st := &l.streams[streamStations]
		at, ok := st.index[key]
		belongs := !gone && runOnTab(j, t)
		switch {
		case ok && belongs:
			oldRun := st.items[at].Run
			var atChanged bool
			if oldRun != j {
				atChanged = !j.UpdatedAt.Equal(oldRun.UpdatedAt)
				st.items[at].Run = j
			} else if hadPrev {
				atChanged = !j.UpdatedAt.Equal(prevUpdatedAt)
			}
			repositioned := st.repositionAt(at)
			if atChanged || repositioned {
				s.bumpQueueTab(t, false)
				anyStructural = true
			}
		case ok:
			st.removeAt(at)
			st.total = max(0, st.total-1)
			moved = true
			s.bumpQueueTab(t, false)
			anyStructural = true
		case belongs:
			st.insertSorted(QueueRow{Run: j}, true)
			st.total++
			moved = true
			s.bumpQueueTab(t, false)
			anyStructural = true
		}
	}
	if !anyStructural {
		s.markDirty(DirtyQueue)
	}
	if moved || gone || j.Status.IsTerminal() {
		q.count(s)
	}
}

// filterFreshTabRecords reconciles paginated or refreshed record rows against
// newer live SSE marks and deletions so an in-flight stale page (e.g. page 2 of
// paused records) can never resurrect a deleted record or a record that already
// transitioned out of tab t (such as Paused -> Complete).
func (s *Store) filterFreshTabRecords(t Tab, rows []QueueRow) ([]QueueRow, int) {
	if len(rows) == 0 {
		return rows, 0
	}
	kept := make([]QueueRow, 0, len(rows))
	dropped := 0
	for _, row := range rows {
		if row.Record == nil {
			kept = append(kept, row)
			continue
		}
		ref := row.Record.Ref
		if s.Records.gone[ref] {
			dropped++
			continue
		}
		cp := *row.Record
		if m, ok := s.Records.marks[ref]; ok && !s.Records.staleMarks[ref] {
			if m.State != "" || m.Paused || m.TracksDone > 0 || m.TracksWanted > 0 {
				cp.State = m.State
				cp.Paused = m.Paused
				cp.TracksDone = m.TracksDone
				cp.TracksWanted = m.TracksWanted
				cp.WithheldCount = m.WithheldCount
				cp.WantedAll = m.WantedAll
				if m.State == domain.RecordComplete && m.TracksDone >= m.TracksWanted {
					cp.TracksFailed = 0
					cp.TracksGivenUp = 0
				}
			}
			if m.ActiveJobID != "" {
				cp.ActiveJobID = m.ActiveJobID
			}
			if m.File != nil {
				cp.VideoFile = m.File
			}
		}
		if !recordOnTab(cp, t) {
			dropped++
			continue
		}
		row.Record = &cp
		kept = append(kept, row)
	}
	return kept, dropped
}

// filterDeletedStationRows removes any station run rows already tombstoned via
// download_deleted so in-flight or stale queue reads never resurrect deleted
// station jobs.
func (s *Store) filterDeletedStationRows(rows []QueueRow) ([]QueueRow, int) {
	if len(rows) == 0 || len(s.deletedJobs) == 0 {
		return rows, 0
	}
	kept := rows[:0]
	dropped := 0
	for _, row := range rows {
		if row.Run != nil && s.isJobDeleted(row.Run.ID) {
			dropped++
			continue
		}
		kept = append(kept, row)
	}
	return kept, dropped
}

// invalidateStationReads fences in-flight queue tab and pagination reads on
// streamStations after a download_deleted event so an older TabAll/TabDone/
// TabFailed read cannot re-insert the deleted station job.
func (q *QueueList) invalidateStationReads(s *Store) {
	if !q.open {
		return
	}
	q.minCountGen = q.countGen + 1
	for _, t := range []Tab{TabAll, TabDone, TabFailed} {
		l := &q.tabs[t]
		l.views[streamStations]++
		if l.More == PageLoading && l.moreStream == streamStations {
			l.cancelMoreLoading()
		}
		if l.busy {
			l.minReadGen = l.readGen + 1
			l.stale = true
			l.again = true
		}
	}
}

// runGone drops a deleted run of no record the store held only in a list.
func (q *QueueList) runGone(s *Store, id string) bool {
	for t := range q.tabs {
		st := &q.tabs[t].streams[streamStations]
		if at, ok := st.index[id]; ok {
			q.runFeed(s, st.items[at].Run, true)
			return true
		}
	}
	return false
}

// dropRecord takes a removed record out of every tab's list.
func (q *QueueList) dropRecord(ref domain.ResourceRef) {
	q.byRefValid = false
	i := recordStreamIndex(ref.Kind)
	for t := range q.tabs {
		st := &q.tabs[t].streams[i]
		if at, ok := st.index[ref.ID]; ok {
			st.removeAt(at)
			st.total = max(0, st.total-1)
		}
	}
}

// recordOnTab reports whether record r belongs on tab t's list.
func recordOnTab(r Record, t Tab) bool {
	switch t {
	case TabActive:
		return pausedOf(r)
	case TabDone:
		return r.State == domain.RecordComplete
	case TabFailed:
		return failedOf(r)
	}
	return t == TabAll
}

// pausedOf reports whether r is paused with unfinished work (shown in the
// Active tab's Paused section and excluded from Clear All history).
func pausedOf(r Record) bool { return r.Paused && r.State != domain.RecordComplete }

// failedOf reports whether r is on the Failed tab: r.Failed.
func failedOf(r Record) bool { return r.Failed() }

// runOnTab reports whether a run of no record j belongs on tab t's list.
func runOnTab(j *Job, t Tab) bool {
	switch t {
	case TabDone:
		return j.Status == domain.JobCompleted
	case TabFailed:
		return j.Status == domain.JobFailed
	}
	return t == TabAll
}
