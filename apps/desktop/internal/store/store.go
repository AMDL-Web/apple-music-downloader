// Package store holds the desktop app's state: the job list as the backend
// reports it, the tracks of the jobs being followed, the connection, the
// selection and the link field. Every field is read and changed on the UI
// thread; background work hands its results over through the post function
// the store was made with, which runs them there and redraws.
package store

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"amdl/apps/desktop/internal/shellcache"
	"amdl/apps/desktop/locales"
	"amdl/internal/browserturn"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// sseCoalesceInterval bounds how frequently SSE updates trigger UI redraws
// (~30 Hz cap) and coalesces rapid back-to-back stage transitions so brief
// intermediate states do not flash on screen.
const sseCoalesceInterval = 33 * time.Millisecond

// tracksConcurrency bounds background GET /downloads/{id} calls launched by
// WantTracks when scrolling rapidly through completed queue rows.
const tracksConcurrency = 4

type queueRowsCacheEntry struct {
	jobsVer  uint64
	queueVer uint64
	rows     []QueueRow
	more     bool
	valid    bool
}

type decodedFeedMsg struct {
	msg    domain.DownloadFeedMessage
	rec    Record
	hasRec bool
}

type decodedJobEvent struct {
	ev   domain.Event
	item *domain.JobItem
	job  *domain.Job
}

type sseBatchKind uint8

const (
	sseBatchFeed sseBatchKind = iota
	sseBatchJob
)

// sseBatchItem is one queued entry in the store-wide SSE coalescing batcher.
// Feed messages and per-job events share a single 33ms timer so N concurrent
// active downloads coalesce into at most one UI-thread commit per window while
// preserving each stream's cancellation context and database epoch fence.
type sseBatchItem struct {
	kind  sseBatchKind
	ctx   context.Context
	epoch uint64
	jobID string
	feed  decodedFeedMsg
	event decodedJobEvent
}

// sseBatcher coalesces decoded SSE items off the UI thread with trailing-edge
// delivery (~30 Hz cap during bursts). Deferring delivery by one coalesce
// window lets rapid back-to-back stage transitions (such as a brief wait
// immediately followed by the active stage) collapse into a single UI update
// instead of flashing the transient state for one full coalesce interval.
type sseBatcher[T any] struct {
	interval time.Duration
	deliver  func([]T)

	mu      sync.Mutex
	pending []T
	timer   *time.Timer
	stopped bool
}

func newSSEBatcher[T any](interval time.Duration, deliver func([]T)) *sseBatcher[T] {
	return &sseBatcher[T]{interval: interval, deliver: deliver}
}

func (b *sseBatcher[T]) push(item T) {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	b.pending = append(b.pending, item)
	if b.timer == nil {
		b.timer = time.AfterFunc(b.interval, b.flush)
	}
	b.mu.Unlock()
}

func (b *sseBatcher[T]) flush() {
	b.mu.Lock()
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.stopped || len(b.pending) == 0 {
		b.pending = nil
		b.mu.Unlock()
		return
	}
	batch := b.pending
	b.pending = nil
	// Deliver under the lock: a snapshot, detail or state change calls flush
	// and then posts itself, so it must not overtake a timer flush that has
	// already taken older items but not yet handed them over.
	b.deliver(batch)
	b.mu.Unlock()
}

func (b *sseBatcher[T]) stop() {
	b.mu.Lock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.pending = nil
	b.mu.Unlock()
}

// Notifier hears about download batches that finished while the app watched.
type Notifier interface {
	// BatchFinished is called once when the active download queue becomes idle
	// after at least one observed job reached completed or failed.
	BatchFinished(summary BatchSummary)
}

