// Package demo is an amdl backend held in memory, for the browser demos of
// the desktop app and the terminal interface: a made-up catalog, jobs whose
// tracks move, and writes that change only memory. It answers the API routes
// those clients call (internal/api/openapi.yaml) with the client and domain
// types, through an http.RoundTripper, so no port opens and nothing leaves
// the process.
package demo

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"sync"
	"time"

	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/drm"
	"amdl/internal/outputrule"
	"amdl/internal/progress"
	"amdl/internal/themes"
)

// Address is the demo backend's address, which clients of it name.
const Address = "http://demo"

// Tick is how often a running backend moves its jobs on.
const Tick = 500 * time.Millisecond

const (
	// feedEvery is how often the feed sends a running job's progress, as
	// the real feed's ticker does.
	feedEvery = 2 * time.Second
	// maxRunning jobs run at once, each with up to perJob tracks under way.
	maxRunning = 2
	perJob     = 2
	// maxEvents bounds the events a job keeps for its stream to replay.
	maxEvents = 4000
)

// Backend is the demo's backend. Its methods are safe for concurrent use.
type Backend struct {
	now func() time.Time
	rt  http.RoundTripper

	mu      sync.Mutex
	seq     int64
	jobs    []*job // newest first
	nextJob int
	// lastOrder is the highest queue_order handed out.
	lastOrder int64
	config    map[string]any
	// pending are the restart keys PUT changed since the last restart.
	pending        map[string]bool
	signedIn       bool
	accountEnabled bool
	accountSync    bool
	accountApple   bool
	sinceFeed      time.Duration
	feeds          map[chan domain.DownloadFeedMessage]bool
	covers         map[string][]byte
	hooks          client.Hooks
	rules          *outputrule.Manager
	// Selections and pause state are local to this demo session.
	paused      map[string]bool
	selections  map[string]*selection
	checks      []*domain.CheckRun
	upgrade     *demoUpgradeState
	themes      *themes.Store
	drm         *drm.Store
	mediaCDNOpt *client.MediaCDNOptimizeSnapshot
	stateRevs   map[domain.StateDomain]uint64
}

// A selection outlives a run. Its keys are the wanted song IDs, even
// while their files are pending. Clearing run history leaves files intact.
type selection struct {
	all   bool
	slots map[string]demoSlot
}

type demoSlot struct {
	state domain.AudioState
	size  int64
}

type job struct {
	selection *selection
	domain.Job
	album  *album
	items  []domain.JobItem
	events []domain.Event
	subs   map[chan domain.Event]bool
	// ran is how long each track has been under way, by index.
	ran []time.Duration
	// sent is the progress the feed last carried.
	sent float64
}

// New returns a backend whose clock is now, with its jobs as they stand at
// that moment: two running, one waiting, some finished, one failed.
func New(now func() time.Time) *Backend {
	b := &Backend{now: now, signedIn: true, accountEnabled: true, accountSync: true, accountApple: true, pending: map[string]bool{}, feeds: map[chan domain.DownloadFeedMessage]bool{}, covers: map[string][]byte{}, hooks: demoHooks(), rules: newDemoRules(),
		paused: map[string]bool{}, selections: map[string]*selection{}, upgrade: defaultDemoUpgrade(), themes: themes.NewMemoryStore(), drm: drm.NewMemoryStore(nil)}
	view, err := config.MutableView(config.Default())
	if err != nil {
		panic("demo: the default config does not render: " + err.Error())
	}
	b.config = view
	b.rt = roundTripper{b.handler()}
	if dl, ok := view["download"].(map[string]any); ok {
		dl["downloads_dir"] = musicDir
		dl["quality_priority"] = []any{"alac", "ec3"}
	}
	t := now()
	seed := []struct {
		album  *album
		status domain.JobStatus
		ago    time.Duration
		done   int
	}{
		{albums[6], domain.JobQueued, 20 * time.Second, 0},
		{albums[2], domain.JobRunning, 40 * time.Second, 1},
		{albums[0], domain.JobRunning, 3 * time.Minute, 5},
		{albums[4], domain.JobCompleted, 26 * time.Hour, -1},
		{albums[1], domain.JobFailed, 2 * 24 * time.Hour, 8},
		{albums[7], domain.JobCompleted, 4 * 24 * time.Hour, -1},
		{albums[5], domain.JobCancelled, 5 * 24 * time.Hour, 2},
	}
	for i := len(seed) - 1; i >= 0; i-- {
		s := seed[i]
		b.want(s.album, nil)
		j := b.newJob(s.album, t.Add(-s.ago))
		b.settle(j, s.status, s.done, t.Add(-s.ago))
	}
	return b
}

