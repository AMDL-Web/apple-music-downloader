// Package store holds the desktop app's state: the job list as the backend
// reports it, the tracks of the jobs being followed, the connection, the
// selection and the link field. Every field is read and changed on the UI
// thread; background work hands its results over through the post function
// the store was made with, which runs them there and redraws.
package store

import (
	"context"
	"errors"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Notifier hears about jobs that finished while the app watched.
type Notifier interface {
	// JobFinished is called once per run of a job that reached completed or
	// failed after the app saw it unfinished.
	JobFinished(j *Job)
}

// Store is the app's state. Use it only on the UI thread.
type Store struct {
	post     func(func())
	notifier Notifier
	now      func() time.Time
	// after runs a function once a pause is over (SetAfter).
	after func(time.Duration, func())

	client *client.Client
	ctx    context.Context
	cancel context.CancelFunc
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
	HookTests map[string]HookTest
	// Server is the backend's health, resources and settings in effect, for
	// Settings and the tray panel.
	Server Server
	// Config is the backend's runtime configuration, which Settings edits.
	Config Config
	// Login is the Apple Music sign-in Settings runs.
	Login Login
	// accountOps counts the account changes waiting for their answer.
	accountOps int
	// accountsRead is when the accounts were last read, by WatchAccounts or
	// the server's state; accountsReading is set while a read is out.
	accountsRead    time.Time
	accountsReading bool

	nextSeq   int
	followers map[string]context.CancelFunc
	// histories names the jobs whose follower read their events from the
	// first one, for the activity log.
	histories map[string]bool
	notified  map[string]domain.JobStatus
	// tracksRead names the jobs whose tracks WantTracks read.
	tracksRead map[string]bool
}

// Notice is a short message about an action's outcome.
type Notice struct {
	Text  string
	Error bool
	At    time.Time
}

// New returns an empty store. post runs a function on the UI thread and
// redraws; notifier may be nil.
func New(post func(func()), notifier Notifier) *Store {
	s := &Store{post: post, notifier: notifier, now: time.Now, after: afterFunc}
	s.reset()
	return s
}

func (s *Store) reset() {
	s.Conn, s.ConnChanged, s.LastLive, s.Loaded, s.snapshotIn = client.ConnState{Phase: client.Connecting}, s.now(), time.Time{}, false, false
	s.Jobs, s.byID, s.Counts, s.move = nil, map[string]*Job{}, domain.JobStatusCounts{}, nil
	s.Selection, s.DetailID = map[string]bool{}, ""
	s.followers, s.histories, s.notified, s.tracksRead = map[string]context.CancelFunc{}, map[string]bool{}, map[string]domain.JobStatus{}, map[string]bool{}
	s.Omni.reset()
	s.Search.reset()
	s.Server, s.Config, s.Login, s.accountOps = Server{}, Config{}, Login{}, 0
	s.accountsRead, s.accountsReading = time.Time{}, false
	s.Records.reset()
	s.Queue.reset()
	s.Library.reset()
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

// SetNotifier sets who hears about finished jobs.
func (s *Store) SetNotifier(n Notifier) { s.notifier = n }

// Client returns the backend the store follows, or nil.
func (s *Store) Client() *client.Client { return s.client }

// Connect starts following c, dropping everything known about the previous
// backend. A nil c only disconnects.
func (s *Store) Connect(c *client.Client) {
	if s.cancel != nil {
		s.cancel()
	}
	s.reset()
	s.client = c
	if c == nil {
		s.ctx, s.cancel = nil, nil
		return
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	ctx := s.ctx
	go c.FollowFeed(ctx, client.FeedHandlers{
		Snapshot: func(l client.DownloadList) { s.postIf(ctx, func() { s.ApplySnapshot(l) }) },
		Message:  func(m domain.DownloadFeedMessage) { s.postIf(ctx, func() { s.applyMessage(m) }) },
		State:    func(st client.ConnState) { s.postIf(ctx, func() { s.setConn(st) }) },
	})
}

// Close stops all background work.
func (s *Store) Close() { s.Connect(nil) }

// postIf posts fn unless ctx, the connection it belongs to, has ended by
// the time it runs: results of a backend the store left are dropped.
func (s *Store) postIf(ctx context.Context, fn func()) {
	s.post(func() {
		if ctx.Err() == nil {
			fn()
		}
	})
}

func (s *Store) setConn(st client.ConnState) {
	if st.Phase != s.Conn.Phase {
		s.ConnChanged = s.now()
	}
	if s.Conn.Phase == client.Live || st.Phase == client.Live {
		s.LastLive = s.now()
	}
	s.Conn = st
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
		s.unfollowUnlessNeeded(prev)
	}
}

// follow starts a follower for j unless one runs. history follows its events
// from the first one, so the activity log shows the whole run: a follower
// that started later, as every running job's does, starts again from there.
func (s *Store) follow(j *Job, history bool) {
	if s.client == nil {
		return
	}
	if stop := s.followers[j.ID]; stop != nil {
		if !history || s.histories[j.ID] {
			return
		}
		// The replay writes the log again from its start.
		stop()
		j.Activity = nil
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.followers[j.ID], s.histories[j.ID] = cancel, history
	id, c := j.ID, s.client
	go func() {
		err := c.FollowJob(ctx, id, client.JobHandlers{
			FromStart: history,
			Detail:    func(d client.DownloadDetail) { s.postIf(ctx, func() { s.applyDetail(id, d) }) },
			Event:     func(e domain.Event) { s.postIf(ctx, func() { s.applyEvent(id, e) }) },
		})
		s.postIf(ctx, func() {
			delete(s.followers, id)
			delete(s.histories, id)
			if errors.Is(err, client.ErrJobGone) {
				s.remove(id)
				return
			}
			// The job may have been retried while its old run wound down.
			if j := s.byID[id]; j != nil && j.Status == domain.JobRunning {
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
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	go func() {
		a, err := c.Retry(ctx, id)
		s.postIf(ctx, func() {
			switch {
			case err != nil:
				s.setNotice(err.Error(), true)
			case a.Job != nil:
				s.upsert(*a.Job)
				if s.DetailID == id {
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
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	go func() {
		err := call(c, ctx, id)
		s.postIf(ctx, func() {
			if err != nil {
				s.setNotice(err.Error(), true)
			} else {
				s.setNotice(okText, false)
			}
		})
	}()
}

func (s *Store) setNotice(text string, isErr bool) {
	s.Notice = Notice{Text: text, Error: isErr, At: s.now()}
}