// Store is the app's state. Use it only on the UI thread.
type Store struct {
	post      func(func())
	quietPost func(func() bool)
	notifier  Notifier
	now       func() time.Time
	// after runs a function once a pause is over (SetAfter).
	after func(time.Duration, func())

	client         *client.Client
	lastClientBase string
	ctx            context.Context
	cancel         context.CancelFunc
	// AutoRestart restarts the backend as soon as a saved key waits for a
	// restart: set while the app runs the backend itself.
	AutoRestart bool

	// Conn is the job feed's connection, and ConnChanged when it last
	// changed phase.
	Conn        client.ConnState
	ConnChanged time.Time
	// LastLive is when the feed was last known to be live: the age of what
	// an offline view shows.
	LastLive time.Time
	// Loaded is set once the first snapshot arrived, with the queue's first
	// lists and counts; snapshotIn once the snapshot did.
	Loaded     bool
	snapshotIn bool

	// Jobs are newest first, as the backend lists them.
	Jobs []*Job
	byID map[string]*Job
	// move is the queue move waiting for its answer, numbered by moveGen.
	move    *queueMove
	moveGen int
	// Counts are the backend's status counts over all jobs, which can be
	// more than Jobs holds.
	Counts domain.JobStatusCounts

	// Selection holds the ids of the selected jobs.
	Selection map[string]bool
	// DetailID is the job the detail screen shows, or "".
	DetailID string

	// Omni is home's link and search field.
	Omni Omnibox
	// Search is the catalog search for the words in Omni.
	Search Search
	// Records are the newest marks of amdl's records and the disk check.
	Records Records
	// Queue is what the queue lists below Up next: records and station runs.
	Queue QueueList
	// Library is the Library screen: Apple Music.s library.
	Library Library
	// Notice is the latest message for a toast, or zero.
	Notice Notice
	// HookTests are the webhooks' last tests, by name.
	HookTests        map[string]HookTest
	hookWrites       map[string]uint64
	hookRevision     uint64
	ruleWrites       map[string]uint64
	ruleRevision     uint64
	rulesStaleWrites bool
	// Server is the backend's health, resources and settings in effect, for
	// Settings and the tray panel.
	Server Server
	// Config is the backend's runtime configuration, which Settings edits.
	Config Config
	// Login is the Apple Music sign-in Settings runs.
	Login Login
	// AccountSubs caches Apple Music subscription probes per account ID.
	AccountSubs map[string]AccountSubState
	requestSeq  uint64 // survives removal and reuse of a resource key
	// DeviceSlots holds the state of the "Manage Devices" dialog.
	DeviceSlots DeviceSlotsState
	// Upgrades holds backend-hosted major-upgrade migration tools.
	Upgrades      UpgradesState
	Themes        ThemesState
	DRM           DRMState
	Cloud         *CloudLibrary
	CloudActivity CloudActivity
	Recognize     RecognizeState
	Replay        ReplayState
	onReplay      func(uint64)
	// accountOps counts the account changes waiting for their answer.
	accountOps          int
	librarySyncEnabling bool
	librarySyncSeq      uint64
	// A poll started before a completed account change cannot publish its
	// snapshot, even if the mutation has already left accountOps.
	accountsVersion uint64
	// accountsRead is when the accounts were last read, by WatchAccounts or
	// the server's state; accountsReading is set while a read is out.
	accountsRead             time.Time
	accountsReading          bool
	accountsDirty            bool
	accountsInvSeq           uint64
	accountsConfirmed        bool
	accountsPendingReconfirm bool
	accountsFailCount        int
	accountsRetryAt          time.Time
	wrapperConfirmed         bool
	wrapperPendingReconfirm  bool
	systemConfirmed          bool
	systemPendingReconfirm   bool
	themesConfirmed          bool
	shellHydrated            shellcache.ScopeSnapshot
	shellSnapshotSink        func(shellcache.ScopeSnapshot)
	everLive                 bool
	feedLive                 bool

	nextSeq             int
	connGen             uint64
	resetGen            uint64
	rebindDetailFollow  bool
	dbEpoch             uint64
	dbEpochAtomic       atomic.Uint64
	artistMultiInclude  artistMultiIncludeCap
	snapshotSeq         uint64
	completeSnapshotSeq uint64
	completeSnapCursor  int64
	feedCursor          int64
	followers           map[string]context.CancelFunc
	sseBatch            *sseBatcher[sseBatchItem]
	// histories names the jobs whose follower read their events from the
	// first one, for the activity log.
	histories map[string]bool
	notified  map[string]domain.JobStatus
	// tracksRead names the jobs whose tracks WantTracks read.
	tracksRead map[string]bool
	tracksSem  chan struct{}

	// Monotonic versions and derived per-frame caches (UI-thread only).
	// jobsVer advances on structural job/queue/record changes; progressVer
	// advances on running-job track progress ticks without invalidating
	// structural caches (Finished, Queued, Now, QueueRows, Summary cold base).
	jobsVer             uint64
	progressVer         uint64
	queueVer            uint64
	tabQueueVer         [TabFailed + 1]uint64
	finishedVer         uint64
	finishedValid       bool
	finishedCache       []*Job
	queuedVer           uint64
	queuedValid         bool
	queuedCache         []*Job
	runningVer          uint64
	runningValid        bool
	runningCache        []*Job
	nowVer              uint64
	nowValid            bool
	nowCache            *Job
	pinnedNowID         string
	nextProgressSeq     uint64
	batch               downloadBatch
	notifyBatch         notifyBatch
	notifyBatchDepth    int
	summaryBaseVer      uint64
	summaryBaseMidnight time.Time
	summaryBaseValid    bool
	summaryBase         Summary
	summaryRunning      []*Job
	summaryVer          uint64
	summaryProgressVer  uint64
	summaryMidnight     time.Time
	summaryValid        bool
	summaryCache        Summary
	queueRowsCache      [TabFailed + 1]queueRowsCacheEntry

	dirty                DirtyDelta
	postObserver         func(func())
	pendingDirectSubmits []directSubmitRequest
	// A non-nil set tracks accepted jobs while a feed snapshot can still
	// replace the list. It belongs to this connection attempt only.
	submittedBeforeSnap map[string]struct{}
	// deletedJobs tombstones job IDs removed via download_deleted or absent
	// from a complete non-truncated snapshot (bounded FIFO) along with the
	// monotonic deleteSeq at which each was removed, so delayed HTTP
	// submit/reset/move/read/detail responses started before deletion cannot
	// resurrect a deleted job. Cleared on reset and confirmed DB CursorReset.
	deleteSeq    uint64
	deletedJobs  map[string]uint64
	deletedOrder []string
}