// Start moves the jobs on every Tick until ctx ends.
func (b *Backend) Start(ctx context.Context) {
	go func() {
		t := time.NewTicker(Tick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				b.Step(Tick)
			}
		}
	}()
}

// Transport is the RoundTripper that serves this backend to a client.
func (b *Backend) Transport() http.RoundTripper { return b.rt }

// musicDir is the downloads folder the demo reports, a NAS's.
const musicDir = "/volume1/music"

// want widens a record, never narrowing a previous selection.
func (b *Backend) want(a *album, one *song) bool {
	sel := b.selections[a.id]
	if sel == nil {
		sel = &selection{slots: make(map[string]demoSlot)}
		b.selections[a.id] = sel
	}
	changed := one == nil && !sel.all
	sel.all = sel.all || one == nil
	for i := range a.tracks {
		id := songID(a, i)
		if one != nil && one.id != id {
			continue
		}
		if _, ok := sel.slots[id]; !ok {
			sel.slots[id] = demoSlot{state: domain.AudioPending}
			changed = true
		}
	}
	return changed
}

// newJob starts only the outstanding wanted slots. Additional selections
// join the same active run without disturbing its existing items.
func (b *Backend) newJob(a *album, t time.Time) *job {
	if active := b.activeRun(a); active != nil {
		active.extend(t)
		return active
	}
	b.nextJob++
	j := &job{album: a, selection: b.selections[a.id], subs: map[chan domain.Event]bool{}}
	j.Job = domain.Job{
		ID: fmt.Sprintf("demo-%04d", b.nextJob), Input: a.url(), Type: "album", Storefront: "us",
		Title: a.title, ArtworkURL: a.artwork(), ArtistName: a.artist.name, ArtistURL: a.artist.url(),
		ReleaseDate: a.releaseDate(), Genre: a.artist.genre, ArtworkBgColor: a.bg, ArtworkTextColor1: a.fg,
		ArtworkTextColor2: "ffffff", Status: domain.JobQueued, QueueOrder: b.nextOrder(), CreatedAt: t, UpdatedAt: t,
		ResourceKind: domain.ResourceAlbum, ResourceID: a.id, Trigger: domain.TriggerManual, Priority: domain.PriorityManual,
	}
	delete(b.paused, a.id)
	j.extend(t)
	b.jobs = append([]*job{j}, b.jobs...)
	b.emit(j, domain.EventJobQueued, "", j.snapshot(), t)
	return j
}

func (j *job) extend(t time.Time) {
	a := j.album
	for i := range a.tracks {
		id := songID(a, i)
		slot, ok := j.selection.slots[id]
		if !ok || slot.state == domain.AudioDone || slices.ContainsFunc(j.items, func(it domain.JobItem) bool { return it.AdamID == id }) {
			continue
		}
		j.selection.slots[id] = demoSlot{state: domain.AudioPending}
		n := len(j.items)
		j.ran = append(j.ran, 0)
		j.items = append(j.items, domain.JobItem{
			ID: fmt.Sprintf("%s-%02d", j.ID, n+1), JobID: j.ID, AdamID: id, Kind: "song", Index: n + 1, Slot: domain.SlotMain, OwnerKind: domain.ResourceAlbum, OwnerID: a.id,
			Title: a.tracks[i], Artist: a.artist.name, Album: a.title, DurationMS: durationMS(id),
			ArtworkURL: a.artwork(), HasLyrics: hash(id)%3 != 0, Status: domain.ItemQueued,
			Progress: domain.ItemProgress{Resolved: true}, CreatedAt: t, UpdatedAt: t,
		})
	}
	j.TotalItems = len(j.items)
	j.UpdatedAt = t
}

