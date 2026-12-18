package mvstream

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/SyngUp/amcore-hiro-go/hls"
)

func TestSeekReadsBothCoveringSegmentsWithoutDownloadingPrefix(t *testing.T) {
	t.Parallel()
	var init bytes.Buffer
	if err := mp4.CreateEmptyInit().Encode(&init); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var reads []string
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("signed") != "yes" {
			http.Error(w, "missing query", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/init" {
			_, _ = w.Write(init.Bytes())
			return
		}
		mu.Lock()
		reads = append(reads, r.URL.Path)
		mu.Unlock()
		http.ServeContent(w, r, "media", time.Time{}, bytes.NewReader([]byte("0123456789")))
	}))
	defer cdn.Close()
	track := func(kind string, durations ...float64) Track {
		pl := hls.EncryptedMediaPlaylist{InitURI: cdn.URL + "/init"}
		for i, d := range durations {
			pl.Segments = append(pl.Segments, hls.Segment{
				URI: fmt.Sprintf("%s/%s%d", cdn.URL, kind, i), Duration: d,
				ByteRange: &hls.ByteRange{Offset: int64(i), Length: 1},
			})
		}
		v, err := NewTrack(cdn.URL+"/index?signed=yes", kind, pl, nil)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	p := Plan{Video: track("v", 6, 6, 6), Audio: track("a", 4, 4, 4, 4, 2)}
	r, err := Open(t.Context(), cdn.Client(), &p)
	if err != nil {
		t.Fatal(err)
	}
	idx := r.SegmentIndexForTime(9 * time.Second)
	var gotV, gotA []byte
	for i := idx; i < r.SegmentCount(); i++ {
		v, a, err := r.ReadSegmentPair(t.Context(), i, uint32(i+1))
		if err != nil {
			t.Fatal(err)
		}
		gotV = append(gotV, v...)
		gotA = append(gotA, a...)
	}
	mu.Lock()
	defer mu.Unlock()
	if string(gotV) != "12" || string(gotA) != "234" || !slices.Equal(reads, []string{"/v1", "/a2", "/v2", "/a3", "/a4"}) {
		t.Fatalf("misaligned seek: video %s audio %s reads %v", gotV, gotA, reads)
	}
	if r.SegmentIndexForTime(12*time.Second) != 4 || r.SegmentIndexForTime(-time.Second) != 0 {
		t.Fatal("seek at a shared boundary or before the start selected the wrong segment")
	}
}