const maxDeletedJobs = 2048

func (s *Store) markJobDeleted(id string) {
	if id == "" {
		return
	}
	s.deleteSeq++
	if s.deletedJobs == nil {
		s.deletedJobs = make(map[string]uint64)
	}
	if _, ok := s.deletedJobs[id]; ok {
		s.deletedJobs[id] = s.deleteSeq
		return
	}
	s.deletedJobs[id] = s.deleteSeq
	s.deletedOrder = append(s.deletedOrder, id)
	for len(s.deletedOrder) > maxDeletedJobs {
		oldest := s.deletedOrder[0]
		s.deletedOrder = s.deletedOrder[1:]
		delete(s.deletedJobs, oldest)
	}
}

func (s *Store) isJobDeleted(id string) bool {
	if id == "" || len(s.deletedJobs) == 0 {
		return false
	}
	_, ok := s.deletedJobs[id]
	return ok
}

func (s *Store) isJobDeletedSince(id string, sinceSeq uint64) bool {
	if id == "" || len(s.deletedJobs) == 0 {
		return false
	}
	seq, ok := s.deletedJobs[id]
	return ok && seq > sinceSeq
}

func (s *Store) clearDeletedJobs() {
	s.deletedJobs = nil
	s.deletedOrder = nil
}

// NoticeKind classifies a transient toast's visual semantics.
type NoticeKind uint8

const (
	NoticeOK NoticeKind = iota
	NoticeError
	NoticePending
	NoticeWarn
)

// Notice is a short message about an action's outcome.
type Notice struct {
	Text    string
	Format  func() string
	Locale  string
	Error   bool
	Kind    NoticeKind
	ErrKind ErrorKind
	At      time.Time
}

// New returns an empty store. post runs a function on the UI thread and
// redraws; notifier may be nil.
func New(post func(func()), notifier Notifier) *Store {
	s := &Store{post: post, notifier: notifier, now: time.Now, after: afterFunc}
	s.reset()
	return s
}