// settle puts a seeded job where it stands: done tracks finished, and for
// a running job the next ones part way.
func (b *Backend) settle(j *job, status domain.JobStatus, done int, t time.Time) {
	if status == domain.JobQueued {
		return
	}
	if done < 0 {
		done = len(j.items)
	}
	j.Status, j.StartedAt = domain.JobRunning, ptr(t.Add(2*time.Second))
	for i := range j.items {
		switch {
		case i < done:
			j.ran[i] = j.length(i)
			j.place(i, t)
		case status == domain.JobRunning && i < done+perJob:
			j.ran[i] = j.length(i) * time.Duration(1+i%3) / 4
			j.place(i, t)
		case status == domain.JobFailed:
			it := &j.items[i]
			j.selection.slots[it.AdamID] = demoSlot{state: domain.AudioFailed}
			it.Status, it.Error = domain.ItemFailed, "the song is not available in the us storefront"
		case status == domain.JobCancelled:
			j.items[i].Status = domain.ItemCancelled
		}
	}
	if status != domain.JobRunning {
		j.Status, j.FinishedAt = status, ptr(t.Add(time.Duration(len(j.items))*40*time.Second))
		if status == domain.JobCancelled {
			j.Error = "cancelled"
		}
	}
	j.sent = j.progress()
}

// Step moves the jobs on by dt: waiting jobs start while fewer than
// maxRunning run, and each running job's tracks go through their stages.
func (b *Backend) Step(dt time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.startWaiting(now)
	for _, j := range b.jobs {
		if j.Status == domain.JobRunning {
			b.advance(j, dt, now)
		}
	}
	b.sinceFeed += dt
	if b.sinceFeed >= feedEvery {
		b.sinceFeed = 0
		for _, j := range b.jobs {
			if p := j.progress(); j.Status == domain.JobRunning && p != j.sent {
				j.sent = p
				b.feed(j)
			}
		}
	}
	b.startWaiting(now)
	b.stepUpgrade(now)
}

func (b *Backend) startWaiting(now time.Time) {
	running := 0
	var waiting []*job
	for _, j := range b.jobs {
		switch j.Status {
		case domain.JobRunning:
			running++
		case domain.JobQueued:
			waiting = append(waiting, j)
		}
	}
	// The first in the run order goes first.
	sortByQueueOrder(waiting)
	for i := 0; i < len(waiting) && running < maxRunning; i++ {
		j := waiting[i]
		j.Status, j.StartedAt, j.UpdatedAt = domain.JobRunning, ptr(now), now
		b.emit(j, domain.EventJobStarted, "", j.snapshot(), now)
		b.feed(j)
		running++
	}
}

func (b *Backend) advance(j *job, dt time.Duration, now time.Time) {
	active := 0
	for i := range j.items {
		it := &j.items[i]
		if finished(it.Status) {
			continue
		}
		if it.Status == domain.ItemQueued && active >= perJob {
			continue
		}
		active++
		j.ran[i] += dt
		j.place(i, now)
		if it.Status == domain.ItemCompleted {
			b.emit(j, domain.EventItemCompleted, it.ID, *it, now)
			j.sent = j.progress()
			b.feed(j)
			continue
		}
		b.emit(j, domain.EventItemProgress, it.ID, *it, now)
	}
	for _, it := range j.items {
		if !finished(it.Status) {
			return
		}
	}
	j.Status, j.FinishedAt, j.UpdatedAt = domain.JobCompleted, ptr(now), now
	for _, it := range j.items {
		if it.Status == domain.ItemFailed {
			j.Status = domain.JobFailed
		}
	}
	b.emit(j, domain.EventJobFinished, "", j.snapshot(), now)
	b.feed(j)
}

