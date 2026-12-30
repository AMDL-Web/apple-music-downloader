package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"amdl/internal/domain"
)

// Phase is where a follower's connection stands.
type Phase int

const (
	// Connecting: no answer yet, or reconnecting right after a stream ended.
	Connecting Phase = iota
	// Live: the stream is open and changes arrive as they happen.
	Live
	// Offline: the backend did not answer; RetryAt says when the next try is.
	Offline
)

// ConnState is a follower's connection state, reported on every change.
type ConnState struct {
	Phase Phase
	// Err is why the backend is offline or the stream ended.
	Err error
	// RetryAt is when an offline follower tries again.
	RetryAt time.Time
}

// FeedHandlers receive what FollowFeed sees, all on FollowFeed's goroutine.
type FeedHandlers struct {
	// InitialCursor, when > 0, seeds FollowFeed with the previously confirmed
	// event cursor across a same-target reconnect so its very first snapshot
	// still detects a database replacement (EventCursor < InitialCursor) and
	// fires CursorReset before Snapshot.
	InitialCursor int64
	// Snapshot is a fresh copy of the job list, which replaces what the
	// receiver holds: on start, and whenever resuming the feed is impossible.
	Snapshot func(DownloadList)
	// CursorReset, when non-nil, is called immediately before Snapshot only
	// when FollowFeed confirms the backend's event cursor moved backwards
	// (e.g. after database replacement), distinguishing a real DB reset from
	// a same-DB 4xx snapshot retry.
	CursorReset func()
	// Message is one change after the latest snapshot.
	Message func(domain.DownloadFeedMessage)
	// State reports the connection.
	State func(ConnState)
}

// SnapshotLimit is how many jobs a feed snapshot reads: the API's maximum
// page. Older jobs reach the receiver only as they change.
const SnapshotLimit = 200