func (s *Store) reset() {
	// Detach without calling stop() synchronously under the UI lock: an
	// in-flight flush() holds batcher.mu while calling post(), which would
	// ABBA-deadlock against synchronous UI dispatchers. Cancelling s.ctx in
	// Connect/Close already drops any in-flight batch and triggers async
	// cleanup via context.AfterFunc / FollowFeed's defer batcher.stop().
	s.sseBatch = nil
	s.Conn, s.ConnChanged, s.LastLive, s.Loaded, s.snapshotIn, s.feedCursor = client.ConnState{Phase: client.Connecting}, s.now(), time.Time{}, false, false, 0
	s.Jobs, s.byID, s.Counts, s.move = nil, map[string]*Job{}, domain.JobStatusCounts{}, nil
	s.Selection, s.DetailID = map[string]bool{}, ""
	s.clearDeletedJobs()
	s.followers, s.histories, s.notified, s.tracksRead = map[string]context.CancelFunc{}, map[string]bool{}, map[string]domain.JobStatus{}, map[string]bool{}
	s.tracksSem = make(chan struct{}, tracksConcurrency)
	s.jobsVer++
	s.progressVer++
	s.queueVer++
	for t := range s.tabQueueVer {
		s.tabQueueVer[t]++
	}
	s.finishedValid, s.finishedCache = false, nil
	s.queuedValid, s.queuedCache = false, nil
	s.runningValid, s.runningCache = false, nil
	s.nowValid, s.nowCache = false, nil
	s.batch = downloadBatch{}
	s.notifyBatch = notifyBatch{}
	s.notifyBatchDepth = 0
	s.summaryBaseValid, s.summaryBase, s.summaryBaseMidnight = false, Summary{}, time.Time{}
	clear(s.summaryRunning)
	s.summaryRunning = nil
	s.summaryValid, s.summaryCache, s.summaryMidnight = false, Summary{}, time.Time{}
	s.summaryProgressVer = 0
	s.queueRowsCache = [TabFailed + 1]queueRowsCacheEntry{}
	s.Omni.reset()
	s.Search.reset()
	s.Server, s.Config, s.Login, s.accountOps = Server{}, Config{}, Login{}, 0
	s.librarySyncEnabling = false
	s.librarySyncSeq++
	s.HookTests, s.hookWrites = nil, nil
	s.ruleWrites, s.rulesStaleWrites = nil, false
	s.AccountSubs = map[string]AccountSubState{}
	s.DeviceSlots = DeviceSlotsState{}
	s.Upgrades = UpgradesState{}
	s.Themes = defaultThemesState()
	s.DRM = defaultDRMState()
	s.Cloud = nil
	s.CloudActivity.reset()
	s.accountsRead, s.accountsReading, s.accountsDirty, s.accountsInvSeq, s.everLive, s.feedLive = time.Time{}, false, false, 0, false, false
	s.accountsConfirmed, s.accountsPendingReconfirm = false, false
	s.accountsFailCount, s.accountsRetryAt = 0, time.Time{}
	s.wrapperConfirmed, s.wrapperPendingReconfirm = false, false
	s.systemConfirmed, s.systemPendingReconfirm = false, false
	s.themesConfirmed = false
	s.shellHydrated = shellcache.ScopeSnapshot{}
	s.Records.reset()
	s.Queue.reset()
	s.Library.reset()
	s.resetRecognizeView()
	s.Replay.reset()
	s.pendingDirectSubmits = nil
	s.submittedBeforeSnap = nil
	s.connGen++
	s.resetGen++
	s.rebindDetailFollow = false
	s.advanceDBEpoch()
	s.artistMultiInclude = artistMultiIncludeUnknown
	s.snapshotSeq = 0
	s.completeSnapshotSeq = 0
	s.completeSnapCursor = 0
	s.dirty = DirtyDelta{Domains: DirtyAll, AllJobs: true, Reset: true}
}

func (s *Store) bumpJobs() {
	s.jobsVer++
	s.markDirty(DirtyJobs | DirtySummary)
}

func (s *Store) bumpJobProgress() {
	s.progressVer++
	s.markDirty(DirtyJobs | DirtySummary)
}

// InvalidateJobs advances the monotonic jobs version so derived per-frame
// caches (Finished, Queued, QueueRows, Now, Summary) recompute on the next
// read. Store mutators advance it automatically; tests that mutate s.Jobs or
// a Job field in place call InvalidateJobs afterward.
func (s *Store) InvalidateJobs() {
	for _, j := range s.Jobs {
		j.invalidateHot()
	}
	s.bumpJobs()
}

func (s *Store) bumpQueue() {
	s.queueVer++
	for t := range s.tabQueueVer {
		s.tabQueueVer[t]++
	}
	s.Queue.byRefValid = false
	s.markDirty(DirtyQueue)
}

func (s *Store) bumpQueueTab(t Tab, invalidateByRef bool) {
	s.queueVer++
	s.tabQueueVer[t]++
	if invalidateByRef {
		s.Queue.byRefValid = false
	}
	s.markDirty(DirtyQueue)
}

// SetClock replaces the clock the store stamps requests with, which a test
// of a screen sets to its tester's, so that "how long has it waited" means
// the same to both.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// SetAfter replaces how the store waits out a pause before it acts: for
// typing to pause before a search starts (searchDelay), and for the backend
// to find the wrapper's accounts again (AccountsSettle). after runs f once
// d is over, on any goroutine; a test runs it at once or on its own clock.
func (s *Store) SetAfter(after func(d time.Duration, f func())) { s.after = after }

func afterFunc(d time.Duration, f func()) { time.AfterFunc(d, f) }

// SetQuietPost installs a main-thread dispatcher that redraws only when fn
// returns true. When unset, Store falls back to post.
func (s *Store) SetQuietPost(fn func(func() bool)) { s.quietPost = fn }

// SetNotifier sets who hears about finished jobs.
func (s *Store) SetNotifier(n Notifier) { s.notifier = n }

// Client returns the backend the store follows, or nil.
func (s *Store) Client() *client.Client { return s.client }

// ConnGen returns a monotonic counter incremented each time the store resets
// or rebinds its backend connection via Connect, Rebind, DetachForRebind, or Close.
func (s *Store) ConnGen() uint64 { return s.connGen }

