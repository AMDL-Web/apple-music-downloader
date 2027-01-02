package store

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/progress"
)

// Job is one download as the app knows it. It promotes domain.Job's
// MarshalJSON, so json.Marshal of a Job writes only the domain.Job fields.
type Job struct {
	domain.Job
	// Items are the job's tracks, by index, once the app has followed it;
	// nil for a job only the list feed has reported.
	Items []domain.JobItem
	// VideoFile is the saved slot selected when opening this specific run.
	// A later download of the same video may replace the current record.
	VideoFile *domain.VideoFileSpec
	// RecordOnly marks a synthetic detail view backed by a record or catalog
	// preview rather than a live/saved backend run (kept only in byID, never
	// in Jobs or queue counts, and never followed via SSE).
	RecordOnly bool
	// PreviewOnly marks a synthetic catalog music-video preview opened from
	// Search, Artist, or Library cards before any download has been started.
	PreviewOnly bool
	// PreviewPromoting is set only after the user explicitly clicks Download
	// from this preview session, authorizing promotion to the newly created
	// active run while preventing snapshot replays of historical failed runs
	// from hijacking the preview.
	PreviewPromoting bool
	// PreviewAccount holds the Apple Library account selected when opening an
	// MV preview from the Library screen so playback from the preview carries
	// that exact account without putting account identifiers into shareable URLs.
	PreviewAccount string
	// PreviewDBEpoch records s.dbEpoch when this synthetic preview was created
	// so stale preview state (including PreviewAccount) is never reused across
	// database replacements or reconnects.
	PreviewDBEpoch uint64
	Hooks          []domain.HookState
	// Activity is what happened to the job, newest first, from its events.
	Activity []Activity
	// Stages is how far the job's tracks have come on average, and Progress
	// their weighted sum (progress.Weights).
	Stages   progress.Stages
	Progress float64
	// Remaining estimates the time left from the recent progress rate; 0
	// when there is not enough to go on.
	Remaining time.Duration

	rate             progress.Rate
	seq              int
	firstProgressSeq uint64
	snapshotCursor   int64
	stateCursor      int64
	itemsCursor      int64
	// speed is the figure ShownSpeed shows, taken at speedAt.
	speed   float64
	speedAt time.Time
	// linkOf is the Input link last parsed, into linkType, linkID and
	// linkOK (link).
	linkOf, linkType, linkID string
	linkOK                   bool
	// album is the album bar recompute made of Status and Items, when
	// albumOK: the views ask for it of every job on every frame.
	album        progress.Album
	albumOK      bool
	cachedStatus domain.JobStatus

	// Pointer-free DOD hot projection of Items and O(1) incremental running
	// aggregates. Guarded by hotValid + hotItemsPtr + len(hot)==len(Items) so
	// bare struct literals or direct test mutations to j.Items fall back cleanly.
	hot         []itemHot
	itemIdx     map[string]int
	hotAgg      hotAgg
	finScratch  []hotFinishKey
	hotItemsPtr *domain.JobItem
	hotValid    bool
	runsDirty   bool
	indexDirty  bool
	// termCounts holds the backend's authoritative [completed, skipped, failed,
	// cancelled] item counters from the latest terminal job snapshot so early
	// follower teardown can restore them if mid-run items never finished draining.
	termCounts [4]int
}

// link is parseLink of the job's Input, parsed once: the views ask for it
// of every job on every frame.
func (j *Job) link() (typ, id string, ok bool) {
	// An empty Input, never parsed, has the zero values parseLink gives it.
	if j.linkOf != j.Input {
		j.linkOf = j.Input
		j.linkType, j.linkID, j.linkOK = parseLink(j.Input)
	}
	return j.linkType, j.linkID, j.linkOK
}

// speedHold is how long ShownSpeed keeps a running job's figure.
const speedHold = 2 * time.Second

// Activity is one line of a job's activity log.
type Activity struct {
	At   time.Time
	Text string
	Kind ActivityKind
	// id is the event's, which orders the log and keeps an event that
	// comes again, from a replay, from showing twice.
	id int64
	// event holds the raw structured event so Format re-renders the line in
	// the active UI locale whenever the user switches languages.
	event    domain.Event
	hasEvent bool
}

// ID returns the event's stable sequence number (0 for synthetic entries).
func (a Activity) ID() int64 { return a.id }

// Format renders the activity line in the current UI locale when backed by a
// structured event, falling back to Text for synthetic entries.
func (a Activity) Format(j *Job) string {
	if a.hasEvent && j != nil {
		if text, _, ok := describe(j, a.event); ok {
			return text
		}
	}
	return a.Text
}

// RefreshActivityLocale re-formats cached activity texts on all known jobs in
// the active UI locale and marks activity dirty.
func (s *Store) RefreshActivityLocale() {
	changed := false
	for _, j := range s.byID {
		for i := range j.Activity {
			if j.Activity[i].hasEvent {
				if text, kind, ok := describe(j, j.Activity[i].event); ok {
					if j.Activity[i].Text != text || j.Activity[i].Kind != kind {
						j.Activity[i].Text = text
						j.Activity[i].Kind = kind
						changed = true
					}
				}
			}
		}
	}
	if changed {
		s.markDirty(DirtyActivity)
	}
}

// ActivityKind colors an activity line.
type ActivityKind int

// Activity kinds.
const (
	ActivityInfo ActivityKind = iota
	ActivityDone
	ActivityWarn
	ActivityFailed
)

// maxActivity bounds a job's activity log.
const maxActivity = 60

// Name is the job's title, an album's without the " - EP" or " - Single"
// Apple Music ends it with (Kind says that), or its link before the input
// resolves.
func (j *Job) Name() string {
	switch {
	case j.Title == "":
		return j.Input
	case j.Type == "album":
		_, name := AlbumKind(j.Title)
		return name
	}
	return j.Title
}

// IsMusicVideo applies to a standalone job, never to an album or playlist
// merely because one of its items is a video.
func (j *Job) IsMusicVideo() bool {
	return j != nil && (j.ResourceKind == domain.ResourceMusicVideo || j.Type == "music-video")
}

// Kind is the job's type as the app shows it: an album's EP, Single or
// Album (AlbumKind), else the type, capitalized.
func (j *Job) Kind() string {
	if j.Type == "album" {
		kind, _ := AlbumKind(j.Title)
		return kind
	}
	return strings.ToUpper(j.Type[:min(1, len(j.Type))]) + j.Type[min(1, len(j.Type)):]
}

// AlbumKind is what Apple Music calls a collection by its title's suffix,
// and the title without it, which is how the app shows an album's title
// everywhere: the kind goes with the facts beside it.
func AlbumKind(title string) (kind, name string) {
	for _, k := range []string{"Single", "EP"} {
		if n, ok := strings.CutSuffix(title, " - "+k); ok && n != "" {
			return k, n
		}
	}
	return "Album", title
}

// By is the job's artist, curator or, failing both, its localized media kind.
func (j *Job) By() string {
	switch {
	case j.ArtistName != "":
		return j.ArtistName
	case j.CuratorName != "":
		return j.CuratorName
	}
	return locales.MediaKind(j.Kind())
}

// hasAllItems reports whether j.Items holds the job's complete track list.
// While a job is resolving or before a post-resolve snapshot arrives, j.Items
// may hold only the active lookahead subset; dividing by len(j.Items) then
// inflates progress and corrupts totals.
func (j *Job) hasAllItems() bool {
	return len(j.Items) > 0 && len(j.Items) >= j.TotalItems
}

// Done counts the tracks that are finished, written now or found on disk.
// When the full track list is loaded it uses Album().OnDisk so unavailable
// tracks (which the backend folds into SkippedItems) are not counted as on
// disk, matching the album detail caption and web console.
func (j *Job) Done() int {
	if j.hasAllItems() {
		return j.Album().OnDisk
	}
	return j.CompletedItems + j.SkippedItems
}

// Album is the job's album bar, from the tracks the app has followed: as
// the store last read them (recompute), or else made now.
func (j *Job) Album() progress.Album {
	if j.hotOK() && j.albumOK && j.cachedStatus == j.Status {
		return j.album
	}
	return progress.AlbumProgress(j.Status, j.Items)
}

