package db

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"

	"amdl/internal/domain"
)

const (
	// maxGroupCommitBatch caps the number of concurrent item-progress writes
	// coalesced into a single SQLite write transaction so writer latency stays
	// bounded for other callers sharing s.db.
	maxGroupCommitBatch = 32

	insertEventSQL = `INSERT INTO run_events(job_id,item_id,type,phase,message,payload,created_at) VALUES(?,?,?,?,?,?,?)`
)

type itemProgressState uint8

const (
	itemProgressQueued itemProgressState = iota
	itemProgressPromoted
	itemProgressClaimed
	itemProgressDone
	itemProgressCancelled
)

type itemProgressReq struct {
	ctx   context.Context
	item  domain.JobItem
	event domain.Event

	// Intrusive FIFO queue links and state, guarded by itemProgressGroup.mu.
	prev, next *itemProgressReq
	state      itemProgressState

	// promote is closed when a retiring leader hands write-lane ownership to
	// this waiter.
	promote chan struct{}
	// done is closed after stored and err are written for this waiter.
	done chan struct{}

	// Result fields written before closing done and read only after <-done.
	stored   domain.Event
	err      error
	resolved bool
}

func canCoalesceContext(a, b context.Context) bool {
	da, oka := a.Deadline()
	db, okb := b.Deadline()
	return oka == okb && (!oka || da.Equal(db))
}

func newSharedBatchContext(batch []*itemProgressReq) (context.Context, func()) {
	batchCtx, cancel := context.WithCancelCause(context.WithoutCancel(batch[0].ctx))
	var remaining atomic.Int32
	remaining.Store(int32(len(batch)))
	stops := make([]func() bool, 0, len(batch))
	for _, req := range batch {
		r := req
		stop := context.AfterFunc(r.ctx, func() {
			if remaining.Add(-1) == 0 {
				cancel(context.Cause(r.ctx))
			}
		})
		stops = append(stops, stop)
	}
	cleanup := func() {
		for _, stop := range stops {
			stop()
		}
		cancel(nil)
	}
	return batchCtx, cleanup
}

// itemProgressGroup implements zero-goroutine, zero-idle-delay opportunistic
// leader-follower group commit for Store.UpdateItemAndAddEvent.
//
// Invariant: while active is true, exactly one goroutine owns the write lane
// and is responsible for eventually calling releaseOrHandoff (or handoffLocked
// if it yields before running a transaction). Database I/O never runs while mu
// is held.
type itemProgressGroup struct {
	mu     sync.Mutex
	active bool
	head   *itemProgressReq
	tail   *itemProgressReq
	queued int

	// txCount records the number of SQLite write transactions started for
	// UpdateItemAndAddEvent (for observability and coalescing tests).
	txCount atomic.Int64

	// beforeBatchTx is an optional test-only hook invoked right before a
	// multi-item batch opens its SQLite transaction.
	beforeBatchTx func(batchLen int)

	// beforeSingleReplay is an optional test-only hook invoked right before an
	// individual fallback transaction during batch rollback recovery.
	beforeSingleReplay func(index int)
}

func (g *itemProgressGroup) pushLocked(req *itemProgressReq) {
	req.prev = g.tail
	req.next = nil
	if g.tail != nil {
		g.tail.next = req
	} else {
		g.head = req
	}
	g.tail = req
	g.queued++
}

func (g *itemProgressGroup) popHeadLocked() *itemProgressReq {
	req := g.head
	if req == nil {
		return nil
	}
	g.head = req.next
	if g.head != nil {
		g.head.prev = nil
	} else {
		g.tail = nil
	}
	req.prev = nil
	req.next = nil
	g.queued--
	return req
}

func (g *itemProgressGroup) unlinkLocked(req *itemProgressReq) {
	if req.prev != nil {
		req.prev.next = req.next
	} else {
		g.head = req.next
	}
	if req.next != nil {
		req.next.prev = req.prev
	} else {
		g.tail = req.prev
	}
	req.prev = nil
	req.next = nil
	g.queued--
}

// handoffLocked transfers write-lane ownership to the oldest non-cancelled
// waiter in the queue, or releases the lane when no valid waiters remain.
func (g *itemProgressGroup) handoffLocked() {
	for g.head != nil {
		w := g.popHeadLocked()
		if err := w.ctx.Err(); err != nil {
			w.state = itemProgressDone
			w.err = err
			close(w.done)
			continue
		}
		w.state = itemProgressPromoted
		close(w.promote)
		return
	}
	g.active = false
}

func (g *itemProgressGroup) releaseOrHandoff() {
	g.mu.Lock()
	g.handoffLocked()
	g.mu.Unlock()
}