// ResetGen returns a monotonic counter incremented only on full state resets
// (Connect / Close), staying unchanged across same-target Rebind.
func (s *Store) ResetGen() uint64 { return s.resetGen }

// DBEpoch returns a monotonic counter incremented on reset, Connect, and
// confirmed backend database replacement (CursorReset).
// DBEpoch returns the store's monotonic database epoch counter.
func (s *Store) DBEpoch() uint64 { return s.dbEpoch }

func (s *Store) advanceDBEpoch() {
	s.dbEpoch++
	s.dbEpochAtomic.Store(s.dbEpoch)
}

// Connect starts following c, dropping everything known about the previous
// backend. A nil c only disconnects.
func (s *Store) Connect(c *client.Client) {
	s.connectWithShell(c, nil, true)
}

// ConnectWithShell switches to a different backend target, atomically resetting
// previous backend state and hydrating the new target's startup shell snapshot
// before beginning feed/theme reads so the UI never flashes zero defaults.
// Any buffered direct submissions from the outgoing target are cancelled and
// never forwarded to the new target.
func (s *Store) ConnectWithShell(c *client.Client, snap *shellcache.ScopeSnapshot) {
	s.connectWithShell(c, snap, false)
}

// AttachInitial binds the first backend client on a cold-launched store without
// wiping an already-hydrated startup shell projection (themes, sidebar library
// visibility, search region, pending links/text).
func (s *Store) AttachInitial(c *client.Client) {
	if c == nil {
		return
	}
	if s.client != nil || s.everLive {
		s.Connect(c)
		return
	}
	s.client = c
	s.lastClientBase = c.Base()
	if runtime.GOOS == "js" && c.StreamYield == nil {
		c.StreamYield = browserturn.Yield
	}
	s.submittedBeforeSnap = make(map[string]struct{})
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.startFeed(c, s.ctx, 0)
	s.LoadThemes()
	pendingDirect := s.pendingDirectSubmits
	s.pendingDirectSubmits = nil
	for _, req := range pendingDirect {
		s.submitDirect(req.urls, req.then)
	}
	s.resumePendingReads()
	s.markDirty(DirtyConn)
}

func (s *Store) connectWithShell(c *client.Client, snap *shellcache.ScopeSnapshot, preserveBootBuffer bool) {
	var pendingText string
	var pendingDirect []directSubmitRequest
	if s.client == nil {
		if preserveBootBuffer {
			pendingText = s.Omni.Text
			pendingDirect = s.pendingDirectSubmits
		} else if len(s.pendingDirectSubmits) > 0 {
			dropped := s.pendingDirectSubmits
			s.pendingDirectSubmits = nil
			for _, req := range dropped {
				if req.then != nil {
					req.then(domain.BatchSubmitResponse{}, context.Canceled)
				}
			}
		}
	} else {
		s.lastClientBase = s.client.Base()
	}
	switchedBackend := !preserveBootBuffer || (c != nil && s.lastClientBase != "" && c.Base() != s.lastClientBase)
	if s.cancel != nil {
		s.cancel()
	}
	s.reset()
	if snap != nil {
		s.HydrateShell(*snap)
	}
	if switchedBackend {
		s.Recognize.History = nil
	}
	s.client = c
	if c == nil {
		s.ctx, s.cancel = nil, nil
		if pendingText != "" {
			s.SetOmniText(pendingText)
		}
		s.pendingDirectSubmits = pendingDirect
		return
	}
	s.lastClientBase = c.Base()
	if runtime.GOOS == "js" && c.StreamYield == nil {
		c.StreamYield = browserturn.Yield
	}
	s.submittedBeforeSnap = make(map[string]struct{})
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.startFeed(c, s.ctx, 0)
	s.LoadThemes()
	if pendingText != "" {
		s.SetOmniText(pendingText)
	}
	for _, req := range pendingDirect {
		s.submitDirect(req.urls, req.then)
	}
	s.ReconcileShellDomains()
}

func (s *Store) startFeed(c *client.Client, ctx context.Context, initialCursor int64) {
	batcher := s.newSharedSSEBatcher(ctx)
	s.sseBatch = batcher
	go func() {
		defer batcher.stop()
		var pendingCursorReset bool
		c.FollowFeed(ctx, client.FeedHandlers{
			InitialCursor: initialCursor,
			CursorReset: func() {
				pendingCursorReset = true
			},
			Snapshot: func(l client.DownloadList) {
				batcher.flush()
				// Only reset feedCursor and per-job cursors unconditionally
				// when FollowFeed explicitly confirmed a backend cursor rollback
				// (database replacement). Same-DB snapshots never roll back
				// feedCursor or newer per-job state.
				allowReset := pendingCursorReset
				pendingCursorReset = false
				s.postIf(ctx, func() { _ = s.applySnapshot(l, allowReset, true) })
			},
			Message: func(m domain.DownloadFeedMessage) {
				dm := decodedFeedMsg{msg: m}
				if m.Type == "resource_updated" {
					dm.rec, dm.hasRec = decodeFeedResource(m)
				}
				batcher.push(sseBatchItem{
					kind: sseBatchFeed,
					ctx:  ctx,
					feed: dm,
				})
			},
			State: func(st client.ConnState) {
				batcher.flush()
				s.postIf(ctx, func() { s.setConn(st) })
			},
		})
	}()
}

