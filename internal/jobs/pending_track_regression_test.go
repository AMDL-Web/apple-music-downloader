package jobs

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/testwait"
)

func pendingStatus(t *testing.T, m *Manager, id int64, want domain.PendingStatus) domain.PendingAddStatus {
	t.Helper()
	st, err := m.GetPendingStatus(t.Context(), id)
	if err != nil || st.Status != want || (want == domain.PendingStatusFailed && (st.AlreadyDownloaded || st.Error == "")) {
		t.Fatalf("pending %d = %+v (%v), want %s", id, st, err, want)
	}
	return st
}

func pendingSong(t *testing.T, m *Manager) int64 {
	t.Helper()
	row, err := m.AddPending(t.Context(), domain.PendingAdd{
		Kind: domain.PendingSong, CatalogID: "102", AlbumHint: "album", Source: domain.SourceManual,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row.ID
}

func waitResolved(t *testing.T, m *Manager, id int64) {
	t.Helper()
	// resolveOne holds coordMu across both the row deletion and finishResolve.
	// Sample between transitions so the tracker has caught up when the row
	// disappears, without polling GetPendingStatus for the expected outcome.
	testwait.Until(t, 5*time.Second, "resolver drained pending add", func() bool {
		if !m.coordMu.TryLock() {
			return false
		}
		defer m.coordMu.Unlock()
		_, err := m.store.GetPending(t.Context(), id)
		if err != nil && !errors.Is(err, db.ErrPendingNotFound) {
			t.Fatalf("read pending %d: %v", id, err)
		}
		return errors.Is(err, db.ErrPendingNotFound)
	}, func(done bool) bool { return done })
}

func startSong101(t *testing.T, m *Manager, proc *recordProcessor) string {
	t.Helper()
	proc.started, proc.hold = make(chan domain.Job, 2), make(chan struct{})
	startManager(t, m)
	first := m.SubmitBatch(t.Context(), []string{"song|us|101|album"}, nil)
	if first.Accepted != 1 || first.Results[0].Job == nil {
		t.Fatalf("submit 101 = %+v", first)
	}
	select {
	case j := <-proc.started:
		if j.ID != first.Results[0].Job.ID {
			t.Fatalf("started wrong run %s", j.ID)
		}
		return j.ID
	case <-time.After(5 * time.Second):
		t.Fatal("101 never started")
		return ""
	}
}

func TestPendingTrackUnplannedRunningJobIncludesAppendedSong(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		slotErr  error
		wantSlot domain.AudioState
		wantJob  domain.JobStatus
		artist   bool
	}{
		{"given_up_and_retry_101_only", nonRetryableErr{msg: "permanent"}, domain.AudioGivenUp, domain.JobFailed, false},
		{"codec_unavailable", errUnavailableCodec, domain.AudioUnavailable, domain.JobCompleted, false},
		{"catalog_unavailable", nil, "", domain.JobCompleted, false},
		{"before_plan_failure", nil, "", domain.JobFailed, false},
		{"success_without_polling", nil, domain.AudioDone, domain.JobCompleted, false},
		{"whole_album_without_polling", nil, domain.AudioDone, domain.JobCompleted, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"101", "102"}, outcome: func(slot PlannedSlot) error {
				if slot.SongID == "102" {
					return tc.slotErr
				}
				return nil
			}}
			if tc.name == "catalog_unavailable" {
				proc.tracks = []string{"101"}
			}
			if tc.name == "before_plan_failure" {
				proc.runErr = errors.New("catalog failed")
			}
			m, store := newRecordManager(t, proc, config.Default())
			first := startSong101(t, m, proc)
			var id int64
			if tc.artist {
				m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art": {"album"}}})
				id = m.SubmitBatch(ctx, []string{"artist|us|art"}, nil).Results[0].PendingID
			} else {
				id = pendingSong(t, m)
			}
			waitResolved(t, m, id)
			if tc.wantSlot != domain.AudioDone {
				if st := pendingStatus(t, m, id, domain.PendingStatusQueuedForPicker); len(st.JobIDs) != 0 {
					t.Fatalf("claimed unplanned run: %+v", st)
				}
			}
			close(proc.hold)
			job := waitTerminal(t, m, first)
			if job.Status != tc.wantJob {
				t.Fatalf("run = %s, want %s", job.Status, tc.wantJob)
			}
			if tc.wantSlot == "" {
				if st := pendingStatus(t, m, id, domain.PendingStatusFailed); len(st.JobIDs) != 0 {
					t.Fatalf("matched omitted song: %+v", st)
				}
				return
			}
			f := fileState(t, store, "album", "102", domain.SlotMain)
			if f.AudioState != tc.wantSlot || f.LastRunID != first {
				t.Fatalf("102 = %+v, want %s from %s", f, tc.wantSlot, first)
			}
			switch tc.wantSlot {
			case domain.AudioDone:
				out, err := m.ClearQueue(ctx, ClearQueueRequest{})
				if err != nil || out != (ClearQueueResult{}) {
					t.Fatalf("clear completed queue = %+v, %v", out, err)
				}
				alb, err := store.GetAlbum(ctx, "album")
				if err != nil || alb.Paused || alb.State != domain.RecordComplete || alb.TracksDone != 2 {
					t.Fatalf("completed album = %+v, %v", alb, err)
				}
			case domain.AudioUnavailable:
				again := pendingSong(t, m)
				waitPendingStatus(t, m, again, domain.PendingStatusFailed)
			case domain.AudioGivenUp:
				reset, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "album", What: ResetAudio, SongIDs: []string{"101"}})
				if err != nil || reset.Run == nil {
					t.Fatalf("reset = %+v, %v", reset, err)
				}
				if retry := waitTerminal(t, m, reset.Run.ID); retry.Status != domain.JobCompleted || len(proc.lastPlan().Slots) != 1 || proc.lastPlan().Slots[0].SongID != "101" {
					t.Fatalf("retry = %+v, slots = %+v", retry, proc.lastPlan().Slots)
				}
			}
			if st := pendingStatus(t, m, id, domain.PendingStatusJobCreated); st.AlreadyDownloaded || !slices.Equal(st.JobIDs, []string{first}) {
				t.Fatalf("wrong plan association: %+v", st)
			}
		})
	}
}

