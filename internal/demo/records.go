package demo

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

// The demo's records are what its jobs left, as albumMark reads them, with
// the albums paused and removed here. It keeps no playlist records.

// libraryRoutes serves the /library and /apple-library routes the desktop
// app calls.
func (b *Backend) libraryRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/library/summary", b.librarySummary)
	m.HandleFunc("GET /api/v1/library/albums", b.libraryAlbums)
	m.HandleFunc("GET /api/v1/library/playlists", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "total": 0})
	})
	m.HandleFunc("GET /api/v1/library/music-videos", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}, "total": 0})
	})
	m.HandleFunc("GET /api/v1/library/pending", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{}})
	})
	m.HandleFunc("GET /api/v1/library/albums/{id}", b.recordDo(b.recordDetail))
	m.HandleFunc("POST /api/v1/library/albums/{id}/download", b.recordDo(b.downloadRecord))
	m.HandleFunc("POST /api/v1/library/albums/{id}/reset", b.recordDo(b.resetRecord))
	m.HandleFunc("POST /api/v1/library/albums/{id}/pause", b.recordDo(b.pauseRecord(true)))
	m.HandleFunc("POST /api/v1/library/albums/{id}/resume", b.recordDo(b.pauseRecord(false)))
	m.HandleFunc("DELETE /api/v1/library/albums/{id}", b.recordDo(b.removeRecord))
	m.HandleFunc("POST /api/v1/library/reset", b.resetLibrary)
	m.HandleFunc("POST /api/v1/library/check", b.startCheck)
	m.HandleFunc("GET /api/v1/library/check", func(w http.ResponseWriter, r *http.Request) {
		query, err := url.ParseQuery(r.URL.RawQuery)
		id, ok := domain.ParseCheckID(query["check_id"])
		if err != nil || !ok {
			writeError(w, http.StatusBadRequest, "invalid_request", "check_id must be a single positive integer")
			return
		}
		b.mu.Lock()
		defer b.mu.Unlock()
		check := b.checkRun(id)
		if id != 0 && check == nil {
			writeError(w, http.StatusNotFound, "resource_not_found", "no such disk check")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"check": check})
	})
	m.HandleFunc("GET /api/v1/apple-library/status", b.appleStatus)
	m.HandleFunc("POST /api/v1/apple-library/sync", b.appleStatus)
	m.HandleFunc("POST /api/v1/apple-library/download", b.appleDownload)
	m.HandleFunc("GET /api/v1/apple-library/{kind}", b.appleList)
	m.HandleFunc("GET /api/v1/apple-library/playlists/{id}/tracks", b.appleTracks)
}

// albumResource is an album record as GET /library/albums lists it.
type albumResource struct {
	domain.Album
	ActiveJobID string    `json:"active_job_id,omitempty"`
	ActivityAt  time.Time `json:"activity_at"`
}

// activity is when a's newest run last changed, or zero without one. The
// caller holds b.mu.
func (b *Backend) activity(a *album) time.Time {
	if j := b.lastRun(a); j != nil {
		return runAt(j)
	}
	return time.Time{}
}

// lastRun is the album run of a that changed last, nil for none. The
// caller holds b.mu.
func (b *Backend) lastRun(a *album) *job {
	var last *job
	for _, j := range b.jobs {
		if j.album == a && j.Type == "album" && (last == nil || runAt(j).After(runAt(last))) {
			last = j
		}
	}
	return last
}

func runAt(j *job) time.Time {
	if j.FinishedAt != nil {
		return *j.FinishedAt
	}
	return j.UpdatedAt
}

