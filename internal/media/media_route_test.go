package media

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

type testMediaSelector struct {
	selected       atomic.Value
	opened, closed atomic.Int32
}

func (s *testMediaSelector) CurrentMediaCDNRoute() string { return s.selected.Load().(string) }
func (s *testMediaSelector) BeginMediaCDNTransfer() (string, func(cdnhttp.DownloadResult, error)) {
	s.opened.Add(1)
	return s.CurrentMediaCDNRoute(), func(cdnhttp.DownloadResult, error) { s.closed.Add(1) }
}

func TestMediaRouteStaysWithTransferAcrossJobs(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.MaxParallelDownloads = 1
	d := NewDownloaderFrom(config.NewStore(cfg), nil, nil, nil, nil)
	const mediaURL = "https://aod.itunes.apple.com/music.m4a"
	var routes testMediaSelector
	routes.selected.Store("192.0.2.1")
	d.SetMediaCDNSelector(&routes)
	job := d.withConfig(cfg)
	if c, finish := job.beginMediaTransfer("https://example.test/cover.jpg"); c != d.http || finish != nil {
		t.Fatal("non-media host picked up the audio override")
	}
	first, finishFirst := job.beginMediaTransfer(mediaURL)
	second, finishSecond := d.withConfig(cfg).beginMediaTransfer(mediaURL)
	if second != first || job.audioPlaylistClient() != first {
		t.Fatal("concurrent jobs did not share the route's keep-alive pool")
	}
	routes.selected.Store("")
	dns, finishDNS := job.beginMediaTransfer(mediaURL)
	pin := func(c *http.Client) string { return c.Transport.(*mediaTransport).cdnIP() }
	if pin(first) != "192.0.2.1" || pin(dns) != "" || job.audioPlaylistClient() != dns {
		t.Fatal("removing the pin changed an existing transfer or left a stale route")
	}
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			if i%2 == 0 {
				routes.selected.Store("192.0.2.2")
			} else {
				routes.selected.Store("")
			}
			c, done := job.beginMediaTransfer(mediaURL)
			if pin(c) == "192.0.2.1" || pin(first) != "192.0.2.1" || pin(dns) != "" {
				t.Error("route leaked between transfers")
			}
			done(cdnhttp.DownloadResult{}, context.Canceled)
		})
	}
	wg.Wait()
	finishFirst(cdnhttp.DownloadResult{}, nil)
	finishDNS(cdnhttp.DownloadResult{}, nil)
	finishSecond(cdnhttp.DownloadResult{}, context.Canceled)
	if routes.opened.Load() != 35 || routes.closed.Load() != routes.opened.Load() {
		t.Fatalf("leases opened %d, released %d", routes.opened.Load(), routes.closed.Load())
	}
}
