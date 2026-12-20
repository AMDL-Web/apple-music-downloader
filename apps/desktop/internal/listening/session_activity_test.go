package listening

import (
	"sync"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/activity"

	"amdl/apps/desktop/internal/playerstate"
)

func TestHistoryOnlyForPlaysStartedWithConsent(t *testing.T) {
	t.Parallel()
	var reported []Status
	out := &playerOutput{report: func(st Status) { reported = append(reported, st) }}
	out.plan.Store(&playOrder{shuffle: true})
	song := activity.Song{ID: "123", Duration: 3 * time.Minute, Mode: activity.Mode{Repeat: 1}}
	out.Start(song, 0, false)
	out.setHistory(true)
	out.Seek(song.ID, time.Second, time.Minute, song.Duration)
	out.End(song.ID, time.Minute, activity.EndExited, song.Duration)
	if len(reported) != 0 {
		t.Fatal("enabling history included a play already in progress")
	}
	// The SDK and the application's status loop write concurrently.
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 12 {
			out.write(Status{Playing: true, ID: song.ID})
		}
	})
	out.Start(song, time.Minute, true)
	out.Seek(song.ID, time.Minute, 2*time.Minute, song.Duration)
	out.setHistory(false)
	out.End(song.ID, 2*time.Minute, activity.EndExited, song.Duration)
	wg.Wait()

	var events []playerstate.Activity
	statuses := 0
	for _, st := range reported {
		if e := st.Activity; e != nil {
			events = append(events, *e)
		} else if st.Playing && st.ID == song.ID {
			statuses++
		}
	}
	if statuses != 12 || len(events) != 2 {
		t.Fatalf("interleaved status or opt-out failed: %d statuses, %+v", statuses, events)
	}
	start, seek := events[0], events[1]
	if start.Kind != "start" || !start.Resumed || !start.Shuffle || start.Repeat != 1 || start.Duration != song.Duration || start.Position != time.Minute ||
		seek.Kind != "seek" || seek.From != start.Position || seek.Position != 2*time.Minute || seek.ID != song.ID {
		t.Fatalf("activity lost playback context: %+v", events)
	}
}
