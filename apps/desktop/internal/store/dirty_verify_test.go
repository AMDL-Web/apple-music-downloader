package store

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// domainFingerprints captures a deterministic snapshot of every observable
// domain in Store so tests can prove that no mutation escapes DirtyDomain
// tracking.
func domainFingerprints(s *Store) map[DirtyDomain]string {
	type jobSnap struct {
		ID         string
		Status     domain.JobStatus
		Progress   float64
		Completed  int
		Skipped    int
		Failed     int
		ItemsLen   int
		QueueOrder *int64
	}
	type statusSnap struct {
		ID         string
		Status     domain.JobStatus
		QueueOrder *int64
	}
	jobs := make([]jobSnap, len(s.Jobs))
	statuses := make([]statusSnap, len(s.Jobs))
	actLen := 0
	for i, j := range s.Jobs {
		jobs[i] = jobSnap{
			ID: j.ID, Status: j.Status, Progress: j.Progress,
			Completed: j.CompletedItems, Skipped: j.SkippedItems, Failed: j.FailedItems,
			ItemsLen: len(j.Items), QueueOrder: j.QueueOrder,
		}
		statuses[i] = statusSnap{ID: j.ID, Status: j.Status, QueueOrder: j.QueueOrder}
		actLen += len(j.Activity)
	}
	queueTabSnap := func(t Tab) string {
		l := &s.Queue.tabs[t]
		return fmt.Sprintf("%v:%v:%v:%q:%v:%d:%d:%d",
			l.read, l.stale, l.Status, l.Err, l.More,
			len(l.streams[0].items), len(l.streams[1].items), len(l.streams[2].items))
	}
	mustJSON := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%#v", v)
		}
		return string(b)
	}
	linksSnap := make([]string, len(s.Omni.Links))
	for i, l := range s.Omni.Links {
		linksSnap[i] = fmt.Sprintf("%s:%d:%s:%s:%s", l.URL, l.State, l.Lookup.ID, l.Err, l.ErrCode)
	}
	return map[DirtyDomain]string{
		DirtyJobs: fmt.Sprintf("loaded=%v detail=%q sel=%s counts=%+v move=%v jobs=%s",
			s.Loaded, s.DetailID, mustJSON(s.Selection), s.Counts, s.move != nil, mustJSON(jobs)),
		DirtyJobStatus: fmt.Sprintf("loaded=%v detail=%q sel=%s counts=%+v move=%v statuses=%s",
			s.Loaded, s.DetailID, mustJSON(s.Selection), s.Counts, s.move != nil, mustJSON(statuses)),
		DirtyQueue: fmt.Sprintf("loaded=%v open=%v counted=%v busy=%v done=%d failed=%d adds=%d sum=%s tabs=%s|%s|%s",
			s.Loaded, s.Queue.open, s.Queue.counted, s.Queue.countBusy, s.Queue.done, s.Queue.failed,
			len(s.Queue.Adds), mustJSON(s.Queue.Summary), queueTabSnap(TabAll), queueTabSnap(TabDone), queueTabSnap(TabFailed)),
		DirtyRecords: fmt.Sprintf("marks=%s gone=%s", fmt.Sprintf("%#v", s.Records.marks), fmt.Sprintf("%#v", s.Records.gone)),
		DirtySummary: fmt.Sprintf("%+v", func() Summary {
			sum := s.Summary()
			sum.Now = nil // compare Now by ID separately
			return sum
		}()) + fmt.Sprintf(" now=%v", func() string {
			if n := s.Now(); n != nil {
				return n.ID
			}
			return ""
		}()),
		DirtyConn:   fmt.Sprintf("%+v:%v:%v", s.Conn, s.ConnChanged.UnixNano(), s.LastLive.UnixNano()),
		DirtySearch: fmt.Sprintf("term=%q st=%d stale=%v err=%q focus=%q reg=%q starting=%d more=%s res=%s", s.Search.Term, s.Search.Status, s.Search.Stale, s.Search.Err, s.Search.Focus, s.Search.Region, len(s.Search.Starting), mustJSON(s.Search.More), mustJSON(s.Search.Result)),
		DirtyArtist: fmt.Sprintf("id=%q sf=%q inc=%q st=%d sw=%v err=%q more=%d artist=%s albums=%d", s.Search.Artist.ID, s.Search.Artist.Storefront, s.Search.Artist.Include, s.Search.Artist.Status, s.Search.Artist.Switching, s.Search.Artist.Err, s.Search.Artist.More, s.Search.Artist.Artist.Name, len(s.Search.Artist.Albums.Items)),
		DirtyAlbum:  fmt.Sprintf("id=%q st=%d err=%q tracks=%d run=%s items=%d", s.Search.Album.ID, s.Search.Album.Status, s.Search.Album.Err, len(s.Search.Album.Album.Tracks), fmt.Sprintf("%+v", s.Search.Album.Run), len(s.Search.Album.items)),
		DirtyOmni:   fmt.Sprintf("txt=%q sub=%v res=%v links=%s", s.Omni.Text, s.Omni.Submitting, s.Omni.Result != nil, mustJSON(linksSnap)),
		DirtyLibrary: fmt.Sprintf("open=%v kind=%q acct=%q st=%d more=%v err=%q items=%d kept=%d marks=%d added=%d sync=%v bulk=%+v",
			s.Library.open, s.Library.AppleKind, s.Library.AppleAccount, s.Library.AppleStatus,
			s.Library.AppleLoadingMore, s.Library.AppleErr, len(s.Library.Apple.Items),
			len(s.Library.Kept), len(s.Library.Marks), len(s.Library.Added), s.Library.AppleSync != nil, s.Library.Bulk),
		DirtyServer: fmt.Sprintf("health=%v err=%q sys=%v wrap=%v accts=%s stale=%v probe=%+v subs=%d dev=%+v ops=%d",
			s.Server.Health != nil, s.Server.HealthErr, s.Server.System != nil, s.Server.Wrapper != nil,
			mustJSON(s.Server.Accounts), s.Server.stale, s.Server.StorageProbe, len(s.AccountSubs), s.DeviceSlots, s.accountOps),
		DirtyConfig:   fmt.Sprintf("vals=%s err=%q saving=%s failed=%s probes=%s reload=%v/%q restart=%v/%v pending=%s", mustJSON(s.Config.Values), s.Config.Err, mustJSON(s.Config.Saving), mustJSON(s.Config.Failed), mustJSON(s.Config.Probes), s.Config.Reloading, s.Config.ReloadErr, s.Config.Restarting, s.Config.stale, mustJSON(s.Config.PendingRestart)),
		DirtyLogin:    fmt.Sprintf("id=%q busy=%v err=%q code=%q", s.Login.LoginID, s.Login.Busy, s.Login.Err, s.Login.Code),
		DirtyHooks:    fmt.Sprintf("hooks=%s tests=%s", mustJSON(s.Server.Hooks), mustJSON(s.HookTests)),
		DirtyNotice:   fmt.Sprintf("%q:%v:%d", s.Notice.Text, s.Notice.Error, s.Notice.At.UnixNano()),
		DirtyActivity: fmt.Sprintf("total=%d", actLen),
		DirtyThemes:   fmt.Sprintf("loaded=%v loading=%v saving=%v up=%v err=%q active=%+v custom=%d rev=%d", s.Themes.Loaded, s.Themes.Loading, s.Themes.Saving, s.Themes.Uploading, s.Themes.Err, s.Themes.Active, len(s.Themes.Custom), s.Themes.Rev),
		DirtyDRM:      fmt.Sprintf("loaded=%v loading=%v imp=%v sav=%v vAll=%v vCnt=%d err=%q creds=%d caps=%+v rev=%d", s.DRM.Loaded, s.DRM.Loading, s.DRM.Importing, s.DRM.Saving, s.DRM.VerifyingAll, len(s.DRM.Verifying), s.DRM.Err, len(s.DRM.Credentials), s.DRM.Capabilities, s.DRM.Rev),
		DirtyReplay:   fmt.Sprintf("acct=%q idx=%v/%v periods=%d months=%d ab=%d views=%d ms=%d share=%v rev=%d", s.Replay.Account, s.Replay.Index.Loaded, s.Replay.Index.Loading, len(s.Replay.Periods), len(s.Replay.Months), len(s.Replay.Abridged), len(s.Replay.Views), len(s.Replay.Milestones), s.Replay.Share.Loading, s.Replay.Rev),
	}
}