// FollowFeed keeps a job list current until ctx ends: it reads a snapshot of
// GET /api/v1/downloads, then follows GET /api/v1/downloads/events from the
// snapshot's cursor. When the stream breaks it resumes from the last event it
// delivered, which replays what happened meanwhile. It reads a new snapshot
// instead when an answer rejects the cursor, or when the backend's newest
// event is older than the cursor, as once its database was replaced: event
// ids only grow in one database, and the new one's would reach the stream
// only after passing the old cursor.
func (c *Client) FollowFeed(ctx context.Context, h FeedHandlers) {
	retry := c.newRetry()
	cursor := h.InitialCursor
	// resumed is set once a stream ran since the snapshot; consecutiveEmptyEOF
	// counts back-to-back HTTP 200 SSE closes with zero delivered events.
	haveSnapshot, hadSnapshot, resumed, cursorReset := false, cursor > 0, false, false
	consecutiveEmptyEOF := 0
	consecutive4xx := 0
	state := func(s ConnState) {
		if h.State != nil {
			h.State(s)
		}
	}
	offline := func(err error) {
		wait := retry.next()
		state(ConnState{Phase: Offline, Err: err, RetryAt: time.Now().Add(wait)})
		sleep(ctx, wait)
	}
	state(ConnState{Phase: Connecting})
	for ctx.Err() == nil {
		if haveSnapshot && resumed {
			head, err := c.Downloads(ctx, ListQuery{Limit: 1})
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				offline(err)
				continue
			}
			if head.EventCursor < cursor {
				haveSnapshot = false
				cursorReset = true
				consecutiveEmptyEOF = 0
			} else if h.Snapshot != nil && consecutiveEmptyEOF >= 2 && head.EventCursor > cursor {
				// Only after >= 2 consecutive HTTP-200 0-event EOFs while newer
				// events landed on the backend (e.g. a proxy stripping SSE)
				// fall back to a full snapshot for snapshot-capable callers;
				// message-only callers (h.Snapshot == nil) cannot observe a
				// snapshot and must keep replaying from cursor, while a single
				// transient EOF still resumes from cursor so out-of-window
				// deletions replay cleanly.
				haveSnapshot = false
				consecutiveEmptyEOF = 0
			}
		}
		if !haveSnapshot {
			list, err := c.Downloads(ctx, ListQuery{Limit: SnapshotLimit})
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				offline(err)
				continue
			}
			if cursorReset || (hadSnapshot && list.EventCursor < cursor) {
				if h.CursorReset != nil {
					h.CursorReset()
				}
			}
			if h.Snapshot != nil {
				h.Snapshot(list)
			}
			cursor, haveSnapshot, hadSnapshot, resumed, cursorReset = list.EventCursor, true, true, false, false
			consecutiveEmptyEOF = 0
		}
		opened := time.Time{}
		hadEvent := false
		res, err := c.Stream(ctx, "/api/v1/downloads/events", strconv.FormatInt(cursor, 10),
			func() {
				opened = time.Now()
				consecutive4xx = 0
				state(ConnState{Phase: Live})
			},
			func(ev Event) {
				// Capture Resource as json.RawMessage so consumers unmarshal it
				// directly into a typed record without an intermediate map[string]any
				// and Marshal->Unmarshal round-trip.
				var rawResource json.RawMessage
				msg := domain.DownloadFeedMessage{Resource: &rawResource}
				if json.Unmarshal([]byte(ev.Data), &msg) != nil {
					return
				}
				if len(rawResource) > 0 && string(rawResource) != "null" {
					msg.Resource = rawResource
				} else {
					msg.Resource = nil
				}
				hadEvent = true
				if msg.EventID > cursor {
					cursor = msg.EventID
				}
				if h.Message != nil {
					h.Message(msg)
				}
			})
		if ctx.Err() != nil {
			return
		}
		resumed = true
		if hadEvent {
			consecutiveEmptyEOF = 0
		} else if res.Status == http.StatusOK && !opened.IsZero() {
			consecutiveEmptyEOF++
		} else {
			consecutiveEmptyEOF = 0
		}
		switch {
		case res.Status >= 400 && res.Status < 500:
			haveSnapshot = false
			state(ConnState{Phase: Connecting, Err: err})
			// Only an isolated 400/410 (e.g. expired cursor) retries immediately
			// after re-snapshotting; 404 or repeated 4xx must back off so a
			// missing/misconfigured events endpoint cannot spin-loop snapshots.
			if res.Status == http.StatusNotFound || consecutive4xx > 0 {
				sleep(ctx, retry.next())
			}
			consecutive4xx++
		case res.Status == 0:
			offline(err)
		default:
			// The stream was open and ended: the server shut down, or the
			// watchdog fired. A stream that lasted a while resets the backoff.
			if !opened.IsZero() && time.Since(opened) > 30*time.Second {
				retry.reset()
			}
			state(ConnState{Phase: Connecting, Err: err})
			sleep(ctx, retry.next())
		}
	}
}

// JobHandlers receive what FollowJob sees, all on FollowJob's goroutine.
type JobHandlers struct {
	// Detail is a fresh snapshot of the job, its items and hooks.
	Detail func(DownloadDetail)
	// Event is one event after the latest snapshot, or with FromStart any
	// event of the job's history. Lifecycle events carry the Job's fields in
	// Payload, item events the JobItem's.
	Event func(domain.Event)
	// FromStart replays the job's whole event history after the first
	// snapshot, for an activity log, even when the job has finished. Events
	// up to that snapshot's EventCursor are older than it: a receiver keeps
	// the snapshot's state over theirs.
	FromStart bool
	// StopAtTerminal ends the follow as soon as the job is finished, without
	// waiting for its post-download hooks, which run after the terminal
	// status. DownloadDetail.HooksRunning on the last Detail says whether any
	// still do.
	StopAtTerminal bool
}

// ErrJobGone is returned by FollowJob when the job no longer exists.
var ErrJobGone = errors.New("job not found")

