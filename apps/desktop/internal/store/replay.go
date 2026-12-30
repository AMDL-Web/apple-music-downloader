package store

import (
	"maps"
	"slices"
	"strings"

	"amdl/internal/client"
)

// ReplayIndexState holds the load state for GET /api/v1/replay/index.
type ReplayIndexState struct {
	Loading bool
	Loaded  bool
	Err     string
	ErrCode string
	Data    *client.ReplayIndex
	seq     uint64
}

// ReplayPeriodState holds the load state for one Replay period summary.
type ReplayPeriodState struct {
	PeriodID string
	Loading  bool
	Loaded   bool
	Err      string
	ErrCode  string
	Data     *client.ReplayPeriod
	seq      uint64
}

// ReplayMonthsState holds the load state for one year's monthly index.
type ReplayMonthsState struct {
	Year    int
	Loading bool
	Loaded  bool
	Err     string
	ErrCode string
	Data    *client.ReplayMonthIndex
	seq     uint64
}

// ReplayAbridgedState holds the load state for one year's abridged monthly data.
type ReplayAbridgedState struct {
	Year    int
	Loading bool
	Loaded  bool
	Err     string
	ErrCode string
	Data    *client.ReplayMonthsAbridged
	seq     uint64
}

// ReplayViewState holds the load and pagination state for one Replay view.
type ReplayViewState struct {
	PeriodID    string
	View        string
	Loading     bool
	LoadingMore bool
	Loaded      bool
	Err         string
	ErrCode     string
	Data        *client.ReplayViewPage
	seq         uint64
}

// ReplayMilestonesState holds the load state for one year's milestones.
type ReplayMilestonesState struct {
	Year    int
	Loading bool
	Loaded  bool
	Err     string
	ErrCode string
	Data    *client.ReplayMilestones
	seq     uint64
}

// ReplayShareState holds the load state for the latest generated share card.
type ReplayShareState struct {
	PeriodID   string
	AssetKind  string
	ColorTheme string
	Loading    bool
	Loaded     bool
	Err        string
	ErrCode    string
	Data       *client.ReplayShareAsset
	seq        uint64
}

// ReplayState holds the desktop store's reactive Apple Music Replay state for
// the active Replay account. Read it on the UI thread via Store.ReplayState().
type ReplayState struct {
	Account    string
	Index      ReplayIndexState
	Periods    map[string]ReplayPeriodState
	Months     map[int]ReplayMonthsState
	Abridged   map[int]ReplayAbridgedState
	Views      map[string]ReplayViewState
	Milestones map[int]ReplayMilestonesState
	Share      ReplayShareState
	Rev        uint64

	accountGen uint64
}

func (r *ReplayState) reset() {
	gen := r.accountGen + 1
	rev := r.Rev + 1
	*r = ReplayState{
		Periods:    map[string]ReplayPeriodState{},
		Months:     map[int]ReplayMonthsState{},
		Abridged:   map[int]ReplayAbridgedState{},
		Views:      map[string]ReplayViewState{},
		Milestones: map[int]ReplayMilestonesState{},
		Rev:        rev,
		accountGen: gen,
	}
}

func (r *ReplayState) ensureMaps() {
	if r.Periods == nil {
		r.Periods = map[string]ReplayPeriodState{}
	}
	if r.Months == nil {
		r.Months = map[int]ReplayMonthsState{}
	}
	if r.Abridged == nil {
		r.Abridged = map[int]ReplayAbridgedState{}
	}
	if r.Views == nil {
		r.Views = map[string]ReplayViewState{}
	}
	if r.Milestones == nil {
		r.Milestones = map[int]ReplayMilestonesState{}
	}
}

func replayViewKey(periodID, view string) string {
	return periodID + "/" + view
}

// Period returns the cached period state for periodID, or zero if not loaded.
func (r ReplayState) Period(periodID string) ReplayPeriodState {
	return r.Periods[periodID]
}

// MonthIndex returns the cached monthly index state for year, or zero.
func (r ReplayState) MonthIndex(year int) ReplayMonthsState {
	return r.Months[year]
}

// AbridgedYear returns the cached abridged months state for year, or zero.
func (r ReplayState) AbridgedYear(year int) ReplayAbridgedState {
	return r.Abridged[year]
}

// View returns the cached paginated view state for (periodID, view), or zero.
func (r ReplayState) View(periodID, view string) ReplayViewState {
	return r.Views[replayViewKey(periodID, view)]
}

// MilestonesYear returns the cached milestones state for year, or zero.
func (r ReplayState) MilestonesYear(year int) ReplayMilestonesState {
	return r.Milestones[year]
}