func (s *Store) itemProgressTxCount() int64 {
	return s.itemProgress.txCount.Load()
}

func (s *Store) itemProgressQueuedCount() int {
	s.itemProgress.mu.Lock()
	defer s.itemProgress.mu.Unlock()
	return s.itemProgress.queued
}

func (s *Store) updateItemAndAddEventGrouped(ctx context.Context, item domain.JobItem, event domain.Event) (domain.Event, error) {
	if err := ctx.Err(); err != nil {
		return domain.Event{}, err
	}

	g := &s.itemProgress
	g.mu.Lock()
	if !g.active {
		// Uncontended fast path: take leadership immediately with 0ms wait and
		// zero request/channel allocations.
		g.active = true
		g.mu.Unlock()
		return s.runDirectItemProgress(ctx, item, event)
	}

	req := &itemProgressReq{
		ctx:     ctx,
		item:    item,
		event:   event,
		state:   itemProgressQueued,
		promote: make(chan struct{}),
		done:    make(chan struct{}),
	}
	g.pushLocked(req)
	g.mu.Unlock()

	select {
	case <-req.done:
		return req.stored, req.err
	case <-req.promote:
		return s.runPromotedItemProgress(req)
	case <-ctx.Done():
		return s.cancelOrWaitItemProgress(req)
	}
}

func (s *Store) runDirectItemProgress(ctx context.Context, item domain.JobItem, event domain.Event) (domain.Event, error) {
	defer s.itemProgress.releaseOrHandoff()
	return s.updateItemAndAddEventSingle(ctx, item, event)
}

func (s *Store) runPromotedItemProgress(req *itemProgressReq) (domain.Event, error) {
	g := &s.itemProgress
	g.mu.Lock()
	if err := req.ctx.Err(); err != nil {
		req.state = itemProgressCancelled
		g.handoffLocked()
		g.mu.Unlock()
		return domain.Event{}, err
	}

	req.state = itemProgressClaimed
	batch := make([]*itemProgressReq, 1, maxGroupCommitBatch)
	batch[0] = req
	for len(batch) < maxGroupCommitBatch && g.head != nil {
		if err := g.head.ctx.Err(); err != nil {
			w := g.popHeadLocked()
			w.state = itemProgressDone
			w.err = err
			close(w.done)
			continue
		}
		// Keep requests with distinct deadlines (such as bounded 5s terminal-state
		// retries) in their own FIFO turn so a shared batch never stretches a
		// caller past its explicit context deadline while waiting on s.db.
		if !canCoalesceContext(req.ctx, g.head.ctx) {
			break
		}
		w := g.popHeadLocked()
		w.state = itemProgressClaimed
		batch = append(batch, w)
	}
	g.mu.Unlock()

	return s.executeItemProgressBatch(batch)
}

func (s *Store) cancelOrWaitItemProgress(req *itemProgressReq) (domain.Event, error) {
	g := &s.itemProgress
	g.mu.Lock()
	switch req.state {
	case itemProgressQueued:
		g.unlinkLocked(req)
		req.state = itemProgressCancelled
		g.mu.Unlock()
		return domain.Event{}, req.ctx.Err()
	case itemProgressPromoted:
		// Raced with handoffLocked; we own the write lane and must hand it off.
		req.state = itemProgressCancelled
		g.handoffLocked()
		g.mu.Unlock()
		return domain.Event{}, req.ctx.Err()
	case itemProgressClaimed, itemProgressDone:
		// Already claimed by a leader (or already finished under mu); wait for
		// the committed or rolled-back outcome so caller return value always
		// matches persisted database state.
		g.mu.Unlock()
		<-req.done
		return req.stored, req.err
	default:
		g.mu.Unlock()
		return domain.Event{}, req.ctx.Err()
	}
}