func TestPendingTrackStopBeforePlan(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"cancel", "clear", "clear_artist"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			proc := &recordProcessor{}
			m, store := newRecordManager(t, proc, config.Default())
			if action == "clear_artist" {
				seedPendingAlbum(t, store, "done", domain.AudioDone)
			}
			first := startSong101(t, m, proc)
			var id int64
			if action == "clear_artist" {
				m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art": {"album", "done"}}})
				id = m.SubmitBatch(ctx, []string{"artist|us|art"}, nil).Results[0].PendingID
			} else {
				id = pendingSong(t, m)
			}
			waitResolved(t, m, id)
			if action == "cancel" {
				if err := m.Cancel(ctx, first); err != nil {
					t.Fatal(err)
				}
				pendingStatus(t, m, id, domain.PendingStatusFailed)
				return
			}
			out, err := m.ClearQueue(ctx, ClearQueueRequest{IncludeRunning: true})
			if err != nil || out.RemovedRecords != 1 {
				t.Fatalf("clear = %+v, %v", out, err)
			}
			if action == "clear_artist" {
				st := pendingStatus(t, m, id, domain.PendingStatusFailed)
				if len(st.Resources) != 1 || st.Resource == nil || st.Resource.ID != "done" || len(st.JobIDs) != 0 {
					t.Fatalf("stale reference: %+v", st)
				}
			} else if st := pendingStatus(t, m, id, domain.PendingStatusRemoved); st.Resource != nil || len(st.Resources)+len(st.JobIDs) != 0 {
				t.Fatalf("stale reference: %+v", st)
			}
		})
	}
}

// Persist the plan selected before the resolver widened the record. The
// worker still has to notify the tracker after the new waiter is registered.
type omittedSongProcessor struct{ recordProcessor }

