package setupupgrade

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/internal/updater"
	"amdl/apps/desktop/locales"
	"amdl/internal/buildinfo"
	"amdl/internal/format"
)

// DownloadStatus describes the same live transfer in Settings and the notes dialog.
func DownloadStatus(label string, u *updater.Updater) string {
	if u.Total > 0 {
		return locales.UpdatesDownloadingProgress(label, format.Bytes(u.Downloaded), format.Bytes(u.Total))
	}
	return locales.UpdatesDownloading(label)
}

// OpenUpdateNotes opens the in-app structured release notes modal for the
// currently available (or staged) desktop update.
func (a View) OpenUpdateNotes() {
	if a.Updater() == nil || a.Updater().Available == nil {
		return
	}
	a.SetNotesVisible(true)
	a.Sync()
}

// CloseUpdateNotes dismisses the in-app release notes modal.
func (a View) CloseUpdateNotes() {
	if !a.NotesVisible() {
		return
	}
	a.SetNotesVisible(false)
	a.Sync()
}

func (a View) UpdateNotesDialog() {
	a.EnsureSignals()
	ui.Watch(a.UpdateNotesOpen().Get, func(open, _ bool) {
		if !open {
			a.SetNotesVisible(false)
		}
	})
	ui.Watch(func() bool {
		if !a.UpdateNotesOpen().Get() {
			return false
		}
		_ = a.RevUpdater().Get()
		_ = a.RuntimeSettings()
		return a.Updater() == nil || a.Updater().Available == nil
	}, func(invalid, _ bool) {
		if invalid {
			a.SetNotesVisible(false)
			a.UpdateNotesOpen().Set(false)
		}
	})
	a.DialogBase(a.UpdateNotesOpen(), func(_, panel ui.Element) {
		panel.Key("update-notes-dialog").Label(func() string {
			_ = a.RevUpdater().Get()
			if a.Updater() != nil && a.Updater().Available != nil && a.Updater().Available.Version != "" {
				return "AMDL " + updater.DisplayLabel(a.Updater().Available.Version)
			}
			return locales.SettingsNavUpdates()
		}).Style(
			a.DialogWidth(640),
			style.MaxHeight(style.Percent(86)),
			style.Padding(0),
			style.Gap(0),
			style.Overflow(style.Clip),
		)

		// Per-open locale selector index, initialized from the active UI locale
		// and updated via ui.Watch when the release version or UI locale changes.
		initLang := 0
		if a.Updater() != nil && a.Updater().Available != nil {
			initLang = preferredNotesLocaleIndex(a.Updater().Available.ParsedNotes().AvailableLocales(), locales.Current())
		}
		langIdx := ui.NewSignal(initLang)
		type langSyncKey struct {
			ver string
			loc string
		}
		ui.Watch(func() langSyncKey {
			_ = a.RevUpdater().Get()
			_ = a.RuntimeSettings()
			ver := ""
			if a.Updater() != nil && a.Updater().Available != nil {
				ver = a.Updater().Available.Version
			}
			return langSyncKey{ver: ver, loc: locales.Current()}
		}, func(next, _ langSyncKey) {
			if a.Updater() == nil || a.Updater().Available == nil {
				langIdx.Set(0)
				return
			}
			avail := a.Updater().Available.ParsedNotes().AvailableLocales()
			langIdx.Set(preferredNotesLocaleIndex(avail, next.loc))
		})

		type notesDialogKey struct {
			version     string
			state       updater.Phase
			canInstall  bool
			hasInstall  bool
			downloadURL string
			releaseURL  string
			commitURL   string
			skipped     bool
			autoBlocked bool
			level       updater.ReleaseLevel
			manualOnly  bool
			uiLocale    string
			phone       bool
		}

		ui.DynamicOn(func() notesDialogKey {
			_ = a.RevUpdater().Get()
			_ = a.RuntimeSettings()
			u := a.Updater()
			if u == nil || u.Available == nil {
				return notesDialogKey{uiLocale: locales.Current(), phone: a.IsPhone()}
			}
			rel := u.Available
			parsed := rel.ParsedNotes()
			skipped := rel.Version != "" && strings.TrimPrefix(strings.TrimSpace(a.Settings().SkippedVersion), "v") == rel.Version
			return notesDialogKey{
				version:     rel.Version,
				state:       u.State,
				canInstall:  u.CanInstall,
				hasInstall:  rel.Prepare != nil,
				downloadURL: rel.DownloadURL,
				releaseURL:  rel.ReleaseURL,
				commitURL:   rel.CommitURL,
				skipped:     skipped,
				autoBlocked: u.AutoInstallBlocked || (a.Settings().AutoDownloadUpdates && u.CanInstall && parsed.RequiresManualInstall()),
				level:       parsed.Level,
				manualOnly:  parsed.RequiresManualInstall(),
				uiLocale:    locales.Current(),
				phone:       a.IsPhone(),
			}
		}, func(k notesDialogKey) {
			u := a.Updater()
			if u == nil || u.Available == nil {
				return
			}
			rel := u.Available
			parsed := rel.ParsedNotes()
			availLocs := parsed.AvailableLocales()

			curVer := u.Current
			if curVer == "" {
				curVer = buildinfo.Get().Version
			}

			languagePicker := func() {
				labels := make([]string, len(availLocs))
				for i, code := range availLocs {
					labels[i] = NotesLocaleLabel(code)
				}
				uikit.Segmented("update-notes-lang", langIdx, labels, nil)
			}
			padX := float32(20)
			headerAlign := style.Center
			if k.phone {
				padX = 16
				headerAlign = style.Start
			}
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(16, padX, 14, padX),
				style.Gap(12),
				style.Align(headerAlign),
				style.NoShrink(true),
				style.BorderWidth(0, 0, 1, 0),
				style.BorderColor(uitheme.AdaptiveInk.Line),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text("AMDL "+updater.DisplayLabel(rel.Version)).Role(ui.RoleHeading).Level(2).Style(
							style.FontSize(18), style.FontWeight(700), style.SingleLine(true),
						)
						switch {
						case parsed.Level == updater.LevelImportant:
							ui.Text(locales.UpdatesLevelImportant()).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(uitheme.AdaptiveInk.Warn))
						case parsed.HasBreaking() && k.state != updater.PhaseAvailable:
							ui.Text(locales.UpdatesLevelBreaking()).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(uitheme.AdaptiveInk.Bad))
						}
					})
					metaParts := []string{locales.UpdatesNotesCurrentVersion(updater.DisplayLabel(curVer))}
					if !rel.Date.IsZero() {
						metaParts = append(metaParts, rel.Date.Local().Format("2006-01-02"))
					}
					if len(parsed.Versions) > 1 {
						metaParts = append(metaParts, locales.UpdatesNotesMultiVersion(fmt.Sprint(len(parsed.Versions))))
					}
					ui.Text(strings.Join(metaParts, " · ")).Style(
						style.FontSize(12), style.TextColor(uitheme.AdaptiveInk.Muted),
						style.SingleLine(true), style.Ellipsis("…"),
					)
					if k.phone && len(availLocs) > 1 {
						ui.Row().Style(style.Padding(6, 0, 0, 0)).Children(languagePicker)
					}
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					if !k.phone && len(availLocs) > 1 {
						languagePicker()
					}
					ui.ButtonBase().Key("update-notes-close").Label(locales.ActionClose()).Style(
						style.Width(28), style.Height(28), style.Radius(uitheme.RadiusControl),
						style.Align(style.Center), style.Justify(style.Center),
						style.Cursor(style.CursorPointer),
						style.Hover(style.Background(uitheme.AdaptiveInk.Track)),
						style.Pressed(style.Background(uitheme.AdaptiveInk.TrackPressed)),
					).OnClick(a.CloseUpdateNotes).Children(func() {
						ui.Icon(uitheme.IcCross).Style(style.FontSize(14), style.TextColor(uitheme.AdaptiveInk.Muted))
					})
				})
			})

			// Leave some of the gap below the pinned notice outside the scroll view.
			bodyTop := float32(16)
			if k.manualOnly && k.state == updater.PhaseAvailable {
				bodyTop = 8
				ink, icon := uitheme.AdaptiveInk.Warn, uitheme.IcInfo
				notice := locales.UpdatesManualInstallBannerAutoPaused()
				if parsed.HasBreaking() {
					ink, icon = uitheme.AdaptiveInk.Bad, uitheme.IcWarn
					notice = locales.UpdatesBreakingBanner()
					if k.autoBlocked {
						notice = locales.UpdatesBreakingBannerAutoPaused()
					}
				}
				ui.Row().Key("update-notes-breaking-banner").Style(
					style.Width(style.Fill), style.Padding(16, padX, 8, padX),
					style.Align(style.Center), style.Gap(6), style.NoShrink(true),
				).Children(func() {
					ui.Icon(icon).Style(style.FontSize(15), style.TextColor(ink), style.NoShrink(true))
					ui.Text(notice).Style(
						style.FontSize(12.5), style.FontWeight(550), style.LineHeight(1.45),
						style.TextColor(ink), style.Grow(1), style.Shrink(1), style.MinWidth(0),
					)
				})
			}

			// Scrollable structured release notes body
			mdOpts := a.releaseNotesMarkdownOptions()
			sc := uikit.FadeScroll(ui.ScrollView()).Key("update-notes-scroll").Style(
				style.Width(style.Fill),
				style.Shrink(1),
				style.MinHeight(0),
			)
			a.BindScrollbar(sc)
			sc.Children(func() {
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(bodyTop, padX, 20, padX),
					style.Gap(20),
				).Children(func() {
					ui.DynamicOn(func() int {
						if len(availLocs) == 0 {
							return -1
						}
						idx := langIdx.Get()
						if idx < 0 || idx >= len(availLocs) {
							return 0
						}
						return idx
					}, func(idx int) {
						if parsed.Empty() || idx < 0 || idx >= len(availLocs) {
							emptyMsg := locales.UpdatesNotesEmpty()
							if updater.IsMainVersion(rel.Version) {
								emptyMsg = locales.UpdatesNotesEmptyMain()
							}
							ui.Text(emptyMsg).Key("update-notes-empty").Style(
								style.Width(style.Fill), style.FontSize(12.5), style.LineHeight(1.45),
								style.TextColor(uitheme.AdaptiveInk.Muted),
							)
							return
						}
						loc := parsed.Locales[availLocs[idx]]
						if loc == nil {
							return
						}
						if strings.TrimSpace(loc.Summary) != "" {
							markdown.View(loc.Summary, mdOpts)
						} else if len(loc.Sections) == 0 {
							markdown.View(loc.Raw, mdOpts)
						}
						for i, sec := range loc.Sections {
							renderReleaseSection(i, sec, mdOpts)
						}
					})
				})
			})

			// Keep the notes and the current screen visible throughout installation.
			install := func() {
				u.Install()
				a.Sync()
			}
			switch k.state {
			case updater.PhaseChecking, updater.PhaseDownloading:
				ui.Text(func() string {
					_ = a.RevUpdater().Get()
					if k.state == updater.PhaseChecking {
						return locales.UpdatesChecking()
					}
					return DownloadStatus(updater.DisplayLabel(k.version), u)
				}).Style(style.Padding(0, padX, 10, padX), style.FontSize(12.5), style.TextColor(uitheme.AdaptiveInk.Muted), style.NoShrink(true))
			case updater.PhaseFailed:
				ui.Text(u.Err).Style(style.Padding(0, padX, 10, padX), style.FontSize(12.5), style.TextColor(uitheme.AdaptiveInk.Bad), style.NoShrink(true))
			}

			cancel := func() {
				if v := u.Cancel(); v != "" {
					next := a.Settings()
					next.SkippedVersion = v
					a.SetSkippedVersion(v)
					a.Actions().ApplySettings(next)
				}
				a.Sync()
			}
			// Footer actions
			canInstallNow := k.state == updater.PhaseAvailable && k.canInstall && k.hasInstall
			readOnlyAvailable := k.state == updater.PhaseAvailable && !canInstallNow
			externalURL, externalLabel := "", ""
			switch {
			case k.releaseURL != "":
				externalURL, externalLabel = k.releaseURL, locales.UpdatesViewOnGitHub()
			case k.commitURL != "":
				externalURL, externalLabel = k.commitURL, locales.UpdatesViewCommit()
			}
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(12, padX, 14, padX),
				style.Gap(8),
				style.Wrap(true),
				style.Align(style.Center),
				style.Justify(style.End),
				style.NoShrink(true),
				style.BorderWidth(1, 0, 0, 0),
				style.BorderColor(uitheme.AdaptiveInk.Line),
			).Children(func() {
				if externalURL != "" && (!readOnlyAvailable || k.downloadURL != "") {
					uikit.Button(uikit.ButtonGhost, externalLabel, uitheme.IcLink).Key("update-notes-github").OnClick(func() {
						a.Actions().OpenURL(externalURL)
					})
				}
				ui.Spacer()
				switch k.state {
				case updater.PhaseAvailable:
					if rel.Version != "" {
						label := uikit.Pick(k.skipped, locales.UpdatesUndoSkip(), locales.UpdatesSkipVersion())
						uikit.ButtonRooms(uikit.ButtonGhost, label, nil, false, locales.UpdatesSkipVersion(), locales.UpdatesUndoSkip()).Key("update-notes-skip").OnClick(func() {
							next := a.Settings()
							next.SkippedVersion = uikit.Pick(k.skipped, "", rel.Version)
							a.SetSkippedVersion(next.SkippedVersion)
							a.Actions().ApplySettings(next)
							a.CloseUpdateNotes()
						})
					}
					uikit.Button(uikit.ButtonPlain, locales.ActionClose(), nil).Key("update-notes-dismiss").OnClick(a.CloseUpdateNotes)
					if canInstallNow {
						if k.manualOnly {
							btn := uikit.Button(uikit.ButtonPrimary, locales.UpdatesInstallManually(), uitheme.IcDown).Key("update-notes-install-manual")
							if parsed.HasBreaking() {
								btn.Style(style.Background(uitheme.AdaptiveInk.Bad))
							}
							btn.OnClick(install)
						} else {
							uikit.Button(uikit.ButtonPrimary, locales.UpdatesInstall(), uitheme.IcDown).Key("update-notes-install").OnClick(install)
						}
					} else if k.downloadURL != "" {
						uikit.Button(uikit.ButtonPrimary, locales.UpdatesDownloadPackage(), uitheme.IcDown).Key("update-notes-download-package").OnClick(func() {
							a.Actions().OpenURL(k.downloadURL)
						})
					} else if k.releaseURL == "" && k.commitURL != "" {
						uikit.Button(uikit.ButtonPrimary, locales.UpdatesViewCommit(), uitheme.IcLink).Key("update-notes-open-commit").OnClick(func() {
							a.Actions().OpenURL(k.commitURL)
						})
					} else {
						uikit.Button(uikit.ButtonPrimary, locales.UpdatesOpenOnGitHub(), uitheme.IcLink).Key("update-notes-open-github").OnClick(func() {
							a.Actions().OpenURL(u.ReleaseURL())
						})
					}
				case updater.PhaseChecking, updater.PhaseDownloading:
					uikit.Button(uikit.ButtonGhost, locales.ActionCancel(), nil).OnClick(cancel)
					uikit.Button(uikit.ButtonPlain, locales.ActionClose(), nil).OnClick(a.CloseUpdateNotes)
				case updater.PhaseFailed:
					uikit.Button(uikit.ButtonPlain, locales.ActionClose(), nil).OnClick(a.CloseUpdateNotes)
					if u.CanCheck() {
						uikit.Button(uikit.ButtonPrimary, locales.ActionTryAgain(), nil).OnClick(func() {
							u.Retry()
							a.Sync()
						})
					}
				case updater.PhaseReadyToRestart:
					uikit.Button(uikit.ButtonGhost, locales.UpdatesCancel(), nil).OnClick(cancel)
					uikit.Button(uikit.ButtonPlain, locales.ActionClose(), nil).OnClick(a.CloseUpdateNotes)
					uikit.Button(uikit.ButtonPrimary, locales.UpdatesRestartNow(), nil).OnClick(func() {
						u.Restart()
						a.Sync()
					})
				default:
					uikit.Button(uikit.ButtonPlain, locales.ActionClose(), nil).OnClick(a.CloseUpdateNotes)
				}
			})
		})
	})
}

