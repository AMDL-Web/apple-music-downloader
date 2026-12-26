package tui

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
)

const (
	tuiBatchInterval  = 50 * time.Millisecond // ~20 Hz coalesce during SSE bursts
	lookupConcurrency = 4
)

// Messages from the backend, sent to the program by the goroutines below or
// returned by commands.
type (
	connectedMsg struct {
		system  client.SystemInfo
		wrapper *client.WrapperStatus
		err     error
	}
	snapshotMsg   struct{ list client.DownloadList }
	feedMsg       struct{ m domain.DownloadFeedMessage }
	feedBatchMsg  struct{ ms []domain.DownloadFeedMessage }
	connMsg       struct{ s client.ConnState }
	detailMsg     struct{ d client.DownloadDetail }
	eventMsg      struct{ ev domain.Event }
	eventBatchMsg struct{ evs []domain.Event }
	followedMsg   struct{ id string }
	lookupMsg     struct {
		gen     int
		links   []string
		lookups []lookupResult
	}
	searchMsg struct {
		gen  int
		term string
		res  client.SearchResult
		err  error
	}
	albumsMsg struct {
		gen    int
		artist client.SearchHit
		res    client.ArtistAlbums
		err    error
	}
	submitMsg struct {
		batch domain.BatchSubmitResponse
		err   error
	}
	doneMsg struct {
		out  string
		clip string // what to put on the terminal's clipboard
		err  error
	}
	jobsMsg struct {
		gen        int
		pendingGen int
		jobs       []domain.Job
		pending    []domain.PendingAdd
		tracked    map[int64]trackedPendingResult
		hasPending bool
		err        error
	}
	pendingMsg struct {
		gen     int
		items   []domain.PendingAdd
		tracked map[int64]trackedPendingResult
		err     error
	}
	removeCheckMsg struct {
		gen       int
		removeGen int
		targetID  string
		job       domain.Job
		err       error
	}
	loginMsg struct {
		status, loginID string
		err             error
	}
)

type trackedPendingResult struct {
	status   domain.PendingAddStatus
	notFound bool
	err      error
}

type lookupResult struct {
	link string
	l    client.Lookup
	err  error
}

// bus delivers messages from goroutines to the running program.
type bus struct{ p *tea.Program }

func (b *bus) send(msg tea.Msg) {
	if b.p != nil {
		b.p.Send(msg)
	}
}

// tuiBatcher coalesces high-rate SSE messages at ~20 Hz while delivering
// isolated events on the leading edge with zero added latency.
type tuiBatcher[T any] struct {
	interval time.Duration
	deliver  func([]T)

	mu        sync.Mutex
	pending   []T
	lastFlush time.Time
	timer     *time.Timer
	stopped   bool
}

func newTUIBatcher[T any](interval time.Duration, deliver func([]T)) *tuiBatcher[T] {
	return &tuiBatcher[T]{interval: interval, deliver: deliver}
}

func (b *tuiBatcher[T]) push(item T) {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	b.pending = append(b.pending, item)
	now := time.Now()
	if b.timer == nil && (b.lastFlush.IsZero() || now.Sub(b.lastFlush) >= b.interval) {
		batch := b.pending
		b.pending = nil
		b.lastFlush = now
		// Deliver under the lock so a concurrent timer flush cannot hand an
		// older batch over after this one (see flush).
		b.deliver(batch)
		b.mu.Unlock()
		return
	}
	if b.timer == nil {
		wait := b.interval - now.Sub(b.lastFlush)
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		b.timer = time.AfterFunc(wait, b.flush)
	}
	b.mu.Unlock()
}

func (b *tuiBatcher[T]) flush() {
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
	b.lastFlush = time.Now()
	// Deliver under the lock: a snapshot, detail or state change calls flush
	// and then posts itself, so it must not overtake a timer flush that has
	// already taken older items but not yet handed them over.
	b.deliver(batch)
	b.mu.Unlock()
}

func (b *tuiBatcher[T]) stop() {
	b.mu.Lock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.pending = nil
	b.mu.Unlock()
}

// connect reads what the header shows concurrently.
func connect(ctx context.Context, c *client.Client) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var (
			sys    client.SystemInfo
			sysErr error
			w      client.WrapperStatus
			wErr   error
			wg     sync.WaitGroup
		)
		wg.Add(2)
		go func() { defer wg.Done(); sys, sysErr = c.System(ctx) }()
		go func() { defer wg.Done(); w, wErr = c.WrapperStatus(ctx) }()
		wg.Wait()
		if sysErr != nil {
			return connectedMsg{err: sysErr}
		}
		msg := connectedMsg{system: sys}
		if wErr == nil {
			msg.wrapper = &w
		}
		return msg
	}
}

