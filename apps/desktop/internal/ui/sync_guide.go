package ui

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type syncGuideSource int

const (
	syncGuideFromMaster syncGuideSource = iota
	syncGuideFromAccount
)

// syncGuideState holds the open library-sync onboarding confirmation sheet.
type syncGuideState struct {
	source     syncGuideSource
	accountID  string
	selected   map[string]bool
	alsoMaster bool
	startMode  int // 0 = start fresh (reset stale anchors), 1 = continue from last checkpoint
	open       bool
}

func (a *App) syncAnchorSize(accountID string) int {
	sv := &a.Store.Server
	if sv.Sync == nil {
		return 0
	}
	for _, e := range sv.Sync.Accounts {
		if e.AccountID == accountID {
			return e.AnchorSize
		}
	}
	return 0
}

func (a *App) masterLibrarySyncEnabled() (on, known bool) {
	cf := &a.Store.Config
	if cf.Values == nil {
		return false, false
	}
	v, _ := cf.Value("library_sync.enabled").(bool)
	return v, true
}

func (a *App) activeAccounts() []client.Account {
	var out []client.Account
	for _, acc := range a.Store.Server.Accounts {
		if acc.State == client.AccountActive {
			out = append(out, acc)
		}
	}
	return out
}

// shouldGuideAccountLibrarySync reports whether turning on Library sync for
// account id should open the onboarding/confirmation dialog: always when the
// account holds an existing checkpoint (backfill risk), when the master switch
// is currently off, or when no account has Library sync enabled yet.
func (a *App) shouldGuideAccountLibrarySync(id string) bool {
	if a.syncAnchorSize(id) > 0 {
		return true
	}
	if masterOn, known := a.masterLibrarySyncEnabled(); known && !masterOn {
		return true
	}
	for _, acc := range a.Store.Server.Accounts {
		if acc.LibrarySync {
			return false
		}
	}
	return true
}

// openSyncGuide opens the library-sync onboarding confirmation sheet.
func (a *App) openSyncGuide(source syncGuideSource, accountID string) {
	f := &a.set
	f.ensureSignals()
	selected := map[string]bool{}
	active := a.activeAccounts()
	switch source {
	case syncGuideFromAccount:
		if accountID != "" {
			selected[accountID] = true
		}
	default:
		anyOn := false
		for _, acc := range active {
			if acc.LibrarySync {
				selected[acc.ID] = true
				anyOn = true
			}
		}
		if !anyOn && len(active) > 0 {
			selected[active[0].ID] = true
		}
	}
	masterOn, known := a.masterLibrarySyncEnabled()
	g := &syncGuideState{
		source:     source,
		accountID:  accountID,
		selected:   selected,
		alsoMaster: source == syncGuideFromAccount && known && !masterOn,
		startMode:  0, // safe default: start fresh from now
		open:       true,
	}
	f.syncGuide = g
	f.syncGuideOpen.Set(true)
	a.Sync()
}

func (a *App) closeSyncGuide() {
	f := &a.set
	if f.syncGuide != nil {
		f.syncGuide.open = false
		f.syncGuide = nil
	}
	if f.syncGuideOpen != nil {
		f.syncGuideOpen.Set(false)
	}
	a.Sync()
}