func (p *omittedSongProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter Reporter) error {
	if len(p.lastPlan().Slots) > 0 {
		return p.recordProcessor.ProcessJob(ctx, job, reporter)
	}
	m := reporter.(*Manager)
	if err := m.ApplyAlbumRead(ctx, db.AlbumRead{
		Album:      domain.Album{ID: job.ResourceID, ReleaseTrackCount: 2},
		Tracks:     []domain.Track{{SongID: "101", SongNumber: 1}, {SongID: "102", SongNumber: 2}},
		Storefront: "us",
	}); err != nil {
		return err
	}
	due, err := m.store.DueSlots(ctx, job.ResourceKind, job.ResourceID, time.Now())
	if err != nil || len(due) != 1 {
		return errors.New("expected only 101 due before widening")
	}
	plan := Plan{Planned: true, Slots: []PlannedSlot{{FileKey: due[0].File.FileKey}}}
	p.mu.Lock()
	p.plans = append(p.plans, plan)
	p.mu.Unlock()
	p.started <- job
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.hold:
	}
	raw, err := encodePlan(plan)
	if err != nil {
		return err
	}
	if err := m.store.SetRunPlan(ctx, job.ID, raw); err != nil {
		return err
	}
	m.onRunPlanned(ctx, job, plan)
	return m.SlotDone(ctx, job.ID, plan.Slots[0].FileKey, db.FileOutcome{Codec: "alac", Path: "album/101.m4a"})
}

func TestPendingTrackPlanSelectedBeforeWidening(t *testing.T) {
	t.Parallel()
	proc := &omittedSongProcessor{recordProcessor{dir: t.TempDir(), tracks: []string{"101", "102"}}}
	m, store := newRecordManager(t, proc, config.Default())
	first := startSong101(t, m, &proc.recordProcessor)
	id := pendingSong(t, m)
	waitResolved(t, m, id)
	close(proc.hold)
	st := waitPendingStatus(t, m, id, domain.PendingStatusJobCreated)
	if len(st.JobIDs) != 1 || st.JobIDs[0] == first {
		t.Fatalf("matched old plan: %+v", st)
	}
	waitTerminal(t, m, st.JobIDs[0])
	if f := fileState(t, store, "album", "102", domain.SlotMain); f.LastRunID != st.JobIDs[0] {
		t.Fatalf("102 ran in %s, expected %v", f.LastRunID, st.JobIDs)
	}
}

func seedPendingAlbum(t *testing.T, store *db.Store, album string, states ...domain.AudioState) {
	t.Helper()
	ctx, now := t.Context(), time.Now().UTC()
	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: album, WantedAll: true, Source: domain.SourceArtist, Now: now}); err != nil {
		t.Fatal(err)
	}
	var tracks []domain.Track
	for i := range states {
		tracks = append(tracks, domain.Track{SongID: strconv.Itoa(101 + i), SongNumber: i + 1, TrackNumber: i + 1})
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{Album: domain.Album{ID: album, ReleaseTrackCount: len(tracks)}, Tracks: tracks, Storefront: "us", Now: now}); err != nil {
		t.Fatal(err)
	}
	for i, state := range states {
		key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: album, SongID: tracks[i].SongID, Slot: domain.SlotMain}
		var err error
		switch state {
		case domain.AudioDone, domain.AudioMissing:
			err = store.MarkFileDone(ctx, key, db.FileOutcome{Path: album + "/" + key.SongID + ".m4a", Codec: "alac", Now: now})
			if err == nil && state == domain.AudioMissing {
				_, err = store.MarkFileMissing(ctx, key, now.Add(time.Second))
			}
		case domain.AudioGivenUp, domain.AudioFailed:
			_, err = store.MarkFileFailed(ctx, key, db.FileFailure{Error: "slot failed", NonRetryable: state == domain.AudioGivenUp, GiveUpAfter: 5, Now: now})
		case domain.AudioUnavailable:
			err = store.MarkFileUnavailable(ctx, key, "old", now)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestPendingTrackGivenUpWatchNeverBinds101OnlyReset(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, store := newRecordManager(t, keyedProcessor{}, config.Default())
	m.capacity = 1
	seedPendingAlbum(t, store, "album", domain.AudioDone, domain.AudioPending)
	block := m.SubmitBatch(ctx, []string{"album|us|block"}, nil).Results[0].Job
	id := pendingSong(t, m)
	m.resolvePending(ctx)
	pendingStatus(t, m, id, domain.PendingStatusQueuedForPicker)
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "album", SongID: "102", Slot: domain.SlotMain}
	if _, err := store.MarkFileFailed(ctx, key, db.FileFailure{Error: "permanent", NonRetryable: true, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(ctx, block.ID); err != nil {
		t.Fatal(err)
	}
	reset, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "album", What: ResetAudio, SongIDs: []string{"101"}})
	if err != nil || reset.Run == nil {
		t.Fatalf("reset = %+v, %v", reset, err)
	}
	again := pendingSong(t, m)
	m.resolvePending(ctx)
	for _, pid := range []int64{id, again} {
		if st := pendingStatus(t, m, pid, domain.PendingStatusFailed); len(st.JobIDs) != 0 {
			t.Fatalf("matched unrelated reset %s: %+v", reset.Run.ID, st)
		}
	}
}