func domainName(d DirtyDomain) string {
	switch d {
	case DirtyJobs:
		return "DirtyJobs"
	case DirtyJobStatus:
		return "DirtyJobStatus"
	case DirtyQueue:
		return "DirtyQueue"
	case DirtyRecords:
		return "DirtyRecords"
	case DirtySummary:
		return "DirtySummary"
	case DirtyConn:
		return "DirtyConn"
	case DirtySearch:
		return "DirtySearch"
	case DirtyArtist:
		return "DirtyArtist"
	case DirtyAlbum:
		return "DirtyAlbum"
	case DirtyOmni:
		return "DirtyOmni"
	case DirtyLibrary:
		return "DirtyLibrary"
	case DirtyServer:
		return "DirtyServer"
	case DirtyConfig:
		return "DirtyConfig"
	case DirtyLogin:
		return "DirtyLogin"
	case DirtyHooks:
		return "DirtyHooks"
	case DirtyNotice:
		return "DirtyNotice"
	case DirtyActivity:
		return "DirtyActivity"
	case DirtyThemes:
		return "DirtyThemes"
	case DirtyDRM:
		return "DirtyDRM"
	case DirtyReplay:
		return "DirtyReplay"
	default:
		return fmt.Sprintf("Dirty(%#x)", uint32(d))
	}
}