// syncGuideDialog guides users when turning on or resuming Library sync so they
// understand that existing library items are not downloaded automatically, can
// coordinate master & account switches together, and choose safely when a
// previous checkpoint exists.
func (a *App) syncGuideDialog(k *Ink) {
	f := &a.set
	f.ensureSignals()
	ui.Watch(func() bool {
		_ = a.sig.revLocal.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revConfig.Get()
		return f.syncGuide != nil && f.syncGuide.open
	}, func(open, _ bool) {
		f.syncGuideOpen.Set(open)
	})
	ui.Watch(f.syncGuideOpen.Get, func(open, prev bool) {
		if prev && !open && f.syncGuide != nil {
			f.syncGuide.open = false
			f.syncGuide = nil
			a.Sync()
		}
	})
	ui.DialogBase(f.syncGuideOpen, func(back, panel ui.Element) {
		back.Style(style.Background(style.RGBA(0, 0, 0, 0.45)))
		panel.Key("sync-guide").Style(
			style.Width(460), style.Padding(padCard), style.Gap(16),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.DynamicOn(func() *syncGuideState {
			_ = a.sig.revLocal.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revConfig.Get()
			return f.syncGuide
		}, func(g *syncGuideState) {
			if g == nil {
				return
			}
			selTick := ui.NewSignal(uint64(0))
			alsoMasterSig := ui.NewSignal(g.alsoMaster)
			startModeSig := ui.NewSignal(g.startMode)
			ui.Watch(alsoMasterSig.Get, func(v, _ bool) { g.alsoMaster = v })
			ui.Watch(startModeSig.Get, func(v, _ int) { g.startMode = v })

			selectedIDs := func() []string {
				_ = selTick.Get()
				return a.syncGuideAffectedIDs(g, false)
			}
			hasStaleAnchor := func() bool {
				_ = a.sig.revLocal.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revConfig.Get()
				_ = selTick.Get()
				masterOn, _ := a.masterLibrarySyncEnabled()
				willEnableMaster := g.source == syncGuideFromMaster || (alsoMasterSig.Get() && !masterOn)
				for _, id := range a.syncGuideAffectedIDs(g, willEnableMaster) {
					if a.syncAnchorSize(id) > 0 {
						return true
					}
				}
				return false
			}

			// Tier 1: Title + concise subtitle grouped tightly (matches libraryBulkDownloadDialog).
			ui.Column().Style(style.Gap(5)).Children(func() {
				ui.Text(func() string {
					if hasStaleAnchor() {
						return locales.SyncGuideResumeTitle()
					}
					return locales.SyncGuideTitle()
				}).Style(style.FontSize(15.5), style.FontWeight(650))
				ui.Text(locales.SyncGuideHowItWorks()).Style(style.FontSize(12.5), style.TextColor(k.Muted), style.LineHeight(1.45))
			})

			// Tier 2: Hairline-delimited account list or master-switch row (no nested cards or pills).
			active := ui.Untrack(a.activeAccounts)
			masterOn, masterKnown := a.masterLibrarySyncEnabled()
			showAccounts := g.source == syncGuideFromMaster && len(active) > 0
			showMasterRow := g.source == syncGuideFromAccount && masterKnown && !masterOn

			if showAccounts {
				ui.Column().Style(style.Gap(8)).Children(func() {
					label(k, locales.SyncGuideAccountsLabel())
					ui.Column().Key("sync-guide-accounts").Style(
						style.BorderWidth(1, 0, 1, 0), style.BorderColor(k.Line),
					).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
						for _, account := range active {
							acc := account
							accSig := ui.NewSignal(g.selected[acc.ID])
							name := accountLabel(acc)
							ui.Row().Key("guide-acc-"+acc.ID).Style(style.Height(42), style.Gap(10), style.Align(style.Center)).Children(func() {
								ui.Text(name).Style(style.FontSize(13), style.FontWeight(500), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
								ui.Show(func() bool {
									_ = a.sig.revLocal.Get()
		_ = a.sig.revServer.Get()
		_ = a.sig.revConfig.Get()
									return a.syncAnchorSize(acc.ID) > 0
								}, func() {
									ui.Text(locales.SyncGuideHasAnchorBadge()).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(k.Warn), style.SingleLine(true), style.NoShrink(true))
								})
								toggle(k, "guide-toggle-"+acc.ID, accSig, name).Style(style.NoShrink(true)).OnChange(func() {
									g.selected[acc.ID] = accSig.Peek()
									selTick.Set(selTick.Peek() + 1)
								})
							})
						}
					})
				})
			}

			if showMasterRow {
				ui.Row().Key("sync-guide-master-row").Style(
					style.BorderWidth(1, 0, 1, 0), style.BorderColor(k.Line),
					style.Padding(12, 0), style.Gap(12), style.Align(style.Center),
				).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(3)).Children(func() {
						ui.Text(locales.SyncGuideAlsoEnableMaster()).Style(style.FontSize(13), style.FontWeight(600))
						ui.Text(locales.SyncGuideAlsoEnableMasterHelp()).Style(style.FontSize(11.5), style.TextColor(k.Muted), style.LineHeight(1.4))
					})
					toggle(k, "sync-guide-master", alsoMasterSig, locales.SyncGuideAlsoEnableMaster()).Style(style.NoShrink(true))
				})
			}

			// Tier 2b: Starting-point choice whenever any affected account has a saved checkpoint.
			ui.Show(hasStaleAnchor, func() {
				attrs := []style.Attr{
					style.Gap(8),
					style.BorderWidth(0, 0, 1, 0), style.BorderColor(k.Line),
					style.Padding(0, 0, 14, 0),
					a.revealMotion(),
				}
				if !showAccounts && !showMasterRow {
					attrs = []style.Attr{
						style.Gap(8),
						style.BorderWidth(1, 0, 1, 0), style.BorderColor(k.Line),
						style.Padding(14, 0, 14, 0),
						a.revealMotion(),
					}
				}
				ui.Column().Key("sync-guide-stale").Style(attrs...).Children(func() {
					label(k, locales.SyncGuideStaleTitle())
					ui.Row().Children(func() {
						segmented(k, "sync-guide-start", startModeSig, []string{
							locales.SyncGuideStartFresh(),
							locales.SyncGuideContinueOld(),
						}, nil)
					})
					ui.Text(func() string {
						if startModeSig.Get() == 0 {
							return locales.SyncGuideStartFreshDesc()
						}
						return locales.SyncGuideContinueOldDesc()
					}).Style(style.FontSize(11.5), style.TextColor(k.Muted), style.LineHeight(1.4))
				})
			})

			// Tier 3: Footer actions.
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(2, 0, 0, 0)).Children(func() {
				button(k, buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
					a.closeSyncGuide()
				})
				button(k, buttonPrimary, locales.SyncGuideConfirm(), nil).Disabled(func() bool {
					return g.source == syncGuideFromMaster && len(active) > 0 && len(selectedIDs()) == 0
				}).OnClick(func() {
					a.applySyncGuide(g)
					a.closeSyncGuide()
				})
			})
		})
	})
}

