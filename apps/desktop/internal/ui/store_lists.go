package ui

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/domain"
)

// All 7 bounded ForStore snapshot types below are strictly flat (scalars and
// strings only — no time.Time, error, slices, maps, pointers, interfaces, or
// localized strings) so MyGo's ui.NewStore + ui.Reconcile diff fields by ==
// and wake only changed rows.

type hookSnap struct {
	Key           string
	Name          string
	Type          string
	Preset        string
	Origin        string
	Enabled       bool
	HooksEnabled  bool
	PresetFound   bool
	PresetKind    string
	PresetName    string
	EventsMask    uint8
	JobTypesMask  uint8
	StatsOK       int
	StatsFail     int
	TestHas       bool
	TestRunning   bool
	TestSucceeded bool
	TestErr       string
	TestAtNano    int64
}

type accountSnap struct {
	ID                 string
	Name               string
	Region             string
	State              string
	Default            bool
	IsDefaultRow       bool
	Position           int
	LibrarySync        bool
	AppleLibrary       bool
	NeedsLogin         bool
	DeviceLimitReached bool
	SubKind            uint8
	SubExpiresNano     int64
}

const (
	accountSubNone uint8 = iota
	accountSubActive
	accountSubExpired
	accountSubInactive
)

type failedAddSnap struct {
	ID         int64
	Kind       domain.PendingAddKind
	CatalogID  string
	Storefront string
	LastError  string
}

type omniLinkSnap struct {
	URL           string
	State         store.LinkState
	Err           string
	LookupType    string
	LookupID      string
	Title         string
	ArtistName    string
	CuratorName   string
	ArtworkURL    string
	BgColor       string
	TextColor1    string
	TextColor2    string
	TextColor3    string
	TextColor4    string
	TrackCount    int
	Storefront    string
	ContentRating string
	Refused       string
	HasClient     bool
	Running       bool
	Held          bool
	Openable      bool
}

type panelMiniSnap struct {
	ID          string
	Title       string
	Type        string
	ArtistName  string
	CuratorName string
	Input       string
	ArtworkURL  string
	BgColor     string
	Text1       string
	Text2       string
	Text3       string
	Text4       string
	Status      domain.JobStatus
	Done        int
	TotalItems  int
	Percent     int
}

type upNextJobSnap struct {
	ID           string
	Running      bool
	Index        int
	RunningCount int
	QueuedCount  int
	Dragged      bool
	LandGen      uint64
	LandAtNano   int64
}

type wallJobSnap struct {
	ID               string
	Title            string
	Type             string
	ArtistName       string
	CuratorName      string
	Input            string
	ArtworkURL       string
	MotionArtworkURL string
	BgColor          string
	Text1            string
	Text2            string
	Text3            string
	Text4            string
	MotionBgColor    string
	MotionText1      string
	MotionText2      string
	MotionText3      string
	MotionText4      string
}

func (s panelMiniSnap) asJob() *store.Job {
	return &store.Job{
		Job: domain.Job{
			ID:                s.ID,
			Title:             s.Title,
			Type:              s.Type,
			ArtistName:        s.ArtistName,
			CuratorName:       s.CuratorName,
			Input:             s.Input,
			ArtworkURL:        s.ArtworkURL,
			ArtworkBgColor:    s.BgColor,
			ArtworkTextColor1: s.Text1,
			ArtworkTextColor2: s.Text2,
			ArtworkTextColor3: s.Text3,
			ArtworkTextColor4: s.Text4,
			Status:            s.Status,
			TotalItems:        s.TotalItems,
		},
	}
}

func (s wallJobSnap) asJob() *store.Job {
	return &store.Job{
		Job: domain.Job{
			ID:                      s.ID,
			Title:                   s.Title,
			Type:                    s.Type,
			ArtistName:              s.ArtistName,
			CuratorName:             s.CuratorName,
			Input:                   s.Input,
			ArtworkURL:              s.ArtworkURL,
			MotionArtworkURL:        s.MotionArtworkURL,
			ArtworkBgColor:          s.BgColor,
			ArtworkTextColor1:       s.Text1,
			ArtworkTextColor2:       s.Text2,
			ArtworkTextColor3:       s.Text3,
			ArtworkTextColor4:       s.Text4,
			MotionArtworkBgColor:    s.MotionBgColor,
			MotionArtworkTextColor1: s.MotionText1,
			MotionArtworkTextColor2: s.MotionText2,
			MotionArtworkTextColor3: s.MotionText3,
			MotionArtworkTextColor4: s.MotionText4,
		},
	}
}