func (s *Store) newSharedSSEBatcher(connCtx context.Context) *sseBatcher[sseBatchItem] {
	b := newSSEBatcher[sseBatchItem](sseCoalesceInterval, func(batch []sseBatchItem) {
		s.postIf(connCtx, func() {
			s.applySSEBatch(batch)
		})
	})
	if connCtx != nil {
		context.AfterFunc(connCtx, b.stop)
	}
	return b
}

func (s *Store) applySSEBatch(batch []sseBatchItem) {
	if len(batch) == 0 {
		return
	}
	s.beginNotifyBatch()
	defer s.endNotifyBatch()

	// Feed messages act as strict ordering barriers so per-job events never
	// cross feed upserts, deletes, or resource updates. Within each contiguous
	// segment of job events, group events by (jobID, ctx, epoch) in first-seen
	// order so applyDecodedEvents runs finishRecomputeBatch once per job per
	// 33ms coalesce window while honoring cancellation and dbEpoch fences.
	type jobBatchKey struct {
		jobID string
		ctx   context.Context
		epoch uint64
	}
	type jobGroup struct {
		key    jobBatchKey
		events []decodedJobEvent
	}
	var groups []jobGroup
	var groupIdx map[jobBatchKey]int

	flushJobGroups := func() {
		for i := range groups {
			g := &groups[i]
			if g.key.ctx.Err() != nil || s.dbEpoch != g.key.epoch {
				continue
			}
			s.applyDecodedEvents(g.key.jobID, g.events)
		}
		clear(groups)
		groups = groups[:0]
		if groupIdx != nil {
			clear(groupIdx)
		}
	}

	for i := range batch {
		it := &batch[i]
		if it.ctx.Err() != nil {
			continue
		}
		if it.kind == sseBatchFeed {
			if len(groups) > 0 {
				flushJobGroups()
			}
			s.applyDecodedMessage(it.feed)
			continue
		}
		if s.dbEpoch != it.epoch {
			continue
		}
		key := jobBatchKey{jobID: it.jobID, ctx: it.ctx, epoch: it.epoch}
		if len(groups) > 0 && groups[len(groups)-1].key == key {
			groups[len(groups)-1].events = append(groups[len(groups)-1].events, it.event)
			continue
		}
		if groupIdx == nil {
			groupIdx = make(map[jobBatchKey]int, 8)
		}
		if idx, ok := groupIdx[key]; ok {
			groups[idx].events = append(groups[idx].events, it.event)
			continue
		}
		groupIdx[key] = len(groups)
		groups = append(groups, jobGroup{key: key, events: []decodedJobEvent{it.event}})
	}
	if len(groups) > 0 {
		flushJobGroups()
	}
}

// Close stops all background work.
func (s *Store) Close() {
	s.pendingDirectSubmits = nil
	s.Omni.Text = ""
	s.Connect(nil)
}

func (s *Store) runObserved(fn func()) {
	if s.postObserver != nil {
		s.postObserver(fn)
		return
	}
	fn()
}

// postIf posts fn unless ctx, the connection it belongs to, has ended by
// the time it runs: results of a backend the store left are dropped.
func (s *Store) postIf(ctx context.Context, fn func()) {
	s.post(func() {
		if ctx.Err() == nil {
			s.runObserved(fn)
		}
	})
}

// postEpoch posts fn unless ctx has ended or the backend database epoch has
// advanced (via reset/Connect or confirmed DB CursorReset), preventing delayed
// responses from a replaced database from mutating the new database's state.
func (s *Store) postEpoch(ctx context.Context, epoch uint64, fn func()) {
	s.post(func() {
		if ctx.Err() == nil && s.dbEpoch == epoch {
			s.runObserved(fn)
		}
	})
}

// postMaybeIf runs fn on the UI thread unless ctx has ended, requesting a
// redraw only when fn reports that visible state changed.
func (s *Store) postMaybeIf(ctx context.Context, fn func() bool) {
	if s.quietPost != nil {
		s.quietPost(func() bool {
			if ctx.Err() != nil {
				return false
			}
			changed := false
			s.runObserved(func() { changed = fn() })
			return changed
		})
		return
	}
	s.post(func() {
		if ctx.Err() == nil {
			s.runObserved(func() { _ = fn() })
		}
	})
}

