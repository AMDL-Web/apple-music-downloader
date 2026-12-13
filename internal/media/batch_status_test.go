package media

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"amdl/internal/config"
	"amdl/internal/db/dbtest"
	"amdl/internal/events"
	"amdl/internal/jobs"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

func TestSubmissionSharesOnlyItsOwnRemoteStatus(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		io.WriteString(w, `{"code":0,"msg":"SUCCESS","data":{"ready":true,"regions":["us","jp"]}}`)
	}))
	defer server.Close()
	cfg := config.Default()
	cfg.Wrapper.Address = server.URL
	c, err := wrapper.Open(t.TempDir(), wrapper.OpenOptions{KeyCacheDir: t.TempDir(), Wrapper: cfg.Wrapper})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	p := usertoken.New()
	p.SetExtraRegions([]string{"us", "jp"})
	log := slog.New(slog.DiscardHandler)
	d := NewDownloaderFrom(config.NewStore(cfg), p, fakeDownloaderCatalog{}, c, log)
	m := jobs.NewManager(dbtest.Open(t), events.NewHub(), d, 1, log)
	one := "https://music.apple.com/us/album/test/12345678"
	two := "https://music.apple.com/jp/album/test/23456789"
	a := m.SubmitBatch(t.Context(), []string{one, one, two, one}, nil)
	if a.Accepted != 2 || a.Rejected != 2 || hits.Load() != 1 {
		t.Fatalf("accepted %d, rejected %d, status reads %d", a.Accepted, a.Rejected, hits.Load())
	}
	if err := d.validateStorefront(t.Context(), "us", "execution"); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 {
		t.Fatalf("execution reused submission status, requests = %d", hits.Load())
	}
}