func (a *App) snapshotHooks() []hookSnap {
	if a.Store == nil || a.Store.Server.Hooks == nil {
		return nil
	}
	h := a.Store.Server.Hooks
	out := make([]hookSnap, len(h.Entries))
	for i, e := range h.Entries {
		var evMask uint8
		for idx, ev := range hookEvents {
			if slices.Contains(e.Events, ev.id) {
				evMask |= 1 << idx
			}
		}
		var typeMask uint8
		for idx, tp := range hookTypes {
			if slices.Contains(e.JobTypes, tp.id) {
				typeMask |= 1 << idx
			}
		}
		var okCnt, failCnt int
		if st := a.Store.Server.Stats; st != nil {
			for _, o := range st.Hooks {
				if o.Name == e.Name {
					okCnt, failCnt = o.Succeeded, o.Failed
					break
				}
			}
		}
		p, pFound := a.findPreset(e.Preset)
		snap := hookSnap{
			Key:          e.Name + "\x00" + e.Type + "\x00" + e.Preset,
			Name:         e.Name,
			Type:         e.Type,
			Preset:       e.Preset,
			Origin:       e.Origin,
			Enabled:      e.Enabled,
			HooksEnabled: h.Enabled,
			PresetFound:  pFound,
			PresetKind:   p.Kind,
			PresetName:   p.Name,
			EventsMask:   evMask,
			JobTypesMask: typeMask,
			StatsOK:      okCnt,
			StatsFail:    failCnt,
		}
		if t, ok := a.Store.HookTests[e.Name]; ok {
			snap.TestHas = true
			snap.TestRunning = t.Running
			snap.TestSucceeded = t.Succeeded
			snap.TestErr = t.Error
			if !t.At.IsZero() {
				snap.TestAtNano = t.At.UnixNano()
			}
		}
		out[i] = snap
	}
	return out
}

func (a *App) snapshotAccounts() []accountSnap {
	if a.Store == nil {
		return nil
	}
	list := a.Store.Server.Accounts
	out := make([]accountSnap, len(list))
	for i, acc := range list {
		var subKind uint8
		var expNano int64
		if st, ok := a.Store.AccountSubs[acc.ID]; ok && st.Sub != nil {
			if st.Sub.Active != nil {
				if *st.Sub.Active {
					subKind = accountSubActive
				} else if strings.EqualFold(st.Sub.State, "expired") {
					subKind = accountSubExpired
				} else {
					subKind = accountSubInactive
				}
			}
			if st.Sub.ExpiresAt != nil {
				expNano = st.Sub.ExpiresAt.UnixNano()
			}
		}
		out[i] = accountSnap{
			ID:                 acc.ID,
			Name:               acc.Name,
			Region:             acc.Region,
			State:              acc.State,
			Default:            acc.Default,
			IsDefaultRow:       i == 0 && len(list) > 1,
			Position:           acc.Position,
			LibrarySync:        acc.LibrarySync,
			AppleLibrary:       acc.AppleLibrary,
			NeedsLogin:         acc.NeedsLogin,
			DeviceLimitReached: acc.DeviceLimitReached,
			SubKind:            subKind,
			SubExpiresNano:     expNano,
		}
	}
	return out
}

func (a *App) snapshotFailedAdds() []failedAddSnap {
	if a.Store == nil {
		return nil
	}
	adds := a.Store.Queue.Adds
	out := make([]failedAddSnap, len(adds))
	for i, p := range adds {
		out[i] = failedAddSnap{
			ID:         p.ID,
			Kind:       p.Kind,
			CatalogID:  p.CatalogID,
			Storefront: p.Storefront,
			LastError:  p.LastError,
		}
	}
	return out
}