// overallProgress computes the job's overall progress in [0, 1] using
// progress.Overall when the full item list is present, and otherwise honoring
// j.TotalItems and the backend's Job.Progress so partial item lists never
// inflate the percentage by dividing by len(j.Items).
func (j *Job) overallProgress() float64 {
	if j.hotOK() {
		return j.overallProgressFromHot()
	}
	if j.hasAllItems() {
		return progress.Overall(j.Status, j.Items)
	}
	if j.Status == domain.JobCompleted {
		return 1
	}
	if j.TotalItems <= 0 {
		return 0
	}
	var p float64
	if j.Job.Progress != nil {
		p = min(1, max(0, *j.Job.Progress))
	} else {
		p = min(1, float64(j.CompletedItems+j.SkippedItems)/float64(j.TotalItems))
	}
	if len(j.Items) > 0 {
		sum := 0.0
		for _, it := range j.Items {
			sum += progress.ItemFraction(it)
		}
		p = max(p, min(1, sum/float64(j.TotalItems)))
	}
	if j.Status == domain.JobRunning {
		return min(p, 0.99)
	}
	return p
}

// Overall returns the job's overall progress in [0, 1] matching Percent().
func (j *Job) Overall() float64 {
	if j.hasAllItems() {
		if j.hotOK() {
			return j.overallFromHot()
		}
		return progress.Overall(j.Status, j.Items)
	}
	if j.Progress > 0 {
		return j.Progress
	}
	return j.overallProgress()
}

// Percent is the job's overall progress as its album bar states it, so every
// number the app shows for a job agrees with the web console's; a job whose
// full track list has not arrived yet falls back to its overall progress over
// TotalItems.
func (j *Job) Percent() int {
	if j.hasAllItems() {
		return j.Album().Percent
	}
	return int(math.Round(j.Overall() * 100))
}

// Bytes sums the file sizes of the tracks written so far in this run.
func (j *Job) Bytes() int64 {
	if j.hotOK() {
		return j.hotAgg.completedBytes
	}
	var n int64
	for _, it := range j.Items {
		if it.Status == domain.ItemCompleted {
			n += it.FileSize
		}
	}
	return n
}

// Transferred is the bytes the run has moved so far (progress.Transferred).
func (j *Job) Transferred() int64 {
	if j.hotOK() {
		return j.hotAgg.transferred
	}
	return progress.Transferred(j.Items)
}

// ActiveCounts returns the number of items currently downloading and decrypting.
func (j *Job) ActiveCounts() (downloading, decrypting int) {
	if j.hotOK() {
		return j.hotAgg.statusCounts[hotStatusDownloading], j.hotAgg.statusCounts[hotStatusDecrypting]
	}
	for _, it := range j.Items {
		switch it.Status {
		case domain.ItemDownloading:
			downloading++
		case domain.ItemDecrypting:
			decrypting++
		}
	}
	return downloading, decrypting
}

// AvgSpeed is the bytes moved per second of the run, until now or until it
// finished (progress.AvgSpeed). 0 when unknown.
func (j *Job) AvgSpeed(now time.Time) float64 {
	if j.StartedAt == nil {
		return 0
	}
	if j.FinishedAt != nil {
		now = *j.FinishedAt
	}
	elapsed := now.Sub(*j.StartedAt).Seconds()
	if elapsed < 1 {
		return 0
	}
	return float64(j.Transferred()) / elapsed
}

// ShownSpeed is AvgSpeed as the views show it: a running job's figure is
// taken again at most every speedHold, so it does not change with every
// frame and every track's burst, and a finished job's is its last.
func (j *Job) ShownSpeed(now time.Time) float64 {
	if j.speed == 0 || j.FinishedAt != nil || now.Sub(j.speedAt) >= speedHold || now.Before(j.speedAt) {
		j.speed, j.speedAt = j.AvgSpeed(now), now
	}
	return j.speed
}

// Phase is what a job is doing, for its status pill.
type Phase int

// Job phases.
const (
	PhaseQueued Phase = iota
	PhaseResolving
	PhaseDownloading
	PhaseDecrypting
	PhaseFinishing
	PhaseDone
	PhaseFailed
	PhaseCancelled
)

// Phase reads the job's status and, while it runs, what most of its active
// tracks do.
func (j *Job) Phase() Phase {
	if j.hotOK() {
		return j.phaseFromHot()
	}
	return j.computePhase()
}

func (j *Job) computePhase() Phase {
	switch j.Status {
	case domain.JobQueued:
		return PhaseQueued
	case domain.JobCompleted:
		return PhaseDone
	case domain.JobFailed:
		return PhaseFailed
	case domain.JobCancelled:
		return PhaseCancelled
	}
	if j.TotalItems == 0 {
		return PhaseResolving
	}
	var down, dec, fin int
	for _, it := range j.Items {
		switch it.Status {
		case domain.ItemWaitingDownload, domain.ItemDownloading:
			down++
		case domain.ItemWaitingDecrypt, domain.ItemDecrypting:
			dec++
		case domain.ItemRemuxing, domain.ItemTagging, domain.ItemSaving:
			fin++
		}
	}
	switch {
	case down == 0 && dec == 0 && fin > 0:
		return PhaseFinishing
	case dec > down:
		return PhaseDecrypting
	}
	return PhaseDownloading
}

// RemainingAt returns the estimated time left evaluated at now, aging cleanly
// when no new progress events have arrived since the last update.
func (j *Job) RemainingAt(now time.Time) time.Duration {
	if j.Status != domain.JobRunning {
		return 0
	}
	return j.rate.RemainingAt(now)
}

// recompute refreshes the track counters and the derived progress fields.
func (j *Job) recompute(now time.Time) {
	j.ensureHotSynced()
	j.finishRecompute(now)
}

// ApplyRecoverySnapshot applies an out-of-band recovery snapshot only when its
// EventCursor is not older than the latest overview feed cursor already
// consumed, while preserving any per-job detail/SSE updates ahead of the
// snapshot cursor.
func (s *Store) ApplyRecoverySnapshot(l client.DownloadList) bool {
	return s.applySnapshot(l, false, true)
}

// ApplySnapshot replaces the job list with l, as the feed's first message
// does; tests use it to seed the store. Following a backend, the store is
// Loaded once the queue's lists and counts are read too, so the queue's
// first frame shows them. Under the same backend/DB, cursor-bearing snapshots
// older than s.feedCursor (once an overview snapshot has been received) are
// ignored, while newer snapshots preserve any individual job whose stateCursor
// is ahead of l.EventCursor. A cursorless ApplySnapshot (EventCursor == 0)
// acts as a direct test seed and replaces the list cleanly.
func (s *Store) ApplySnapshot(l client.DownloadList) {
	_ = s.applySnapshot(l, false, false)
}