// followFeed keeps the job list current for the life of ctx.
func followFeed(ctx context.Context, c *client.Client, b *bus) {
	batcher := newTUIBatcher[domain.DownloadFeedMessage](tuiBatchInterval, func(ms []domain.DownloadFeedMessage) {
		b.send(feedBatchMsg{ms})
	})
	defer batcher.stop()
	c.FollowFeed(ctx, client.FeedHandlers{
		Snapshot: func(l client.DownloadList) {
			batcher.flush()
			b.send(snapshotMsg{l})
		},
		Message: func(m domain.DownloadFeedMessage) {
			batcher.push(m)
		},
		State: func(s client.ConnState) {
			batcher.flush()
			b.send(connMsg{s})
		},
	})
}

// followJob streams one job's items until it is finished.
func followJob(ctx context.Context, c *client.Client, b *bus, id string) {
	batcher := newTUIBatcher[domain.Event](tuiBatchInterval, func(evs []domain.Event) {
		b.send(eventBatchMsg{evs})
	})
	_ = c.FollowJob(ctx, id, client.JobHandlers{ // the feed reports how the job ended
		Detail: func(d client.DownloadDetail) {
			batcher.flush()
			b.send(detailMsg{d})
		},
		Event: func(ev domain.Event) {
			batcher.push(ev)
		},
	})
	batcher.flush()
	batcher.stop()
	b.send(followedMsg{id})
}

func lookupLinks(ctx context.Context, c *client.Client, gen int, links []string) tea.Cmd {
	return func() tea.Msg {
		out := make([]lookupResult, len(links))
		if len(links) <= 1 {
			for i, l := range links {
				lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				res, err := c.Lookup(lctx, l)
				cancel()
				out[i] = lookupResult{link: l, l: res, err: err}
			}
			return lookupMsg{gen: gen, links: links, lookups: out}
		}
		sem := make(chan struct{}, min(lookupConcurrency, len(links)))
		var wg sync.WaitGroup
		for i, l := range links {
			wg.Add(1)
			go func(idx int, link string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				res, err := c.Lookup(lctx, link)
				cancel()
				out[idx] = lookupResult{link: link, l: res, err: err}
			}(i, l)
		}
		wg.Wait()
		return lookupMsg{gen: gen, links: links, lookups: out}
	}
}

func search(ctx context.Context, c *client.Client, gen int, term string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := c.Search(ctx, client.SearchQuery{Term: term, Limit: 6})
		return searchMsg{gen: gen, term: term, res: res, err: err}
	}
}

func artistAlbums(ctx context.Context, c *client.Client, gen int, artist client.SearchHit) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		res, err := c.ArtistAlbums(ctx, artist.ID, client.PageQuery{Limit: 50})
		return albumsMsg{gen: gen, artist: artist, res: res, err: err}
	}
}

func submit(ctx context.Context, c *client.Client, urls []string, o *config.DownloadOverrides) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		res, err := c.Submit(ctx, urls, o)
		if err != nil && len(res.Results) > 0 {
			err = nil // the per-link results say why each was refused
		}
		return submitMsg{batch: res, err: err}
	}
}

func listJobs(ctx context.Context, c *client.Client, gen, pendingGen int, trackedIDs []int64, q client.ListQuery) tea.Cmd {
	ids := append([]int64(nil), trackedIDs...)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		var (
			l       client.DownloadList
			listErr error
			pend    []domain.PendingAdd
			pendErr error
			wg      sync.WaitGroup
		)
		wg.Add(2)
		go func() { defer wg.Done(); l, listErr = c.Downloads(ctx, q) }()
		go func() { defer wg.Done(); pend, pendErr = c.PendingAdds(ctx) }()
		wg.Wait()
		var tracked map[int64]trackedPendingResult
		if pendErr == nil && len(ids) > 0 {
			tracked = fetchTrackedPending(ctx, c, pend, ids)
		}
		return jobsMsg{gen: gen, pendingGen: pendingGen, jobs: l.Downloads, pending: pend, tracked: tracked, hasPending: pendErr == nil, err: listErr}
	}
}

func fetchPending(ctx context.Context, c *client.Client, gen int, trackedIDs []int64) tea.Cmd {
	if c == nil {
		return nil
	}
	ids := append([]int64(nil), trackedIDs...)
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		items, err := c.PendingAdds(ctx)
		if err != nil {
			return pendingMsg{gen: gen, err: err}
		}
		tracked := fetchTrackedPending(ctx, c, items, ids)
		return pendingMsg{gen: gen, items: items, tracked: tracked}
	}
}

