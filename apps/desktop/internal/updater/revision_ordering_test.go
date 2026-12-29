package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"

	"amdl/internal/buildinfo"
)

func TestSystemDepsZeroGitHubAPICallsWithManifestRevisions(t *testing.T) {
	t.Parallel()

	var githubAPICalls atomic.Int32

	// Hostile api.github.com mock: any runtime call fails the test.
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		githubAPICalls.Add(1)
		t.Errorf("unexpected api.github.com call: %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ghAPI.Close()

	var webSrv *httptest.Server
	webSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/app/releases/latest/download/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.1","revision":762,"commit":"8866bd7d00000000000000000000000000000000","notes":"- stable notes","date":"2026-12-27T05:45:02Z","url":%q}`, webSrv.URL+"/org/app/releases/download/v2.8.1/archive.tar.gz")
		case "/org/app/releases.atom":
			w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.8.1-rc.2</id>
    <updated>2026-12-28T04:00:00Z</updated>
    <link rel="alternate" href="%s/org/app/releases/tag/v2.8.1-rc.2"/>
  </entry>
  <entry>
    <id>tag:github.com,2008:Repository/1/v2.8.1</id>
    <updated>2026-12-27T05:45:02Z</updated>
    <link rel="alternate" href="%s/org/app/releases/tag/v2.8.1"/>
  </entry>
</feed>`, webSrv.URL, webSrv.URL)
		case "/org/app/releases/download/v2.8.1-rc.2/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.1-rc.2","revision":790,"commit":"55e90bde00000000000000000000000000000000","notes":"- rc notes","date":"2026-12-28T04:00:00Z","url":%q}`, webSrv.URL+"/org/app/releases/download/v2.8.1-rc.2/archive.tar.gz")
		case "/updates/desktop/main/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.2-rc.1.main.803.ge5d5755f","revision":803,"commit":"e5d5755f00000000000000000000000000000000","notes":"- main fix","date":"2026-12-29T04:00:00Z","url":%q}`, webSrv.URL+"/updates/desktop/builds/e5d5755f/archive.tar.gz")
		default:
			http.NotFound(w, r)
		}
	}))
	defer webSrv.Close()

	currentVer := "2.8.2-rc.1.main.795.g6342cbd9"
	currentInfo := buildinfo.Info{Version: currentVer}
	fakeCheckSource := func(ctx context.Context, src mygo.UpdateSource, pre bool, accept func(string) (bool, error)) (*mygo.Update, error) {
		rc, err := src.Manifest(ctx, pre)
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		var m struct {
			Version string `json:"version"`
			Notes   string `json:"notes"`
			Date    string `json:"date"`
		}
		if err := json.NewDecoder(rc).Decode(&m); err != nil {
			return nil, err
		}
		if accept != nil {
			ok, err := accept(m.Version)
			if err != nil || !ok {
				return nil, err
			}
		}
		dt, _ := time.Parse(time.RFC3339, m.Date)
		return &mygo.Update{Version: m.Version, Notes: m.Notes, Date: dt}, nil
	}

	deps := newSystemDeps(systemDepsConfig{
		transport:      webSrv.Client().Transport,
		mainFeedBase:   webSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     webSrv.URL,
		repo:           "org/app",
		goos:           "darwin",
		goarch:         "arm64",
		enabled:        func() bool { return true },
		currentVersion: func() string { return currentVer },
		buildInfo:      func() buildinfo.Info { return currentInfo },
		setSource:      func(mygo.UpdateSource, bool) {},
		checkSource:    fakeCheckSource,
		relaunch:       func() {},
	})

	// 1. Main check on skipped older Main build (795 -> 803): zero api.github.com calls.
	rel, err := deps.Check(t.Context(), ChannelMain)
	if err != nil || rel == nil || rel.Version != "2.8.2-rc.1.main.803.ge5d5755f" {
		t.Fatalf("Check(Main) = (%+v, %v), want main.803", rel, err)
	}

	// 2. Concurrent Settings channel probes (Stable rev 762, RC rev 790 vs running 795):
	//    both return ErrOlderChannel locally via manifest revision with zero api.github.com calls.
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, ch := range []Channel{ChannelStable, ChannelRC} {
		wg.Add(1)
		go func(idx int, c Channel) {
			defer wg.Done()
			_, errs[idx] = deps.Probe(t.Context(), currentVer, c)
		}(i, ch)
	}
	wg.Wait()
	for i, ch := range []Channel{ChannelStable, ChannelRC} {
		if !errors.Is(errs[i], ErrOlderChannel) {
			t.Fatalf("Probe(%s) err = %v, want ErrOlderChannel", ch, errs[i])
		}
	}

	// 3. Out-of-order RC switch: running main.789 -> v2.8.1-rc.2 (rev 790) allowed locally!
	currentVer = "2.8.2-rc.1.main.789.g79b896c4"
	currentInfo = buildinfo.Info{Version: currentVer}
	rcRel, err := deps.Probe(t.Context(), currentVer, ChannelRC)
	if err != nil || rcRel == nil || rcRel.Version != "2.8.1-rc.2" {
		t.Fatalf("Probe(RC) from rev 789 = (%+v, %v), want 2.8.1-rc.2", rcRel, err)
	}

	// 4. Same-commit cross-channel switch: main.790 (55e90bde) -> v2.8.1-rc.2 (55e90bde) allowed locally!
	currentVer = "2.8.2-rc.1.main.790.g55e90bde"
	currentInfo = buildinfo.Info{Version: currentVer}
	sameRel, err := deps.Probe(t.Context(), currentVer, ChannelRC)
	if err != nil || sameRel == nil || sameRel.Version != "2.8.1-rc.2" {
		t.Fatalf("Probe(RC) on same commit = (%+v, %v), want 2.8.1-rc.2", sameRel, err)
	}

	// 5. Running Stable with stamped buildinfo.Revision (762) checking RC (790) and Main (803).
	currentVer = "2.8.1"
	currentInfo = buildinfo.Info{Version: "v2.8.1", Commit: "8866bd7d", Revision: 762}
	if r, err := deps.Probe(t.Context(), currentVer, ChannelRC); err != nil || r == nil || r.Version != "2.8.1-rc.2" {
		t.Fatalf("Probe(RC) from stamped Stable = (%+v, %v)", r, err)
	}
	if r, err := deps.Probe(t.Context(), currentVer, ChannelMain); err != nil || r == nil || r.Version != "2.8.2-rc.1.main.803.ge5d5755f" {
		t.Fatalf("Probe(Main) from stamped Stable = (%+v, %v)", r, err)
	}

	if githubAPICalls.Load() != 0 {
		t.Fatalf("expected 0 api.github.com calls across all checks/probes, got %d", githubAPICalls.Load())
	}
}

func TestSystemDepsReadOnlyInstallUsesGitHubWebWithoutAPI(t *testing.T) {
	t.Parallel()

	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected api.github.com call on read-only install: %s", r.URL.RequestURI())
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ghAPI.Close()

	var webSrv *httptest.Server
	webSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/app/releases/latest":
			http.Redirect(w, r, webSrv.URL+"/org/app/releases/tag/v2.8.1", http.StatusFound)
		case "/org/app/releases/download/v2.8.1/update-linux-amd64.json":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			fmt.Fprint(w, `{"version":"2.8.1","revision":762,"commit":"8866bd7d","notes":"### Fixes\n- Fixed .deb update check."}`)
		case "/org/app/releases.atom":
			w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
			fmt.Fprintf(w, `<feed><entry><updated>2026-12-28T04:00:00Z</updated><link rel="alternate" href="%s/org/app/releases/tag/v2.8.1-rc.2"/></entry></feed>`, webSrv.URL)
		case "/org/app/releases/download/v2.8.1-rc.2/update-linux-amd64.json":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			fmt.Fprint(w, `{"version":"2.8.1-rc.2","revision":790,"commit":"55e90bde","notes":"### Fixes\n- RC web notes."}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer webSrv.Close()

	deps := newSystemDeps(systemDepsConfig{
		transport:      webSrv.Client().Transport,
		mainFeedBase:   webSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     webSrv.URL,
		repo:           "org/app",
		goos:           "linux",
		goarch:         "amd64",
		enabled:        func() bool { return false },
		currentVersion: func() string { return "2.8.0" },
		buildInfo:      func() buildinfo.Info { return buildinfo.Info{Version: "v2.8.0", Commit: "3c9cc5c7", Revision: 719} },
		setSource:      func(mygo.UpdateSource, bool) {},
		relaunch:       func() {},
	})

	// Stable check resolves via /releases/latest redirect + static manifest without api.github.com.
	rel, err := deps.CheckFallback(t.Context(), "2.8.0", ChannelStable)
	if err != nil || rel == nil || rel.Version != "2.8.1" || rel.Notes == "" {
		t.Fatalf("CheckFallback(Stable) = (%+v, %v)", rel, err)
	}

	// RC check resolves via releases.atom + static manifest revision without api.github.com.
	rcRel, err := deps.CheckFallback(t.Context(), "2.8.0", ChannelRC)
	if err != nil || rcRel == nil || rcRel.Version != "2.8.1-rc.2" || rcRel.Notes == "" {
		t.Fatalf("CheckFallback(RC) = (%+v, %v)", rcRel, err)
	}
}