// syncGuideAffectedIDs returns every active account that will be polling once
// g is confirmed. When triggered from an account row with master-switch
// coordination enabled, other active accounts whose LibrarySync switch is
// already on will also start polling and must be included in stale-checkpoint
// checks and resets.
func (a *App) syncGuideAffectedIDs(g *syncGuideState, willEnableMaster bool) []string {
	var ids []string
	switch g.source {
	case syncGuideFromAccount:
		if g.accountID != "" && g.selected[g.accountID] {
			ids = append(ids, g.accountID)
		}
		if willEnableMaster {
			for _, acc := range a.activeAccounts() {
				if acc.LibrarySync && !slices.Contains(ids, acc.ID) {
					ids = append(ids, acc.ID)
				}
			}
		}
	default:
		for _, acc := range a.activeAccounts() {
			if g.selected[acc.ID] {
				ids = append(ids, acc.ID)
			}
		}
	}
	return ids
}

func (a *App) applySyncGuide(g *syncGuideState) {
	if g == nil {
		return
	}
	var enableAccounts, disableAccounts, resetAccounts []string
	resetStale := g.startMode == 0
	masterOn, _ := a.masterLibrarySyncEnabled()
	enableMaster := g.source == syncGuideFromMaster || (g.alsoMaster && !masterOn)

	switch g.source {
	case syncGuideFromAccount:
		if g.accountID != "" {
			enableAccounts = append(enableAccounts, g.accountID)
		}
	default:
		for _, acc := range a.activeAccounts() {
			want := g.selected[acc.ID]
			if want {
				if !acc.LibrarySync {
					enableAccounts = append(enableAccounts, acc.ID)
				}
			} else if acc.LibrarySync {
				disableAccounts = append(disableAccounts, acc.ID)
			}
		}
	}
	if resetStale {
		for _, id := range a.syncGuideAffectedIDs(g, enableMaster) {
			if a.syncAnchorSize(id) > 0 {
				resetAccounts = append(resetAccounts, id)
			}
		}
	}

	a.Store.EnableLibrarySync(enableMaster, enableAccounts, disableAccounts, resetAccounts)
}