func ReleaseLevelPill(level updater.ReleaseLevel) ui.Element {
	switch level {
	case updater.LevelBreaking:
		return uikit.Pill(uikit.PillBad, uitheme.IcWarn, locales.UpdatesLevelBreaking())
	case updater.LevelImportant:
		return uikit.Pill(uikit.PillWarn, uitheme.IcInfo, locales.UpdatesLevelImportant())
	default:
		return uikit.Pill(uikit.PillRun, uitheme.IcDown, locales.UpdatesLevelStandard())
	}
}

func renderReleaseSection(idx int, sec updater.ReleaseSection, mdOpts *markdown.Options) {
	ink := uitheme.AdaptiveInk.Fg
	switch sec.Kind {
	case updater.ChangeBreaking:
		ink = uitheme.AdaptiveInk.Bad
	case updater.ChangeMigration:
		ink = uitheme.AdaptiveInk.Warn
	}

	ui.Column().Key(fmt.Sprintf("notes-sec-%d-%s", idx, sec.Kind)).Style(
		style.Width(style.Fill), style.Gap(8),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Baseline)).Children(func() {
			ui.Text(sec.Title).Role(ui.RoleHeading).Level(3).Style(
				style.FontSize(15), style.FontWeight(700), style.TextColor(ink),
				style.Shrink(1), style.MinWidth(0),
			)
			if sec.Version != "" {
				uikit.MetaText(updater.DisplayLabel(sec.Version), 12).Style(
					style.TextColor(uitheme.AdaptiveInk.Muted), style.NoShrink(true),
				)
			}
		})
		markdown.View(sec.Markdown, mdOpts)
	})
}