// length is how long track i takes in all: a download of 7 to 13 seconds,
// then the wait for its key, the decryption and the writing.
func (j *job) length(i int) time.Duration {
	return downloadTime(j.items[i].AdamID) + keyTime + decryptTime + writeTime
}

// keyTime is the wait for the track's key from the wrapper, which answers one
// key at a time; the decryption itself is short.
const (
	keyTime     = 1500 * time.Millisecond
	decryptTime = 500 * time.Millisecond
	writeTime   = 1200 * time.Millisecond
)

func downloadTime(id string) time.Duration {
	return 7*time.Second + time.Duration(hash(id)%6000)*time.Millisecond
}

// place sets track i's stage and progress from how long it has run.
func (j *job) place(i int, now time.Time) {
	it := &j.items[i]
	dl := downloadTime(it.AdamID)
	j.selection.slots[it.AdamID] = demoSlot{state: domain.AudioRunning}
	t := j.ran[i]
	p := domain.ItemProgress{Resolved: true}
	size := int64(durationMS(it.AdamID)) * 290
	switch {
	case t < dl:
		it.Status, p.Download = domain.ItemDownloading, float64(t)/float64(dl)
		p.DownloadBytes = int64(p.Download * float64(size))
	case t < dl+keyTime:
		it.Status, p.Download, p.DownloadBytes = domain.ItemWaitingDecrypt, 1, size
	case t < dl+keyTime+decryptTime:
		it.Status, p.Download, p.DownloadBytes, p.Decrypt = domain.ItemDecrypting, 1, size, float64(t-dl-keyTime)/float64(decryptTime)
	case t < dl+keyTime+decryptTime+writeTime:
		p.CompleteTransfers()
		p.DownloadBytes = size
		w := t - dl - keyTime - decryptTime
		// The pipeline's order: remux, then saving (the integrity check),
		// then tagging.
		switch {
		case w < writeTime/3:
			it.Status = domain.ItemRemuxing
		case w < writeTime*2/3:
			it.Status, p.Remuxed, p.Verified = domain.ItemSaving, true, true
		default:
			it.Status, p.Remuxed, p.Verified = domain.ItemTagging, true, true
		}
	default:
		p.CompleteTransfers()
		p.DownloadBytes = size
		p.Remuxed, p.Verified, p.Tagged, p.Saved = true, true, true, true
		it.Status = domain.ItemCompleted
		it.FileSize = size
		j.selection.slots[it.AdamID] = demoSlot{state: domain.AudioDone, size: size}
		track, _ := findSong(it.AdamID)
		it.OutputPath = fmt.Sprintf("%s/library/%s/%s/%02d. %s.m4a", musicDir, j.album.artist.name, j.album.title, track.index+1, it.Title)
		if it.HasLyrics {
			it.LyricsStatus = domain.LyricsFetched
		}
	}
	// The codec is chosen before the download starts.
	it.Codec, it.BitDepth, it.SampleRate = "alac", 24, 48000
	it.Progress, it.UpdatedAt = p, now
}

func finished(s domain.ItemStatus) bool {
	switch s {
	case domain.ItemCompleted, domain.ItemSkipped, domain.ItemFailed, domain.ItemCancelled:
		return true
	}
	return false
}

// snapshot is the job as the API answers it: counters from the tracks and
// the overall progress.
func (j *job) snapshot() domain.Job {
	s := j.Job
	s.CompletedItems, s.SkippedItems, s.FailedItems, s.CancelledItems = 0, 0, 0, 0
	for _, it := range j.items {
		switch it.Status {
		case domain.ItemCompleted:
			s.CompletedItems++
		case domain.ItemSkipped:
			s.SkippedItems++
		case domain.ItemFailed:
			s.FailedItems++
		case domain.ItemCancelled:
			s.CancelledItems++
		}
	}
	p := j.progress()
	s.Progress = &p
	coverage := j.selection.progress(j.album)
	if !j.Status.IsTerminal() {
		for _, it := range j.items {
			if !finished(it.Status) && j.selection.slots[it.AdamID].state != domain.AudioDone {
				coverage.InFlight += progress.ItemFraction(it)
			}
		}
	}
	s.AlbumProgress = &coverage
	return s
}

