package media

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
)

// fakeClock drives progressGate deterministically.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestGate(base *recordingReporter, interval time.Duration) (*progressGate, *fakeClock) {
	clock := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	gate := newProgressGate(base, interval)
	gate.now = clock.now
	return gate, clock
}

func TestProgressGateAllowsFirstUpdateThenEnforcesInterval(t *testing.T) {
	t.Parallel()
	gate, clock := newTestGate(&recordingReporter{}, 500*time.Millisecond)

	if !gate.allowOrHold() {
		t.Fatal("the first meter update must never be withheld")
	}
	gate.emitted()
	if gate.allowOrHold() {
		t.Fatal("a meter update inside the interval must be withheld")
	}
	clock.advance(499 * time.Millisecond)
	if gate.allowOrHold() {
		t.Fatal("499ms into a 500ms interval must still be withheld")
	}
	clock.advance(time.Millisecond)
	if !gate.allowOrHold() {
		t.Fatal("the interval elapsed; the meter update must be allowed")
	}
}

// A held meter value must reach the wire immediately BEFORE the event that
// supersedes it — never after, which would rewind the item on every client.
func TestProgressGateFlushesHeldUpdateAheadOfTerminalEvent(t *testing.T) {
	t.Parallel()
	base := &recordingReporter{}
	gate, _ := newTestGate(base, time.Hour) // nothing may pass on the time gate
	gate.emit = func(context.Context) {
		gate.emitted()
		_ = base.Event(context.Background(), domain.Event{
			ItemID: "item-1", Type: eventItemProgress, Phase: "downloading", Message: "held 100%",
		})
	}

	gate.emitted() // an earlier publish starts the interval
	if gate.allowOrHold() {
		t.Fatal("later meter move was not withheld")
	}

	if err := gate.Event(context.Background(), domain.Event{
		ItemID: "item-1", Type: "item_completed", Message: "done",
	}); err != nil {
		t.Fatal(err)
	}

	if len(base.events) != 2 {
		t.Fatalf("events = %d, want the flushed progress plus the terminal event", len(base.events))
	}
	if base.events[0].Type != eventItemProgress || base.events[0].Message != "held 100%" {
		t.Fatalf("first event = %+v, want the flushed meter value", base.events[0])
	}
	if base.events[1].Type != "item_completed" {
		t.Fatalf("second event = %+v, want item_completed", base.events[1])
	}
	if gate.held {
		t.Fatal("the held update was not cleared, so it can be published a second time")
	}
}

// The gate must not insert a spurious progress event when nothing is held, and
// must never withhold a non-progress event.
func TestProgressGatePassesNonProgressEventsStraightThrough(t *testing.T) {
	t.Parallel()
	base := &recordingReporter{}
	gate, _ := newTestGate(base, time.Hour)
	gate.emit = func(context.Context) { t.Fatal("nothing was held; emit must not be called") }

	for _, ty := range []domain.EventType{"codec_selected", "item_failed", "item_skipped", "operation_retry"} {
		if err := gate.Event(context.Background(), domain.Event{ItemID: "item-1", Type: ty}); err != nil {
			t.Fatal(err)
		}
	}
	if len(base.events) != 4 {
		t.Fatalf("events = %d, want all 4 delivered untouched", len(base.events))
	}
}

// simulateTrackEvents runs one simulated track end to end at the given
// coalescing interval and returns the recorded event stream. durationMS sets
// the track length, which (with the 2.5 Mbps manifest below) decides the
// simulated byte count and therefore how long the meters sweep for.
func simulateTrackEvents(t *testing.T, intervalMS, durationMS, minKBps, maxKBps int) []domain.Event {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-alac-stereo-44100-24\",NAME=\"Lossless\",BIT-DEPTH=24,SAMPLE-RATE=44100\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=2500000,AVERAGE-BANDWIDTH=2500000,AUDIO=\"audio-alac-stereo-44100-24\",CODECS=\"alac\"\n" +
				"media.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/P000000000/s1/e1/c23\"\n" +
				"#EXT-X-MAP:URI=\"encrypted.mp4\"\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)

	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.QualityPriority = []string{"alac"}
	cfg.Download.CodecAlternative = false
	cfg.Download.ProgressEventIntervalMS = intervalMS
	cfg.Simulate = config.SimulateConfig{Enabled: true, MinSpeedKBps: minKBps, MaxSpeedKBps: maxKBps}

	song := applemusic.Song{
		ID: "song-1", Name: "Track", ArtistName: "Artist", AlbumName: "Album",
		DurationInMillis: durationMS, EnhancedHLS: server.URL + "/master.m3u8",
	}
	// The simulated transfer and the progress gate run on the bubble's
	// virtual clock; the manifest server stays outside it.
	var events []domain.Event
	synctest.Test(t, func(t *testing.T) {
		downloader := (newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeDownloaderCatalog{song: song},
			http:    bubbleClient(),
		})).withConfig(cfg)

		reporter := &recordingReporter{}
		if err := downloader.processTrack(t.Context(), domain.Job{ID: "job-1"},
			domain.JobItem{ID: "item-1", JobID: "job-1"}, applemusic.Song{ID: "song-1"}, "cn",
			applemusic.TypeAlbum, "Album", "album-1", 1, reporter); err != nil {
			t.Fatalf("simulated processTrack failed: %v", err)
		}
		events = reporter.events
	})
	return events
}

