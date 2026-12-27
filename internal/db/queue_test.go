package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
)

// queueStore opens a store holding queued jobs q1..qn created in that order,
// each at the end of the run order, plus a running and a completed job.
func queueStore(t *testing.T, n int) *Store {
	t.Helper()
	store := openStore(t)
	now := time.Now().UTC()
	add := func(id string, status domain.JobStatus) {
		job := domain.Job{ID: id, Input: id, Type: "song", Storefront: "us", CanonicalKey: "song:us:" + id, Status: status, CreatedAt: now, UpdatedAt: now}
		if err := store.CreateJob(context.Background(), job); err != nil {
			t.Fatal(err)
		}
	}
	add("running", domain.JobRunning)
	add("done", domain.JobCompleted)
	for i := 1; i <= n; i++ {
		add("q"+strconv.Itoa(i), domain.JobQueued)
	}
	return store
}

func queuedIDs(t *testing.T, store *Store) []string {
	t.Helper()
	ids, err := store.QueuedJobIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func queueOrders(t *testing.T, store *Store) map[string]int64 {
	t.Helper()
	rows, err := store.db.Query(`SELECT id, queue_order FROM runs`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var order int64
		if err := rows.Scan(&id, &order); err != nil {
			t.Fatal(err)
		}
		out[id] = order
	}
	return out
}

func TestCreateJobAppendsToRunOrder(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 3)
	orders := queueOrders(t, store)
	if orders["q1"] >= orders["q2"] || orders["q2"] >= orders["q3"] || orders["q3"]-orders["q2"] != QueueOrderGap {
		t.Fatalf("queue orders = %v, want q1 < q2 < q3, %d apart", orders, QueueOrderGap)
	}
	next, err := store.NextQueueOrder(context.Background())
	if err != nil || next != orders["q3"]+QueueOrderGap {
		t.Fatalf("NextQueueOrder = %d (%v), want %d", next, err, orders["q3"]+QueueOrderGap)
	}
	job, err := store.GetJob(context.Background(), "q2")
	if err != nil || job.QueueOrder == nil || *job.QueueOrder != orders["q2"] {
		t.Fatalf("GetJob(q2).QueueOrder = %v (%v), want %d", job.QueueOrder, err, orders["q2"])
	}
}

func TestMoveQueuedJobPlacements(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		job   string
		place Placement
		want  []string
	}{
		{"before", "q4", Placement{Before: "q2"}, []string{"q1", "q4", "q2", "q3"}},
		{"after", "q1", Placement{After: "q3"}, []string{"q2", "q3", "q1", "q4"}},
		{"after last", "q2", Placement{After: "q4"}, []string{"q1", "q3", "q4", "q2"}},
		{"before first", "q3", Placement{Before: "q1"}, []string{"q3", "q1", "q2", "q4"}},
		{"first", "q4", Placement{Edge: EdgeFirst}, []string{"q4", "q1", "q2", "q3"}},
		{"last", "q1", Placement{Edge: EdgeLast}, []string{"q2", "q3", "q4", "q1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := queueStore(t, 4)
			before := queueOrders(t, store)
			job, events, err := store.MoveQueuedJob(context.Background(), tc.job, tc.place)
			if err != nil {
				t.Fatal(err)
			}
			if got := queuedIDs(t, store); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("run order = %v, want %v", got, tc.want)
			}
			// Only the moved job's value changed, so one snapshot tells a
			// client everything.
			after := queueOrders(t, store)
			for id, order := range before {
				if id != tc.job && after[id] != order {
					t.Errorf("%s.queue_order changed %d -> %d", id, order, after[id])
				}
			}
			if job.ID != tc.job || job.QueueOrder == nil || *job.QueueOrder != after[tc.job] {
				t.Fatalf("returned job = %s order %v, want %s order %d", job.ID, job.QueueOrder, tc.job, after[tc.job])
			}
			if len(events) != 1 || events[0].JobID != tc.job || events[0].Type != domain.EventJobMoved || events[0].ID == 0 {
				t.Fatalf("events = %+v, want one stored job_moved for %s", events, tc.job)
			}
			var payload struct {
				ID         string `json:"id"`
				Status     string `json:"status"`
				QueueOrder *int64 `json:"queue_order"`
			}
			if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID != tc.job || payload.Status != "queued" || payload.QueueOrder == nil || *payload.QueueOrder != after[tc.job] {
				t.Fatalf("job_moved payload = %s, want the job with queue_order %d", events[0].Payload, after[tc.job])
			}
		})
	}
}