func (s *Store) executeItemProgressBatch(batch []*itemProgressReq) (domain.Event, error) {
	released := false
	finishFollower := func(req *itemProgressReq, stored domain.Event, err error) {
		if req.resolved {
			return
		}
		req.stored = stored
		req.err = err
		req.resolved = true
		close(req.done)
	}
	defer func() {
		abortErr := errors.New("db: item progress group commit aborted")
		for _, req := range batch[1:] {
			if !req.resolved {
				finishFollower(req, domain.Event{}, abortErr)
			}
		}
		if !released {
			s.itemProgress.releaseOrHandoff()
		}
	}()

	if len(batch) == 1 {
		stored, err := s.updateItemAndAddEventSingle(batch[0].ctx, batch[0].item, batch[0].event)
		batch[0].resolved = true
		s.itemProgress.releaseOrHandoff()
		released = true
		return stored, err
	}

	if fn := s.itemProgress.beforeBatchTx; fn != nil {
		fn(len(batch))
	}

	batchCtx, cleanupBatchCtx := newSharedBatchContext(batch)
	stored, err := s.commitItemProgressBatch(batchCtx, batch)
	cleanupBatchCtx()
	if err == nil {
		batch[0].stored = stored[0]
		batch[0].resolved = true
		for i := 1; i < len(batch); i++ {
			finishFollower(batch[i], stored[i], nil)
		}
	} else {
		// The batch transaction rolled back cleanly. Replay each request with
		// its own context and publish each follower's outcome immediately so a
		// panic or error on a later request never clobbers an already-committed
		// sibling.
		for i, req := range batch {
			var itemStored domain.Event
			var itemErr error
			if fn := s.itemProgress.beforeSingleReplay; fn != nil {
				fn(i)
			}
			if ctxErr := req.ctx.Err(); ctxErr != nil {
				itemErr = ctxErr
			} else {
				itemStored, itemErr = s.updateItemAndAddEventSingle(req.ctx, req.item, req.event)
			}
			if i == 0 {
				req.stored = itemStored
				req.err = itemErr
				req.resolved = true
			} else {
				finishFollower(req, itemStored, itemErr)
			}
		}
	}

	s.itemProgress.releaseOrHandoff()
	released = true
	return batch[0].stored, batch[0].err
}

func (s *Store) commitItemProgressBatch(ctx context.Context, batch []*itemProgressReq) ([]domain.Event, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) ([]domain.Event, error) {
		s.itemProgress.txCount.Add(1)
		var (
			updStmt, insStmt *sql.Stmt
			err              error
		)
		if s.stmtUpdateItem != nil {
			updStmt = tx.StmtContext(ctx, s.stmtUpdateItem)
		} else {
			updStmt, err = tx.PrepareContext(ctx, updateItemSQL)
			if err != nil {
				return nil, err
			}
		}
		defer updStmt.Close()
		if s.stmtInsertEvent != nil {
			insStmt = tx.StmtContext(ctx, s.stmtInsertEvent)
		} else {
			insStmt, err = tx.PrepareContext(ctx, insertEventSQL)
			if err != nil {
				return nil, err
			}
		}
		defer insStmt.Close()

		stored := make([]domain.Event, len(batch))
		for i, req := range batch {
			if _, err := updStmt.ExecContext(ctx, itemUpdateArgs(req.item)...); err != nil {
				return nil, err
			}
			if err := syncEmbeddedVideoTrackArtwork(ctx, tx, req.item); err != nil {
				return nil, err
			}
			ev := req.event
			if ev.CreatedAt.IsZero() {
				ev.CreatedAt = now()
			}
			res, err := insStmt.ExecContext(ctx, ev.JobID, ev.ItemID, string(ev.Type), ev.Phase, ev.Message, string(ev.Payload), formatTime(ev.CreatedAt))
			if err != nil {
				return nil, err
			}
			ev.ID, err = res.LastInsertId()
			if err != nil {
				return nil, err
			}
			stored[i] = ev
		}
		return stored, nil
	})
}

func (s *Store) updateItemAndAddEventSingle(ctx context.Context, item domain.JobItem, event domain.Event) (domain.Event, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.Event, error) {
		s.itemProgress.txCount.Add(1)
		if s.stmtUpdateItem != nil {
			updStmt := tx.StmtContext(ctx, s.stmtUpdateItem)
			defer updStmt.Close()
			if _, err := updStmt.ExecContext(ctx, itemUpdateArgs(item)...); err != nil {
				return domain.Event{}, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, updateItemSQL, itemUpdateArgs(item)...); err != nil {
				return domain.Event{}, err
			}
		}
		if err := syncEmbeddedVideoTrackArtwork(ctx, tx, item); err != nil {
			return domain.Event{}, err
		}
		if s.stmtInsertEvent != nil {
			if event.CreatedAt.IsZero() {
				event.CreatedAt = now()
			}
			insStmt := tx.StmtContext(ctx, s.stmtInsertEvent)
			defer insStmt.Close()
			res, err := insStmt.ExecContext(ctx, event.JobID, event.ItemID, string(event.Type), event.Phase, event.Message, string(event.Payload), formatTime(event.CreatedAt))
			if err != nil {
				return event, err
			}
			event.ID, _ = res.LastInsertId()
			return event, nil
		}
		return addEvent(ctx, tx, event)
	})
}
