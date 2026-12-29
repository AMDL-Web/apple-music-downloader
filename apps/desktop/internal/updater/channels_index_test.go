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

func TestSystemDepsZeroGitHubAPICallsWithChannelsIndex(t *testing.T) {
	t.Parallel()

	var (
		githubAPICalls atomic.Int32
		channelsHits   atomic.Int32
		channels304s   atomic.Int32
		manifestHits   atomic.Int32
	)

	// Hostile api.github.com mock: any runtime call fails the test.
	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		githubAPICalls.Add(1)
		t.Errorf("unexpected api.github.com call: %s %s", r.Method, r.URL.RequestURI())
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ghAPI.Close()

	var feedSrv *httptest.Server
	feedSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates/desktop/channels.json":
			channelsHits.Add(1)
			const etag = `"chan-v1"`
			if r.Header.Get("If-None-Match") == etag {
				channels304s.Add(1)
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", etag)
			_ = json.NewEncoder(w).Encode(channelsIndex{
				Schema: 1,
				Repo:   "org/app",
				Targets: map[string]targetChannelEntries{
					"darwin-arm64": {
						Stable: &channelFeedEntry{
							Version:     "2.8.1",
							Tag:         "v2.8.1",
							Commit:      "8866bd7d00000000000000000000000000000000",
							Revision:    762,
							Linear:      true,
							Date:        "2026-12-27T05:45:02Z",
							ReleaseURL:  feedSrv.URL + "/org/app/releases/tag/v2.8.1",
							ManifestURL: feedSrv.URL + "/org/app/releases/download/v2.8.1/update-darwin-arm64.json",
							DownloadURL: feedSrv.URL + "/org/app/releases/download/v2.8.1/amdl-desktop-2.8.1-arm64.dmg",
						},
						RC: &channelFeedEntry{
							Version:     "2.8.1-rc.2",
							Tag:         "v2.8.1-rc.2",
							Commit:      "55e90bde00000000000000000000000000000000",
							Revision:    790,
							Linear:      true,
							Date:        "2026-12-28T04:00:00Z",
							ReleaseURL:  feedSrv.URL + "/org/app/releases/tag/v2.8.1-rc.2",
							ManifestURL: feedSrv.URL + "/org/app/releases/download/v2.8.1-rc.2/update-darwin-arm64.json",
							DownloadURL: feedSrv.URL + "/org/app/releases/download/v2.8.1-rc.2/amdl-desktop-2.8.1-rc.2-arm64.dmg",
						},
						Main: &channelFeedEntry{
							Version:     "2.8.2-rc.1.main.803.ge5d5755f",
							Tag:         "v2.8.2-rc.1.main.803.ge5d5755f",
							Commit:      "e5d5755f00000000000000000000000000000000",
							Revision:    803,
							Linear:      true,
							Date:        "2026-12-29T04:00:00Z",
							CommitURL:   "https://github.com/org/app/commit/e5d5755f",
							ManifestURL: feedSrv.URL + "/updates/desktop/main/update-darwin-arm64.json",
							DownloadURL: feedSrv.URL + "/updates/desktop/builds/e5d5755f/archive.tar.gz",
						},
					},
				},
				Revisions: map[string]revisionRecord{
					"2.8.1":      {Commit: "8866bd7d00000000000000000000000000000000", Revision: 762, Linear: true},
					"2.8.1-rc.2": {Commit: "55e90bde00000000000000000000000000000000", Revision: 790, Linear: true},
				},
			})
		case "/updates/desktop/main/update-darwin-arm64.json":
			manifestHits.Add(1)
			fmt.Fprintf(w, `{"version":"2.8.2-rc.1.main.803.ge5d5755f","revision":803,"commit":"e5d5755f00000000000000000000000000000000","notes":"- main fix","date":"2026-12-29T04:00:00Z","url":%q}`, feedSrv.URL+"/updates/desktop/builds/e5d5755f/archive.tar.gz")
		case "/org/app/releases/download/v2.8.1-rc.2/update-darwin-arm64.json":
			manifestHits.Add(1)
			fmt.Fprintf(w, `{"version":"2.8.1-rc.2","revision":790,"commit":"55e90bde00000000000000000000000000000000","notes":"- rc notes","date":"2026-12-28T04:00:00Z","url":%q}`, feedSrv.URL+"/org/app/releases/download/v2.8.1-rc.2/archive.tar.gz")
		default:
			http.NotFound(w, r)
		}
	}))
	defer feedSrv.Close()

	var currentVer = "2.8.2-rc.1.main.795.g6342cbd9"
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
		transport:      feedSrv.Client().Transport,
		channelsURL:    feedSrv.URL + "/updates/desktop/channels.json",
		mainFeedBase:   feedSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     feedSrv.URL,
		repo:           "org/app",
		goos:           "darwin",
		goarch:         "arm64",
		enabled:        func() bool { return true },
		currentVersion: func() string { return currentVer },
		buildInfo:      func() buildinfo.Info { return buildinfo.Info{Version: currentVer} },
		setSource:      func(mygo.UpdateSource, bool) {},
		checkSource:    fakeCheckSource,
		relaunch:       func() {},
	})

	// 1. Regular Main check on skipped older Main build (795 -> 803): succeeds with 0 GitHub API calls.
	rel, err := deps.Check(t.Context(), ChannelMain)
	if err != nil || rel == nil || rel.Version != "2.8.2-rc.1.main.803.ge5d5755f" {
		t.Fatalf("Check(Main) = (%+v, %v), want main.803", rel, err)
	}
	if manifestHits.Load() != 1 {
		t.Fatalf("manifestHits = %d, want 1", manifestHits.Load())
	}

	// 2. Concurrent probes of Stable and RC (simulating Settings -> Updates opening):
	//    both are older than rev 795, so both return ErrOlderChannel with ZERO manifest fetches
	//    and ZERO extra channels.json requests (served from soft TTL cache).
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
	if manifestHits.Load() != 1 {
		t.Fatalf("older channel probes unexpectedly downloaded manifests: hits=%d", manifestHits.Load())
	}

	// 3. Second regular Main check sends If-None-Match and hits 304 Not Modified.
	rel2, err := deps.Check(t.Context(), ChannelMain)
	if err != nil || rel2 == nil || rel2.Version != "2.8.2-rc.1.main.803.ge5d5755f" {
		t.Fatalf("second Check(Main) = (%+v, %v)", rel2, err)
	}
	if channels304s.Load() != 1 {
		t.Fatalf("expected 1 ETag 304 response on revalidation, got %d (total hits=%d)", channels304s.Load(), channelsHits.Load())
	}

	// 4. Out-of-order RC switch: running main.789 -> v2.8.1-rc.2 (rev 790) succeeds locally!
	currentVer = "2.8.2-rc.1.main.789.g79b896c4"
	rcRel, err := deps.Probe(t.Context(), currentVer, ChannelRC)
	if err != nil || rcRel == nil || rcRel.Version != "2.8.1-rc.2" {
		t.Fatalf("Probe(RC) from rev 789 = (%+v, %v), want 2.8.1-rc.2", rcRel, err)
	}

	// 5. Same-commit cross-channel switch: main.790 (55e90bde) -> v2.8.1-rc.2 (55e90bde) allowed locally!
	currentVer = "2.8.2-rc.1.main.790.g55e90bde"
	sameRel, err := deps.Probe(t.Context(), currentVer, ChannelRC)
	if err != nil || sameRel == nil || sameRel.Version != "2.8.1-rc.2" {
		t.Fatalf("Probe(RC) on same commit = (%+v, %v), want 2.8.1-rc.2", sameRel, err)
	}

	// 6. Already on latest Main (803): instant up-to-date without even downloading manifest!
	prevManifestHits := manifestHits.Load()
	currentVer = "2.8.2-rc.1.main.803.ge5d5755f"
	upToDateRel, err := deps.Check(t.Context(), ChannelMain)
	if err != nil || upToDateRel != nil {
		t.Fatalf("Check(Main) on latest = (%+v, %v), want (nil, nil)", upToDateRel, err)
	}
	if manifestHits.Load() != prevManifestHits {
		t.Fatalf("up-to-date check unexpectedly fetched manifest")
	}

	if githubAPICalls.Load() != 0 {
		t.Fatalf("expected 0 api.github.com calls across all checks/probes, got %d", githubAPICalls.Load())
	}
}