func TestMoveQueuedJobBeforeHigherPriorityAnchorChangesNextClaim(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 3)
	ctx := t.Context()
	for _, id := range []string{"q1", "q2"} {
		if err := store.SetRunPriority(ctx, id, domain.PriorityNow); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetRunPriority(ctx, "q3", domain.PriorityManual); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.MoveQueuedJob(ctx, "q3", Placement{Before: "q1"}); err != nil {
		t.Fatal(err)
	}
	if got := queuedIDs(t, store); !slices.Equal(got, []string{"q3", "q1", "q2"}) {
		t.Errorf("run order after move = %v, want q3 first", got)
	}
	if id, ok, err := store.NextQueuedJobID(ctx, nil); err != nil || !ok || id != "q3" {
		t.Fatalf("next queued job = %q, ok=%v, err=%v, want q3", id, ok, err)
	}
}

func TestMoveQueuedJobInPlaceWritesNothing(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 3)
	before := queueOrders(t, store)
	for _, tc := range []struct {
		job   string
		place Placement
	}{
		{"q2", Placement{Before: "q3"}},
		{"q2", Placement{After: "q1"}},
		{"q2", Placement{Before: "q2"}},
		{"q2", Placement{After: "q2"}},
		{"q1", Placement{Edge: EdgeFirst}},
		{"q3", Placement{Edge: EdgeLast}},
	} {
		_, events, err := store.MoveQueuedJob(context.Background(), tc.job, tc.place)
		if err != nil {
			t.Fatalf("%s %+v: %v", tc.job, tc.place, err)
		}
		if len(events) != 0 || !reflect.DeepEqual(queueOrders(t, store), before) {
			t.Fatalf("%s %+v: events %+v, orders %v -> %v; want nothing written", tc.job, tc.place, events, before, queueOrders(t, store))
		}
	}
}

func TestMoveQueuedJobRefusesJobsOutsideTheQueue(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 2)
	ctx := context.Background()
	if _, _, err := store.MoveQueuedJob(ctx, "missing", Placement{Edge: EdgeFirst}); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("move missing job: %v, want ErrJobNotFound", err)
	}
	for _, id := range []string{"running", "done"} {
		_, _, err := store.MoveQueuedJob(ctx, id, Placement{Edge: EdgeFirst})
		if !errors.Is(err, ErrJobNotQueued) || !strings.Contains(err.Error(), id) {
			t.Fatalf("move %s job: %v, want ErrJobNotQueued naming it", id, err)
		}
	}
	for _, anchor := range []string{"running", "done", "missing"} {
		_, _, err := store.MoveQueuedJob(ctx, "q2", Placement{Before: anchor})
		if !errors.Is(err, ErrJobNotQueued) || !strings.Contains(err.Error(), anchor) {
			t.Fatalf("move before %s: %v, want ErrJobNotQueued naming the anchor", anchor, err)
		}
	}
	if got := queuedIDs(t, store); !reflect.DeepEqual(got, []string{"q1", "q2"}) {
		t.Fatalf("run order after refused moves = %v", got)
	}
}

// When no integer is left between the new neighbors, the queue is renumbered
// and every job whose value changed gets its own job_moved, the moved job's
// last.
func TestMoveQueuedJobRenumbersWhenNoGapIsLeft(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 3)
	ctx := context.Background()
	for id, order := range map[string]int64{"q1": 10, "q2": 11, "q3": 12} {
		if err := store.SetQueueOrder(ctx, id, order); err != nil {
			t.Fatal(err)
		}
	}
	_, events, err := store.MoveQueuedJob(ctx, "q3", Placement{After: "q1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := queuedIDs(t, store); !reflect.DeepEqual(got, []string{"q1", "q3", "q2"}) {
		t.Fatalf("run order = %v, want [q1 q3 q2]", got)
	}
	orders := queueOrders(t, store)
	if orders["q1"] != QueueOrderGap || orders["q3"] != 2*QueueOrderGap || orders["q2"] != 3*QueueOrderGap {
		t.Fatalf("orders = %v, want the queue renumbered %d apart", orders, QueueOrderGap)
	}
	var got []string
	for _, ev := range events {
		if ev.Type != domain.EventJobMoved {
			t.Fatalf("event %+v, want job_moved", ev)
		}
		got = append(got, ev.JobID)
	}
	if !reflect.DeepEqual(got, []string{"q1", "q2", "q3"}) {
		t.Fatalf("job_moved for %v, want every renumbered job with the moved one last", got)
	}

	// Repeated moves into one gap keep working past its 20 halvings.
	for i := 0; i < 25; i++ {
		target, anchor := "q2", "q1"
		if i%2 == 1 {
			target, anchor = "q3", "q1"
		}
		if _, _, err := store.MoveQueuedJob(ctx, target, Placement{After: anchor}); err != nil {
			t.Fatalf("move %d: %v", i, err)
		}
		if got := queuedIDs(t, store); got[0] != "q1" || got[1] != target {
			t.Fatalf("move %d: run order = %v, want %s right after q1", i, got, target)
		}
	}
}

