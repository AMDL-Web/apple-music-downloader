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
func (a *App) syncGuideDialog(k *Tokens) {
	f := &a.set
	f.ensureSignals()
	ui.Watch(func() bool {
		_ = a.sig.rev.Get()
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
			style.Width(500), style.Padding(padCard), style.Gap(14),
			style.Radius(radiusCard), style.Background(k.Raise),
			style.BorderWidth(1), style.BorderColor(k.Line2),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 48, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}),
		)
		ui.DynamicOn(func() *syncGuideState {
			_ = a.sig.rev.Get()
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
				_ = a.sig.rev.Get()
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

			// Header.
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Icon(icSync).Style(style.FontSize(16), style.TextColor(k.Accent), style.NoShrink(true))
				ui.Text(func() string {
					if hasStaleAnchor() {
						return locales.SyncGuideResumeTitle()
					}
					return locales.SyncGuideTitle()
				}).Style(style.FontSize(15), style.FontWeight(650))
			})

			// How it works callout.
			ui.Column().Style(
				style.Padding(10, 12), style.Gap(5), style.Radius(radiusControl),
				style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line),
			).Children(func() {
				ui.Text(locales.SyncGuideHowItWorks()).Style(style.FontSize(12.5), style.TextColor(k.Fg), style.LineHeight(1.45))
				ui.Text(locales.SyncGuideExistingHint()).Style(style.FontSize(11.5), style.TextColor(k.Muted), style.LineHeight(1.4))
			})

			// Accounts section (master-switch entry lists all active accounts;
			// single-account entry shows the target account context).
			active := ui.Untrack(a.activeAccounts)
			if g.source == syncGuideFromMaster && len(active) > 0 {
				ui.Column().Style(style.Gap(6)).Children(func() {
					label(k, locales.SyncGuideAccountsLabel())
					ui.Column().Key("sync-guide-accounts").Style(
						style.Padding(2, 12), style.Radius(radiusControl),
						style.Background(k.Raise2), style.BorderWidth(1), style.BorderColor(k.Line),
					).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
						for _, account := range active {
							acc := account
							accSig := ui.NewSignal(g.selected[acc.ID])
							name := accountLabel(acc)
							ui.Row().Key("guide-acc-"+acc.ID).Style(style.Height(40), style.Gap(10), style.Align(style.Center)).Children(func() {
								toggle(k, "guide-toggle-"+acc.ID, accSig, name).OnChange(func() {
									g.selected[acc.ID] = accSig.Peek()
									selTick.Set(selTick.Peek() + 1)
								})
								ui.Text(name).Style(style.FontSize(12.5), style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Grow(1), style.Shrink(1), style.MinWidth(0))
								ui.Show(func() bool {
									_ = a.sig.rev.Get()
									return a.syncAnchorSize(acc.ID) > 0
								}, func() {
									chip(k, locales.SyncGuideHasAnchorBadge(), k.Warn).Style(style.NoShrink(true))
								})
							})
						}
					})
				})
			}

			// Master switch coordination when triggered from an Account row while master is off.
			if masterOn, known := a.masterLibrarySyncEnabled(); g.source == syncGuideFromAccount && known && !masterOn {
				settingRow(k, "sync-guide-master", alsoMasterSig, locales.SyncGuideAlsoEnableMaster(), locales.SyncGuideAlsoEnableMasterHelp())
			}

			// Stale anchor warning + starting-point choice whenever any selected account has an existing checkpoint.
			ui.Show(hasStaleAnchor, func() {
				ui.Column().Key("sync-guide-stale").Style(
					style.Padding(10, 12), style.Gap(8), style.Radius(radiusControl),
					style.Background(k.Warn.Alpha(0.10)), style.BorderWidth(1), style.BorderColor(k.Warn.Alpha(0.32)),
					a.revealMotion(),
				).Children(func() {
					ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
						ui.Icon(icWarn).Style(style.FontSize(13), style.TextColor(k.Warn), style.NoShrink(true))
						ui.Text(locales.SyncGuideStaleTitle()).Style(style.FontSize(12.5), style.FontWeight(650), style.TextColor(k.Fg))
					})
					ui.Text(locales.SyncGuideStaleBody()).Style(style.FontSize(12), style.TextColor(k.Muted), style.LineHeight(1.45))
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

			// Footer actions.
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				button(k, buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
					a.closeSyncGuide()
				})
				button(k, buttonPrimary, locales.SyncGuideConfirm(), icSync).Disabled(func() bool {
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