// albumRecord is a's record, false when amdl keeps none. The caller holds
// b.mu.
func (b *Backend) albumRecord(a *album) (albumResource, bool) {
	m, states := b.albumMark(a)
	if m == nil {
		return albumResource{}, false
	}
	t := b.now()
	rec := albumResource{ActiveJobID: m.ActiveJobID, Album: domain.Album{
		ID: a.id, Name: a.title, ArtistName: a.artist.name, ArtistID: a.artist.id, ReleaseDate: a.releaseDate(), Genre: a.artist.genre,
		Artwork:    domain.Artwork{URL: a.artwork(), Colors: domain.ArtworkColors{Bg: a.bg, Text1: a.fg, Text2: "ffffff"}},
		ResolvedAt: &t, ReleaseTrackCount: len(a.tracks), CatalogState: domain.CatalogOK, WantedAll: m.WantedAll, Paused: m.Paused,
		Priority: domain.PriorityManual, CoverState: domain.CoverDone, ArtistCoverState: domain.CoverDone, AddedAt: t, UpdatedAt: t,
		Rollup: domain.Rollup{TracksWanted: m.TracksWanted, TracksDone: m.TracksDone, State: m.State},
	}}
	rec.ActivityAt = b.activity(a)
	if rec.ActivityAt.IsZero() {
		rec.ActivityAt = t
	}
	for _, st := range states {
		if st == domain.AudioFailed {
			rec.TracksFailed++
		}
	}
	return rec, true
}

func (b *Backend) records(filter func(albumResource) bool) []albumResource {
	var out []albumResource
	for _, a := range albums {
		if rec, ok := b.albumRecord(a); ok && (filter == nil || filter(rec)) {
			out = append(out, rec)
		}
	}
	return out
}

func (b *Backend) libraryAlbums(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	b.mu.Lock()
	defer b.mu.Unlock()
	states, flags := splitList(q["state"]), splitList(q["flag"])
	items := b.records(func(rec albumResource) bool {
		if len(states) > 0 && !slices.Contains(states, string(rec.State)) {
			return false
		}
		if len(flags) == 0 {
			return true
		}
		return (slices.Contains(flags, "paused") && rec.Paused) || (slices.Contains(flags, "failed") && rec.TracksFailed > 0)
	})
	if q.Get("sort") == "activity" {
		sort.SliceStable(items, func(x, y int) bool { return items[x].ActivityAt.After(items[y].ActivityAt) })
	}
	total := len(items)
	offset, _ := strconv.Atoi(q.Get("offset"))
	items = items[min(max(offset, 0), total):]
	if limit, _ := strconv.Atoi(q.Get("limit")); limit > 0 && limit < len(items) {
		items = items[:limit]
	}
	if items == nil {
		items = []albumResource{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// splitList reads a repeated, comma-separated query parameter.
func splitList(values []string) []string {
	var out []string
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func (b *Backend) librarySummary(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	albums := client.RecordCounts{States: map[domain.RecordState]int{domain.RecordNone: 0, domain.RecordPartial: 0, domain.RecordComplete: 0},
		Flags: map[string]int{}}
	for _, rec := range b.records(nil) {
		albums.Total++
		albums.States[rec.State]++
		if rec.Paused {
			albums.Flags["paused"]++
		}
		if rec.TracksFailed > 0 {
			albums.Flags["failed"]++
		}
	}
	empty := client.RecordCounts{States: map[domain.RecordState]int{domain.RecordNone: 0, domain.RecordPartial: 0, domain.RecordComplete: 0}, Flags: map[string]int{}}
	writeJSON(w, http.StatusOK, client.LibrarySummary{Albums: albums, Playlists: empty,
		Pending: map[domain.PendingAddState]int{domain.PendingAddPending: 0, domain.PendingAddFailed: 0}, Check: b.checkRun(0)})
}

// recordDo runs fn on the album record the path names, under b.mu.
func (b *Backend) recordDo(fn func(http.ResponseWriter, *http.Request, *album, time.Time)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		a := findAlbum(r.PathValue("id"))
		if a == nil {
			writeError(w, http.StatusNotFound, "resource_not_found", "no album record "+r.PathValue("id"))
			return
		}
		if _, ok := b.albumRecord(a); !ok {
			writeError(w, http.StatusNotFound, "resource_not_found", "no album record "+a.id)
			return
		}
		fn(w, r, a, b.now())
	}
}

// recordDetail is a's record with its tracks and their main slots, as GET
// /library/albums/{id} answers; a slot's size is the one its last run wrote.
func (b *Backend) recordDetail(w http.ResponseWriter, r *http.Request, a *album, now time.Time) {
	rec, _ := b.albumRecord(a)
	type slot struct {
		Slot       string            `json:"slot"`
		AudioState domain.AudioState `json:"audio_state"`
		FileSize   int64             `json:"file_size,omitempty"`
		Failures   int               `json:"failures"`
	}
	type track struct {
		SongID string `json:"song_id"`
		Name   string `json:"name"`
		Wanted bool   `json:"wanted"`
		Files  []slot `json:"files"`
	}
	out := struct {
		albumResource
		Sources []string `json:"sources"`
		Tracks  []track  `json:"tracks"`
	}{albumResource: rec, Sources: []string{"manual"}, Tracks: []track{}}
	for i, t := range a.tracks {
		id := songID(a, i)
		f, wanted := b.selections[a.id].slots[id]
		row := track{SongID: id, Name: t, Wanted: wanted, Files: []slot{}}
		if wanted {
			file := slot{Slot: domain.SlotMain, AudioState: f.state, FileSize: f.size}
			if f.state == domain.AudioFailed {
				file.Failures = 1
			}
			row.Files = append(row.Files, file)
		}
		out.Tracks = append(out.Tracks, row)
	}
	writeJSON(w, http.StatusOK, out)
}

// activeRun is a's queued or running job, nil for none.
func (b *Backend) activeRun(a *album) *job {
	return b.active(a.url())
}

func (b *Backend) downloadRecord(w http.ResponseWriter, r *http.Request, a *album, now time.Time) {
	delete(b.paused, a.id)
	if j := b.activeRun(a); j != nil {
		snap := j.snapshot()
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "job": snap})
		return
	}
	if m, _ := b.albumMark(a); m != nil && m.State == domain.RecordComplete {
		b.feedRecord(a)
		writeJSON(w, http.StatusOK, map[string]any{"status": "already_downloaded"})
		return
	}
	j := b.newJob(a, now)
	b.feed(j)
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "job": j.snapshot()})
}