func itemProgressSnapshot(t *testing.T, ev domain.Event) domain.JobItem {
	t.Helper()
	var snapshot domain.JobItem
	if err := json.Unmarshal(ev.Payload, &snapshot); err != nil {
		t.Fatalf("decode %s payload: %v", ev.Type, err)
	}
	return snapshot
}

// The headline invariant: with coalescing turned up so high that essentially
// every meter tick is withheld, the item must still finish, still walk every
// pipeline state, and still report a full meter at the end.
func TestCoalescingNeverSwallowsStateTransitionsOrTheFinalValue(t *testing.T) {
	t.Parallel()
	// A 10s interval against a ~2s simulated transfer: no meter update clears
	// the time gate on its own, so everything that still gets published is
	// published because it is a state change or a flush.
	events := simulateTrackEvents(t, 10_000, 30_000, 20480, 30720)

	var lastTerminal = -1
	var lastProgressBeforeTerminal *domain.JobItem
	seenStatuses := map[string]bool{}
	for i, ev := range events {
		switch ev.Type {
		case eventItemProgress:
			seenStatuses[ev.Phase] = true
			if lastTerminal >= 0 {
				t.Fatalf("item_progress at index %d arrived AFTER the terminal event at %d: "+
					"a client would rewind the finished item to %q", i, lastTerminal, ev.Phase)
			}
			snapshot := itemProgressSnapshot(t, ev)
			lastProgressBeforeTerminal = &snapshot
		case "item_completed", "item_failed", "item_skipped":
			lastTerminal = i
		}
	}

	if lastTerminal < 0 {
		t.Fatal("the item never reached a terminal event")
	}
	// Every entered pipeline state must survive coalescing. Uncontended tracks
	// with prefetched keys go straight through active stages without flashing
	// waiting_download or waiting_decrypt.
	for _, status := range []domain.ItemStatus{
		domain.ItemResolving, domain.ItemDownloading,
		domain.ItemDecrypting,
		domain.ItemRemuxing, domain.ItemSaving, domain.ItemTagging,
	} {
		if !seenStatuses[string(status)] {
			t.Errorf("state %q was coalesced away; only progress within a state may be delayed", status)
		}
	}
	for _, unexpected := range []domain.ItemStatus{domain.ItemWaitingDownload, domain.ItemWaitingDecrypt} {
		if seenStatuses[string(unexpected)] {
			t.Errorf("uncontended track unexpectedly emitted %q", unexpected)
		}
	}

	// The final meter value must survive. The last progress event before the
	// terminal one has to show a finished download, not the stale percentage
	// that happened to clear the gate several seconds earlier.
	if lastProgressBeforeTerminal == nil {
		t.Fatal("no item_progress was published at all")
	}
	if lastProgressBeforeTerminal.Progress.Download != 1 {
		t.Errorf("last item_progress before the terminal event has download=%v, want 1: "+
			"the final meter value was swallowed", lastProgressBeforeTerminal.Progress.Download)
	}

	// And the terminal event itself must carry the completed breakdown, so a
	// client that only reads terminal events also converges.
	completed := itemProgressSnapshot(t, events[lastTerminal])
	if completed.Progress.Download != 1 || completed.Progress.Decrypt != 1 {
		t.Errorf("item_completed breakdown = %+v, want both meters pinned to 1", completed.Progress)
	}
	if completed.Status != domain.ItemCompleted {
		t.Errorf("terminal snapshot status = %q, want completed", completed.Status)
	}
}