func (s *Store) applySnapshot(l client.DownloadList, allowCursorReset, fromFeed bool) bool {
	enforceCursor := fromFeed || l.EventCursor > 0
	if !allowCursorReset && enforceCursor && s.snapshotIn && s.feedCursor > 0 && l.EventCursor < s.feedCursor {
		return false
	}
	s.beginNotifyBatch()
	defer s.endNotifyBatch()
	recovery := s.snapshotIn
	defer func() {
		s.snapshotIn = true
		if s.client != nil {
			if recovery {
				s.reconcileRecordsAfterSnapshot()
			} else {
				s.OpenQueue(TabAll)
			}
		}
		s.noteLoaded()
	}()
	s.snapshotSeq++
	preserveNewer := !allowCursorReset && enforceCursor
	if allowCursorReset {
		// Confirmed database replacement: fence out every in-flight HTTP
		// callback from the old DB, drop stale tombstones/cursors/followers/
		// caches/resource marks, and clear in-flight UI flags whose old-epoch
		// callbacks will be dropped.
		s.advanceDBEpoch()
		s.artistMultiInclude = artistMultiIncludeUnknown
		s.completeSnapshotSeq = 0
		s.completeSnapCursor = 0
		s.clearDeletedJobs()
		clear(s.Records.marks)
		clear(s.Records.releaseTracks)
		clear(s.Records.staleMarks)
		clear(s.Records.eventCursor)
		clear(s.Records.gone)
		for id, cancel := range s.followers {
			cancel()
			delete(s.followers, id)
			delete(s.histories, id)
		}
		clear(s.tracksRead)
		clear(s.notified)
		s.batch = downloadBatch{}
		s.notifyBatch = notifyBatch{}
		s.Queue.countBusy, s.Queue.countAgain = false, false
		for t := range s.Queue.tabs {
			s.Queue.tabs[t].busy = false
			s.Queue.tabs[t].again = false
			s.Queue.tabs[t].More = PageIdle
			s.Queue.tabs[t].moreGen++
		}
		s.Omni.cancelSubmit()
		s.Omni.Submitting = false
		for _, link := range s.Omni.Links {
			if link != nil {
				link.cancelReads()
				link.Lookup.Resource = nil
			}
		}
		for _, link := range s.Omni.cache {
			if link != nil {
				link.cancelReads()
			}
		}
		clear(s.Omni.cache)
		s.Search.stopReads()
		if s.Search.Status == SearchLoading {
			s.Search.Status = SearchIdle
			s.Search.Result = nil
			s.Search.want = ""
			s.Search.Term = ""
			s.Search.key = ""
			s.Search.Stale = false
		}
		s.Search.More = nil
		if s.Search.cache != nil {
			s.Search.cache.dropIf(func(string) bool { return true })
		}
		if s.Search.emptyProbed != nil {
			s.Search.emptyProbed.dropIf(func(string) bool { return true })
		}
		stripSearchResultResources(s.Search.Result)
		s.Search.Artist.stopRead()
		if s.Search.Artist.Switching && s.Search.Artist.LoadedInclude != "" {
			s.Search.Artist.Include = s.Search.Artist.LoadedInclude
			s.Search.Artist.Switching = false
			s.Search.Artist.key = ""
		} else if s.Search.Artist.Status == SearchLoading && s.Search.Artist.ID != "" && s.Search.Artist.LoadedInclude == "" {
			s.Search.Artist.Status = SearchFailed
			s.Search.Artist.Err = locales.StoreNotConnected()
			s.Search.Artist.ErrKind = ErrKindUnreachable
			s.Search.Artist.Switching = false
			s.Search.Artist.key = ""
		} else if s.Search.Artist.Status == SearchLoading {
			s.Search.Artist.Status = SearchIdle
			s.Search.Artist.Include = ""
			s.Search.Artist.Switching = false
			s.Search.Artist.key = ""
		} else {
			s.Search.Artist.Switching = false
			s.Search.Artist.key = ""
		}
		s.Search.Artist.More = PageIdle
		if s.Search.Artist.cache != nil {
			s.Search.Artist.cache.dropIf(func(string) bool { return true })
		}
		stripHitGroupResources(&s.Search.Artist.Albums)
		s.Search.Album.stopRead()
		if s.Search.Album.Status == SearchLoading && s.Search.Album.ID != "" {
			s.Search.Album.Status = SearchFailed
			s.Search.Album.Err = locales.StoreNotConnected()
		} else if s.Search.Album.Status == SearchLoading {
			s.Search.Album.Status = SearchIdle
		}
		if s.Search.Album.cache != nil {
			s.Search.Album.cache.dropIf(func(string) bool { return true })
		}
		s.Search.Album.Hit.Resource = nil
		s.Search.Album.Album.Resource = nil
		clear(s.Search.Album.items)
		clear(s.Search.Album.read)
		s.Search.Album.Run.Key = ""
		clear(s.Search.Starting)
		clear(s.Search.sent)
		clear(s.Search.gone)
		clear(s.Search.songWatch)
		s.Library.stopRead()
		s.Library.syncPolling = false
		if s.Library.Bulk.Open && s.Library.Bulk.Submitting {
			// Visible dialog is the active submit: keep Bulk.inFlight,
			// Bulk.Submitting, and Bulk.gen intact so the in-flight POST blocks
			// duplicate submits and cleanly dismisses this dialog upon return.
			s.Library.Bulk.Loading = false
			s.Library.Bulk.Preview = nil
		} else if s.Library.Bulk.Open {
			// Visible dialog is a preview (with or without an earlier submit
			// still inFlight in the background): invalidate old-DB preview,
			// surface disconnect + Retry, and bump gen so the returning old
			// submit only clears inFlight without dismissing this dialog.
			s.Library.Bulk.gen++
			s.Library.Bulk.Loading = false
			s.Library.Bulk.Submitting = false
			s.Library.Bulk.Preview = nil
			s.Library.Bulk.Err = locales.StoreNotConnected()
		}
		clear(s.Library.Added)
		clear(s.Library.Marks)
		clear(s.Library.Kept)
		clear(s.Library.appleRead)
		clear(s.Library.appleReadMarkGen)
		for i := range s.Library.Apple.Items {
			s.Library.Apple.Items[i].Resource = nil
		}
		s.Library.songReading = nil
		s.move = nil
		s.submittedBeforeSnap = nil
		s.markDirty(DirtySearch | DirtyArtist | DirtyAlbum | DirtyOmni | DirtyLibrary | DirtyActivity)
	} else if !enforceCursor {
		s.clearDeletedJobs()
	}
	if allowCursorReset || l.EventCursor > s.feedCursor {
		s.feedCursor = l.EventCursor
	}
	s.Counts = l.StatusCounts
	keep := map[string]*Job{}
	s.Jobs = s.Jobs[:0]
	for _, dj := range l.Downloads {
		var j *Job
		if !allowCursorReset {
			j = s.byID[dj.ID]
		}
		if j == nil {
			j = &Job{}
		} else if preserveNewer && j.stateCursor > l.EventCursor {
			if dj.Status != j.Status {
				subStatusCount(&s.Counts, dj.Status)
				addStatusCount(&s.Counts, j.Status)
			}
			j.seq = s.nextSeq
			s.nextSeq++
			keep[j.ID] = j
			s.Jobs = append(s.Jobs, j)
			continue
		}
		j.Job = dj
		j.seq = s.nextSeq
		s.nextSeq++
		j.stateCursor = l.EventCursor
		j.saveTerminalCounts(dj)
		s.pruneStaleTerminalItems(j, dj)
		j.recompute(s.now())
		keep[j.ID] = j
		s.Jobs = append(s.Jobs, j)
	}
	// An older snapshot can arrive after a successful submit. Keep that
	// row (and its open detail) until the stream catches up. A later
	// snapshot, or an explicit deletion, is authoritative again.
	for id := range s.submittedBeforeSnap {
		if keep[id] != nil {
			continue
		}
		if j := s.byID[id]; j != nil && !j.RecordOnly {
			keep[id] = j
			s.Jobs = append(s.Jobs, j)
			addStatusCount(&s.Counts, j.Status)
		}
	}
	s.submittedBeforeSnap = nil
	total := max(l.Total, l.StatusCounts.Total)
	var truncated bool
	if total > 0 {
		truncated = total > len(l.Downloads)
	} else {
		truncated = len(l.Downloads) >= client.SnapshotLimit
	}
	// On a non-truncated snapshot, l.Downloads lists every job that existed at
	// l.EventCursor, so any absent job with stateCursor > l.EventCursor was
	// created strictly after l.EventCursor and is not yet counted in
	// l.StatusCounts. On a truncated snapshot (>SnapshotLimit jobs),
	// l.StatusCounts already includes out-of-window older jobs, so we must not
	// re-add them to s.Counts (open out-of-window DetailID is preserved below).
	if preserveNewer && !truncated {
		for id, j := range s.byID {
			if keep[id] != nil || j == nil || j.RecordOnly {
				continue
			}
			if j.stateCursor > l.EventCursor {
				keep[id] = j
				s.Jobs = append(s.Jobs, j)
				addStatusCount(&s.Counts, j.Status)
			}
		}
	}
	s.sortJobs()
	for id, cancel := range s.followers {
		if keep[id] == nil && id != s.DetailID {
			cancel()
			delete(s.followers, id)
			delete(s.histories, id)
		}
	}
	var promotedDetail *Job
	var verifyOutOfWindowDetail string
	if s.DetailID != "" && keep[s.DetailID] == nil {
		if cur := s.byID[s.DetailID]; cur != nil {
			if cur.PreviewOnly {
				// promoteRecordDetail checks the download intent in the new
				// index before handing the preview over to the real run.
				keep[s.DetailID] = cur
				if cur.PreviewPromoting && cur.PreviewDBEpoch == s.dbEpoch {
					promotedDetail = s.LastRun(domain.ResourceRef{Kind: cur.ResourceKind, ID: cur.ResourceID})
				}
			} else if cur.RecordOnly {
				if real := s.LastRun(domain.ResourceRef{Kind: cur.ResourceKind, ID: cur.ResourceID}); real != nil {
					promotedDetail = real
				} else if !allowCursorReset {
					keep[s.DetailID] = cur
				}
			} else if truncated && !allowCursorReset {
				// Paginated snapshots only hold SnapshotLimit (200) runs; absence
				// from a truncated window does not prove the open detail was deleted.
				keep[s.DetailID] = cur
				if recovery {
					verifyOutOfWindowDetail = s.DetailID
				}
			}
		}
	}
	if !truncated && enforceCursor && !allowCursorReset {
		s.completeSnapshotSeq = s.snapshotSeq
		if l.EventCursor > s.completeSnapCursor {
			s.completeSnapCursor = l.EventCursor
		}
	}
	s.byID = keep
	if s.pinnedNowID != "" {
		if pinned := keep[s.pinnedNowID]; pinned == nil || pinned.Status != domain.JobRunning {
			s.pinnedNowID = ""
		}
	}
	s.runningValid = false
	for _, j := range s.RunningJobs() {
		s.noteJobLiveProgress(j)
	}
	s.batch.snapshot(keep, s.Count(TabActive))
	s.notifyBatch.snapshot(keep, s.Count(TabActive), s.notified)
	if promotedDetail != nil {
		s.promoteRecordDetail(promotedDetail)
	} else if s.DetailID != "" && keep[s.DetailID] == nil && (!truncated || allowCursorReset) {
		oldDetailID := s.DetailID
		s.DetailID = ""
		if cancel := s.followers[oldDetailID]; cancel != nil {
			cancel()
			delete(s.followers, oldDetailID)
			delete(s.histories, oldDetailID)
		}
	}
	for id := range s.Selection {
		if keep[id] == nil {
			delete(s.Selection, id)
		}
	}
	s.dirty.AllJobs = true
	s.markDirty(DirtyJobStatus)
	s.bumpAllRecordsChange()
	s.bumpJobs()
	rebindDetail := s.rebindDetailFollow
	s.rebindDetailFollow = false
	if (allowCursorReset || rebindDetail) && s.DetailID != "" {
		if detail := keep[s.DetailID]; detail != nil && !detail.RecordOnly {
			s.follow(detail, true)
		}
	}
	for _, j := range s.Jobs {
		if j.Status == domain.JobRunning {
			s.follow(j, false)
		}
	}
	if verifyOutOfWindowDetail != "" && s.client != nil {
		s.verifyOpenDetailAfterRecovery(verifyOutOfWindowDetail)
	}
	if allowCursorReset && s.client != nil {
		s.requeuePendingLinks()
	}
	return true
}