func TestPendingTrackSlotQueryErrorDoesNotBindJob(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, store := newRecordManager(t, keyedProcessor{}, config.Default())
	m.capacity = 1
	m.SubmitBatch(ctx, []string{"album|us|block"}, nil)
	id := pendingSong(t, m)
	m.resolvePending(ctx)
	pendingStatus(t, m, id, domain.PendingStatusQueuedForPicker)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	m.pendingTrack.onRecordJobCreated(recordKey{domain.ResourceAlbum, "album"}, domain.Job{ID: "other", Status: domain.JobQueued})
	st, _, ok := m.pendingTrack.snapshot(id)
	if !ok || st.Status != domain.PendingStatusFailed || st.Error == "" || len(st.JobIDs) != 0 {
		t.Fatalf("lookup failure = %+v", st)
	}
}

func submitPendingArtist(t *testing.T, m *Manager, albums ...string) int64 {
	t.Helper()
	m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art": albums}})
	sub := m.SubmitBatch(t.Context(), []string{"artist|us|art"}, nil)
	if sub.Accepted != 1 || sub.Results[0].PendingID <= 0 {
		t.Fatalf("artist submit = %+v", sub)
	}
	m.resolvePending(t.Context())
	return sub.Results[0].PendingID
}

func TestPendingTrackArtistSecondaryOverflow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, store := newRecordManager(t, keyedProcessor{}, config.Default())
	m.capacity = 1
	seedPendingAlbum(t, store, "album", domain.AudioDone)
	m.SubmitBatch(ctx, []string{"album|us|block"}, nil)
	r, err := m.DownloadRecord(ctx, RecordDownload{Kind: domain.ResourceAlbum, ID: "album", Codec: "aac"})
	if err != nil || r.Job != nil || r.AlreadyDownloaded {
		t.Fatalf("extra quality = %+v, %v", r, err)
	}
	id := submitPendingArtist(t, m, "album")
	pendingStatus(t, m, id, domain.PendingStatusQueuedForPicker)
	out, err := m.ClearQueue(ctx, ClearQueueRequest{})
	if err != nil || out.PausedRecords != 1 {
		t.Fatalf("clear = %+v, %v", out, err)
	}
	m.pickOnce(ctx)
	if j, ok, err := store.ActiveRunID(ctx, domain.ResourceAlbum, "album"); err != nil || ok {
		t.Fatalf("requeued %s after clear: %v", j, err)
	}
	pendingStatus(t, m, id, domain.PendingStatusFailed)
}