func TestListJobsSortsByQueueOrder(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 3)
	ctx := context.Background()
	if _, _, err := store.MoveQueuedJob(ctx, "q3", Placement{Edge: EdgeFirst}); err != nil {
		t.Fatal(err)
	}
	jobs, _, err := store.ListJobs(ctx, JobListFilter{Sort: JobListSortQueueOrder, Order: JobListOrderAsc})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(jobs); !reflect.DeepEqual(got, []string{"q3", "q1", "q2", "running", "done"}) {
		t.Fatalf("sort=queue_order asc = %v, want the queue in run order, then the rest in insertion order", got)
	}
	jobs, _, err = store.ListJobs(ctx, JobListFilter{Sort: JobListSortQueueOrder, Order: JobListOrderDesc, Statuses: []domain.JobStatus{domain.JobQueued}})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(jobs); !reflect.DeepEqual(got, []string{"q2", "q1", "q3"}) {
		t.Fatalf("sort=queue_order desc = %v, want [q2 q1 q3]", got)
	}
}

func TestPreviewMetadataGuardsAndClaimOrder(t *testing.T) {
	t.Parallel()
	store := queueStore(t, 3)
	ctx := context.Background()

	if _, _, err := store.MoveQueuedJob(ctx, "q3", Placement{Edge: EdgeFirst}); err != nil {
		t.Fatal(err)
	}
	untitled, err := store.ListQueuedJobsWithoutTitle(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(untitled); !reflect.DeepEqual(got, []string{"q3", "q1", "q2"}) {
		t.Fatalf("ListQueuedJobsWithoutTitle = %v, want [q3 q1 q2]", got)
	}

	meta := JobPreviewMetadata{
		Storefront: "jp", Title: "Mahoutsukai no Yoru OST", ArtistName: "Hideyuki Fukasawa",
		ArtworkURL: "https://art.example/{w}x{h}.jpg", ArtworkColors: domain.ArtworkColors{Bg: "112233"},
	}
	applied, err := store.SetJobPreviewMetadata(ctx, "q3", meta)
	if err != nil || !applied {
		t.Fatalf("SetJobPreviewMetadata(q3) = (%v, %v), want (true, nil)", applied, err)
	}
	// Already titled or non-queued rows must not be overwritten.
	if applied, err := store.SetJobPreviewMetadata(ctx, "q3", meta); err != nil || applied {
		t.Fatalf("second SetJobPreviewMetadata(q3) = (%v, %v), want (false, nil)", applied, err)
	}
	if applied, err := store.SetJobPreviewMetadata(ctx, "running", meta); err != nil || applied {
		t.Fatalf("SetJobPreviewMetadata(running) = (%v, %v), want (false, nil)", applied, err)
	}

	q3, err := store.GetJob(ctx, "q3")
	if err != nil {
		t.Fatal(err)
	}
	if q3.Title != meta.Title || q3.ArtistName != meta.ArtistName || q3.ArtworkURL != meta.ArtworkURL || q3.ArtworkBgColor != "112233" {
		t.Fatalf("q3 metadata = %+v", q3)
	}
	untitled, err = store.ListQueuedJobsWithoutTitle(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(untitled); !reflect.DeepEqual(got, []string{"q1", "q2"}) {
		t.Fatalf("ListQueuedJobsWithoutTitle after update = %v, want [q1 q2]", got)
	}

	// Record preview fills unresolved unnamed records without setting resolved_at.
	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "6839489816", WantedAll: true, Source: domain.SourceManual}); err != nil {
		t.Fatal(err)
	}
	if applied, err := store.SetRecordPreviewMetadata(ctx, domain.ResourceAlbum, "6839489816", meta); err != nil || !applied {
		t.Fatalf("SetRecordPreviewMetadata(album) = (%v, %v), want (true, nil)", applied, err)
	}
	album, err := store.GetAlbum(ctx, "6839489816")
	if err != nil {
		t.Fatal(err)
	}
	if album.Name != meta.Title || album.Artwork.URL != meta.ArtworkURL || album.ResolvedAt != nil {
		t.Fatalf("album preview = %+v, want title/art with nil ResolvedAt", album)
	}
	if applied, err := store.SetRecordPreviewMetadata(ctx, domain.ResourceAlbum, "6839489816", meta); err != nil || applied {
		t.Fatalf("second SetRecordPreviewMetadata(album) = (%v, %v), want (false, nil)", applied, err)
	}
}