func TestSystemDepsReadOnlyInstallUsesChannelsIndexWithoutGitHubAPI(t *testing.T) {
	t.Parallel()

	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected api.github.com call on read-only install: %s", r.URL.RequestURI())
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ghAPI.Close()

	var feedSrv *httptest.Server
	feedSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates/desktop/channels.json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(channelsIndex{
				Schema: 1,
				Repo:   "org/app",
				Targets: map[string]targetChannelEntries{
					"linux-amd64": {
						Stable: &channelFeedEntry{
							Version:     "2.8.1",
							Tag:         "v2.8.1",
							Commit:      "8866bd7d00000000000000000000000000000000",
							Revision:    762,
							Linear:      true,
							Date:        "2026-12-27T05:45:02Z",
							ReleaseURL:  feedSrv.URL + "/org/app/releases/tag/v2.8.1",
							ManifestURL: feedSrv.URL + "/org/app/releases/download/v2.8.1/update-linux-amd64.json",
							DownloadURL: feedSrv.URL + "/org/app/releases/download/v2.8.1/amdl-desktop_2.8.1_amd64.deb",
						},
					},
				},
				Revisions: map[string]revisionRecord{
					"2.8.0": {Commit: "3c9cc5c700000000000000000000000000000000", Revision: 719, Linear: true},
					"2.8.1": {Commit: "8866bd7d00000000000000000000000000000000", Revision: 762, Linear: true},
				},
			})
		case "/org/app/releases/download/v2.8.1/update-linux-amd64.json":
			fmt.Fprint(w, `{"version":"2.8.1","notes":"### Fixes\n- Fixed .deb update check."}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer feedSrv.Close()

	deps := newSystemDeps(systemDepsConfig{
		transport:      feedSrv.Client().Transport,
		channelsURL:    feedSrv.URL + "/updates/desktop/channels.json",
		mainFeedBase:   feedSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     feedSrv.URL,
		repo:           "org/app",
		goos:           "linux",
		goarch:         "amd64",
		enabled:        func() bool { return false },
		currentVersion: func() string { return "2.8.0" },
		buildInfo:      func() buildinfo.Info { return buildinfo.Info{Version: "2.8.0"} },
		setSource:      func(mygo.UpdateSource, bool) {},
		relaunch:       func() {},
	})

	rel, err := deps.CheckFallback(t.Context(), "2.8.0", ChannelStable)
	if err != nil || rel == nil {
		t.Fatalf("CheckFallback(Stable) = (%+v, %v)", rel, err)
	}
	if rel.Version != "2.8.1" || rel.DownloadURL == "" || rel.Notes == "" {
		t.Fatalf("unexpected read-only release: %+v", rel)
	}
}

func TestSystemDepsOfflineChannelsFallbackAvoidsGitHubAPI(t *testing.T) {
	t.Parallel()

	ghAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected api.github.com call during Main/Stable fallback: %s", r.URL.RequestURI())
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ghAPI.Close()

	var feedSrv *httptest.Server
	feedSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/updates/desktop/channels.json":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/updates/desktop/main/update-darwin-arm64.json":
			fmt.Fprintf(w, `{"version":"2.8.2-main.803.ge5d5755f","revision":803,"commit":"e5d5755f00000000000000000000000000000000","date":"2026-12-29T04:00:00Z","url":%q}`, feedSrv.URL+"/updates/desktop/builds/e5d5755f/archive.tar.gz")
		case "/org/app/releases/latest":
			w.Header().Set("Location", feedSrv.URL+"/org/app/releases/tag/v2.8.1")
			w.WriteHeader(http.StatusFound)
		case "/org/app/releases/download/v2.8.1/update-darwin-arm64.json":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer feedSrv.Close()

	deps := newSystemDeps(systemDepsConfig{
		transport:      feedSrv.Client().Transport,
		channelsURL:    feedSrv.URL + "/updates/desktop/channels.json",
		mainFeedBase:   feedSrv.URL + "/updates/desktop/main",
		githubAPI:      ghAPI.URL,
		githubBase:     feedSrv.URL,
		repo:           "org/app",
		goos:           "darwin",
		goarch:         "arm64",
		enabled:        func() bool { return false },
		currentVersion: func() string { return "2.8.2-main.795.g6342cbd9" },
		buildInfo:      func() buildinfo.Info { return buildinfo.Info{Version: "2.8.2-main.795.g6342cbd9"} },
		setSource:      func(mygo.UpdateSource, bool) {},
		relaunch:       func() {},
	})

	// Even with channels.json returning 503, Main-to-Main orders locally via version sequence.
	rel, err := deps.CheckFallback(t.Context(), "2.8.2-main.795.g6342cbd9", ChannelMain)
	if err != nil || rel == nil || rel.Version != "2.8.2-main.803.ge5d5755f" {
		t.Fatalf("fallback Main check = (%+v, %v)", rel, err)
	}

	// Stable-to-Stable fallback also resolves via github.com web redirect + SemVer, zero api.github.com.
	sRel, err := deps.CheckFallback(t.Context(), "2.8.0", ChannelStable)
	if err != nil || sRel == nil || sRel.Version != "2.8.1" {
		t.Fatalf("fallback Stable check = (%+v, %v)", sRel, err)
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

func TestIsTrustedChannelURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		url  string
		want bool
	}{
		{"https://amdl.dev/updates/desktop/main/update-darwin-arm64.json", true},
		{"https://amdl.dev/updates/desktop/builds/abc/archive.tar.gz", true},
		{"https://github.com/AMDL-Web/apple-music-downloader/releases/download/v2.8.1/update-darwin-arm64.json", true},
		{"https://evil.example/update-darwin-arm64.json", false},
		{"https://github.com/other/repo/releases/download/v2.8.1/update-darwin-arm64.json", false},
		{"http://amdl.dev/updates/desktop/main/update-darwin-arm64.json", false},
		{"https://amdl.dev/updates/desktop/../secret", false},
		{"http://127.0.0.1:8080/updates/desktop/channels.json", true},
	}
	for _, tc := range cases {
		got := isTrustedChannelURL(tc.url, DefaultMainFeedBase, DefaultGitHubBase, DefaultRepo)
		if got != tc.want {
			t.Errorf("isTrustedChannelURL(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}