func (b *Backend) resetRecord(w http.ResponseWriter, r *http.Request, a *album, now time.Time) {
	var req client.RecordReset
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_scope", "the body is not a reset: "+err.Error())
		return
	}
	if b.activeRun(a) != nil {
		writeError(w, http.StatusConflict, "run_active", a.title+" has a queued or running run; pause it first")
		return
	}
	if req.What == "all" {
		delete(b.paused, a.id)
	}
	sel := b.selections[a.id]
	slots := 0
	for id, file := range sel.slots {
		if len(req.States) > 0 && !slices.Contains(req.States, file.state) {
			continue
		}
		if len(req.Songs) == 0 || slices.Contains(req.Songs, id) {
			sel.slots[id] = demoSlot{state: domain.AudioPending}
			slots++
		}
	}
	if b.paused[a.id] || slots == 0 {
		b.feedRecord(a)
		writeJSON(w, http.StatusOK, map[string]any{"slots": slots, "job": nil})
		return
	}
	j := b.newJob(a, now)
	b.feed(j)
	snap := j.snapshot()
	writeJSON(w, http.StatusOK, map[string]any{"slots": slots, "job": snap})
}

func (b *Backend) pauseRecord(paused bool) func(http.ResponseWriter, *http.Request, *album, time.Time) {
	return func(w http.ResponseWriter, r *http.Request, a *album, now time.Time) {
		if paused {
			b.paused[a.id] = true
			if j := b.activeRun(a); j != nil {
				b.cancel(j, now)
			}
		} else {
			delete(b.paused, a.id)
			if m, _ := b.albumMark(a); m != nil && m.State != domain.RecordComplete && b.activeRun(a) == nil {
				b.feed(b.newJob(a, now))
			}
		}
		b.feedRecord(a)
		rec, _ := b.albumRecord(a)
		writeJSON(w, http.StatusOK, rec)
	}
}

func (b *Backend) removeRecord(w http.ResponseWriter, r *http.Request, a *album, now time.Time) {
	if b.activeRun(a) != nil {
		writeError(w, http.StatusConflict, "run_active", a.title+" has a queued or running run; pause it first")
		return
	}
	delete(b.selections, a.id)
	delete(b.paused, a.id)
	for _, j := range slices.Clone(b.jobs) {
		if j.album.id == a.id {
			b.drop(j)
		}
	}
	b.send(domain.DownloadFeedMessage{Type: "resource_deleted", ResourceKind: domain.ResourceAlbum, ResourceID: a.id,
		EventID: b.seq, StatusCounts: b.counts()})
	w.WriteHeader(http.StatusNoContent)
}