// FollowJob follows one job until it is finished and nothing more will
// arrive for it, hooks included unless StopAtTerminal is set (nil), the job is deleted (ErrJobGone), or ctx ends. It reads
// GET /api/v1/downloads/{id}, then its event stream from that snapshot's
// cursor, resuming after breaks. When the stream ends cleanly, answers 204, or
// receives an event that changes the item set or job-only metadata
// (resolved_input, job_recovered, motion_artwork_resolved, or an unknown item),
// it reads the snapshot again so clients never stay on a partial item list.
func (c *Client) FollowJob(ctx context.Context, id string, h JobHandlers) error {
	retry := c.newRetry()
	path := "/api/v1/downloads/" + url.PathEscape(id) + "/events"
	cursor := ""
	needDetail, first := true, true
	var detailCursor, lastRefetchID int64
	knownItems := map[string]struct{}{}
	triedUnknown := map[string]struct{}{}
	for ctx.Err() == nil {
		if needDetail {
			d, err := c.Download(ctx, id)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				var apiErr *APIError
				if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
					return ErrJobGone
				}
				sleep(ctx, retry.next())
				continue
			}
			detailCursor = d.EventCursor
			clear(knownItems)
			for _, it := range d.Items {
				if it.ID != "" {
					knownItems[it.ID] = struct{}{}
				}
			}
			if h.Detail != nil {
				h.Detail(d)
			}
			cursor, needDetail = strconv.FormatInt(d.EventCursor, 10), false
			if first && h.FromStart {
				cursor = "0"
			} else if Terminal(d.Job.Status) && (h.StopAtTerminal || !d.HooksRunning()) {
				return nil
			}
			first = false
		}
		sctx, stop := context.WithCancel(ctx)
		finished := false
		refetch := false
		res, err := c.Stream(sctx, path, cursor, nil, func(ev Event) {
			var e domain.Event
			if json.Unmarshal([]byte(ev.Data), &e) != nil {
				return
			}
			if h.Event != nil {
				h.Event(e)
			}
			if h.StopAtTerminal && finishesJob(e.Type) {
				finished = true
				stop()
				return
			}
			if e.ID > detailCursor && e.ID > lastRefetchID {
				switch {
				case needsDetailRefetch(e.Type):
					refetch = true
					lastRefetchID = e.ID
					clear(triedUnknown)
					stop()
				// Notices can deliberately identify rejected, out-of-job items.
				case e.ItemID != "" && e.Type != domain.EventHookNotice:
					if _, ok := knownItems[e.ItemID]; !ok {
						if _, tried := triedUnknown[e.ItemID]; !tried {
							refetch = true
							lastRefetchID = e.ID
							triedUnknown[e.ItemID] = struct{}{}
							stop()
						}
					}
				}
			}
		})
		stop()
		cursor = res.LastID
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch {
		case finished || refetch:
			// The snapshot decides: a job_failed event can be followed by a retry,
			// and resolved_input/job_recovered/unknown items require the full item set.
			needDetail = true
			retry.reset()
		case res.Status == http.StatusNotFound:
			return ErrJobGone
		case res.Status == http.StatusNoContent || (err == nil && res.Status == http.StatusOK):
			needDetail = true
			if res.Events == 0 {
				// Guards against a server that keeps closing at once.
				sleep(ctx, retry.next())
			} else {
				retry.reset()
			}
		default:
			sleep(ctx, retry.next())
		}
	}
	return ctx.Err()
}

// finishesJob reports whether an event type announces a terminal job status.
func finishesJob(t domain.EventType) bool {
	return t == domain.EventJobFinished || t == domain.EventJobFailed || t == domain.EventJobCancelled
}

// needsDetailRefetch reports whether an event changes the job's item set or
// job-level metadata that is not carried by per-item events.
func needsDetailRefetch(t domain.EventType) bool {
	return t == domain.EventResolvedInput || t == domain.EventJobRecovered || t == domain.EventMotionArtworkResolved
}

// retry is an exponential backoff between RetryMin and RetryMax.
type retry struct {
	min, max, cur time.Duration
}

func (c *Client) newRetry() *retry {
	lo, hi := c.RetryMin, c.RetryMax
	if lo <= 0 {
		lo = time.Second
	}
	if hi < lo {
		hi = 30 * time.Second
	}
	return &retry{min: lo, max: hi}
}

func (r *retry) next() time.Duration {
	if r.cur == 0 {
		r.cur = r.min
	} else {
		r.cur = min(r.cur*2, r.max)
	}
	return r.cur
}

func (r *retry) reset() { r.cur = 0 }

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
