package store

import (
	"context"
	"runtime"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/browserturn"
	"amdl/internal/client"
)

// DetachForRebind tears down the active transport, SSE batcher, followers, and
// in-flight writes in preparation for reconnecting to the SAME logical backend
// (for example restarting an embedded backend or waiting for a local service
// takeover) while keeping previously rendered UI slices mounted on screen.
//
// Cross-target switches must use Connect / ConnectWithShell instead so state
// never leaks across distinct backends.
func (s *Store) DetachForRebind() {
	if s.cancel != nil {
		s.cancel()
		s.ctx, s.cancel = nil, nil
	}
	s.client = nil
	s.rebindCleanup()
	s.Conn = client.ConnState{Phase: client.Connecting}
	s.ConnChanged = s.now()
	s.feedLive = false
	s.markDirty(DirtyConn | DirtyServer | DirtyConfig | DirtyThemes | DirtyDRM | DirtyLibrary | DirtyQueue | DirtySearch | DirtyArtist | DirtyAlbum | DirtyLogin | DirtyCloudLibrary | DirtyHooks | DirtyRules | DirtyReplay)
}

// Rebind attaches a new client for the SAME logical backend without wiping
// already-rendered UI slices (Jobs, Queue, Server display state, Config.Values,
// Themes, DRM, Upgrades, Library, Search, Replay). Every transport handle,
// in-flight write, busy flag, and per-connection confirmation marker is cleanly
// retired and reconciled against the new connection.
//
// The new FollowFeed starts with InitialCursor set to the last confirmed
// feedCursor so its very first snapshot detects a database replacement
// (EventCursor < feedCursor) and triggers the existing CursorReset cleanup.
func (s *Store) Rebind(c *client.Client) {
	if c == nil {
		s.DetachForRebind()
		return
	}
	if !s.everLive && s.client == nil && !s.snapshotIn && s.Server.Read.IsZero() && s.Server.Accounts == nil && s.Config.Values == nil {
		s.AttachInitial(c)
		return
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.rebindCleanup()
	s.client = c
	s.lastClientBase = c.Base()
	if runtime.GOOS == "js" && c.StreamYield == nil {
		c.StreamYield = browserturn.Yield
	}
	s.Conn = client.ConnState{Phase: client.Connecting}
	s.ConnChanged = s.now()
	s.feedLive = false
	s.ctx, s.cancel = context.WithCancel(context.Background())

	// Re-follow an open detail job (even terminal) after the new connection
	// attaches so its live/history follower never stays silently detached.
	s.rebindDetailFollow = s.DetailID != ""

	var initCursor int64
	if s.snapshotIn && s.feedCursor > 0 {
		initCursor = s.feedCursor
	}
	s.startFeed(c, s.ctx, initCursor)

	// Reconcile control-plane and active-view slices in the background while
	// keeping existing UI state visible until fresh answers land.
	s.LoadThemes()
	if s.DRM.Loaded {
		s.LoadDRM()
	}
	s.invalidateControlPlane()
	if s.Config.Restarting || s.Config.stale {
		s.Config.tried = time.Time{}
		s.WatchConfig()
	}
	for _, req := range s.pendingDirectSubmits {
		s.submitDirect(req.urls, req.then)
	}
	s.pendingDirectSubmits = nil
	s.resumePendingReads()
	s.markDirty(DirtyConn | DirtyServer | DirtyConfig | DirtyThemes | DirtyDRM | DirtyLibrary | DirtyQueue | DirtySearch | DirtyArtist | DirtyAlbum | DirtyLogin | DirtyCloudLibrary | DirtyHooks | DirtyRules | DirtyReplay)
}

// resumePendingReads idempotently starts read-only queries requested while
// s.client was nil (cold frame-0 navigation/typing or mid-reconnect waits).
// It never replays mutations or write operations.
func (s *Store) resumePendingReads() {
	if s.client == nil {
		return
	}
	if s.Library.open {
		s.Library.refresh(s)
	}
	if q := &s.Search; q.want != "" && q.pendingConnect {
		q.pendingConnect = false
		if !s.showCachedSearch(q.want) {
			s.startSearch(q.want)
		}
	}
	if ar := &s.Search.Artist; ar.ID != "" && ar.pendingConnect {
		ar.pendingConnect = false
		switching := ar.pendingSwitch
		ar.pendingSwitch = false
		s.openShelf(ar.ID, ar.Storefront, ar.Include, ar.Artist, switching)
	}
	if al := &s.Search.Album; al.ID != "" && al.pendingConnect {
		al.pendingConnect = false
		s.RetryAlbum()
	}
	s.requeuePendingLinks()
	s.ReconcileShellDomains()
}

func (s *Store) rebindCleanup() {
	// Detach old SSE batcher & advance connection generation; keep dbEpoch
	// unchanged until a confirmed CursorReset or cross-target Connect.
	s.sseBatch = nil
	s.connGen++
	for id, cancel := range s.followers {
		cancel()
		delete(s.followers, id)
		delete(s.histories, id)
	}
	s.submittedBeforeSnap = make(map[string]struct{})

	// Queue: keep Loaded/Jobs/Queue rows/counts, release in-flight busy flags.
	s.move = nil
	s.moveGen++
	s.Queue.countBusy = false
	s.Queue.countAgain = false
	s.Queue.countGen++
	for t := range s.Queue.tabs {
		s.Queue.tabs[t].busy = false
		s.Queue.tabs[t].again = false
		s.Queue.tabs[t].readGen++
		s.Queue.tabs[t].More = PageIdle
		s.Queue.tabs[t].moreGen++
	}

	// Release unfinished per-job track reads whose requests were cancelled so
	// subsequent renders can retry fetching items once reconnected.
	for id := range s.tracksRead {
		if j := s.byID[id]; j == nil || len(j.Items) == 0 {
			delete(s.tracksRead, id)
		}
	}

	// Config: keep confirmed Values/LockedKeys/Persisted/MediaCDNStatus; drop
	// in-flight writes, probes, and optimizer polling and mark dirty. If a
	// server restart POST was interrupted mid-flight, transition it into the
	// polling recovery state (stale=true) so WatchConfig / WatchServer never
	// deadlock permanently.
	cf := &s.Config
	cf.reading = false
	cf.pending = nil
	cf.Saving = nil
	cf.sent = nil
	cf.saves = nil
	cf.inFlight = nil
	cf.queued = nil
	cf.Probes = nil
	cf.Reloading = false
	cf.autoRestartPending = false
	if cf.Restarting {
		cf.stale = true
		cf.tried = time.Time{}
		cf.restartSince = s.now()
	}
	cf.MediaCDNOptimize.Loading = false
	cf.MediaCDNOptimize.Starting = false
	cf.MediaCDNOptimize.polling = false
	cf.MediaCDNOptimize.gen++
	if cf.Values != nil || cf.Err != "" || cf.Restarting {
		cf.dirty = true
		cf.invSeq++
	}

	// Server: keep display snapshots; cancel active fetches, clear busy flags,
	// require fresh per-connection confirmation before destructive redirects.
	sv := &s.Server
	for id, cancel := range sv.fetchCancels {
		cancel()
		delete(sv.fetchCancels, id)
	}
	sv.reading = false
	sv.readingDomains = 0
	for i := range sv.domainActive {
		sv.domainActive[i] = 0
	}
	sv.StorageProbe.Testing = false
	sv.StorageProbe.seq++
	s.accountsReading = false
	s.accountsDirty = true
	s.accountsInvSeq++
	s.accountsConfirmed = false
	s.accountsPendingReconfirm = true
	s.accountsFailCount = 0
	s.accountsRetryAt = time.Time{}
	s.wrapperConfirmed = false
	s.wrapperPendingReconfirm = true
	s.systemConfirmed = false
	s.systemPendingReconfirm = true
	if !sv.Read.IsZero() {
		sv.dirtyDomains |= DomainAll
		sv.invSeq++
	} else {
		var dirty ServerDomain
		if sv.Accounts != nil {
			dirty |= DomainAccounts
		}
		if sv.Wrapper != nil {
			dirty |= DomainWrapper
		}
		if sv.System != nil {
			dirty |= DomainSystem
		}
		if sv.Health != nil {
			dirty |= DomainHealth
		}
		if sv.Hooks != nil || sv.HooksErr != "" {
			dirty |= DomainHooks
		}
		if sv.Rules != nil || sv.RulesErr != "" {
			dirty |= DomainRules
		}
		if dirty != 0 {
			sv.dirtyDomains |= dirty
			sv.invSeq++
		}
	}

	// Retire in-flight mutations and interactive sessions; never auto-replay writes.
	if s.Login.cancel != nil {
		s.Login.cancel()
	}
	s.Login = Login{}
	s.accountOps = 0
	s.accountsVersion++
	s.librarySyncEnabling = false
	s.librarySyncSeq++
	s.DeviceSlots.Loading = false
	s.DeviceSlots.RemovingGUID = ""
	s.DeviceSlots.seq++
	for id, sub := range s.AccountSubs {
		if sub.Loading {
			sub.Loading = false
			sub.seq++
			s.AccountSubs[id] = sub
		}
	}
	if s.Cloud != nil {
		s.Cloud.Checking = false
		s.Cloud.CheckingDuplicate = false
		s.Cloud.LoadingTracks = false
		s.Cloud.checkSeq++
		s.Cloud.previewSeq++
		clear(s.Cloud.Pending)
	}
	s.CloudActivity.loading = false
	s.CloudActivity.primed = false
	s.CloudActivity.Pending = nil
	s.CloudActivity.gen++
	s.hookWrites = nil
	for name, ht := range s.HookTests {
		if ht.Running {
			ht.seq++
			ht.Running = false
			ht.Error = locales.StoreNotConnected()
			ht.At = s.now()
			s.HookTests[name] = ht
		}
	}
	s.ruleWrites = nil
	s.rulesStaleWrites = false

	// Library: keep cached/displayed items; cancel in-flight reads, pagination,
	// sync polling, and bulk dialog submissions.
	lib := &s.Library
	lib.stopRead()
	lib.gen++
	lib.appleReading = false
	lib.AppleLoadingMore = false
	lib.syncPolling = false
	lib.Bulk.Loading = false
	lib.Bulk.Submitting = false
	lib.Bulk.inFlight = false
	lib.Bulk.gen++
	lib.Bulk.submitGen++
	clear(lib.songReading)
	clear(lib.inFlightSongMarks)
	clear(lib.inFlightRecords)
	if lib.AppleStatus == SearchLoading && len(lib.Apple.Items) > 0 {
		lib.AppleStatus = SearchReady
	}

	// Omni / Search / Artist / Album: keep committed results; stop active reads.
	s.Omni.cancelSubmit()
	s.Omni.Submitting = false
	for _, link := range s.Omni.Links {
		if link != nil {
			link.cancelReads()
		}
	}
	q := &s.Search
	q.stopReads()
	clear(q.Starting)
	q.More = nil
	if q.Status == SearchLoading {
		if q.want != "" {
			q.pendingConnect = true
		}
		if q.Result != nil {
			if !q.Stale {
				q.Status = SearchReady
			}
			// When q.Stale is true (e.g. mid-region-switch), keep q.Stale and
			// SearchLoading intact so stale results from the previous region
			// remain non-interactive and are never committed under the new
			// region before the replacement answer lands.
		} else {
			q.Status = SearchIdle
			q.Stale = false
		}
	}
	ar := &q.Artist
	if ar.cancel != nil {
		ar.cancel()
		ar.cancel = nil
	}
	ar.gen++
	wasSwitching := ar.Switching
	ar.More = PageIdle
	if ar.Status == SearchLoading || wasSwitching {
		if ar.ID != "" {
			ar.pendingConnect = true
			ar.pendingSwitch = wasSwitching
		}
		if wasSwitching {
			// Keep Switching=true while awaiting the target shelf so
			// DisplayInclude() still matches the visible LoadedInclude cards
			// and MoreArtist() cannot paginate the old shelf into the new key.
			ar.Switching = true
		} else if len(ar.Albums.Items) > 0 {
			ar.Status = SearchReady
		} else {
			ar.Status = SearchIdle
		}
	}
	al := &q.Album
	al.stopRead()
	al.runGen++
	for id := range al.read {
		if len(al.items[id]) == 0 {
			delete(al.read, id)
		}
	}
	if al.Status == SearchLoading {
		if al.ID != "" {
			al.pendingConnect = true
		}
		if len(al.Album.Tracks) > 0 {
			al.Status = SearchReady
		} else {
			al.Status = SearchIdle
		}
	}

	// Themes / DRM / Upgrades: keep confirmed projections, drop busy flags.
	s.Themes.Loading = false
	s.Themes.Saving = false
	s.Themes.Uploading = false
	s.Themes.dirty = true
	s.Themes.writeGen++
	s.themesConfirmed = false

	s.DRM.Loading = false
	s.DRM.Importing = false
	s.DRM.Saving = false
	s.DRM.VerifyingAll = false
	clear(s.DRM.Verifying)
	s.DRM.reorderInFlight = false
	s.DRM.hasPendingReorder = false
	s.DRM.pendingReorder = nil
	if s.DRM.Loaded {
		s.DRM.dirty = true
	}

	s.Upgrades.Loading = false
	s.Upgrades.Busy = false
	s.Upgrades.polling = false
	s.Upgrades.revision++
	if s.Upgrades.Loaded || s.Upgrades.attempted {
		s.Upgrades.dirty = true
	}

	// Replay: keep loaded data for the active account, clear in-flight loading
	// flags so views can re-request cleanly; confirmed account change will
	// still wipe Replay immediately if the account became ineligible.
	s.rebindClearReplayInFlight()

	// Recognize: cancel active network/capture work while retaining session history.
	if s.Recognize.Busy || s.Recognize.Listening || s.Recognize.ProbeInFlight {
		s.CancelRecognizePending()
	}
}

func (s *Store) rebindClearReplayInFlight() {
	r := &s.Replay
	changed := false
	if r.Index.Loading {
		r.Index.Loading = false
		r.Index.seq++
		changed = true
	}
	for k, v := range r.Periods {
		if v.Loading {
			v.Loading = false
			v.seq++
			r.Periods[k] = v
			changed = true
		}
	}
	for k, v := range r.Months {
		if v.Loading {
			v.Loading = false
			v.seq++
			r.Months[k] = v
			changed = true
		}
	}
	for k, v := range r.Abridged {
		if v.Loading {
			v.Loading = false
			v.seq++
			r.Abridged[k] = v
			changed = true
		}
	}
	for k, v := range r.Views {
		if v.Loading || v.LoadingMore {
			v.Loading = false
			v.LoadingMore = false
			v.seq++
			r.Views[k] = v
			changed = true
		}
	}
	for k, v := range r.Milestones {
		if v.Loading {
			v.Loading = false
			v.seq++
			r.Milestones[k] = v
			changed = true
		}
	}
	if r.Share.Loading {
		r.Share.Loading = false
		r.Share.seq++
		changed = true
	}
	if changed {
		s.bumpReplay()
	}
}