func (s *Store) setConn(st client.ConnState) {
	prev := s.Conn.Phase
	wasFeedLive := s.feedLive
	s.feedLive = st.Phase == client.Live
	if st.Phase != prev {
		s.ConnChanged = s.now()
	}
	if prev == client.Live || st.Phase == client.Live {
		s.LastLive = s.now()
	}
	s.Conn = st
	s.markDirty(DirtyConn)
	switch {
	case st.Phase == client.Live:
		s.submittedBeforeSnap = nil
	case st.Phase == client.Offline:
		s.submittedBeforeSnap = make(map[string]struct{})
	case st.Phase == client.Connecting && (prev != client.Connecting || st.Err != nil || s.submittedBeforeSnap == nil):
		s.submittedBeforeSnap = make(map[string]struct{})
	}
	if st.Phase == client.Live && (prev != client.Live || !wasFeedLive) {
		s.reconcileLive(false)
	}
}

// RecoverOnline transitions Conn to Live after an out-of-band browser HTTP
// recovery probe succeeds before SSE reconnects. It invalidates loaded
// control-plane slices immediately without marking the SSE feed itself live,
// so a subsequent FollowFeed reconnect still reconciles beacons missed while
// the stream was down.
func (s *Store) RecoverOnline() {
	now := s.now()
	s.Conn = client.ConnState{Phase: client.Live}
	s.ConnChanged = now
	s.LastLive = now
	s.markDirty(DirtyConn)
	s.submittedBeforeSnap = nil
	s.reconcileLive(true)
}

func (s *Store) reconcileLive(forceInvalidate bool) {
	if s.everLive || forceInvalidate {
		s.invalidateControlPlane()
	}
	s.everLive = true
	if s.Config.Restarting || s.Config.stale {
		s.Config.tried = time.Time{}
		s.WatchConfig()
	} else if !s.Server.Read.IsZero() && (s.Server.HealthErr != "" || s.Server.System == nil) {
		s.refreshServer()
		s.WatchServer()
	}
	s.requeuePendingLinks()
	s.ReconcileShellDomains()
}

// Job returns the job with id, or nil.
func (s *Store) Job(id string) *Job { return s.byID[id] }

// Detail returns the job the detail screen shows, or nil.
func (s *Store) Detail() *Job { return s.byID[s.DetailID] }

// OpenDetail shows job id in the detail screen and follows its events from
// the start, for the activity log.
func (s *Store) OpenDetail(id string) {
	if s.DetailID == id {
		return
	}
	prev := s.DetailID
	s.DetailID = id
	s.markDirty(DirtyJobs | DirtyJobStatus)
	if prev != "" {
		s.unfollowUnlessNeeded(prev)
	}
	if j := s.byID[id]; j != nil {
		s.follow(j, true)
	}
}

// CloseDetail leaves the detail screen.
func (s *Store) CloseDetail() {
	prev := s.DetailID
	s.DetailID = ""
	if prev != "" {
		s.markDirty(DirtyJobs | DirtyJobStatus)
		s.unfollowUnlessNeeded(prev)
	}
}