func TestGitHubCompareCacheMemoizesAndRespectsRateLimitCooldown(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		switch r.URL.Path {
		case "/repos/org/app/compare/v2.8.1...v2.8.1-hotfix.1":
			fmt.Fprint(w, `{"status":"ahead"}`)
		case "/repos/org/app/compare/v2.8.1...v2.8.0":
			fmt.Fprint(w, `{"status":"behind"}`)
		case "/repos/org/app/compare/v2.8.1...v2.9.0-rc.1":
			if n <= 3 {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("Retry-After", "600")
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
				return
			}
			fmt.Fprint(w, `{"status":"ahead"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cache := newGitHubCompareCache(func() time.Time { return now })

	// Conclusive outcomes (ahead & behind) are cached across repeated calls.
	for range 3 {
		if err := cache.Compare(t.Context(), srv.Client(), srv.URL, "org/app", "2.8.1", "2.8.1-hotfix.1"); err != nil {
			t.Fatalf("ahead compare failed: %v", err)
		}
		if err := cache.Compare(t.Context(), srv.Client(), srv.URL, "org/app", "2.8.1", "2.8.0"); !errors.Is(err, ErrOlderChannel) {
			t.Fatalf("behind compare = %v, want ErrOlderChannel", err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 network hits for 6 repeated compares, got %d", hits.Load())
	}

	// Rate limit triggers cooldown: repeated calls during cooldown do NOT hit the server.
	err := cache.Compare(t.Context(), srv.Client(), srv.URL, "org/app", "2.8.1", "2.9.0-rc.1")
	if !errors.Is(err, errGitHubRateLimit) {
		t.Fatalf("expected rate limit error, got %v", err)
	}
	beforeCooldownHits := hits.Load()
	err = cache.Compare(t.Context(), srv.Client(), srv.URL, "org/app", "2.8.1", "2.9.0-rc.1")
	if !errors.Is(err, errGitHubRateLimit) {
		t.Fatalf("expected cooldown rate limit error, got %v", err)
	}
	if hits.Load() != beforeCooldownHits {
		t.Fatalf("compare hit server during rate-limit cooldown: before=%d after=%d", beforeCooldownHits, hits.Load())
	}

	// After cooldown elapses, request retries and succeeds.
	now = now.Add(11 * time.Minute)
	if err := cache.Compare(t.Context(), srv.Client(), srv.URL, "org/app", "2.8.1", "2.9.0-rc.1"); err != nil {
		t.Fatalf("compare after cooldown failed: %v", err)
	}
}