func TestPendingTrackArtistMixedBatchDeleteOrPause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, first, second, action string
	}{
		{"job_and_deleted", "queued", "wait", "delete_wait"},
		{"job_and_paused", "queued", "wait", "pause_wait"},
		{"cancel_queued_before_picker", "queued", "wait", "cancel_queued"},
		{"wait_and_done", "wait", "done", "delete_wait"},
		{"done_and_paused", "done", "wait", "pause_wait"},
		{"done_and_initially_paused", "done", "paused", ""},
		{"deleted_done_then_picker", "done", "wait", "delete_done"},
		{"done_and_queued", "done", "queued", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m, store := newRecordManager(t, keyedProcessor{}, config.Default())
			m.capacity = 1
			var block *domain.Job
			if tc.first == "done" || tc.second == "done" {
				seedPendingAlbum(t, store, "done", domain.AudioDone)
				if tc.first == "wait" || tc.second == "wait" {
					block = m.SubmitBatch(ctx, []string{"album|us|block"}, nil).Results[0].Job
				}
			}
			if tc.second == "paused" {
				paused := true
				if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "paused", WantedAll: true, Paused: &paused, Source: domain.SourceManual, Now: time.Now()}); err != nil {
					t.Fatal(err)
				}
			}
			id := submitPendingArtist(t, m, tc.first, tc.second)
			if tc.action != "" {
				pendingStatus(t, m, id, domain.PendingStatusQueuedForPicker)
			}
			var err error
			switch tc.action {
			case "delete_wait":
				err = m.DeleteRecord(ctx, domain.ResourceAlbum, "wait")
			case "pause_wait":
				err = m.Pause(ctx, domain.ResourceAlbum, "wait")
			case "cancel_queued":
				err = m.Cancel(ctx, runsOf(t, store, domain.ResourceAlbum, "queued")[0].ID)
				m.pickOnce(ctx)
			case "delete_done":
				err = m.DeleteRecord(ctx, domain.ResourceAlbum, "done")
				if err == nil {
					err = m.Cancel(ctx, block.ID)
				}
				m.pickOnce(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			want := domain.PendingStatusFailed
			if tc.second == "queued" {
				want = domain.PendingStatusJobCreated
			}
			st := pendingStatus(t, m, id, want)
			var resources []domain.ResourceRef
			var jobs []string
			for _, album := range []string{tc.first, tc.second} {
				if tc.action == "delete_"+album {
					continue
				}
				resources = append(resources, domain.ResourceRef{Kind: domain.ResourceAlbum, ID: album})
				if job, active, err := store.ActiveRunID(ctx, domain.ResourceAlbum, album); err != nil {
					t.Fatal(err)
				} else if active {
					jobs = append(jobs, job)
				}
			}
			if !slices.Equal(st.Resources, resources) || st.Resource == nil || *st.Resource != resources[0] || !slices.Equal(st.JobIDs, jobs) {
				t.Fatalf("status = %+v, want resources %v and jobs %v", st, resources, jobs)
			}
			if tc.action == "cancel_queued" && len(jobs) != 1 {
				t.Fatalf("second album never picked: %+v", st)
			}
		})
	}
}

func TestPendingTrackArtistResubmitUnschedulableAlbumsFailsImmediately(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		slots   []domain.AudioState
		catalog domain.CatalogState
	}{
		{"given_up", []domain.AudioState{domain.AudioGivenUp}, ""},
		{"partial", []domain.AudioState{domain.AudioDone, domain.AudioGivenUp}, ""},
		{"unavailable", []domain.AudioState{domain.AudioUnavailable}, ""},
		{"missing", []domain.AudioState{domain.AudioMissing}, ""},
		{"backoff", []domain.AudioState{domain.AudioFailed}, ""},
		{"not_in_storefront", nil, domain.CatalogNotInStorefront},
		{"gone", nil, domain.CatalogGone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, store := newRecordManager(t, keyedProcessor{}, config.Default())
			seedPendingAlbum(t, store, "album", tc.slots...)
			if tc.catalog != "" {
				if err := store.SetCatalogState(t.Context(), domain.ResourceAlbum, "album", tc.catalog, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			albums := []string{"album"}
			if tc.name == "given_up" {
				seedPendingAlbum(t, store, "done", domain.AudioDone)
				albums = append(albums, "done")
			}
			id := submitPendingArtist(t, m, albums...)
			st := pendingStatus(t, m, id, domain.PendingStatusFailed)
			if len(st.JobIDs) != 0 || len(m.pendingTrack.waitingByRecord) != 0 {
				t.Fatalf("unexpected job or waiter: %+v", st)
			}
		})
	}
}