func (a View) releaseNotesMarkdownOptions() *markdown.Options {
	return &markdown.Options{
		WrapCode: true,
		Theme: &markdown.Theme{
			FontSize:            13,
			CodeFont:            uitheme.MonoFont,
			LineHeight:          1.55,
			CodeLineHeight:      1.4,
			Text:                uitheme.AdaptiveInk.Fg,
			Muted:               uitheme.AdaptiveInk.Muted,
			Link:                uitheme.AdaptiveInk.Accent,
			Strong:              uitheme.AdaptiveInk.Fg,
			StrongWeight:        style.Semibold,
			Code:                uitheme.AdaptiveInk.Fg,
			CodeBackground:      uitheme.AdaptiveInk.Track,
			CodeSize:            0.88,
			InlineCodeMargin:    0.125,
			BlockSpacing:        0.5,
			ItemSpacing:         0.5,
			ListIndent:          1.5,
			QuoteBar:            uitheme.AdaptiveInk.Line2,
			QuoteText:           uitheme.AdaptiveInk.Muted,
			QuoteBarWidth:       3,
			Rule:                uitheme.AdaptiveInk.Line,
			CodeBlockBackground: uitheme.AdaptiveInk.Ground,
			CodeBlockBorder:     uitheme.AdaptiveInk.Line,
			CodeBlockRadius:     uitheme.RadiusInner,
			CodeBlockPadding:    0.75,
			TableBorder:         uitheme.AdaptiveInk.Line,
			TableHeader:         uitheme.AdaptiveInk.Track,
			Mark:                uitheme.AdaptiveInk.WarnSoft,
			Checkbox:            uitheme.AdaptiveInk.Accent,
		},
		OnLink: func(dest string) bool {
			if strings.HasPrefix(dest, "https://") || strings.HasPrefix(dest, "http://") {
				a.Actions().OpenURL(dest)
			}
			return true
		},
		Resolve: func(in parser.Inline) (string, bool) {
			if in.Kind == parser.Reference {
				repo, num := in.Ref()
				if num > 0 {
					if repo == "" {
						repo = updater.DefaultRepo
					}
					return fmt.Sprintf("https://github.com/%s/issues/%d", repo, num), true
				}
			}
			return "", false
		},
	}
}

func preferredNotesLocaleIndex(avail []string, uiLocale string) int {
	if len(avail) == 0 {
		return 0
	}
	norm := strings.ToLower(strings.TrimSpace(uiLocale))
	want := "en"
	if strings.HasPrefix(norm, "zh") {
		want = "zh-Hans"
	}
	for i, code := range avail {
		if code == want {
			return i
		}
	}
	return 0
}

func NotesLocaleLabel(code string) string {
	switch code {
	case "zh-Hans":
		return "简体中文"
	case "en":
		return "English"
	default:
		return code
	}
}