func (a *App) snapshotOmniLinks() []omniLinkSnap {
	if a.Store == nil {
		return nil
	}
	s := a.Store
	links := s.Omni.Links
	out := make([]omniLinkSnap, len(links))
	hasClient := s.Client() != nil
	for i, l := range links {
		lk := l.Lookup
		out[i] = omniLinkSnap{
			URL:           l.URL,
			State:         l.State,
			Err:           l.Err,
			LookupType:    lk.Type,
			LookupID:      lk.ID,
			Title:         lk.Title,
			ArtistName:    lk.ArtistName,
			CuratorName:   lk.CuratorName,
			ArtworkURL:    lk.ArtworkURL,
			BgColor:       lk.ArtworkBgColor,
			TextColor1:    lk.ArtworkTextColor1,
			TextColor2:    lk.ArtworkTextColor2,
			TextColor3:    lk.ArtworkTextColor3,
			TextColor4:    lk.ArtworkTextColor4,
			TrackCount:    lk.TrackCount,
			Storefront:    lk.Storefront,
			ContentRating: lk.ContentRating,
			Refused:       refused(s, l),
			HasClient:     hasClient,
			Running:       s.Running(l) != nil,
			Held:          s.Held(l),
			Openable:      a.linkOpenAction(l) != nil,
		}
	}
	return out
}

func (a *App) snapshotPanelMini() []panelMiniSnap {
	if a.Store == nil {
		return nil
	}
	s := a.Store
	now := s.Now()
	out := make([]panelMiniSnap, 0, panelMiniRows)
	for _, j := range s.Jobs {
		if len(out) == panelMiniRows {
			break
		}
		if j == now || (j.Status != domain.JobRunning && j.Status != domain.JobQueued) {
			continue
		}
		out = append(out, panelMiniSnap{
			ID:          j.ID,
			Title:       j.Title,
			Type:        j.Type,
			ArtistName:  j.ArtistName,
			CuratorName: j.CuratorName,
			Input:       j.Input,
			ArtworkURL:  j.ArtworkURL,
			BgColor:     j.ArtworkBgColor,
			Text1:       j.ArtworkTextColor1,
			Text2:       j.ArtworkTextColor2,
			Text3:       j.ArtworkTextColor3,
			Text4:       j.ArtworkTextColor4,
			Status:      j.Status,
			Done:        j.Done(),
			TotalItems:  j.TotalItems,
			Percent:     j.Percent(),
		})
	}
	return out
}

func (a *App) snapshotUpNext() (running, queued []upNextJobSnap) {
	if a.Store == nil {
		return nil, nil
	}
	runJobs, order, _ := a.upNextJobs()
	d := &a.qd
	running = make([]upNextJobSnap, len(runJobs))
	for i, j := range runJobs {
		running[i] = upNextJobSnap{
			ID:           j.ID,
			Running:      true,
			Index:        i,
			RunningCount: len(runJobs),
			QueuedCount:  len(order),
		}
	}
	queued = make([]upNextJobSnap, len(order))
	for i, id := range order {
		var landGen uint64
		var landNano int64
		if d.landed == id {
			landGen = d.landGen
			if !d.landAt.IsZero() {
				landNano = d.landAt.UnixNano()
			}
		}
		queued[i] = upNextJobSnap{
			ID:           id,
			Running:      false,
			Index:        i,
			RunningCount: len(runJobs),
			QueuedCount:  len(order),
			Dragged:      d.item == id,
			LandGen:      landGen,
			LandAtNano:   landNano,
		}
	}
	return running, queued
}

func makeWallJobSnaps(jobs []*store.Job) []wallJobSnap {
	out := make([]wallJobSnap, len(jobs))
	for i, j := range jobs {
		out[i] = wallJobSnap{
			ID:               j.ID,
			Title:            j.Title,
			Type:             j.Type,
			ArtistName:       j.ArtistName,
			CuratorName:      j.CuratorName,
			Input:            j.Input,
			ArtworkURL:       j.ArtworkURL,
			MotionArtworkURL: j.MotionArtworkURL,
			BgColor:          j.ArtworkBgColor,
			Text1:            j.ArtworkTextColor1,
			Text2:            j.ArtworkTextColor2,
			Text3:            j.ArtworkTextColor3,
			Text4:            j.ArtworkTextColor4,
			MotionBgColor:    j.MotionArtworkBgColor,
			MotionText1:      j.MotionArtworkTextColor1,
			MotionText2:      j.MotionArtworkTextColor2,
			MotionText3:      j.MotionArtworkTextColor3,
			MotionText4:      j.MotionArtworkTextColor4,
		}
	}
	return out
}

func (a *App) hooksListStore() *ui.Store[[]hookSnap] {
	a.ensureSignals()
	if a.sig.hooksStore == nil {
		a.sig.hooksStore = ui.NewStore(a.snapshotHooks())
	}
	return a.sig.hooksStore
}