// verifyOpenDetailAfterRecovery reconciles an open detail that fell outside a
// truncated recovery snapshot window, removing it cleanly if the server now
// answers 404 or updating it if still present.
func (s *Store) verifyOpenDetailAfterRecovery(id string) {
	c, ctx, epoch, snapSeq := s.client, s.ctx, s.dbEpoch, s.snapshotSeq
	if c == nil || id == "" {
		return
	}
	go func() {
		d, err := c.Download(ctx, id)
		s.postEpoch(ctx, epoch, func() {
			if s.snapshotSeq != snapSeq || s.isJobDeleted(id) {
				return
			}
			if err != nil {
				var apiErr *client.APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
					s.remove(id)
				}
				return
			}
			s.applyDetailFrom(id, d, snapSeq)
		})
	}()
}

// ApplyMessage applies one decoded download feed SSE message (used by tests to
// drive the real SSE feed path without mocking Sync).
func (s *Store) ApplyMessage(m domain.DownloadFeedMessage) {
	s.applyMessage(m)
}

func (s *Store) applyMessage(m domain.DownloadFeedMessage) {
	dm := decodedFeedMsg{msg: m}
	if m.Type == "resource_updated" {
		dm.rec, dm.hasRec = decodeFeedResource(m)
	}
	s.applyDecodedMessage(dm)
}

func (s *Store) applyDecodedMessage(dm decodedFeedMsg) {
	s.beginNotifyBatch()
	defer s.endNotifyBatch()
	m := dm.msg
	staleFeed := m.EventID > 0 && s.feedCursor > 0 && m.EventID < s.feedCursor
	if m.EventID > s.feedCursor {
		s.feedCursor = m.EventID
	}
	staleUpsert := m.Type == "download_upserted" && m.Job != nil && m.EventID > 0 &&
		s.byID[m.Job.ID] != nil && s.byID[m.Job.ID].stateCursor > m.EventID
	countsChanged := false
	if !staleFeed {
		nextCounts := m.StatusCounts
		if staleUpsert {
			cur := s.byID[m.Job.ID]
			if cur.Status != m.Job.Status {
				subStatusCount(&nextCounts, m.Job.Status)
				addStatusCount(&nextCounts, cur.Status)
			}
		}
		if s.Counts != nextCounts {
			runningOrQueuedChanged := s.Counts.Running != nextCounts.Running || s.Counts.Queued != nextCounts.Queued
			s.Counts = nextCounts
			countsChanged = true
			// The final count can arrive on a deletion of an unseen run.
			s.batch.resetIfIdle(s.Count(TabActive))
			s.markDirty(DirtyJobs | DirtyJobStatus | DirtySummary | DirtyQueue)
			if runningOrQueuedChanged && (!s.Server.Read.IsZero() || s.Server.System != nil) {
				s.markServerDomainsDirty(DomainSystem)
				s.markDirty(DirtyServer)
			}
		}
	}
	switch m.Type {
	case "download_upserted":
		if m.Job != nil && !staleFeed && !staleUpsert {
			if j := s.upsert(*m.Job); j != nil && m.EventID > j.stateCursor {
				j.stateCursor = m.EventID
			}
			if m.Job.ResourceKind != "" && m.Job.ResourceID != "" {
				s.bumpRecordChange(domain.ResourceRef{Kind: m.Job.ResourceKind, ID: m.Job.ResourceID})
			}
		}
	case "download_deleted":
		s.remove(m.JobID)
	case "resource_updated":
		if dm.hasRec {
			ref := dm.rec.Ref
			if m.EventID > 0 && (staleFeed || m.EventID < s.Records.eventCursor[ref]) {
				break
			}
			if m.EventID > s.Records.eventCursor[ref] {
				if s.Records.eventCursor == nil {
					s.Records.eventCursor = map[domain.ResourceRef]int64{}
				}
				s.Records.eventCursor[ref] = m.EventID
			}
			s.applyDecodedResource(dm.rec)
		}
	case "resource_deleted":
		if m.ResourceKind != "" && m.ResourceID != "" {
			ref := domain.ResourceRef{Kind: m.ResourceKind, ID: m.ResourceID}
			if m.EventID > 0 && (staleFeed || m.EventID < s.Records.eventCursor[ref]) {
				break
			}
			if m.EventID > s.Records.eventCursor[ref] {
				if s.Records.eventCursor == nil {
					s.Records.eventCursor = map[domain.ResourceRef]int64{}
				}
				s.Records.eventCursor[ref] = m.EventID
			}
			s.forgetRecord(ref)
		}
	case "state_invalidated":
		if m.Invalidation != nil {
			s.applyStateInvalidation(*m.Invalidation)
		}
	}
	if countsChanged {
		s.notifyBatch.syncPartial(s.Count(TabActive))
	}
}

// upsert merges a job snapshot newer than what the store holds.
func (s *Store) upsert(dj domain.Job) *Job {
	return s.upsertWith(dj, false)
}

func isStaleNonTerminalUpdate(cur, next domain.Job) bool {
	if cur.Status.IsTerminal() && !next.Status.IsTerminal() {
		if !cur.UpdatedAt.IsZero() && !next.UpdatedAt.IsZero() && !next.UpdatedAt.After(cur.UpdatedAt) {
			return true
		}
		if cur.FinishedAt != nil && !next.UpdatedAt.IsZero() && !next.UpdatedAt.After(*cur.FinishedAt) {
			return true
		}
		if next.Status == domain.JobRunning && cur.StartedAt != nil && next.StartedAt != nil && next.StartedAt.Equal(*cur.StartedAt) {
			return true
		}
		if next.Status == domain.JobQueued && next.UpdatedAt.IsZero() && (!cur.UpdatedAt.IsZero() || cur.FinishedAt != nil) {
			return true
		}
		return false
	}
	if cur.Status == domain.JobRunning && next.Status == domain.JobQueued {
		if !cur.UpdatedAt.IsZero() && !next.UpdatedAt.IsZero() && !next.UpdatedAt.After(cur.UpdatedAt) {
			return true
		}
		if cur.StartedAt != nil && next.StartedAt == nil && (next.UpdatedAt.IsZero() || !next.UpdatedAt.After(cur.UpdatedAt)) {
			return true
		}
	}
	return false
}

