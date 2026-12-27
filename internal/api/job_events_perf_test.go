package api

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
)

type discardSink struct{}

func (discardSink) send(id, name string, data []byte) error         { return nil }
func (discardSink) sendBuffered(id, name string, data []byte) error { return nil }
func (discardSink) flush() error                                    { return nil }
func (discardSink) keepalive() error                                { return nil }

// BenchmarkRunJobEventStreamEmbeddedStorm measures the embedded backend hot
// path when 6 active jobs each persist progress events via UpdateItemAndAddEvent
// and wake their open runJobEventStream SSE loops.
func BenchmarkRunJobEventStreamEmbeddedStorm(b *testing.B) {
	const numJobs = 6
	const eventsPerJob = 40

	b.ReportAllocs()
	for range b.N {
		b.StopTimer()
		store, err := db.Open(filepath.Join(b.TempDir(), "amdl.db"))
		if err != nil {
			b.Fatal(err)
		}
		hub := events.NewHub()
		manager := jobs.NewManager(store, hub, stubProcessor{}, numJobs, quietLogger)
		server := &Server{store: store, hub: hub, manager: manager, logger: quietLogger}
		ctx := context.Background()

		items := make([]domain.JobItem, numJobs)
		wakes := make([]<-chan struct{}, numJobs)
		cancels := make([]func(), numJobs)
		streamCtx, cancelStreams := context.WithCancel(ctx)
		var streamWG sync.WaitGroup

		for i := range numJobs {
			id := fmt.Sprintf("emb-j%d", i)
			if err := store.CreateJob(ctx, domain.Job{ID: id, Input: "song|us|" + id, Type: "album", Status: domain.JobRunning}); err != nil {
				b.Fatal(err)
			}
			it := domain.JobItem{ID: id + "-it0", JobID: id, Index: 1, Title: "Track 1", Status: domain.ItemDownloading}
			if err := store.CreateItem(ctx, it); err != nil {
				b.Fatal(err)
			}
			items[i] = it
			wakes[i], cancels[i] = hub.Subscribe(id)
			jobID, wake := id, wakes[i]
			streamWG.Go(func() {
				server.runJobEventStream(streamCtx, discardSink{}, jobID, 0, nil, wake, streamTicks{})
			})
		}

		b.StartTimer()
		var prodWG sync.WaitGroup
		for i := range numJobs {
			it := items[i]
			prodWG.Go(func() {
				for step := range eventsPerJob {
					it.Progress.Download = float64(step+1) / float64(eventsPerJob)
					it.Progress.DownloadBytes += 8192
					it.UpdatedAt = time.Now().UTC()
					raw, _ := json.Marshal(it)
					stored, err := store.UpdateItemAndAddEvent(ctx, it, domain.Event{
						JobID:   it.JobID,
						ItemID:  it.ID,
						Type:    domain.EventItemProgress,
						Phase:   "downloading",
						Payload: raw,
					})
					if err != nil {
						b.Error(err)
						return
					}
					hub.Publish(stored)
				}
			})
		}
		prodWG.Wait()
		for i := range numJobs {
			id := fmt.Sprintf("emb-j%d", i)
			term, err := store.FinalizeJob(ctx, domain.Job{ID: id, Type: "album", Status: domain.JobCompleted, UpdatedAt: time.Now().UTC()}, domain.Event{
				JobID: id, Type: domain.EventJobFinished,
			})
			if err != nil {
				b.Fatal(err)
			}
			hub.Publish(term)
		}
		streamWG.Wait()
		b.StopTimer()
		cancelStreams()
		for _, c := range cancels {
			c()
		}
		_ = store.Close()
	}
	b.ReportMetric(float64(b.N*numJobs*eventsPerJob)/b.Elapsed().Seconds(), "events/s")
}