func (j *job) progress() float64 { return progress.Overall(j.Status, j.items) }

// emit records an event of j and hands it to j's streams.
func (b *Backend) emit(j *job, t domain.EventType, itemID string, payload any, now time.Time) {
	b.seq++
	ev := domain.Event{ID: b.seq, JobID: j.ID, ItemID: itemID, Type: t, Payload: domain.MarshalEventPayload(payload, nil), CreatedAt: now}
	j.events = append(j.events, ev)
	if len(j.events) > maxEvents {
		j.events = j.events[len(j.events)-maxEvents:]
	}
	for ch := range j.subs {
		select {
		case ch <- ev:
		default:
			// A stream that fell this far behind reads the job again when
			// it reconnects.
		}
	}
}

// feed tells the overview feeds about j.
func (b *Backend) feed(j *job) {
	snap := j.snapshot()
	msg := domain.DownloadFeedMessage{Type: "download_upserted", Job: &snap, EventID: b.seq, StatusCounts: b.counts()}
	b.send(msg)
	if rec, ok := b.albumRecord(j.album); ok {
		b.send(domain.DownloadFeedMessage{Type: "resource_updated", ResourceKind: domain.ResourceAlbum, ResourceID: j.album.id,
			Resource: rec, EventID: b.seq, StatusCounts: msg.StatusCounts})
	}
}

// send hands msg to every overview feed that keeps up.
func (b *Backend) send(msg domain.DownloadFeedMessage) {
	for ch := range b.feeds {
		select {
		case ch <- msg:
		default:
		}
	}
}

// invalidate broadcasts state_invalidated frames for each domain while b.mu is held.
func (b *Backend) invalidate(domains ...domain.StateDomain) {
	if b.stateRevs == nil {
		b.stateRevs = map[domain.StateDomain]uint64{}
	}
	counts := b.counts()
	for _, d := range domains {
		if d == "" {
			continue
		}
		b.stateRevs[d]++
		inv := domain.StateInvalidation{Domain: d, Rev: b.stateRevs[d]}
		b.send(domain.DownloadFeedMessage{
			Type:         "state_invalidated",
			Invalidation: &inv,
			EventID:      b.seq,
			StatusCounts: counts,
		})
	}
}