func (b *Backend) resetLibrary(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	reset, skipped := 0, 0
	for _, rec := range b.records(func(rec albumResource) bool { return rec.TracksFailed > 0 }) {
		a := findAlbum(rec.ID)
		if b.activeRun(a) != nil {
			skipped++
			continue
		}
		b.feed(b.newJob(a, now))
		reset++
	}
	writeJSON(w, http.StatusOK, map[string]any{"reset": reset, "skipped_active": skipped})
}

func (b *Backend) clearQueue(w http.ResponseWriter, r *http.Request) {
	var req client.ClearQueueRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	var res client.ClearQueueResult
	seen := map[string]bool{}
	var touched []*album
	for _, j := range slices.Clone(b.jobs) {
		if j.Status == domain.JobRunning && !req.IncludeRunning {
			res.SkippedRunning++
			continue
		}
		if j.Status != domain.JobQueued && j.Status != domain.JobRunning {
			continue
		}
		if j.album != nil {
			b.paused[j.album.id] = true
			if !seen[j.album.id] {
				seen[j.album.id] = true
				touched = append(touched, j.album)
			}
		}
		b.cancel(j, now)
		res.CancelledRuns++
	}
	for _, a := range touched {
		rec, ok := b.albumRecord(a)
		if ok && rec.TracksDone == 0 {
			delete(b.selections, a.id)
			delete(b.paused, a.id)
			for _, j := range slices.Clone(b.jobs) {
				if j.album != nil && j.album.id == a.id {
					b.drop(j)
				}
			}
			b.send(domain.DownloadFeedMessage{Type: "resource_deleted", ResourceKind: domain.ResourceAlbum, ResourceID: a.id,
				EventID: b.seq, StatusCounts: b.counts()})
			res.RemovedRecords++
		} else {
			res.PausedRecords++
			b.feedRecord(a)
		}
	}
	writeJSON(w, http.StatusOK, res)
}

func (b *Backend) clearDownloads(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Scope string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	if req.Scope != "completed" && req.Scope != "failed" && req.Scope != "all" {
		writeError(w, http.StatusBadRequest, "invalid_scope", "scope must be completed, failed or all")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var res client.ClearDownloadsResult
	match := func(rec albumResource) bool {
		switch req.Scope {
		case "completed":
			return rec.State == domain.RecordComplete
		case "failed":
			return rec.TracksFailed > 0 || rec.TracksGivenUp > 0 || rec.TracksMissing > 0
		default:
			return true
		}
	}
	for _, rec := range b.records(match) {
		a := findAlbum(rec.ID)
		if a == nil {
			continue
		}
		if b.activeRun(a) != nil {
			res.SkippedActive++
			continue
		}
		delete(b.selections, a.id)
		delete(b.paused, a.id)
		for _, j := range slices.Clone(b.jobs) {
			if j.album != nil && j.album.id == a.id {
				b.drop(j)
			}
		}
		b.send(domain.DownloadFeedMessage{Type: "resource_deleted", ResourceKind: domain.ResourceAlbum, ResourceID: a.id,
			EventID: b.seq, StatusCounts: b.counts()})
		res.RemovedRecords++
	}
	writeJSON(w, http.StatusOK, res)
}

// feedRecord tells the overview feeds a's record changed without a run.
// The caller holds b.mu.
func (b *Backend) feedRecord(a *album) {
	if rec, ok := b.albumRecord(a); ok {
		b.send(domain.DownloadFeedMessage{Type: "resource_updated", ResourceKind: domain.ResourceAlbum, ResourceID: a.id,
			Resource: rec, EventID: b.seq, StatusCounts: b.counts()})
	}
}

func (b *Backend) checkRun(id int64) *domain.CheckRun {
	if id == 0 {
		id = int64(len(b.checks))
	}
	if id < 1 || id > int64(len(b.checks)) {
		return nil
	}
	return b.checks[id-1]
}

// startCheck answers a disk check at once: the demo's files are all there.
func (b *Backend) startCheck(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	n := 0
	for _, rec := range b.records(nil) {
		n += rec.TracksDone
	}
	check := &domain.CheckRun{ID: int64(len(b.checks)) + 1, Trigger: domain.CheckManual, Scope: "all", StartedAt: now, FinishedAt: &now, Checked: n}
	b.checks = append(b.checks, check)
	b.send(domain.DownloadFeedMessage{Type: "check_updated", Check: check, EventID: b.seq, StatusCounts: b.counts()})
	writeJSON(w, http.StatusAccepted, map[string]any{"check": check})
}

// retryJob answers POST /downloads/{id}/retry as a record's run does: it
// resumes the record and queues the job again.
func (b *Backend) retryJob(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	j := b.job(r.PathValue("id"))
	switch {
	case j == nil:
		writeError(w, http.StatusNotFound, "job_not_found", "no such job")
		return
	case j.Status != domain.JobFailed && j.Status != domain.JobCancelled:
		writeError(w, errNotRetryable.status, errNotRetryable.code, errNotRetryable.message)
		return
	}
	if active := b.activeRun(j.album); active != nil {
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "job": active.snapshot()})
		return
	}
	delete(b.paused, j.album.id)
	b.retry(j, b.now())
	writeJSON(w, http.StatusAccepted, map[string]any{"status": "queued", "job": j.snapshot()})
}