func (a *App) accountsListStore() *ui.Store[[]accountSnap] {
	a.ensureSignals()
	if a.sig.accountsStore == nil {
		a.sig.accountsStore = ui.NewStore(a.snapshotAccounts())
	}
	return a.sig.accountsStore
}

func (a *App) failedAddsListStore() *ui.Store[[]failedAddSnap] {
	a.ensureSignals()
	if a.sig.failedAddsStore == nil {
		a.sig.failedAddsStore = ui.NewStore(a.snapshotFailedAdds())
	}
	return a.sig.failedAddsStore
}

func (a *App) omniLinksListStore() *ui.Store[[]omniLinkSnap] {
	a.ensureSignals()
	if a.sig.omniLinksStore == nil {
		a.sig.omniLinksStore = ui.NewStore(a.snapshotOmniLinks())
	}
	return a.sig.omniLinksStore
}

func (a *App) panelMiniListStore() *ui.Store[[]panelMiniSnap] {
	a.ensureSignals()
	if a.sig.panelMiniStore == nil {
		a.sig.panelMiniStore = ui.NewStore(a.snapshotPanelMini())
	}
	return a.sig.panelMiniStore
}

func (a *App) upNextStores() (*ui.Store[[]upNextJobSnap], *ui.Store[[]upNextJobSnap]) {
	a.ensureSignals()
	if a.sig.upNextRunningStore == nil || a.sig.upNextQueuedStore == nil {
		run, queued := a.snapshotUpNext()
		a.sig.upNextRunningStore = ui.NewStore(run)
		a.sig.upNextQueuedStore = ui.NewStore(queued)
	}
	return a.sig.upNextRunningStore, a.sig.upNextQueuedStore
}

func (a *App) reconcileUpNext() {
	if a.sig.upNextRunningStore == nil && a.sig.upNextQueuedStore == nil {
		return
	}
	run, queued := a.snapshotUpNext()
	if a.sig.upNextRunningStore != nil {
		a.sig.upNextRunningStore.Update(func(dst *[]upNextJobSnap) {
			ui.Reconcile(dst, run, func(s upNextJobSnap) string { return s.ID })
		})
	}
	if a.sig.upNextQueuedStore != nil {
		a.sig.upNextQueuedStore.Update(func(dst *[]upNextJobSnap) {
			ui.Reconcile(dst, queued, func(s upNextJobSnap) string { return s.ID })
		})
	}
}

func (a *App) reconcileBoundedLists(mask store.DirtyDomain, forceAll bool) {
	if a.sig.hooksStore != nil && (forceAll || mask&(store.DirtyHooks|store.DirtyServer) != 0) {
		fresh := a.snapshotHooks()
		a.sig.hooksStore.Update(func(dst *[]hookSnap) {
			ui.Reconcile(dst, fresh, func(s hookSnap) string { return s.Key })
		})
	}
	if a.sig.accountsStore != nil && (forceAll || mask&store.DirtyServer != 0) {
		fresh := a.snapshotAccounts()
		a.sig.accountsStore.Update(func(dst *[]accountSnap) {
			ui.Reconcile(dst, fresh, func(s accountSnap) string { return s.ID })
		})
	}
	if a.sig.failedAddsStore != nil && (forceAll || mask&store.DirtyQueue != 0) {
		fresh := a.snapshotFailedAdds()
		a.sig.failedAddsStore.Update(func(dst *[]failedAddSnap) {
			ui.Reconcile(dst, fresh, func(s failedAddSnap) int64 { return s.ID })
		})
	}
	if a.sig.omniLinksStore != nil && (forceAll || mask&(store.DirtyOmni|store.DirtyJobStatus|store.DirtyRecords) != 0) {
		fresh := a.snapshotOmniLinks()
		a.sig.omniLinksStore.Update(func(dst *[]omniLinkSnap) {
			ui.Reconcile(dst, fresh, func(s omniLinkSnap) string { return s.URL })
		})
	}
	if a.sig.panelMiniStore != nil && a.sig.panelOpen && (forceAll || mask&(store.DirtyJobStatus|store.DirtyJobs) != 0) {
		fresh := a.snapshotPanelMini()
		a.sig.panelMiniStore.Update(func(dst *[]panelMiniSnap) {
			ui.Reconcile(dst, fresh, func(s panelMiniSnap) string { return s.ID })
		})
	}
	if (a.sig.upNextRunningStore != nil || a.sig.upNextQueuedStore != nil) && (forceAll || mask&store.DirtyJobStatus != 0) {
		a.reconcileUpNext()
	}
}