// SetReplayOnChange registers an optional UI-thread callback invoked whenever
// Store.Replay changes (in addition to DirtyReplay marking via Store.TakeDirty).
func (s *Store) SetReplayOnChange(fn func(rev uint64)) {
	s.onReplay = fn
}

func (s *Store) bumpReplay() {
	s.Replay.Rev++
	s.markDirty(DirtyReplay)
	if s.onReplay != nil {
		s.onReplay(s.Replay.Rev)
	}
}

// ReplayAvailable reports whether at least one listed account is eligible to
// serve Apple Music Replay (enabled, personal library on, active, unlocked,
// and not needing login).
func (s *Store) ReplayAvailable() bool {
	if s == nil {
		return false
	}
	for _, a := range s.Server.Accounts {
		if isReplayEligibleAccount(a) {
			return true
		}
	}
	return false
}

// ReplayAccounts returns all accounts currently eligible for Apple Music Replay
// in position order (default first).
func (s *Store) ReplayAccounts() []client.Account {
	if s == nil {
		return nil
	}
	var out []client.Account
	for _, a := range s.Server.Accounts {
		if isReplayEligibleAccount(a) {
			out = append(out, a)
		}
	}
	return out
}

func isReplayEligibleAccount(a client.Account) bool {
	return a.Enabled && a.AppleLibrary && !a.NeedsLogin && !a.Locked && a.State == client.AccountActive
}

// ReplayState returns a snapshot of the current Replay state with cloned map
// headers so readers never alias internal maps.
func (s *Store) ReplayState() ReplayState {
	if s == nil {
		return ReplayState{}
	}
	snap := s.Replay
	snap.Periods = maps.Clone(s.Replay.Periods)
	snap.Months = maps.Clone(s.Replay.Months)
	snap.Abridged = maps.Clone(s.Replay.Abridged)
	snap.Views = maps.Clone(s.Replay.Views)
	snap.Milestones = maps.Clone(s.Replay.Milestones)
	return snap
}

// SetReplayAccount switches the active Replay account ("" selects the default
// account). Changing accounts clears cached entries for the previous account
// and bumps Replay.Rev / DirtyReplay.
func (s *Store) SetReplayAccount(account string) {
	account = strings.TrimSpace(account)
	if s.Replay.Account == account {
		return
	}
	s.Replay.reset()
	s.Replay.Account = account
	s.markDirty(DirtyReplay)
	if s.onReplay != nil {
		s.onReplay(s.Replay.Rev)
	}
}

func (s *Store) prepareReplayAccount(account string) (string, uint64) {
	account = strings.TrimSpace(account)
	if account != "" && s.Replay.Account != account {
		s.Replay.reset()
		s.Replay.Account = account
	} else if account == "" {
		account = s.Replay.Account
	}
	s.Replay.ensureMaps()
	return account, s.Replay.accountGen
}

func (s *Store) onReplayAccountChanged() {
	r := &s.Replay
	hasState := r.Account != "" || r.Index.Loaded || r.Index.Loading ||
		len(r.Periods) > 0 || len(r.Months) > 0 || len(r.Abridged) > 0 ||
		len(r.Views) > 0 || len(r.Milestones) > 0 || r.Share.Loaded || r.Share.Loading
	if !hasState {
		return
	}
	if !s.ReplayAvailable() {
		r.reset()
		s.markDirty(DirtyReplay)
		if s.onReplay != nil {
			s.onReplay(r.Rev)
		}
		return
	}
	if r.Account != "" {
		stillValid := false
		for _, a := range s.Server.Accounts {
			if a.ID == r.Account && isReplayEligibleAccount(a) {
				stillValid = true
				break
			}
		}
		if !stillValid {
			r.reset()
			s.markDirty(DirtyReplay)
			if s.onReplay != nil {
				s.onReplay(r.Rev)
			}
		}
	}
}

// LoadReplayIndex fetches GET /api/v1/replay/index off the UI thread.
func (s *Store) LoadReplayIndex(account string, refresh bool) {
	c, ctx := s.client, s.ctx
	if c == nil || ctx == nil {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	if !refresh && s.Replay.Index.Loading {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	s.Replay.Index.Loading = true
	s.Replay.Index.Err = ""
	s.Replay.Index.ErrCode = ""
	s.Replay.Index.seq = seq
	s.bumpReplay()

	go func() {
		idx, err := c.ReplayIndex(ctx, acct, refresh)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen || s.Replay.Index.seq != seq {
				return
			}
			s.Replay.Index.Loading = false
			if err != nil {
				s.Replay.Index.Err = Reason(err)
				s.Replay.Index.ErrCode = client.ErrorCode(err)
				s.bumpReplay()
				return
			}
			cp := idx
			s.Replay.Index.Loaded = true
			s.Replay.Index.Err = ""
			s.Replay.Index.ErrCode = ""
			s.Replay.Index.Data = &cp
			s.bumpReplay()
		})
	}()
}