func (b *Backend) counts() domain.JobStatusCounts {
	var c domain.JobStatusCounts
	for _, j := range b.jobs {
		switch j.Status {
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
		c.Total++
	}
	return c
}

func (b *Backend) job(id string) *job {
	for _, j := range b.jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// active is the queued or running job of input, or nil.
func (b *Backend) active(input string) *job {
	for _, j := range b.jobs {
		if j.Input == input && !j.Status.IsTerminal() {
			return j
		}
	}
	return nil
}

// cancel stops j: its unfinished tracks are cancelled.
func (b *Backend) cancel(j *job, now time.Time) {
	for i := range j.items {
		if !finished(j.items[i].Status) {
			j.items[i].Status, j.items[i].UpdatedAt = domain.ItemCancelled, now
			j.selection.slots[j.items[i].AdamID] = demoSlot{state: domain.AudioPending}
		}
	}
	// Every demo run is a record's, and a record's run stops by its pause.
	j.Status, j.Error, j.FinishedAt, j.UpdatedAt = domain.JobCancelled, "paused", ptr(now), now
	b.emit(j, domain.EventJobCancelled, "", j.snapshot(), now)
	b.feed(j)
}

// retry queues j again; its finished tracks stay done.
func (b *Backend) retry(j *job, now time.Time) {
	for i := range j.items {
		it := &j.items[i]
		if it.Status == domain.ItemCompleted || it.Status == domain.ItemSkipped {
			continue
		}
		if j.selection.slots[it.AdamID].state == domain.AudioDone {
			it.Status = domain.ItemSkipped
			continue
		}
		j.selection.slots[it.AdamID] = demoSlot{state: domain.AudioPending}
		it.ResetForRetry()
		j.ran[i] = 0
	}
	j.Status, j.Error, j.StartedAt, j.FinishedAt, j.UpdatedAt = domain.JobQueued, "", nil, nil, now
	j.QueueOrder = b.nextOrder()
	// The demo's catalog serves every song a second time round.
	b.emit(j, domain.EventJobRetried, "", j.snapshot(), now)
	b.feed(j)
}

// nextOrder is a queue_order behind every job's, the place of a new or
// retried job.
func (b *Backend) nextOrder() *int64 {
	b.lastOrder += queueOrderGap
	return ptr(b.lastOrder)
}

// queueOrderGap spaces queue_order values as the real store does.
const queueOrderGap = int64(1) << 20

func sortByQueueOrder(jobs []*job) {
	sort.SliceStable(jobs, func(x, y int) bool { return *jobs[x].QueueOrder < *jobs[y].QueueOrder })
}

// move places the queued job j before or after another queued job, or first
// or last, as POST /downloads/{id}/move does: only j's queue_order changes,
// unless no value is left between its new neighbors and the queue is
// renumbered. Every job whose value changed gets job_moved and a feed
// upsert, j last.
func (b *Backend) move(j *job, req domain.MoveRequest, now time.Time) error {
	if j.Status != domain.JobQueued {
		return &apiError{http.StatusConflict, "job_not_queued", "job " + j.ID + " is not queued"}
	}
	var rest []*job
	from := -1
	for _, x := range b.jobs {
		if x.Status == domain.JobQueued {
			rest = append(rest, x)
		}
	}
	sortByQueueOrder(rest)
	for i, x := range rest {
		if x == j {
			from = i
		}
	}
	rest = append(rest[:from:from], rest[from+1:]...)
	to := len(rest)
	switch {
	case req.Before != "" || req.After != "":
		anchor := req.Before + req.After
		at := -1
		for i, x := range rest {
			if x.ID == anchor {
				at = i
			}
		}
		switch {
		case anchor == j.ID:
			at = from
			if req.After != "" {
				at--
			}
		case at < 0:
			return &apiError{http.StatusConflict, "job_not_queued", "job " + anchor + " is not queued"}
		}
		to = at
		if req.After != "" {
			to++
		}
	case req.To == "first":
		to = 0
	}
	if to == from {
		return nil
	}
	changed := map[*job]int64{}
	switch {
	case len(rest) == 0:
	case to == 0:
		changed[j] = *rest[0].QueueOrder - queueOrderGap
	case to == len(rest):
		changed[j] = *rest[len(rest)-1].QueueOrder + queueOrderGap
	case *rest[to].QueueOrder-*rest[to-1].QueueOrder >= 2:
		changed[j] = *rest[to-1].QueueOrder + (*rest[to].QueueOrder-*rest[to-1].QueueOrder)/2
	default:
		order := append(append(append([]*job{}, rest[:to]...), j), rest[to:]...)
		for i, x := range order {
			if next := int64(i+1) * queueOrderGap; next != *x.QueueOrder {
				changed[x] = next
			}
		}
	}
	var others []*job
	for x := range changed {
		if x != j {
			others = append(others, x)
		}
	}
	sortByQueueOrder(others)
	if _, ok := changed[j]; ok {
		others = append(others, j)
	}
	for _, x := range others {
		x.QueueOrder = ptr(changed[x])
	}
	for _, x := range others {
		b.emit(x, domain.EventJobMoved, "", x.snapshot(), now)
		b.feed(x)
	}
	if *j.QueueOrder > b.lastOrder {
		b.lastOrder = *j.QueueOrder
	}
	return nil
}

// sortedJobs is the jobs newest first, as GET /downloads lists them.
func (b *Backend) sortedJobs() []*job {
	out := append([]*job(nil), b.jobs...)
	sort.SliceStable(out, func(x, y int) bool { return out[x].CreatedAt.After(out[y].CreatedAt) })
	return out
}

func ptr[T any](v T) *T { return &v }