// appleAlbums are the demo account's Apple Music library: some of the
// catalog's albums, newest added first.
var appleAlbums = []int{0, 4, 2, 7, 3}

func (b *Backend) appleStatus(w http.ResponseWriter, r *http.Request) {
	t := b.now().Add(-12 * time.Minute)
	acct := client.AppleLibraryAccountStatus{AccountID: demoAccountID, Name: "demo@example.com", Region: "us", Default: true, Enabled: true,
		Available: true, State: "idle",
		LastSync: &client.AppleLibraryRun{ID: "sync-1", Mode: "incremental", Trigger: "schedule", StartedAt: t, FinishedAt: &t, OK: true},
		Counts:   map[string]int{"albums": len(appleAlbums), "songs": 12, "playlists": 2, "artists": 3}}
	if r.Method == http.MethodPost {
		writeJSON(w, http.StatusAccepted, acct)
		return
	}
	writeJSON(w, http.StatusOK, client.AppleLibraryStatus{SyncIntervalMinutes: 30, FullSyncHours: 24, Accounts: []client.AppleLibraryAccountStatus{acct}})
}

func (b *Backend) appleList(w http.ResponseWriter, r *http.Request) {
	kind := r.PathValue("kind")
	t := b.now().Add(-12 * time.Minute)
	var items []domain.AppleLibraryItem
	switch kind {
	case "albums":
		b.mu.Lock()
		for n, i := range appleAlbums {
			a := albums[i]
			m, _ := b.albumMark(a)
			items = append(items, domain.AppleLibraryItem{ID: "l." + a.id, CatalogID: a.id, URL: a.url(), Name: a.title, ArtistName: a.artist.name,
				ArtworkURL: a.artwork(), Genre: a.artist.genre, ReleaseDate: a.releaseDate(), TrackCount: len(a.tracks),
				DateAdded: t.Add(-time.Duration(n) * 24 * time.Hour).Format(time.RFC3339), Resource: m})
		}
		b.mu.Unlock()
	case "songs":
		b.mu.Lock()
		for _, i := range appleAlbums[:2] {
			a := albums[i]
			for k := range min(6, len(a.tracks)) {
				id := songID(a, k)
				items = append(items, domain.AppleLibraryItem{ID: "i." + id, CatalogID: id, URL: a.url() + "?i=" + id, Name: a.tracks[k],
					ArtistName: a.artist.name, AlbumName: a.title, ArtworkURL: a.artwork(), DurationMS: durationMS(id), TrackNumber: k + 1,
					Resource: b.songMark(id)})
			}
		}
		b.mu.Unlock()
	case "playlists":
		p := playlists[0]
		items = append(items,
			domain.AppleLibraryItem{ID: "p.favourites", Name: "Favourite Songs", PlaylistKind: "favorites", ArtworkURL: albums[0].artwork(), TrackCount: 4},
			domain.AppleLibraryItem{ID: "p." + p.id, CatalogID: p.id, URL: "https://music.apple.com/us/playlist/" + slug(p.name) + "/" + p.id,
				Name: p.name, ArtistName: p.curator, PlaylistKind: "editorial", ArtworkURL: findAlbum(p.cover).artwork()})
	case "artists":
		for _, a := range artists[:3] {
			items = append(items, domain.AppleLibraryItem{ID: "r." + a.id, CatalogID: a.id, URL: a.url(), Name: a.name, Genre: a.genre})
		}
	default:
		writeError(w, http.StatusNotFound, "not_found", "no Apple library list "+kind)
		return
	}
	writeJSON(w, http.StatusOK, client.AppleLibraryPage{Kind: kind, Items: items, Total: len(items), SyncedAt: &t})
}