func upsertAffectsStructure(old, next domain.Job) bool {
	if old.Status != domain.JobRunning || next.Status != domain.JobRunning {
		return true
	}
	timePtrEq := func(a, b *time.Time) bool {
		if a == nil || b == nil {
			return a == b
		}
		return a.Equal(*b)
	}
	return old.QueueOrder != next.QueueOrder ||
		!old.CreatedAt.Equal(next.CreatedAt) ||
		!timePtrEq(old.StartedAt, next.StartedAt) ||
		!timePtrEq(old.FinishedAt, next.FinishedAt) ||
		old.ResourceKind != next.ResourceKind ||
		old.ResourceID != next.ResourceID ||
		old.Type != next.Type ||
		old.Title != next.Title ||
		old.ArtistName != next.ArtistName ||
		old.CuratorName != next.CuratorName ||
		old.ArtworkURL != next.ArtworkURL ||
		old.MotionArtworkURL != next.MotionArtworkURL ||
		old.Storefront != next.Storefront ||
		old.Input != next.Input ||
		old.Error != next.Error ||
		old.TotalItems != next.TotalItems
}

func (s *Store) upsertWith(dj domain.Job, fromDetail bool) *Job {
	j, _ := s.upsertChecked(dj, fromDetail)
	return j
}

func (s *Store) upsertChecked(dj domain.Job, fromDetail bool) (*Job, bool) {
	if dj.ID != "" && s.isJobDeleted(dj.ID) {
		return nil, false
	}
	j := s.byID[dj.ID]
	structural := false
	var prevUpdatedAt time.Time
	hadPrev := false
	if j == nil {
		j = &Job{seq: s.nextSeq}
		s.nextSeq++
		s.byID[dj.ID] = j
		s.Jobs = append(s.Jobs, j)
		j.Job = dj
		s.sortJobs()
		structural = true
	} else {
		if isStaleNonTerminalUpdate(j.Job, dj) {
			return j, false
		}
		old := j.Job
		prevUpdatedAt = old.UpdatedAt
		hadPrev = true
		j.Job = dj
		structural = upsertAffectsStructure(old, dj)
	}
	j.saveTerminalCounts(dj)
	s.promoteRecordDetail(j)
	if s.pruneStaleTerminalItems(j, dj) {
		structural = true
	}
	j.recompute(s.now())
	if s.noteJobLiveProgress(j) {
		structural = true
	}
	s.markJobDirty(j.ID)
	if structural {
		s.markDirty(DirtyJobStatus)
		s.bumpJobs()
	} else {
		s.bumpJobProgress()
	}
	s.noteStatus(j, fromDetail)
	if j.Status == domain.JobRunning {
		s.follow(j, false)
	} else {
		s.unfollowUnlessNeeded(j.ID)
	}
	s.Queue.runFeedWith(s, j, false, hadPrev, prevUpdatedAt)
	return j, true
}

// promoteRecordDetail hands off an open synthetic RecordOnly or PreviewOnly
// detail view to a real job for the same resource, dropping the synthetic
// placeholder from s.byID and opening/following the real job.
func (s *Store) promoteRecordDetail(j *Job) bool {
	if j == nil || j.RecordOnly || j.ResourceKind == "" || j.ResourceID == "" {
		return false
	}
	synID := recordJobID(domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID})
	if s.DetailID == synID {
		delete(s.byID, synID)
		s.OpenDetail(j.ID)
		return true
	}
	if j.ResourceKind == domain.ResourceMusicVideo {
		prevID := videoPreviewJobID(j.ResourceID)
		if s.DetailID == prevID {
			if prev := s.byID[prevID]; prev != nil && prev.PreviewPromoting && prev.PreviewDBEpoch == s.dbEpoch && !j.Status.IsTerminal() {
				delete(s.byID, prevID)
				s.OpenDetail(j.ID)
				return true
			}
		}
	}
	return false
}

func (j *Job) saveTerminalCounts(dj domain.Job) {
	if dj.Status.IsTerminal() {
		j.termCounts = [4]int{dj.CompletedItems, dj.SkippedItems, dj.FailedItems, dj.CancelledItems}
	} else {
		j.termCounts = [4]int{}
	}
}

// pruneStaleTerminalItems drops a mid-run track snapshot when the overview feed
// or a reconnect snapshot already reports the job as terminal while its
// follower will not stay alive to deliver the remaining item events. Without
// this, recompute() would overwrite the backend's authoritative CompletedItems
// with the stale in-flight item counts, and WantTracks would skip refetching
// because len(j.Items) > 0.
func (s *Store) pruneStaleTerminalItems(j *Job, dj domain.Job) bool {
	if !dj.Status.IsTerminal() || len(j.Items) == 0 {
		return false
	}
	if j.ID == s.DetailID && s.followers[j.ID] != nil {
		return false
	}
	j.ensureHotSynced()
	sc := &j.hotAgg.statusCounts
	stale := j.hotAgg.litCount() < len(j.hot) ||
		dj.CompletedItems > sc[hotStatusCompleted] ||
		dj.SkippedItems > sc[hotStatusSkipped]+sc[hotStatusUnavailable] ||
		dj.FailedItems > sc[hotStatusFailed] ||
		dj.CancelledItems > sc[hotStatusCancelled]
	if !stale {
		return false
	}
	j.Items = nil
	j.itemsCursor = 0
	j.hot = nil
	j.itemIdx = nil
	j.finScratch = nil
	j.hotAgg = hotAgg{}
	j.hotItemsPtr = nil
	j.hotValid = false
	j.albumOK = false
	delete(s.tracksRead, j.ID)
	return true
}

func (s *Store) reconcileTerminalAfterUnfollow(j *Job) {
	if j == nil || !j.Status.IsTerminal() || len(j.Items) == 0 {
		return
	}
	dj := j.Job
	dj.CompletedItems = max(dj.CompletedItems, j.termCounts[0])
	dj.SkippedItems = max(dj.SkippedItems, j.termCounts[1])
	dj.FailedItems = max(dj.FailedItems, j.termCounts[2])
	dj.CancelledItems = max(dj.CancelledItems, j.termCounts[3])
	if s.pruneStaleTerminalItems(j, dj) {
		j.Job = dj
		j.recompute(s.now())
		s.markJobDirty(j.ID)
		s.markDirty(DirtyJobStatus)
		s.bumpJobs()
	}
}

func (s *Store) beginNotifyBatch() { s.notifyBatchDepth++ }

func (s *Store) endNotifyBatch() {
	if s.notifyBatchDepth > 0 {
		s.notifyBatchDepth--
	}
	s.flushNotifyBatchIfIdle()
}

func (s *Store) flushNotifyBatchIfIdle() {
	if s.notifyBatchDepth > 0 {
		return
	}
	sum, ok := s.notifyBatch.takeIfIdle(s.Count(TabActive))
	if ok && s.notifier != nil {
		s.notifier.BatchFinished(sum)
	}
}

// noteStatus records a job's lifecycle change for the sidebar batch and the
// queue-completion notification batch.
func (s *Store) noteStatus(j *Job, fromDetail bool) {
	s.batch.observe(j)
	s.batch.resetIfIdle(s.Count(TabActive))
	s.notifyBatch.observe(j, s.notified, fromDetail)
	s.flushNotifyBatchIfIdle()
}

// acceptJob handles a run returned by a write, never an older feed row.
// It reports whether the returned job was accepted (not rejected as a stale
// non-terminal snapshot behind a newer/terminal state already in the store).
func (s *Store) acceptJob(j domain.Job) (*Job, bool) {
	return s.acceptJobSince(j, 0)
}