func TestPendingTrackPlaylistAndArtistMusicVideoUnschedulableSettleFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	m, store := newRecordManager(t, &recordProcessor{dir: t.TempDir(), tracks: []string{"1"}}, config.Default())

	// 1. Playlist marked not_in_storefront -> PendingPlaylist must settle failed (not completed or stuck).
	if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: "pl.unsched", Source: domain.SourceImport1x, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetCatalogState(ctx, domain.ResourcePlaylist, "pl.unsched", domain.CatalogNotInStorefront, now); err != nil {
		t.Fatal(err)
	}
	plRow, err := m.AddPending(ctx, domain.PendingAdd{
		Kind: domain.PendingPlaylist, CatalogID: "pl.unsched", Source: domain.SourceImport1x,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.resolvePending(ctx)
	plSt, err := m.GetPendingStatus(ctx, plRow.ID)
	if err != nil || plSt.Status != domain.PendingStatusFailed || plSt.AlreadyDownloaded || plSt.Error == "" {
		t.Fatalf("unschedulable playlist pending = (%+v, %v), want failed", plSt, err)
	}

	// 2. Artist with only a given_up music video -> PendingArtist must settle failed (not stuck or completed).
	if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: "mv_gu", Source: domain.SourceArtist, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMusicVideoRead(ctx, db.MusicVideoRead{
		MusicVideo: domain.MusicVideo{ID: "mv_gu", Name: "MV GU"}, Storefront: "us", Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkFileFailed(ctx, domain.FileKey{
		OwnerKind: domain.ResourceMusicVideo, OwnerID: "mv_gu", SongID: "mv_gu", Slot: domain.SlotMain,
	}, db.FileFailure{Error: "fatal mv", NonRetryable: true, Now: now}); err != nil {
		t.Fatal(err)
	}
	m.SetCatalog(&multiShelfStubCatalog{
		mvs: map[string][]string{"art_mv_gu": {"mv_gu"}},
	})
	mvSub := m.SubmitBatchWith(ctx, []string{"artist|us|art_mv_gu"}, nil, SubmitOptions{ArtistInclude: domain.ArtistIncludeMusicVideos})
	mvPID := mvSub.Results[0].PendingID
	m.resolvePending(ctx)
	mvSt, err := m.GetPendingStatus(ctx, mvPID)
	if err != nil || mvSt.Status != domain.PendingStatusFailed || mvSt.AlreadyDownloaded || mvSt.Error == "" {
		t.Fatalf("given_up artist MV pending = (%+v, %v), want failed", mvSt, err)
	}

	if len(m.pendingTrack.waitingByRecord) != 0 {
		t.Fatal("playlist or video waiter leaked")
	}
}

func TestPendingTrackArtistCancelledDuringResolution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, store := newRecordManager(t, keyedProcessor{}, config.Default())
	m.SetCatalog(&trackStubCatalog{artists: map[string][]string{"art": {"first", "second"}}})
	row, err := m.AddPending(ctx, domain.PendingAdd{Kind: domain.PendingArtist, CatalogID: "art", Source: domain.SourceManual})
	if err != nil {
		t.Fatal(err)
	}
	result, err := m.resolveRow(ctx, &row, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, ok, err := store.ActiveRunID(ctx, domain.ResourceAlbum, "first")
	if err != nil || !ok {
		t.Fatalf("first not queued: %v", err)
	}
	if err := m.Cancel(ctx, first); err != nil {
		t.Fatal(err)
	}
	second, ok, err := store.ActiveRunID(ctx, domain.ResourceAlbum, "second")
	if err != nil || !ok {
		t.Fatalf("second not queued: %v", err)
	}
	if st := pendingStatus(t, m, row.ID, domain.PendingStatusResolving); !slices.Equal(st.JobIDs, []string{second}) {
		t.Fatalf("stale job while resolving: %+v", st)
	}
	remaining, err := store.CompletePending(ctx, row)
	if err != nil || remaining {
		t.Fatalf("complete pending: remaining=%v, err=%v", remaining, err)
	}
	m.pendingTrack.finishResolve(row, result, remaining)
	if st := pendingStatus(t, m, row.ID, domain.PendingStatusFailed); !slices.Equal(st.JobIDs, []string{second}) {
		t.Fatalf("stale job after resolution: %+v", st)
	}
}

func TestPendingTrackNewAddAfterSlotGaveUpInActivePlan(t *testing.T) {
	t.Parallel()
	hold, started := make(chan struct{}), make(chan struct{}, 1)
	proc := &recordProcessor{dir: t.TempDir(), tracks: []string{"102", "101"}, outcome: func(slot PlannedSlot) error {
		if slot.SongID == "102" {
			return nonRetryableErr{msg: "permanent"}
		}
		started <- struct{}{}
		<-hold
		return nil
	}}
	m, store := newRecordManager(t, proc, config.Default())
	startManager(t, m)
	defer close(hold)
	m.SubmitBatch(t.Context(), []string{"album|us|album"}, nil)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("second track did not start")
	}
	if f := fileState(t, store, "album", "102", domain.SlotMain); f.AudioState != domain.AudioGivenUp {
		t.Fatalf("slot 102 = %+v", f)
	}
	id := pendingSong(t, m)
	waitResolved(t, m, id)
	if st := pendingStatus(t, m, id, domain.PendingStatusFailed); len(st.JobIDs) != 0 {
		t.Fatalf("matched a slot that had already given up: %+v", st)
	}
}