// follow starts a follower for j unless one runs. history follows its events
// from the first one, so the activity log shows the whole run: a follower
// that started later, as every running job's does, starts again from there.
func (s *Store) follow(j *Job, history bool) {
	if s.client == nil || j.RecordOnly {
		return
	}
	if stop := s.followers[j.ID]; stop != nil {
		if !history || s.histories[j.ID] {
			return
		}
		// The replay writes the log again from its start.
		stop()
		j.Activity = nil
		s.markDirty(DirtyActivity)
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.followers[j.ID], s.histories[j.ID] = cancel, history
	batcher := s.sseBatch
	if batcher == nil {
		batcher = s.newSharedSSEBatcher(s.ctx)
		s.sseBatch = batcher
	}
	id, c, epoch, startedSnapSeq := j.ID, s.client, s.dbEpoch, s.snapshotSeq
	go func() {
		err := c.FollowJob(ctx, id, client.JobHandlers{
			FromStart: history,
			Detail: func(d client.DownloadDetail) {
				batcher.flush()
				s.postEpoch(ctx, epoch, func() { s.applyDetailFrom(id, d, startedSnapSeq) })
			},
			Event: func(e domain.Event) {
				batcher.push(sseBatchItem{
					kind:  sseBatchJob,
					ctx:   ctx,
					epoch: epoch,
					jobID: id,
					event: decodeJobEvent(id, e),
				})
			},
		})
		batcher.flush()
		s.postEpoch(ctx, epoch, func() {
			delete(s.followers, id)
			delete(s.histories, id)
			if errors.Is(err, client.ErrJobGone) {
				s.remove(id)
				return
			}
			j := s.byID[id]
			s.reconcileTerminalAfterUnfollow(j)
			// The job may have been retried while its old run wound down.
			if j != nil && j.Status == domain.JobRunning {
				s.follow(j, false)
			}
		})
	}()
}

func (s *Store) unfollowUnlessNeeded(id string) {
	j := s.byID[id]
	if j != nil && (j.Status == domain.JobRunning || id == s.DetailID) {
		return
	}
	if cancel := s.followers[id]; cancel != nil {
		cancel()
		delete(s.followers, id)
		delete(s.histories, id)
		s.reconcileTerminalAfterUnfollow(j)
	}
}

// Following reports whether the store follows job id's events.
func (s *Store) Following(id string) bool { return s.followers[id] != nil }

// Cancel asks the backend to cancel job id, which for a record's run
// pauses the record.
func (s *Store) Cancel(id string) {
	done := locales.StoreCancelled()
	if j := s.byID[id]; j != nil && j.ResourceID != "" {
		done = locales.StorePaused()
	}
	s.act(id, done, (*client.Client).Cancel)
}

// Delete asks the backend to delete finished job id; the feed then drops
// it.
func (s *Store) Delete(id string) { s.act(id, locales.StoreDeleted(), (*client.Client).Delete) }

// Retry asks the backend to download job id's download again, as a new
// job the detail screen moves to when it showed id.
func (s *Store) Retry(id string) {
	if j := s.byID[id]; j != nil && j.RecordOnly && j.ResourceID != "" {
		ref := domain.ResourceRef{Kind: j.ResourceKind, ID: j.ResourceID}
		if r := s.Queue.Find(ref); (r != nil && pausedOf(*r)) || j.Status == domain.JobCancelled {
			s.Resume(ref)
		} else {
			s.DownloadRecordNow(ref, j.Name())
		}
		return
	}
	c, ctx, epoch, delSeq := s.client, s.ctx, s.dbEpoch, s.deleteSeq
	if c == nil {
		return
	}
	go func() {
		a, err := c.Retry(ctx, id)
		s.postEpoch(ctx, epoch, func() {
			switch {
			case err != nil:
				s.setNotice(err.Error(), true)
			case a.Job != nil:
				_, accepted := s.acceptJobSince(*a.Job, delSeq)
				if accepted && s.DetailID == id {
					s.OpenDetail(a.Job.ID)
				}
				s.setNotice(locales.StoreQueuedAgain(), false)
			default:
				s.setNotice(runAnswerNotice(a), false)
			}
		})
	}()
}

func (s *Store) act(id, okText string, call func(*client.Client, context.Context, string) error) {
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return
	}
	go func() {
		err := call(c, ctx, id)
		s.postEpoch(ctx, epoch, func() {
			if err != nil {
				s.setNotice(Reason(err), true)
			} else {
				s.setNotice(okText, false)
			}
		})
	}()
}

// ShowNotice displays a toast message to the user.
func (s *Store) ShowNotice(text string, isErr bool) {
	s.setNotice(text, isErr)
}

func (s *Store) setNotice(text string, isErr bool) {
	kind := NoticeOK
	if isErr {
		kind = NoticeError
	}
	s.setNoticeKind(text, kind)
}

func (s *Store) setNoticeKind(text string, kind NoticeKind) {
	s.Notice = Notice{Text: text, Locale: locales.Current(), Error: kind == NoticeError, Kind: kind, At: s.now()}
	s.markDirty(DirtyNotice)
}

func (s *Store) setNoticeFormat(format func() string, kind NoticeKind) {
	text := ""
	if format != nil {
		text = format()
	}
	s.Notice = Notice{Text: text, Format: format, Locale: locales.Current(), Error: kind == NoticeError, Kind: kind, At: s.now()}
	s.markDirty(DirtyNotice)
}

func (s *Store) setNoticeErr(text string, errKind ErrorKind) {
	s.Notice = Notice{Text: text, Locale: locales.Current(), Error: true, Kind: NoticeError, ErrKind: errKind, At: s.now()}
	s.markDirty(DirtyNotice)
}

// ClearStaticNotice permanently discards any pre-formatted Notice that lacks a
// dynamic Format closure (used on UI locale switches so stale language toasts
// never resurrect if the user switches back within the 4s TTL).
func (s *Store) ClearStaticNotice() bool {
	if s == nil || s.Notice.Format != nil || s.Notice.Text == "" {
		return false
	}
	s.Notice = Notice{}
	return true
}