func TestParsePlacement(t *testing.T) {
	t.Parallel()
	if got, err := ParsePlacement("j1", "", ""); err != nil || got != (Placement{Before: "j1"}) {
		t.Fatalf("ParsePlacement(before) = (%+v, %v)", got, err)
	}
	if got, err := ParsePlacement("", "j2", ""); err != nil || got != (Placement{After: "j2"}) {
		t.Fatalf("ParsePlacement(after) = (%+v, %v)", got, err)
	}
	if got, err := ParsePlacement("", "", EdgeFirst); err != nil || got != (Placement{Edge: EdgeFirst}) {
		t.Fatalf("ParsePlacement(first) = (%+v, %v)", got, err)
	}
	if got, err := ParsePlacement("", "", EdgeLast); err != nil || got != (Placement{Edge: EdgeLast}) {
		t.Fatalf("ParsePlacement(last) = (%+v, %v)", got, err)
	}
	for _, bad := range [][3]string{
		{"", "", ""},
		{"j1", "j2", ""},
		{"j1", "", EdgeFirst},
		{"", "", "middle"},
	} {
		if _, err := ParsePlacement(bad[0], bad[1], bad[2]); !errors.Is(err, ErrInvalidPlacement) {
			t.Fatalf("ParsePlacement(%q,%q,%q) err = %v, want ErrInvalidPlacement", bad[0], bad[1], bad[2], err)
		}
	}
}