// LoadReplayPeriod fetches GET /api/v1/replay/periods/{period_id} off the UI thread.
func (s *Store) LoadReplayPeriod(account, periodID string, refresh bool) {
	c, ctx := s.client, s.ctx
	periodID = strings.TrimSpace(periodID)
	if c == nil || ctx == nil || periodID == "" {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	cur := s.Replay.Periods[periodID]
	if !refresh && cur.Loading {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	cur.PeriodID = periodID
	cur.Loading = true
	cur.Err = ""
	cur.ErrCode = ""
	cur.seq = seq
	s.Replay.Periods[periodID] = cur
	s.bumpReplay()

	go func() {
		period, err := c.ReplayPeriod(ctx, periodID, acct, refresh)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen {
				return
			}
			st, ok := s.Replay.Periods[periodID]
			if !ok || st.seq != seq {
				return
			}
			st.Loading = false
			if err != nil {
				st.Err = Reason(err)
				st.ErrCode = client.ErrorCode(err)
				s.Replay.Periods[periodID] = st
				s.bumpReplay()
				return
			}
			cp := period
			st.Loaded = true
			st.Err = ""
			st.ErrCode = ""
			st.Data = &cp
			s.Replay.Periods[periodID] = st
			s.bumpReplay()
		})
	}()
}

// LoadReplayMonths fetches GET /api/v1/replay/years/{year}/months off the UI thread.
func (s *Store) LoadReplayMonths(account string, year int, refresh bool) {
	c, ctx := s.client, s.ctx
	if c == nil || ctx == nil || year <= 0 {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	cur := s.Replay.Months[year]
	if !refresh && cur.Loading {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	cur.Year = year
	cur.Loading = true
	cur.Err = ""
	cur.ErrCode = ""
	cur.seq = seq
	s.Replay.Months[year] = cur
	s.bumpReplay()

	go func() {
		months, err := c.ReplayMonths(ctx, year, acct, refresh)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen {
				return
			}
			st, ok := s.Replay.Months[year]
			if !ok || st.seq != seq {
				return
			}
			st.Loading = false
			if err != nil {
				st.Err = Reason(err)
				st.ErrCode = client.ErrorCode(err)
				s.Replay.Months[year] = st
				s.bumpReplay()
				return
			}
			cp := months
			st.Loaded = true
			st.Err = ""
			st.ErrCode = ""
			st.Data = &cp
			s.Replay.Months[year] = st
			s.bumpReplay()
		})
	}()
}

// LoadReplayAbridged fetches GET /api/v1/replay/years/{year}/abridged off the UI thread.
func (s *Store) LoadReplayAbridged(account string, year int, refresh bool) {
	c, ctx := s.client, s.ctx
	if c == nil || ctx == nil || year <= 0 {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	cur := s.Replay.Abridged[year]
	if !refresh && cur.Loading {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	cur.Year = year
	cur.Loading = true
	cur.Err = ""
	cur.ErrCode = ""
	cur.seq = seq
	s.Replay.Abridged[year] = cur
	s.bumpReplay()

	go func() {
		ab, err := c.ReplayMonthsAbridged(ctx, year, acct, refresh)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen {
				return
			}
			st, ok := s.Replay.Abridged[year]
			if !ok || st.seq != seq {
				return
			}
			st.Loading = false
			if err != nil {
				st.Err = Reason(err)
				st.ErrCode = client.ErrorCode(err)
				s.Replay.Abridged[year] = st
				s.bumpReplay()
				return
			}
			cp := ab
			st.Loaded = true
			st.Err = ""
			st.ErrCode = ""
			st.Data = &cp
			s.Replay.Abridged[year] = st
			s.bumpReplay()
		})
	}()
}

