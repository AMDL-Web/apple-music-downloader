package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

func TestMediaCDNHealthExcludesPartialDataAndIsolatedErrors(t *testing.T) {
	t.Parallel()
	var h mediaCDNHealth
	now := time.Now()
	sample := func(r cdnhttp.DownloadResult, err error, elapsed time.Duration) bool {
		h.begin(now, 0)
		now = now.Add(elapsed)
		return h.observe(now, 0, r, err)
	}
	track := cdnhttp.DownloadResult{Written: 16 << 20}
	for _, d := range []time.Duration{2 * time.Second, 2 * time.Second, 20 * time.Millisecond} {
		if sample(track, nil, d) {
			t.Fatal("no baseline yet")
		}
	}
	for range 3 {
		if sample(track, context.Canceled, time.Minute) || sample(track, errors.New("disk full"), time.Minute) ||
			sample(cdnhttp.DownloadResult{Written: 1 << 20}, nil, time.Minute) ||
			sample(cdnhttp.DownloadResult{Written: 8 << 20, ResumedFrom: 1}, nil, 2*time.Minute) {
			t.Fatal("canceled, short, failed or resumed track skewed the baseline")
		}
	}
	for range 3 {
		h.begin(now, 0)
		h.begin(now, 1)
		now = now.Add(12 * time.Second)
		if h.observe(now, 1, track, nil) || h.observe(now, 0, track, nil) {
			t.Fatal("compared a batch with solo downloads")
		}
	}
	for i := range 3 {
		if sample(track, nil, 5*time.Second) != (i == 2) {
			t.Fatal("review should follow three slow transfers")
		}
	}
	if sample(track, nil, 2*time.Second) {
		t.Fatal("normal transfer did not reset slow streak")
	}
	track.ChunkRetries = 2
	if sample(track, nil, time.Second) || !sample(track, nil, time.Second) {
		t.Fatal("repeated retries not distinguished from one outlier")
	}
}