// acceptJobSince is acceptJob fenced against any deletion recorded after
// sinceDelSeq (captured when the write request was initiated). A brand-new
// write started strictly after a prior deletion (e.g. a reused ID in tests)
// clears the older tombstone, whereas any delayed response from before the
// deletion is rejected.
func (s *Store) acceptJobSince(j domain.Job, sinceDelSeq uint64) (*Job, bool) {
	if j.ID != "" && s.isJobDeletedSince(j.ID, sinceDelSeq) {
		return nil, false
	}
	prev := s.byID[j.ID]
	if prev != nil && isStaleNonTerminalUpdate(prev.Job, j) {
		return prev, false
	}
	if j.ID != "" && s.deletedJobs != nil {
		delete(s.deletedJobs, j.ID)
	}
	hadPrev := prev != nil
	var prevStatus domain.JobStatus
	if hadPrev {
		prevStatus = prev.Status
	}
	if s.submittedBeforeSnap != nil && j.ID != "" {
		s.submittedBeforeSnap[j.ID] = struct{}{}
	}
	if !hadPrev {
		addStatusCount(&s.Counts, j.Status)
		s.markDirty(DirtyJobs | DirtyJobStatus | DirtySummary | DirtyQueue)
	} else if prevStatus != j.Status {
		subStatusCount(&s.Counts, prevStatus)
		addStatusCount(&s.Counts, j.Status)
		s.markDirty(DirtyJobs | DirtyJobStatus | DirtySummary | DirtyQueue)
	}
	cur, accepted := s.upsertChecked(j, false)
	if !accepted {
		// Defensive rollback if upsertChecked ever rejects after pre-check.
		if !hadPrev {
			subStatusCount(&s.Counts, j.Status)
		} else if prevStatus != j.Status {
			subStatusCount(&s.Counts, j.Status)
			addStatusCount(&s.Counts, prevStatus)
		}
		return cur, false
	}
	return cur, true
}

// LoadJob ensures job id is present in the store, fetching GET /downloads/{id}
// once when it is not yet in the in-memory snapshot (for example during cold
// start or for an older job outside the snapshot window). Returns false without
// calling then if the store has no client yet.
func (s *Store) LoadJob(id string, then func(found bool)) bool {
	return s.loadJob(id, func(j *Job, _ error) {
		if then != nil {
			then(j != nil)
		}
	})
}

// loadJob gives route and queue callers the same snapshot and epoch checks.
// Only the queue owns paginated rows and reports a failed fetch to the user.
func (s *Store) loadJob(id string, then func(*Job, error)) bool {
	if id == "" || s.isJobDeleted(id) {
		then(nil, nil)
		return true
	}
	if j := s.Job(id); j != nil {
		then(j, nil)
		return true
	}
	if s.client == nil || s.ctx == nil {
		return false
	}
	c, ctx, epoch, snapSeq := s.client, s.ctx, s.dbEpoch, s.snapshotSeq
	go func() {
		d, err := c.Download(ctx, id)
		s.post(func() {
			s.runObserved(func() {
				// Always settle a pending route, even after the DB or connection changes.
				if ctx.Err() != nil || s.dbEpoch != epoch {
					then(nil, nil)
					return
				}
				if err == nil && d.Job.ID == id {
					s.applyDetailFrom(id, d, snapSeq)
				}
				then(s.Job(id), err)
			})
		})
	}()
	return true
}

func addStatusCount(c *domain.JobStatusCounts, status domain.JobStatus) {
	c.Total++
	switch status {
	case domain.JobQueued:
		c.Queued++
	case domain.JobRunning:
		c.Running++
	case domain.JobCompleted:
		c.Completed++
	case domain.JobFailed:
		c.Failed++
	case domain.JobCancelled:
		c.Cancelled++
	}
}

func subStatusCount(c *domain.JobStatusCounts, status domain.JobStatus) {
	if c.Total > 0 {
		c.Total--
	}
	switch status {
	case domain.JobQueued:
		if c.Queued > 0 {
			c.Queued--
		}
	case domain.JobRunning:
		if c.Running > 0 {
			c.Running--
		}
	case domain.JobCompleted:
		if c.Completed > 0 {
			c.Completed--
		}
	case domain.JobFailed:
		if c.Failed > 0 {
			c.Failed--
		}
	case domain.JobCancelled:
		if c.Cancelled > 0 {
			c.Cancelled--
		}
	}
}

func (s *Store) remove(id string) {
	s.markJobDeleted(id)
	delete(s.submittedBeforeSnap, id)
	j := s.byID[id]
	if j == nil {
		s.bumpAllRecordsChange()
		s.Queue.invalidateStationReads(s)
		s.batch.forget(id)
		s.batch.resetIfIdle(s.Count(TabActive))
		if !s.Queue.runGone(s, id) && s.Queue.open {
			s.Queue.count(s)
		}
		s.notifyBatch.remove(id)
		s.flushNotifyBatchIfIdle()
		return
	}
	if j.ResourceID == "" {
		s.Queue.invalidateStationReads(s)
	}
	s.Queue.runFeed(s, j, true)
	delete(s.byID, id)
	if j.ResourceKind != "" && j.ResourceID != "" {
		ref := domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
		s.bumpRecordChange(ref)
		if m, ok := s.Records.marks[ref]; ok && m.ActiveJobID == id {
			m.ActiveJobID = ""
			s.Records.marks[ref] = m
		}
	}
	s.batch.forget(id)
	s.batch.resetIfIdle(s.Count(TabActive))
	s.notifyBatch.remove(id)
	s.Search.gone[id] = true
	delete(s.Selection, id)
	delete(s.notified, id)
	if cancel := s.followers[id]; cancel != nil {
		cancel()
		delete(s.followers, id)
		delete(s.histories, id)
	}
	if s.DetailID == id {
		s.DetailID = ""
	}
	for i, x := range s.Jobs {
		if x == j {
			s.Jobs = append(s.Jobs[:i], s.Jobs[i+1:]...)
			break
		}
	}
	s.markJobDirty(id)
	s.markDirty(DirtyJobStatus | DirtySearch)
	s.bumpJobs()
	s.flushNotifyBatchIfIdle()
}

// sortJobs orders the jobs newest first; jobs created together keep the
// order they were submitted in, as the backend lists them.
func (s *Store) sortJobs() {
	sort.SliceStable(s.Jobs, func(a, b int) bool {
		ja, jb := s.Jobs[a], s.Jobs[b]
		if !ja.CreatedAt.Equal(jb.CreatedAt) {
			return ja.CreatedAt.After(jb.CreatedAt)
		}
		return ja.seq < jb.seq
	})
}

func (s *Store) applyDetail(id string, d client.DownloadDetail) {
	s.applyDetailFrom(id, d, s.snapshotSeq)
}

func (s *Store) applyDetailFrom(id string, d client.DownloadDetail, startedSnapSeq uint64) {
	if (id != "" && s.isJobDeleted(id)) || (d.Job.ID != "" && s.isJobDeleted(d.Job.ID)) {
		return
	}
	if s.byID[id] == nil {
		if s.completeSnapshotSeq > startedSnapSeq {
			return
		}
		if d.EventCursor > 0 && s.completeSnapCursor > 0 && d.EventCursor <= s.completeSnapCursor {
			return
		}
	}
	s.beginNotifyBatch()
	defer s.endNotifyBatch()
	j := s.byID[id]
	staleJob := j != nil && d.EventCursor > 0 && j.stateCursor > d.EventCursor
	staleItems := j != nil && d.EventCursor > 0 && j.itemsCursor > d.EventCursor && len(j.Items) > 0
	if j == nil {
		j = s.upsertWith(d.Job, true)
		if j == nil {
			return
		}
	} else if !staleJob && !isStaleNonTerminalUpdate(j.Job, d.Job) {
		j.Job = d.Job
	}
	if !staleItems {
		j.Items = append(j.Items[:0], d.Items...)
		sort.SliceStable(j.Items, func(a, b int) bool { return j.Items[a].Index < j.Items[b].Index })
		j.Hooks = d.Hooks
		if d.EventCursor > j.snapshotCursor {
			j.snapshotCursor = d.EventCursor
		}
		if d.EventCursor > j.itemsCursor {
			j.itemsCursor = d.EventCursor
		}
	}
	if d.EventCursor > j.stateCursor {
		j.stateCursor = d.EventCursor
	}
	j.rebuildHot()
	j.finishRecompute(s.now())
	s.noteJobLiveProgress(j)
	s.noteStatus(j, true)
	s.markJobDirty(j.ID)
	s.markDirty(DirtyJobStatus)
	for _, it := range j.Items {
		s.markItemDirty(j.ID, it.ID)
	}
	s.bumpJobs()
}

// logActivity puts a in the job's activity log in its event's place,
// newest first, unless the log has that event: the live stream and a
// replay from the start, which can follow it, arrive interleaved.
func (j *Job) logActivity(a Activity) bool {
	i := sort.Search(len(j.Activity), func(i int) bool { return j.Activity[i].id <= a.id })
	if i < len(j.Activity) && j.Activity[i].id == a.id {
		return false
	}
	if i >= maxActivity {
		return false
	}
	j.Activity = slices.Insert(j.Activity, i, a)
	if len(j.Activity) > maxActivity {
		j.Activity = j.Activity[:maxActivity]
	}
	return true
}