func assertDirtyCovers(t *testing.T, label string, before, after map[DirtyDomain]string, mask DirtyDomain) {
	t.Helper()
	for d, prev := range before {
		if after[d] != prev && mask&d == 0 {
			t.Errorf("%s mutated %s without setting its DirtyDomain bit (mask=%#x)\n  before: %s\n  after:  %s",
				label, domainName(d), uint32(mask), prev, after[d])
		}
	}
}

func derivedCacheSnapshot(s *Store) string {
	jobIDs := func(list []*Job) []string {
		out := make([]string, len(list))
		for i, j := range list {
			out[i] = fmt.Sprintf("%s:%s", j.ID, j.Status)
		}
		return out
	}
	rowKeys := func(t Tab) string {
		rows, more := s.QueueRows(t)
		keys := make([]string, len(rows))
		for i, r := range rows {
			keys[i] = r.Key()
		}
		return fmt.Sprintf("%v:%v", more, keys)
	}
	nowID := ""
	if n := s.Now(); n != nil {
		nowID = n.ID
	}
	sum := s.Summary()
	sum.Now = nil
	return fmt.Sprintf("fin=%v run=%v q=%v now=%q sum=%+v rows=[%s|%s|%s]",
		jobIDs(s.Finished()), jobIDs(s.RunningJobs()), jobIDs(s.Queued()), nowID, sum,
		rowKeys(TabAll), rowKeys(TabDone), rowKeys(TabFailed))
}

// assertDerivedCachesFresh verifies that the O(1) jobsVer/queueVer caches match
// a cold recomputation after every Store mutation, proving no mutator forgot
// bumpJobs/bumpQueue.
func assertDerivedCachesFresh(t *testing.T, label string, s *Store) {
	t.Helper()
	cached := derivedCacheSnapshot(s)
	s.finishedValid = false
	s.runningValid = false
	s.queuedValid = false
	s.nowValid = false
	s.summaryBaseValid = false
	s.summaryValid = false
	for i := range s.queueRowsCache {
		s.queueRowsCache[i].valid = false
	}
	fresh := derivedCacheSnapshot(s)
	if cached != fresh {
		t.Errorf("%s left stale O(1) derived cache:\n  cached: %s\n  fresh:  %s", label, cached, fresh)
	}
}