// TestRunJobEventStreamSkipsExhaustedOnNonTerminalAndClosesOnTerminal verifies
// that hub wakes delivering non-terminal item_progress events do not force
// redundant GetJobStatus queries while terminal events and zero-event wakes
// still close the stream cleanly.
func TestRunJobEventStreamSkipsExhaustedOnNonTerminalAndClosesOnTerminal(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})
	ctx := context.Background()

	job := domain.Job{ID: "stream-hot", Input: "song|us|1", Type: "album", Status: domain.JobRunning}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	it := domain.JobItem{ID: "stream-hot-it0", JobID: job.ID, Index: 1, Title: "Track 1", Status: domain.ItemDownloading}
	if err := store.CreateItem(ctx, it); err != nil {
		t.Fatal(err)
	}

	wake, cancel := hub.Subscribe(job.ID)
	defer cancel()
	sink := &recordingSink{}
	streamCtx, cancelStream := context.WithTimeout(ctx, 5*time.Second)
	defer cancelStream()

	var (
		mu         sync.Mutex
		readCalls  int
		deliveredN int
	)
	delivered := make(chan int, 32)
	server.readEvents = func(ctx context.Context, jobID string, after int64, limit int) ([]domain.Event, error) {
		evs, err := store.ListEventsAfterLimit(ctx, jobID, after, limit)
		mu.Lock()
		readCalls++
		deliveredN += len(evs)
		got := deliveredN
		mu.Unlock()
		if len(evs) > 0 {
			delivered <- got
		}
		return evs, err
	}

	keepalive := make(chan time.Time)
	done := make(chan struct{})
	go func() {
		server.runJobEventStream(streamCtx, sink, job.ID, 0, nil, wake, streamTicks{keepalive: keepalive})
		close(done)
	}()

	// Synchronize strictly past initial send(backlog) + done(true) before
	// mutating DB status so the test is deterministic even under GOMAXPROCS=1.
	select {
	case keepalive <- time.Now():
	case <-done:
		t.Fatal("stream exited before entering event loop")
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stream to enter event loop")
	}

	// Emit 15 non-terminal progress events while the job row is already marked
	// terminal WITHOUT a terminal event: because hub wakes delivering
	// non-terminal progress skip eventsExhausted, the stream stays open across
	// every progress wake until a terminal event or zero-event wake arrives.
	job.Status = domain.JobCompleted
	job.UpdatedAt = time.Now().UTC()
	if err := store.UpdateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	for step := range 15 {
		it.Progress.Download = float64(step+1) / 15.0
		it.UpdatedAt = time.Now().UTC()
		raw, _ := json.Marshal(it)
		ev, err := store.UpdateItemAndAddEvent(ctx, it, domain.Event{
			JobID:   job.ID,
			ItemID:  it.ID,
			Type:    domain.EventItemProgress,
			Phase:   "downloading",
			Payload: raw,
		})
		if err != nil {
			t.Fatal(err)
		}
		hub.Publish(ev)
		// Wait until this progress event is drained before sending the next so
		// each wake delivers a single non-terminal event.
		for {
			select {
			case got := <-delivered:
				if got >= step+1 {
					goto nextStep
				}
			case <-done:
				t.Fatalf("stream exited early while waiting for progress event %d", step+1)
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for progress event %d", step+1)
			}
		}
	nextStep:
	}

	// Stream must still be open after non-terminal progress wakes.
	select {
	case <-done:
		t.Fatal("stream closed during non-terminal progress wakes; eventsExhausted was not skipped")
	default:
	}

	// A terminal event (or zero-event hub.Wake) must trigger eventsExhausted
	// and close the stream immediately.
	term, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: domain.EventJobFinished, Message: "completed"})
	if err != nil {
		t.Fatal(err)
	}
	hub.Publish(term)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream did not close after terminal event arrived")
	}

	if len(sink.frames) != 16 || sink.frames[len(sink.frames)-1].name != string(domain.EventJobFinished) {
		t.Fatalf("frames = %d (last=%q), want 16 ending with job_finished", len(sink.frames), sink.frames[len(sink.frames)-1].name)
	}
}