// Coalescing must actually reduce the meter feed, and must do so without
// touching the count of state-transition events.
func TestCoalescingReducesMeterEventsButNotTransitions(t *testing.T) {
	t.Parallel()
	countMeter := func(events []domain.Event) (meter, transitions int) {
		for _, ev := range events {
			switch {
			case ev.Type != eventItemProgress:
				continue
			case ev.Phase == string(domain.ItemDownloading) || ev.Phase == string(domain.ItemDecrypting):
				meter++
			default:
				transitions++
			}
		}
		return meter, transitions
	}

	// A slow enough transfer that the ungated run emits a long meter sweep.
	ungatedMeter, ungatedTransitions := countMeter(simulateTrackEvents(t, 0, 30_000, 2048, 2048))
	gatedMeter, gatedTransitions := countMeter(simulateTrackEvents(t, 1000, 30_000, 2048, 2048))

	if gatedMeter >= ungatedMeter {
		t.Errorf("meter events: gated %d, ungated %d — coalescing had no effect", gatedMeter, ungatedMeter)
	}
	if gatedTransitions != ungatedTransitions {
		t.Errorf("state-transition item_progress events changed under coalescing: gated %d, ungated %d",
			gatedTransitions, ungatedTransitions)
	}
}

// When a track actually enters waiting_download or waiting_decrypt, the time
// gate must publish those transitions immediately rather than withholding them.
func TestCoalescingNeverSwallowsWaitingTransitions(t *testing.T) {
	t.Parallel()
	base := &recordingReporter{}
	gate, _ := newTestGate(base, time.Hour)
	run := &trackRun{
		job:      domain.Job{ID: "job-1"},
		item:     domain.JobItem{ID: "item-1", JobID: "job-1", Status: domain.ItemResolving},
		base:     base,
		reporter: gate,
		gate:     gate,
	}
	set := run.stageSetter(context.Background())
	set(domain.ItemResolving, "resolving", nil)
	set(domain.ItemWaitingDownload, "waiting for download slot", nil)
	set(domain.ItemDownloading, "downloading 10%", downloadProgress(100, 0.10))
	set(domain.ItemDownloading, "downloading 20%", downloadProgress(200, 0.20)) // withheld by 1h gate
	set(domain.ItemWaitingDecrypt, "waiting for decrypt slot", nil)
	set(domain.ItemDecrypting, "decrypting", startDecrypt)

	var phases []string
	for _, ev := range base.events {
		if ev.Type == eventItemProgress {
			phases = append(phases, ev.Phase)
		}
	}
	want := []string{"resolving", "waiting_download", "downloading", "waiting_decrypt", "decrypting"}
	if len(phases) != len(want) {
		t.Fatalf("phases = %v, want %v", phases, want)
	}
	for i := range want {
		if phases[i] != want[i] {
			t.Fatalf("phases[%d] = %q, want %q (all: %v)", i, phases[i], want[i], phases)
		}
	}
}

func TestDownloadMeterFlushesLatestBytesAndRoundedTail(t *testing.T) {
	t.Parallel()
	base := &recordingReporter{}
	gate, clock := newTestGate(base, time.Second)
	run := &trackRun{gate: gate, base: base}
	gate.emit = run.publish
	ctx := t.Context()
	set := run.stageSetter(ctx)
	set(domain.ItemDownloading, "start", startDownload)
	meter := run.downloadMeter(ctx, "ALAC download")
	meter(10, 0)
	meter(125, 1000)
	meter(126, 1000)
	if run.item.StatusMessage != "start" {
		t.Fatalf("held meter replaced the live message with %q", run.item.StatusMessage)
	}
	if len(base.events) != 1 {
		t.Fatal("unexpected publish inside interval")
	}
	clock.advance(time.Second)
	meter(127, 1000) // same rounded percent as the held callback
	if len(base.events) != 2 {
		t.Fatal("missed first callback after gate reopened")
	}
	check := func(done int64, message string) {
		t.Helper()
		got := itemProgressSnapshot(t, base.events[len(base.events)-1])
		if got.Progress.DownloadBytes != done || got.Progress.Download != float64(done)/1000 || got.StatusMessage != message {
			t.Fatalf("snapshot %+v %q, want %d bytes, %q", got.Progress, got.StatusMessage, done, message)
		}
	}
	check(127, "ALAC download 13%")
	meter(995, 1000)
	meter(999, 1000)
	gate.flush(ctx)
	check(999, "ALAC download 100%")
	meter(1000, 1000)
	gate.flush(ctx)
	check(1000, "ALAC download 100%")
	gate.flush(ctx)
	if len(base.events) != 4 {
		t.Fatalf("unexpected %d events", len(base.events))
	}
	set(domain.ItemDownloading, "retry", startDownload)
	meter(12, 1000)
	set(domain.ItemDecrypting, "decrypting", startDecrypt)
	gate.flush(ctx)
	if got := itemProgressSnapshot(t, base.events[len(base.events)-1]); got.StatusMessage != "decrypting" || got.Progress.DownloadBytes != 12 {
		t.Fatalf("stale progress after retry: %+v", got)
	}
}