func TestFrontQueueOrderPromoteAndMovePriorityConsistency(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	for i, id := range []string{"m1", "m2", "m3"} {
		job := domain.Job{
			ID: id, Input: id, Type: "album", Storefront: "us",
			Status: domain.JobQueued, Priority: domain.PriorityManual,
			CreatedAt: now.Add(time.Duration(i) * time.Second), UpdatedAt: now,
		}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatal(err)
		}
	}

	// Inserting a PriorityNow job with FrontQueueOrder places it strictly before
	// every existing queued job in both claim order and queue_order listings.
	frontOrd, err := store.FrontQueueOrder(ctx)
	if err != nil {
		t.Fatal(err)
	}
	headJob := domain.Job{
		ID: "head1", Input: "head1", Type: "album", Storefront: "us",
		Status: domain.JobQueued, Priority: domain.PriorityNow, QueueOrder: &frontOrd,
		CreatedAt: now.Add(10 * time.Second), UpdatedAt: now,
	}
	if err := store.CreateJob(ctx, headJob); err != nil {
		t.Fatal(err)
	}
	if got := queuedIDs(t, store); !reflect.DeepEqual(got, []string{"head1", "m1", "m2", "m3"}) {
		t.Fatalf("QueuedJobIDs after front insert = %v", got)
	}
	listed, _, err := store.ListJobs(ctx, JobListFilter{
		Statuses: []domain.JobStatus{domain.JobQueued}, Sort: JobListSortQueueOrder, Order: JobListOrderAsc,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(listed); !reflect.DeepEqual(got, []string{"head1", "m1", "m2", "m3"}) {
		t.Fatalf("ListJobs(sort=queue_order) = %v, want [head1 m1 m2 m3]", got)
	}

	// PromoteQueuedJob on m3 must update BOTH priority and queue_order below head1.
	promoted, events, err := store.PromoteQueuedJob(ctx, "m3", domain.PriorityNow)
	if err != nil {
		t.Fatal(err)
	}
	if promoted.Priority != domain.PriorityNow || promoted.QueueOrder == nil || *promoted.QueueOrder >= frontOrd {
		t.Fatalf("promoted m3 = priority:%d order:%v, want PriorityNow and < %d", promoted.Priority, promoted.QueueOrder, frontOrd)
	}
	if len(events) != 1 || events[0].Type != domain.EventJobMoved || events[0].JobID != "m3" {
		t.Fatalf("PromoteQueuedJob events = %+v", events)
	}
	if got := queuedIDs(t, store); !reflect.DeepEqual(got, []string{"m3", "head1", "m1", "m2"}) {
		t.Fatalf("QueuedJobIDs after promote = %v", got)
	}
	listed, _, err = store.ListJobs(ctx, JobListFilter{
		Statuses: []domain.JobStatus{domain.JobQueued}, Sort: JobListSortQueueOrder, Order: JobListOrderAsc,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(listed); !reflect.DeepEqual(got, []string{"m3", "head1", "m1", "m2"}) {
		t.Fatalf("ListJobs after promote = %v, want [m3 head1 m1 m2]", got)
	}

	// Dragging PriorityNow job m3 behind PriorityManual job m1 relaxes its priority
	// so claim order (priority, queue_order) agrees with the user's explicit move.
	if _, _, err := store.MoveQueuedJob(ctx, "m3", Placement{After: "m1"}); err != nil {
		t.Fatal(err)
	}
	if got := queuedIDs(t, store); !reflect.DeepEqual(got, []string{"head1", "m1", "m3", "m2"}) {
		t.Fatalf("QueuedJobIDs after moving m3 after m1 = %v, want [head1 m1 m3 m2]", got)
	}
	m3After, err := store.GetJob(ctx, "m3")
	if err != nil {
		t.Fatal(err)
	}
	if m3After.Priority != domain.PriorityManual {
		t.Fatalf("m3 priority after moving behind manual = %d, want %d", m3After.Priority, domain.PriorityManual)
	}
}

func TestMoveAndSubmitClaimDisplayOrderAgreement(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	assertOrderMatches := func(step string, want []string) {
		t.Helper()
		claim, err := store.QueuedJobIDs(ctx)
		if err != nil {
			t.Fatalf("%s: QueuedJobIDs: %v", step, err)
		}
		listed, _, err := store.ListJobs(ctx, JobListFilter{
			Statuses: []domain.JobStatus{domain.JobQueued},
			Sort:     JobListSortQueueOrder,
			Order:    JobListOrderAsc,
		})
		if err != nil {
			t.Fatalf("%s: ListJobs(sort=queue_order): %v", step, err)
		}
		display := idsOf(listed)
		if !reflect.DeepEqual(claim, display) {
			t.Fatalf("%s: claim order %v != display order %v", step, claim, display)
		}
		if want != nil && !reflect.DeepEqual(claim, want) {
			t.Fatalf("%s: order = %v, want %v", step, claim, want)
		}
	}

	// Seed manual M and auto A.
	if err := store.CreateJob(ctx, domain.Job{
		ID: "M", Input: "M", Type: "album", Storefront: "us",
		Status: domain.JobQueued, Priority: domain.PriorityManual,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateJob(ctx, domain.Job{
		ID: "A", Input: "A", Type: "album", Storefront: "us",
		Status: domain.JobQueued, Priority: domain.PriorityAuto,
		CreatedAt: now.Add(time.Second), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	assertOrderMatches("initial [M A]", []string{"M", "A"})

	// Move manual M behind auto A (relaxes M's priority to match A).
	if _, _, err := store.MoveQueuedJob(ctx, "M", Placement{After: "A"}); err != nil {
		t.Fatal(err)
	}
	assertOrderMatches("after moving M behind A", []string{"A", "M"})

	// Submit new manual N (higher priority than auto A/M): both claim and
	// display must place N ahead of A and M ([N A M]), never splitting into
	// claim=[N A M] vs display=[A M N].
	if err := store.CreateJob(ctx, domain.Job{
		ID: "N", Input: "N", Type: "album", Storefront: "us",
		Status: domain.JobQueued, Priority: domain.PriorityManual,
		CreatedAt: now.Add(2 * time.Second), UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	assertOrderMatches("after submitting manual N", []string{"N", "A", "M"})

	// Moving N explicitly to EdgeFirst keeps claim === display === [N A M].
	if _, _, err := store.MoveQueuedJob(ctx, "N", Placement{Edge: EdgeFirst}); err != nil {
		t.Fatal(err)
	}
	assertOrderMatches("after moving N to head", []string{"N", "A", "M"})

	// Also verify ListRecoverableJobs agrees with QueuedJobIDs.
	rec, err := store.ListRecoverableJobs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := idsOf(rec); !reflect.DeepEqual(got, []string{"N", "A", "M"}) {
		t.Fatalf("ListRecoverableJobs = %v, want [N A M]", got)
	}
}