// TestDirtyTrackingCompletenessAndIsolation runs real store flows against the
// demo backend with a before/after domain fingerprint verifier around every
// post closure and direct mutator, proving both completeness (zero silent
// mutations) and isolation (an SSE job item tick never dirties unrelated domains).
func TestDirtyTrackingCompletenessAndIsolation(t *testing.T) {
	t.Parallel()
	_, c := testkit.Demo(t, time.Now)
	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	t.Cleanup(s.Close)

	s.postObserver = func(fn func()) {
		before := domainFingerprints(s)
		_ = derivedCacheSnapshot(s) // keep caches hot before every async mutation
		fn()
		after := domainFingerprints(s)
		assertDirtyCovers(t, "postObserver", before, after, s.DirtyMask())
		assertDerivedCachesFresh(t, "postObserver", s)
	}

	check := func(name string, fn func()) {
		t.Helper()
		_ = s.TakeDirty()
		before := domainFingerprints(s)
		_ = derivedCacheSnapshot(s) // keep caches hot before every direct mutation
		fn()
		after := domainFingerprints(s)
		assertDirtyCovers(t, name, before, after, s.DirtyMask())
		assertDerivedCachesFresh(t, name, s)
	}

	s.Connect(c)
	th.Until(func() bool { return s.Loaded })
	_ = s.TakeDirty()

	// Exercise direct UI-thread mutators + async responses across all domains.
	now := s.Now()
	if now == nil {
		t.Fatal("demo backend has no running job")
	}
	check("OpenDetail", func() { s.OpenDetail(now.ID) })
	th.Until(func() bool { return len(now.Items) > 0 })
	_ = s.TakeDirty()

	// Isolation check: a pure track progress event (unchanged Status/meta) must
	// ONLY dirty DirtyJobs | DirtySummary (and DirtyActivity if logged), NEVER
	// DirtyJobStatus, Config, Server, Library, Search, Omni, Artist, Album,
	// Login, Hooks, Notice, Conn, Queue, or Records.
	if len(now.Items) > 0 {
		targetIdx := 0
		for i := range now.Items {
			if now.Items[i].Status == domain.ItemDownloading {
				targetIdx = i
				break
			}
		}
		it := now.Items[targetIdx]
		it.Progress.Download = min(1, it.Progress.Download+0.05)
		it.Progress.DownloadBytes += 4096
		ev := domain.Event{ID: now.snapshotCursor + 100, Type: domain.EventItemProgress, ItemID: it.ID, Payload: json.RawMessage(`{}`)}
		de := decodedJobEvent{ev: ev, item: &it}
		check("SSEItemProgress", func() { s.applyDecodedEvent(now.ID, de) })
		delta := s.TakeDirty()
		if delta.Domains&DirtyJobs == 0 || delta.Domains&DirtySummary == 0 {
			t.Fatalf("SSE item progress missed DirtyJobs|DirtySummary: %#x", uint32(delta.Domains))
		}
		if _, ok := delta.Jobs[now.ID]; !ok {
			t.Errorf("SSE item progress missing job ID %q in delta.Jobs", now.ID)
		}
		if _, ok := delta.Items[ItemKey{JobID: now.ID, ItemID: it.ID}]; !ok {
			t.Errorf("SSE item progress missing item key (%q,%q) in delta.Items", now.ID, it.ID)
		}
		forbidden := DirtyJobStatus | DirtyConfig | DirtyServer | DirtyLibrary | DirtySearch | DirtyArtist | DirtyAlbum | DirtyOmni | DirtyLogin | DirtyHooks | DirtyNotice | DirtyConn | DirtyQueue | DirtyRecords | DirtyReplay
		if leaked := delta.Domains & forbidden; leaked != 0 {
			t.Errorf("SSE item progress leaked into unrelated domains: %#x", uint32(leaked))
		}

		// Item status/metadata transitions MUST set DirtyJobStatus so hero tags,
		// status pills, and reveal actions update without subscribing to revJobs.
		next := it
		if next.Status == domain.ItemCompleted {
			next.Status = domain.ItemDownloading
		} else {
			next.Status = domain.ItemCompleted
			next.OutputPath = "/music/track.m4a"
		}
		ev2 := domain.Event{ID: now.snapshotCursor + 101, Type: domain.EventItemCompleted, ItemID: next.ID, Payload: json.RawMessage(`{}`)}
		check("SSEItemStatusTransition", func() { s.applyDecodedEvent(now.ID, decodedJobEvent{ev: ev2, item: &next}) })
		delta2 := s.TakeDirty()
		if delta2.Domains&DirtyJobStatus == 0 {
			t.Errorf("SSE item status transition missed DirtyJobStatus: %#x", uint32(delta2.Domains))
		}
	}

	check("Select", func() { s.Select(now.ID, false) })
	check("ClearSelection", func() { s.ClearSelection() })
	check("CloseDetail", func() { s.CloseDetail() })

	check("SetOmniText", func() { s.SetOmniText("glass") })
	check("WantSearch", func() { s.WantSearch("glass") })
	th.Until(func() bool { return s.Search.Status == SearchReady })
	check("FocusGroup", func() { s.FocusGroup("albums") })
	check("OpenAlbum", func() {
		s.OpenAlbum(client.SearchHit{Type: "album", ID: "920001", Name: "Glass Weather", URL: "https://music.apple.com/us/album/glass-weather/920001"})
	})
	th.Until(func() bool { return s.Search.Album.Status == SearchReady })
	check("CloseAlbum", func() { s.CloseAlbum() })

	check("OpenLibrary", func() { s.OpenLibrary() })
	th.Until(func() bool { return s.Library.AppleStatus == SearchReady || s.Library.AppleStatus == SearchFailed })
	check("SetAppleKind", func() { s.SetAppleKind("songs") })
	check("CloseLibrary", func() { s.CloseLibrary() })

	check("WatchServer", func() { s.WatchServer() })
	th.Until(func() bool { return !s.Server.Read.IsZero() })
	check("WatchConfig", func() { s.WatchConfig() })
	th.Until(func() bool { return s.Config.Values != nil })

	check("OpenDeviceSlots", func() { s.OpenDeviceSlots("acc-1", "Main", "a@b.com") })
	check("CloseDeviceSlots", func() { s.CloseDeviceSlots() })
	check("CancelLogin", func() { s.CancelLogin() })
	check("setNotice", func() { s.setNotice("hello", false) })
}