func TestDownloadMeterConcurrentWatchdog(t *testing.T) {
	t.Parallel()
	base := &recordingReporter{}
	gate, _ := newTestGate(base, time.Hour)
	run := &trackRun{gate: gate, base: base}
	gate.emit = run.publish
	ctx := t.Context()
	run.stageSetter(ctx)(domain.ItemDownloading, "start", startDownload)
	meter := run.downloadMeter(ctx, "ALAC download")
	var wg sync.WaitGroup
	wg.Go(func() {
		for done := int64(1); done <= 2000; done++ {
			meter(done, 2000)
		}
	})
	wg.Go(func() {
		for range 10 {
			run.setWaitNotice(ctx, &domain.WaitNotice{Code: domain.WaitCDNStalled})
			run.setWaitNotice(ctx, nil)
		}
	})
	wg.Wait()
	gate.flush(ctx)
	var last int64
	for _, ev := range base.events {
		p := itemProgressSnapshot(t, ev).Progress
		if p.DownloadBytes < last || p.Download != float64(p.DownloadBytes)/2000 {
			t.Fatalf("progress %+v after %d bytes", p, last)
		}
		last = p.DownloadBytes
	}
	if last != 2000 {
		t.Fatalf("last = %d", last)
	}
}

func BenchmarkDownloadMeterHeld(b *testing.B) {
	for _, mode := range []string{"eager", "gated"} {
		b.Run(mode, func(b *testing.B) {
			base := &recordingReporter{}
			gate, _ := newTestGate(base, time.Hour)
			run := &trackRun{base: base, gate: gate}
			set := run.stageSetter(b.Context())
			set(domain.ItemDownloading, "start", startDownload)
			progress := run.downloadMeter(b.Context(), "ALAC download")
			if mode == "eager" {
				progress = func(done, total int64) {
					p := clampFrac(float64(done) / float64(total))
					set(domain.ItemDownloading, fmt.Sprintf("%s download %.0f%%", "ALAC", p*100), downloadProgress(done, p))
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				progress(1234, 10000)
			}
		})
	}
}

type slowProgressBackend struct{ mediaBackend }

func (slowProgressBackend) fetch(_ context.Context, _ fetchRequest, progress transferProgress) (encryptedMedia, error) {
	// Keep the watchdog alive across unknown lengths and fractional updates
	// that all round to 0%, then stall once and deliver the final byte.
	for i := int64(1); i <= 8; i++ {
		time.Sleep(600 * time.Millisecond)
		if i <= 4 {
			progress(i, 0)
		} else {
			progress(i, 10000)
		}
	}
	time.Sleep(1100 * time.Millisecond)
	progress(10000, 10000)
	return encryptedMedia{size: 10000}, nil
}

func TestGatedDownloadStillFeedsCDNWatchdog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t), slowStage: slowStageThresholds{CDNTTFB: time.Second, CDNStall: time.Second}})
		base := &recordingReporter{}
		gate, _ := newTestGate(base, time.Hour)
		run := &trackRun{base: base, gate: gate}
		gate.emit = run.publish
		var notices []domain.WaitCode
		ctx := withWaitNoticeSink(t.Context(), func(n *domain.WaitNotice) {
			if n != nil {
				notices = append(notices, n.Code)
			}
			run.setWaitNotice(t.Context(), n)
		})
		m, err := d.downloadSelectedEnhancedMediaWithBackend(ctx, slowProgressBackend{}, selectedDownloadMedia{}, "alac", "job", "out", &keyPrefetch{}, run.stageSetter(ctx), run.downloadMeter(ctx, "ALAC download"))
		if err != nil {
			t.Fatal(err)
		}
		m.release()
		gate.flush(ctx)
		if len(notices) != 1 || notices[0] != domain.WaitCDNStalled {
			t.Fatalf("unexpected notices: %v", notices)
		}
		got := itemProgressSnapshot(t, base.events[len(base.events)-1])
		if got.WaitNotice != nil || got.Progress.DownloadBytes != 10000 {
			t.Fatalf("stale final snapshot: %+v", got)
		}
	})
}