func (b *Backend) appleDownload(w http.ResponseWriter, r *http.Request) {
	var req client.AppleLibraryDownloadRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.Kind != "albums" && req.Kind != "songs" && req.Kind != "playlists" {
		writeError(w, http.StatusBadRequest, "invalid_request", "kind must be albums, songs or playlists")
		return
	}
	q := strings.ToLower(strings.TrimSpace(req.Q))
	resp := client.AppleLibraryDownloadResponse{
		Kind:    req.Kind,
		Account: req.Account,
		Q:       strings.TrimSpace(req.Q),
		Preview: req.Preview,
	}
	match := func(name, artist, album string) bool {
		if q == "" {
			return true
		}
		return strings.Contains(strings.ToLower(name), q) ||
			strings.Contains(strings.ToLower(artist), q) ||
			strings.Contains(strings.ToLower(album), q)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var urls []string
	switch req.Kind {
	case "albums":
		for _, i := range appleAlbums {
			a := albums[i]
			if !match(a.title, a.artist.name, "") {
				continue
			}
			resp.Total++
			m, _ := b.albumMark(a)
			switch {
			case m != nil && m.ActiveJobID != "" && m.WantedAll:
				resp.SkippedActive++
			case m != nil && m.State == domain.RecordComplete && m.WantedAll:
				resp.SkippedDownloaded++
			default:
				urls = append(urls, a.url())
			}
		}
	case "songs":
		for _, i := range appleAlbums[:2] {
			a := albums[i]
			for k := range min(6, len(a.tracks)) {
				if !match(a.tracks[k], a.artist.name, a.title) {
					continue
				}
				resp.Total++
				id := songID(a, k)
				m := b.songMark(id)
				switch {
				case m != nil && m.SongState == domain.AudioDone:
					resp.SkippedDownloaded++
				case m != nil && m.ActiveJobID != "" && m.SongState != "":
					resp.SkippedActive++
				default:
					urls = append(urls, "https://music.apple.com/us/song/"+id)
				}
			}
		}
	case "playlists":
		p := playlists[0]
		if match("Favourite Songs", "", "") {
			resp.Total++
			resp.SkippedUnavailable++
		}
		if match(p.name, p.curator, "") {
			resp.Total++
			plURL := "https://music.apple.com/us/playlist/" + slug(p.name) + "/" + p.id
			if a, _, ok := resolve(plURL); ok && b.active(a.url()) != nil {
				resp.SkippedActive++
			} else {
				urls = append(urls, plURL)
			}
		}
	}
	resp.Eligible = len(urls)
	if !req.Preview && len(urls) > 0 {
		batch := b.submitURLsLocked(urls, b.now())
		for _, res := range batch.Results {
			switch res.Status {
			case domain.SubmitAccepted, domain.SubmitPending:
				resp.Queued++
			case domain.SubmitAlreadyDownloaded:
				resp.SkippedDownloaded++
			case domain.SubmitDuplicateActive, domain.SubmitDuplicateInRequest:
				resp.SkippedActive++
			default:
				resp.Failed++
			}
		}
	}
	status := http.StatusOK
	if resp.Queued > 0 {
		status = http.StatusAccepted
	}
	writeJSON(w, status, resp)
}

func (b *Backend) appleTracks(w http.ResponseWriter, r *http.Request) {
	a := albums[0]
	var items []domain.AppleLibraryTrack
	for k := range 4 {
		id := songID(a, k)
		items = append(items, domain.AppleLibraryTrack{Position: k, SongID: "i." + id, CatalogID: id, URL: a.url() + "?i=" + id,
			Name: a.tracks[k], ArtistName: a.artist.name, AlbumName: a.title, DurationMS: durationMS(id), ArtworkURL: a.artwork()})
	}
	t := b.now()
	writeJSON(w, http.StatusOK, client.AppleLibraryTracks{PlaylistID: r.PathValue("id"), Items: items, Total: len(items), ReadAt: &t})
}