// fetchTrackedPending checks GET /api/v1/library/pending/{id} for any
// session-submitted pending_id that has already left pending_adds (for
// example, while in queued_for_picker) so the TUI keeps showing progress and
// polling until a terminal outcome is reached.
func fetchTrackedPending(ctx context.Context, c *client.Client, items []domain.PendingAdd, trackedIDs []int64) map[int64]trackedPendingResult {
	if c == nil || len(trackedIDs) == 0 {
		return nil
	}
	inList := make(map[int64]bool, len(items))
	for _, p := range items {
		inList[p.ID] = true
	}
	var missing []int64
	for _, id := range trackedIDs {
		if id > 0 && !inList[id] {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	out := make(map[int64]trackedPendingResult, len(missing))
	var mu sync.Mutex
	sem := make(chan struct{}, min(len(missing), lookupConcurrency))
	var wg sync.WaitGroup
	for _, id := range missing {
		wg.Add(1)
		go func(pid int64) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			raw, err := c.Call(ctx, http.MethodGet, "/api/v1/library/pending/"+strconv.FormatInt(pid, 10), nil, nil)
			var res trackedPendingResult
			if err != nil {
				var apiErr *client.APIError
				if errors.As(err, &apiErr) && (apiErr.Status == http.StatusNotFound ||
					apiErr.Status == http.StatusMethodNotAllowed ||
					apiErr.Status == http.StatusNotImplemented ||
					apiErr.Code == "resource_not_found") {
					res.notFound = true
				} else {
					res.err = err
				}
			} else if uerr := jsonInto(raw, &res.status); uerr != nil {
				res.err = uerr
			}
			mu.Lock()
			out[pid] = res
			mu.Unlock()
		}(id)
	}
	wg.Wait()
	return out
}

func checkJobForRemove(ctx context.Context, c *client.Client, gen, removeGen int, id string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		d, err := c.Download(ctx, id)
		return removeCheckMsg{gen: gen, removeGen: removeGen, targetID: id, job: d.Job, err: err}
	}
}

type errorString string

func (e errorString) Error() string { return string(e) }

// reset downloads a hit in the library again: a reset of its record's audio,
// the song's slot alone for a song, with the chosen quality first.
func reset(ctx context.Context, c *client.Client, h client.SearchHit, o *config.DownloadOverrides) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		r := h.Resource
		req := client.RecordReset{What: "audio"}
		if h.Type == "song" {
			req.Songs = []string{h.ID}
		}
		if o != nil && o.QualityPriority != nil {
			req.Slot, req.Codecs = domain.SlotMain, *o.QualityPriority
		}
		job, err := c.ResetRecord(ctx, r.Kind, r.ID, req)
		var res domain.BatchSubmitResponse
		if err == nil {
			res.Accepted = 1
			res.Results = []domain.SubmitResult{{URL: h.URL, Status: domain.SubmitAccepted, Resource: &domain.ResourceRef{Kind: r.Kind, ID: r.ID}, Job: job}}
		}
		return submitMsg{batch: res, err: err}
	}
}

func login(ctx context.Context, c *client.Client, username, password string) tea.Cmd {
	return func() tea.Msg {
		c := c.WithTimeout(client.LoginWait)
		var r struct {
			Status  string `json:"status"`
			LoginID string `json:"login_id"`
		}
		raw, err := c.Call(ctx, http.MethodPost, "/api/v1/wrapper/login", nil, map[string]string{"username": username, "password": password})
		if err == nil {
			err = jsonInto(raw, &r)
		}
		return loginMsg{status: r.Status, loginID: r.LoginID, err: err}
	}
}

func twoStep(ctx context.Context, c *client.Client, loginID, code string) tea.Cmd {
	return func() tea.Msg {
		c := c.WithTimeout(client.LoginWait)
		var r struct {
			Status string `json:"status"`
		}
		raw, err := c.Call(ctx, http.MethodPost, "/api/v1/wrapper/login/"+loginID+"/2fa", nil, map[string]string{"two_step_code": code})
		if err == nil {
			err = jsonInto(raw, &r)
		}
		return loginMsg{status: r.Status, err: err}
	}
}

// isAPIError reports whether err is the server's error code.
func isAPIError(err error, code string) bool {
	var api *client.APIError
	return errors.As(err, &api) && api.Code == code
}

// wrapperProblem is what keeps the wrapper from decrypting, in the TUI's
// words, or empty while it serves an account.
func wrapperProblem(w client.WrapperStatus) string {
	what, fix := w.Problem()
	switch {
	case what == "":
		return ""
	case strings.HasPrefix(fix, "amdl wrapper login"):
		return what + " (/login)"
	}
	return what + " · " + fix
}

// errText is what a person reads for an error: the API's message, or a
// concise transport error without the redundant request URL prefix.
func errText(err error) string {
	var api *client.APIError
	if errors.As(err, &api) && api.Message != "" {
		return api.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "the server did not answer in time"
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.Err != nil {
		var opErr *net.OpError
		if errors.As(urlErr.Err, &opErr) && opErr.Err != nil {
			return opErr.Err.Error()
		}
		return urlErr.Err.Error()
	}
	return err.Error()
}
