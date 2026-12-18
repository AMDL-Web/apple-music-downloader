package listening

import (
	"context"
	"sync"
	"time"
)

// LyricQueue belongs to one playback session. The playback owner serializes
// Select and Prefetch; workers only send results, never mutate the queue.
type LyricQueue struct {
	ctx     context.Context
	workers sync.WaitGroup
	load    func(context.Context, string, string) ([]Line, error)
	current context.CancelFunc
	ahead   *lyricRequest
}

type lyricRequest struct {
	id, language string
	cancel       context.CancelFunc
	result       chan []Line
}

func NewLyricQueue(ctx context.Context, load func(context.Context, string, string) ([]Line, error)) *LyricQueue {
	return &LyricQueue{ctx: ctx, load: load}
}

// Wait drains pending reads before the native player releases its library.
func (q *LyricQueue) Wait() { q.workers.Wait() }

func (q *LyricQueue) read(ctx context.Context, id, language string) []Line {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lines, err := q.load(ctx, id, language)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	return lines
}

// Prefetch keeps only the next distinct song. Reordering, repeat-one and
// the end of the queue can all withdraw a prediction (empty id).
func (q *LyricQueue) Prefetch(id, language string) {
	if old := q.ahead; old != nil {
		if old.id == id && old.language == language {
			return
		}
		old.cancel()
		q.ahead = nil
	}
	if id == "" {
		return
	}
	ctx, cancel := context.WithCancel(q.ctx)
	req := &lyricRequest{id: id, language: language, cancel: cancel, result: make(chan []Line, 1)}
	q.ahead = req
	q.workers.Go(func() {
		defer cancel()
		req.result <- q.read(ctx, id, language)
	})
}

// Select returns a warm hit synchronously so the UI can install it in the
// same update as the new track. Otherwise deliver runs on a worker. An empty
// speculative result is not authoritative: the server also returns an empty
// list when a catalog lookup fails. Retry once when actually selected.
func (q *LyricQueue) Select(id, language string, deliver func([]Line)) []Line {
	if q.current != nil {
		q.current()
		q.current = nil
	}
	req := q.ahead
	q.ahead = nil
	if req != nil && (req.id != id || req.language != language) {
		req.cancel()
		req = nil
	}
	if id == "" || q.ctx.Err() != nil {
		return nil
	}
	if req != nil {
		select {
		case lines := <-req.result:
			if len(lines) > 0 {
				return lines
			}
			req = nil
		default:
		}
	}
	ctx, cancel := context.WithCancel(q.ctx)
	q.current = cancel
	q.workers.Go(func() {
		defer cancel()
		var lines []Line
		if req != nil {
			defer req.cancel()
			select {
			case <-ctx.Done():
				return
			case lines = <-req.result:
			}
		}
		if len(lines) == 0 && ctx.Err() == nil {
			lines = q.read(ctx, id, language)
		}
		if ctx.Err() == nil {
			if lines == nil {
				lines = []Line{}
			}
			deliver(lines)
		}
	})
	return nil
}