func decodeJobEvent(id string, e domain.Event) decodedJobEvent {
	de := decodedJobEvent{ev: e}
	if len(e.Payload) == 0 {
		return de
	}
	if e.ItemID != "" {
		var it domain.JobItem
		if json.Unmarshal(e.Payload, &it) == nil && it.ID != "" {
			de.item = &it
		}
		return de
	}
	switch e.Type {
	case domain.EventJobQueued, domain.EventJobStarted, domain.EventJobRetried,
		domain.EventJobRecovered, domain.EventJobMoved, domain.EventResolvedInput,
		domain.EventJobFinished, domain.EventJobFailed, domain.EventJobCancelled:
		var dj domain.Job
		if json.Unmarshal(e.Payload, &dj) == nil && dj.ID == id {
			de.job = &dj
		}
	}
	return de
}

// ApplyEvent applies one decoded job SSE event to job id (used by tests to
// drive the real SSE fast path without mocking Sync).
func (s *Store) ApplyEvent(id string, e domain.Event) {
	s.applyEvent(id, e)
}

func (s *Store) applyEvent(id string, e domain.Event) {
	s.applyDecodedEvent(id, decodeJobEvent(id, e))
}

func (s *Store) applyDecodedEvent(id string, de decodedJobEvent) {
	one := [1]decodedJobEvent{de}
	s.applyDecodedEvents(id, one[:])
}

func (s *Store) applyDecodedEvents(id string, batch []decodedJobEvent) {
	j := s.byID[id]
	if j == nil || len(batch) == 0 {
		return
	}
	s.beginNotifyBatch()
	defer s.endNotifyBatch()
	var now time.Time
	itemsMutated := false
	metaChanged := false
	hookFileUpdated := false
	prevPhase := j.Phase()
	for _, de := range batch {
		e := de.ev
		if text, kind, ok := describe(j, e); ok {
			if j.logActivity(Activity{At: e.CreatedAt, Text: text, Kind: kind, id: e.ID, event: e, hasEvent: true}) {
				s.markDirty(DirtyActivity)
			}
		}
		if e.ID <= j.snapshotCursor || len(e.Payload) == 0 {
			continue // history older than the snapshot the store holds
		}
		if e.Type == domain.EventHookFileUpdated {
			hookFileUpdated = true
		}
		if e.ItemID != "" {
			if de.item == nil {
				continue
			}
			if e.ID > j.stateCursor {
				j.stateCursor = e.ID
			}
			if e.ID > j.itemsCursor {
				j.itemsCursor = e.ID
			}
			added, meta := j.applyItemHot(*de.item)
			if j.Status == domain.JobRunning {
				if now.IsZero() {
					now = s.now()
				}
				j.rate.AddWork(now, j.workFromHot())
			}
			s.markItemDirty(id, de.item.ID)
			itemsMutated = true
			if added || meta {
				metaChanged = true
			}
			continue
		}
		if de.job != nil {
			if e.ID > 0 && j.stateCursor > e.ID {
				continue
			}
			if e.ID > j.stateCursor {
				j.stateCursor = e.ID
			}
			if now.IsZero() {
				now = s.now()
			}
			// Per-run milestone events omit read-only API projections. Keep
			// the last coverage until the overview or detail refresh arrives.
			coverage := j.AlbumProgress
			j.Job = *de.job
			if j.AlbumProgress == nil {
				j.AlbumProgress = coverage
			}
			j.recompute(now)
			s.noteJobLiveProgress(j)
			prevPhase = j.Phase()
			s.markJobDirty(id)
			s.markDirty(DirtyJobStatus)
			s.bumpJobs()
			s.noteStatus(j, false)
			itemsMutated = false
			metaChanged = false
		}
	}
	if itemsMutated {
		if now.IsZero() {
			now = s.now()
		}
		j.finishRecomputeBatch(now)
		nowSwitched := s.noteJobLiveProgress(j)
		// Non-terminal track stage changes wake per-job/per-item watchers;
		// only escalate to global DirtyJobStatus on terminal/meta changes,
		// when the aggregate job phase pill changes, or when smart hero focus
		// switches onto a newly progressing job.
		if metaChanged || nowSwitched || j.Phase() != prevPhase {
			s.markDirty(DirtyJobStatus)
		}
		if nowSwitched {
			s.markDirty(DirtySummary)
			s.bumpJobs()
		} else if j.Status == domain.JobRunning {
			s.bumpJobProgress()
		} else {
			s.bumpJobs()
		}
	}
	if hookFileUpdated {
		if p := &s.Search.Album; p.ID != "" && ((j.ResourceID != "" && p.Kind() == j.ResourceKind && p.ID == j.ResourceID) || id == s.DetailID) {
			s.invalidateAlbumRun()
		}
	}
}

func itemStatusIsTerminal(st domain.ItemStatus) bool {
	return hotOutcomeRank[encodeHotStatus(st)] >= 0
}

func itemMetaChanged(prev, next domain.JobItem) bool {
	if prev.Status != next.Status && (itemStatusIsTerminal(prev.Status) || itemStatusIsTerminal(next.Status)) {
		return true
	}
	if prev.Codec != next.Codec ||
		prev.QualityLabel != next.QualityLabel ||
		prev.BitDepth != next.BitDepth ||
		prev.SampleRate != next.SampleRate ||
		prev.Bitrate != next.Bitrate ||
		prev.OutputPath != next.OutputPath ||
		prev.Title != next.Title ||
		prev.Error != next.Error ||
		prev.Attempt != next.Attempt {
		return true
	}
	if prev.ALACDamage.HasDamage() != next.ALACDamage.HasDamage() ||
		prev.ALACDamage.HasEscapeDamage() != next.ALACDamage.HasEscapeDamage() ||
		prev.ALACDamage.IsRemoteRepaired() != next.ALACDamage.IsRemoteRepaired() {
		return true
	}
	if prev.CodecFallback.HasFallback() != next.CodecFallback.HasFallback() ||
		prev.CodecFallback.IsLossyDowngrade() != next.CodecFallback.IsLossyDowngrade() ||
		(prev.CodecFallback != nil && next.CodecFallback != nil && prev.CodecFallback.ActualCodec != next.CodecFallback.ActualCodec) {
		return true
	}
	if (prev.WaitNotice == nil) != (next.WaitNotice == nil) {
		return true
	}
	if prev.WaitNotice != nil && next.WaitNotice != nil && prev.WaitNotice.Code != next.WaitNotice.Code {
		return true
	}
	return false
}

// Tab is a filter of the queue.
type Tab int

// Queue tabs, in the order the queue shows them; the zero value, All, is
// the one it opens on.
const (
	TabAll Tab = iota
	TabActive
	TabDone
	TabFailed
)

// Matches reports whether j belongs on tab t.
func (t Tab) Matches(j *Job) bool {
	switch t {
	case TabActive:
		return j.Status == domain.JobQueued || j.Status == domain.JobRunning
	case TabDone:
		return j.Status == domain.JobCompleted
	case TabFailed:
		return j.Status == domain.JobFailed || j.Status == domain.JobCancelled
	}
	return true
}

// Count is the backend's count of the jobs on tab t.
func (s *Store) Count(t Tab) int {
	c := s.Counts
	switch t {
	case TabActive:
		localActive := 0
		for _, j := range s.Jobs {
			if j.Status == domain.JobQueued || j.Status == domain.JobRunning {
				localActive++
			}
		}
		return max(c.Queued+c.Running, localActive)
	case TabDone:
		return c.Completed
	case TabFailed:
		return c.Failed + c.Cancelled
	}
	return c.Total
}

// Filter returns the jobs on tab t whose title, artist or link contains
// query (any case), newest first.
func (s *Store) Filter(t Tab, query string) []*Job {
	var out []*Job
	for _, j := range s.Jobs {
		if t.Matches(j) && matchQuery(j, query) {
			out = append(out, j)
		}
	}
	return out
}