// LoadReplayView fetches GET /api/v1/replay/periods/{period_id}/views/{view}
// off the UI thread. When opts.Next != "" or opts.Offset > 0 and an earlier
// page is already loaded (and !opts.Refresh), the new page is appended cleanly
// to the existing view items.
func (s *Store) LoadReplayView(account, periodID, view string, opts client.ReplayViewQuery) {
	c, ctx := s.client, s.ctx
	periodID = strings.TrimSpace(periodID)
	view = strings.TrimSpace(view)
	if c == nil || ctx == nil || periodID == "" || view == "" {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	opts.Account = acct
	key := replayViewKey(periodID, view)
	cur := s.Replay.Views[key]
	isAppend := !opts.Refresh && cur.Data != nil && (strings.TrimSpace(opts.Next) != "" || opts.Offset > 0)
	if !opts.Refresh && (cur.Loading || cur.LoadingMore) {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	cur.PeriodID = periodID
	cur.View = view
	if isAppend {
		cur.LoadingMore = true
	} else {
		cur.Loading = true
	}
	cur.Err = ""
	cur.ErrCode = ""
	cur.seq = seq
	s.Replay.Views[key] = cur
	s.bumpReplay()

	go func() {
		page, err := c.ReplayViewPage(ctx, periodID, view, opts)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen {
				return
			}
			st, ok := s.Replay.Views[key]
			if !ok || st.seq != seq {
				return
			}
			st.Loading = false
			st.LoadingMore = false
			if err != nil {
				st.Err = Reason(err)
				st.ErrCode = client.ErrorCode(err)
				s.Replay.Views[key] = st
				s.bumpReplay()
				return
			}
			if isAppend && st.Data != nil {
				merged := *st.Data
				merged.Items = append(slices.Clone(merged.Items), page.Items...)
				if len(page.Milestones) > 0 {
					merged.Milestones = append(slices.Clone(merged.Milestones), page.Milestones...)
				}
				merged.Next = page.Next
				if page.Count > merged.Count {
					merged.Count = page.Count
				}
				st.Data = &merged
			} else {
				cp := page
				st.Data = &cp
			}
			st.Loaded = true
			st.Err = ""
			st.ErrCode = ""
			s.Replay.Views[key] = st
			s.bumpReplay()
		})
	}()
}

// LoadReplayMilestones fetches GET /api/v1/replay/years/{year}/milestones off
// the UI thread.
func (s *Store) LoadReplayMilestones(account string, year int, refresh bool) {
	c, ctx := s.client, s.ctx
	if c == nil || ctx == nil || year <= 0 {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	cur := s.Replay.Milestones[year]
	if !refresh && cur.Loading {
		return
	}
	s.requestSeq++
	seq := s.requestSeq
	cur.Year = year
	cur.Loading = true
	cur.Err = ""
	cur.ErrCode = ""
	cur.seq = seq
	s.Replay.Milestones[year] = cur
	s.bumpReplay()

	go func() {
		ms, err := c.ReplayMilestones(ctx, year, acct, refresh)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen {
				return
			}
			st, ok := s.Replay.Milestones[year]
			if !ok || st.seq != seq {
				return
			}
			st.Loading = false
			if err != nil {
				st.Err = Reason(err)
				st.ErrCode = client.ErrorCode(err)
				s.Replay.Milestones[year] = st
				s.bumpReplay()
				return
			}
			cp := ms
			st.Loaded = true
			st.Err = ""
			st.ErrCode = ""
			st.Data = &cp
			s.Replay.Milestones[year] = st
			s.bumpReplay()
		})
	}()
}

// FetchReplayShareAsset fetches GET /api/v1/replay/periods/{period_id}/share-asset
// off the UI thread, updates Store.Replay.Share, and invokes the optional onDone
// callback on the UI thread when the request completes for the current generation.
func (s *Store) FetchReplayShareAsset(account, periodID string, opts client.ReplayShareAssetQuery, onDone func(client.ReplayShareAsset, error)) {
	c, ctx := s.client, s.ctx
	periodID = strings.TrimSpace(periodID)
	if c == nil || ctx == nil || periodID == "" {
		return
	}
	acct, gen := s.prepareReplayAccount(account)
	opts.Account = acct
	s.requestSeq++
	seq := s.requestSeq
	s.Replay.Share = ReplayShareState{
		PeriodID:   periodID,
		AssetKind:  strings.TrimSpace(opts.AssetKind),
		ColorTheme: strings.TrimSpace(opts.ColorTheme),
		Loading:    true,
		seq:        seq,
	}
	s.bumpReplay()

	go func() {
		asset, err := c.ReplayShareAsset(ctx, periodID, opts)
		s.postIf(ctx, func() {
			if s.Replay.accountGen != gen || s.Replay.Share.seq != seq {
				return
			}
			s.Replay.Share.Loading = false
			if err != nil {
				s.Replay.Share.Err = Reason(err)
				s.Replay.Share.ErrCode = client.ErrorCode(err)
				s.bumpReplay()
				if onDone != nil {
					onDone(client.ReplayShareAsset{}, err)
				}
				return
			}
			cp := asset
			s.Replay.Share.Loaded = true
			s.Replay.Share.Err = ""
			s.Replay.Share.ErrCode = ""
			s.Replay.Share.Data = &cp
			s.bumpReplay()
			if onDone != nil {
				onDone(asset, nil)
			}
		})
	}()
}