func jobHasLiveProgress(j *Job) bool {
	if j == nil || j.Status != domain.JobRunning {
		return false
	}
	if j.Progress > 0 || j.Done() > 0 || j.Transferred() > 0 {
		return true
	}
	down, dec := j.ActiveCounts()
	if down > 0 || dec > 0 {
		return true
	}
	if j.hotOK() {
		sc := &j.hotAgg.statusCounts
		return sc[hotStatusRemuxing]+sc[hotStatusTagging]+sc[hotStatusSaving] > 0
	}
	for i := range j.Items {
		switch j.Items[i].Status {
		case domain.ItemDownloading, domain.ItemDecrypting, domain.ItemRemuxing, domain.ItemTagging, domain.ItemSaving:
			return true
		}
	}
	return false
}

// noteJobLiveProgress stamps the first-seen sequence when a running job gains
// real download/transfer progress. It returns true only when that transition
// displaces a currently cached 0%-progress auto-selected Now() job.
func (s *Store) noteJobLiveProgress(j *Job) bool {
	if j == nil {
		return false
	}
	if j.Status != domain.JobRunning {
		j.firstProgressSeq = 0
		return false
	}
	if j.firstProgressSeq == 0 && jobHasLiveProgress(j) {
		s.nextProgressSeq++
		j.firstProgressSeq = s.nextProgressSeq
		if s.pinnedNowID == "" && s.nowValid && s.nowCache != nil && s.nowCache != j && !jobHasLiveProgress(s.nowCache) {
			s.nowValid = false
			s.summaryValid = false
			return true
		}
	}
	return false
}

// FocusNow pins jobID as the queue hero while it remains running. Passing ""
// clears the manual pin and returns to smart auto-selection.
func (s *Store) FocusNow(jobID string) {
	if jobID != "" {
		j := s.byID[jobID]
		if j == nil || j.Status != domain.JobRunning {
			return
		}
	}
	if s.pinnedNowID == jobID {
		return
	}
	s.pinnedNowID = jobID
	s.nowValid = false
	s.summaryValid = false
	s.markDirty(DirtyJobStatus | DirtySummary)
	s.bumpJobs()
}

// StepNow cycles the queue hero focus across RunningJobs() by delta (+1 / -1).
func (s *Store) StepNow(delta int) {
	running := s.RunningJobs()
	if len(running) < 2 || delta == 0 {
		return
	}
	cur := s.Now()
	idx := 0
	for i, j := range running {
		if cur != nil && j.ID == cur.ID {
			idx = i
			break
		}
	}
	next := (idx + delta) % len(running)
	if next < 0 {
		next += len(running)
	}
	s.FocusNow(running[next].ID)
}

// Now returns the running job focused in the queue hero: a valid manual focus
// pin when set, otherwise the earliest running job with real download progress
// (or active transfer work), falling back to the earliest-started running job
// (matching backend claim order).
func (s *Store) Now() *Job {
	if s.nowValid && s.nowVer == s.jobsVer {
		return s.nowCache
	}
	var now *Job
	if s.pinnedNowID != "" {
		if j := s.byID[s.pinnedNowID]; j != nil && j.Status == domain.JobRunning {
			now = j
		} else {
			s.pinnedNowID = ""
		}
	}
	if now == nil {
		running := s.RunningJobs()
		var bestProg *Job
		for _, j := range running {
			if !jobHasLiveProgress(j) {
				continue
			}
			if bestProg == nil {
				bestProg = j
				continue
			}
			aSeq, bSeq := j.firstProgressSeq, bestProg.firstProgressSeq
			if aSeq > 0 && bSeq > 0 {
				if aSeq < bSeq {
					bestProg = j
				}
			} else if aSeq > 0 && bSeq == 0 {
				bestProg = j
			} else if aSeq == 0 && bSeq == 0 && startedBefore(j, bestProg) {
				bestProg = j
			}
		}
		if bestProg != nil {
			now = bestProg
		} else if len(running) > 0 {
			now = running[0]
		}
	}
	s.nowVer, s.nowValid, s.nowCache = s.jobsVer, true, now
	return now
}

func startedAt(j *Job) time.Time {
	if j.StartedAt != nil {
		return *j.StartedAt
	}
	return j.CreatedAt
}

// Summary is what the tray and the menu bar panel show.
type Summary struct {
	Running, Queued int
	// TracksDone and TracksTotal count the tracks of the running jobs.
	TracksDone, TracksTotal int
	// Progress is the weighted progress of the running jobs' tracks.
	Progress float64
	// FailedToday and CompletedToday count the records (and station runs)
	// whose latest run since local midnight failed or completed, and
	// TracksToday the tracks those completed runs wrote: a record
	// downloaded again counts once.
	FailedToday                 int
	CompletedToday, TracksToday int
	// Now is the job the "downloading now" card shows, or nil.
	Now *Job
}

// Summary sums up the jobs the store knows. It uses a two-level cache:
// the cold structural base (queued/today counts and running job pointers)
// rebuilds only on jobsVer or midnight changes, while running track progress
// ticks (progressVer) recompute in O(Running) with zero allocations.
func (s *Store) Summary() Summary {
	now := s.now()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if s.summaryValid && s.summaryVer == s.jobsVer && s.summaryProgressVer == s.progressVer && s.summaryMidnight.Equal(midnight) {
		return s.summaryCache
	}
	if !s.summaryBaseValid || s.summaryBaseVer != s.jobsVer || !s.summaryBaseMidnight.Equal(midnight) {
		s.rebuildSummaryBase(midnight)
	}
	sum := s.summaryBase
	weighted := 0.0
	for _, j := range s.summaryRunning {
		sum.TracksDone += j.Done()
		sum.TracksTotal += j.TotalItems
		weighted += j.Progress * float64(max(j.TotalItems, 1))
	}
	if sum.TracksTotal > 0 {
		sum.Progress = weighted / float64(sum.TracksTotal)
	}
	sum.Now = s.Now()
	s.summaryVer = s.jobsVer
	s.summaryProgressVer = s.progressVer
	s.summaryMidnight = midnight
	s.summaryValid = true
	s.summaryCache = sum
	return sum
}

func (s *Store) rebuildSummaryBase(midnight time.Time) {
	var base Summary
	clear(s.summaryRunning)
	s.summaryRunning = s.summaryRunning[:0]
	var today []*Job
	var todayIdx map[targetKey]int
	for _, j := range s.Jobs {
		switch j.Status {
		case domain.JobRunning:
			base.Running++
			s.summaryRunning = append(s.summaryRunning, j)
		case domain.JobQueued:
			base.Queued++
		case domain.JobFailed, domain.JobCompleted:
			if j.FinishedAt == nil || j.FinishedAt.Before(midnight) {
				continue
			}
			at := -1
			if len(today) >= 8 {
				if todayIdx == nil {
					todayIdx = make(map[targetKey]int, len(today)+8)
					for i, k := range today {
						todayIdx[k.targetKey()] = i
					}
				}
				if i, ok := todayIdx[j.targetKey()]; ok {
					at = i
				}
			} else {
				for i, k := range today {
					if sameTarget(j, k) {
						at = i
						break
					}
				}
			}
			switch {
			case at < 0:
				if todayIdx != nil {
					todayIdx[j.targetKey()] = len(today)
				}
				today = append(today, j)
			case j.FinishedAt.After(*today[at].FinishedAt):
				today[at] = j
			}
		}
	}
	for _, j := range today {
		if j.Status == domain.JobFailed {
			base.FailedToday++
		} else {
			base.CompletedToday++
			base.TracksToday += j.CompletedItems
		}
	}
	s.summaryBaseVer = s.jobsVer
	s.summaryBaseMidnight = midnight
	s.summaryBaseValid = true
	s.summaryBase = base
}

// Select makes id the only selected job; with extend it toggles id instead.
func (s *Store) Select(id string, extend bool) {
	if !extend {
		clear(s.Selection)
		s.Selection[id] = true
		s.markDirty(DirtyJobs | DirtyJobStatus)
		return
	}
	if s.Selection[id] {
		delete(s.Selection, id)
	} else {
		s.Selection[id] = true
	}
	s.markDirty(DirtyJobs | DirtyJobStatus)
}

// ClearSelection selects nothing.
func (s *Store) ClearSelection() {
	if len(s.Selection) > 0 {
		clear(s.Selection)
		s.markDirty(DirtyJobs | DirtyJobStatus)
	}
}

// Selected returns the selected jobs, newest first.
func (s *Store) Selected() []*Job {
	var out []*Job
	for _, j := range s.Jobs {
		if s.Selection[j.ID] {
			out = append(out, j)
		}
	}
	return out
}
