package ui

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/themes"
)

type themeEditorState struct {
	open            bool
	editingExisting bool
	draft           themes.Theme
	previewSide     string // "dark" or "light"
	showAdvanced    bool
	uploading       bool
	uploadName      string
	statusMsg       string
	statusErr       bool
	copiedUntil     time.Time

	ready           bool
	nameSig         *ui.Signal[string]
	sideSig         *ui.Signal[int]
	bgModeSig       *ui.Signal[int]
	bgURLSig        *ui.Signal[string]
	blurSig         *ui.Signal[float64]
	dimSig          *ui.Signal[float64]
	cardOpSig       *ui.Signal[float64]
	glowSig         *ui.Signal[int]
	unifiedTilesSig *ui.Signal[bool]
	osAccentSig     *ui.Signal[bool]

	colGround     *ui.Signal[style.Color]
	colSurface    *ui.Signal[style.Color]
	colFg         *ui.Signal[style.Color]
	colMuted      *ui.Signal[style.Color]
	colAccent     *ui.Signal[style.Color]
	colPill       *ui.Signal[style.Color]
	colInk        *ui.Signal[style.Color]
	colSurfaceAlt *ui.Signal[style.Color]
	colSidebar    *ui.Signal[style.Color]
	colLine       *ui.Signal[style.Color]
	colFaint      *ui.Signal[style.Color]
	colOK         *ui.Signal[style.Color]
	colWarn       *ui.Signal[style.Color]
	colBad        *ui.Signal[style.Color]
	colSkip       *ui.Signal[style.Color]
}

func (a *App) ensureThemeEditor() *themeEditorState {
	if a.themeEd == nil {
		a.themeEd = &themeEditorState{}
	}
	ed := a.themeEd
	if !ed.ready {
		ed.ready = true
		ed.nameSig = ui.NewSignal("")
		ed.sideSig = ui.NewSignal(0)
		ed.bgModeSig = ui.NewSignal(0)
		ed.bgURLSig = ui.NewSignal("")
		ed.blurSig = ui.NewSignal(14.0)
		ed.dimSig = ui.NewSignal(58.0)
		ed.cardOpSig = ui.NewSignal(78.0)
		ed.glowSig = ui.NewSignal(0)
		ed.unifiedTilesSig = ui.NewSignal(false)
		ed.osAccentSig = ui.NewSignal(false)

		ed.colGround = ui.NewSignal(DarkTokens.Ground)
		ed.colSurface = ui.NewSignal(DarkTokens.Raise)
		ed.colFg = ui.NewSignal(DarkTokens.Fg)
		ed.colMuted = ui.NewSignal(DarkTokens.Muted)
		ed.colAccent = ui.NewSignal(DarkTokens.Accent)
		ed.colPill = ui.NewSignal(DarkTokens.Pill)
		ed.colInk = ui.NewSignal(DarkTokens.Ink)
		ed.colSurfaceAlt = ui.NewSignal(DarkTokens.Raise2)
		ed.colSidebar = ui.NewSignal(DarkTokens.Ground.Mix(DarkTokens.Raise, 0.55))
		ed.colLine = ui.NewSignal(DarkTokens.Line)
		ed.colFaint = ui.NewSignal(DarkTokens.Faint)
		ed.colOK = ui.NewSignal(DarkTokens.OK)
		ed.colWarn = ui.NewSignal(DarkTokens.Warn)
		ed.colBad = ui.NewSignal(DarkTokens.Bad)
		ed.colSkip = ui.NewSignal(DarkTokens.Skip)
	}
	return ed
}

func (a *App) allThemes() []themes.Theme {
	out := BuiltinThemes()
	if a.Store != nil {
		for _, ct := range a.Store.Themes.Custom {
			out = append(out, ct.Clone())
		}
	}
	return out
}

func (ed *themeEditorState) activeColors() *themes.Colors {
	if ed.previewSide == "light" {
		if ed.draft.Light == nil {
			def := BuiltinThemeByID("default")
			cp := *def.Light
			ed.draft.Light = &cp
		}
		return ed.draft.Light
	}
	if ed.draft.Dark == nil {
		def := BuiltinThemeByID("default")
		cp := *def.Dark
		ed.draft.Dark = &cp
	}
	return ed.draft.Dark
}

func (ed *themeEditorState) ensureBackground() *themes.Background {
	if ed.draft.Background == nil {
		blur := float32(14)
		dim := float32(0.58)
		cardOp := float32(0.78)
		ed.draft.Background = &themes.Background{
			Mode:        "none",
			Blur:        &blur,
			Dim:         &dim,
			CardOpacity: &cardOp,
		}
	}
	return ed.draft.Background
}

func (ed *themeEditorState) syncSignalsFromDraft(osAccent style.Color) {
	dark := ed.previewSide != "light"
	tok := CompileTokens(&ed.draft, dark, osAccent)
	col := ed.activeColors()

	ed.nameSig.Set(ed.draft.Name)
	if dark {
		ed.sideSig.Set(0)
	} else {
		ed.sideSig.Set(1)
	}
	ed.osAccentSig.Set(strings.EqualFold(strings.TrimSpace(col.Accent), "system"))
	ed.unifiedTilesSig.Set(col.UnifiedTiles)

	ed.colGround.Set(tok.Ground.Alpha(1))
	ed.colSurface.Set(tok.Raise.Alpha(1))
	ed.colFg.Set(tok.Fg.Alpha(1))
	ed.colMuted.Set(tok.Muted.Alpha(1))
	ed.colAccent.Set(tok.Accent.Alpha(1))
	ed.colPill.Set(tok.Pill.Alpha(1))
	ed.colInk.Set(tok.Ink.Alpha(1))
	ed.colSurfaceAlt.Set(tok.Raise2.Alpha(1))
	sb := tok.SidebarBg
	if !sb.IsSet() {
		sb = tok.Ground.Mix(tok.Raise, 0.55)
	}
	ed.colSidebar.Set(sb.Alpha(1))
	ed.colLine.Set(tok.Line)
	ed.colFaint.Set(tok.Faint.Alpha(1))
	ed.colOK.Set(tok.OK.Alpha(1))
	ed.colWarn.Set(tok.Warn.Alpha(1))
	ed.colBad.Set(tok.Bad.Alpha(1))
	ed.colSkip.Set(tok.Skip.Alpha(1))

	bg := ed.ensureBackground()
	switch bg.Mode {
	case "image":
		ed.bgModeSig.Set(1)
	case "album":
		ed.bgModeSig.Set(2)
	default:
		ed.bgModeSig.Set(0)
	}
	ed.bgURLSig.Set(bg.ImageURL)
	ed.blurSig.Set(float64(ThemeBackgroundBlur(&ed.draft)))
	ed.dimSig.Set(math.Round(float64(ThemeBackgroundDim(&ed.draft, dark) * 100)))
	ed.cardOpSig.Set(math.Round(float64(ThemeBackgroundCardOpacity(&ed.draft) * 100)))

	switch ed.draft.Backdrop {
	case "subtle":
		ed.glowSig.Set(1)
	case "off":
		ed.glowSig.Set(2)
	default:
		ed.glowSig.Set(0)
	}
}

func (a *App) openThemeEditor(base *themes.Theme, asNew bool, c *ui.Context) {
	ed := a.ensureThemeEditor()
	def := BuiltinThemeByID("default")
	var src themes.Theme
	if base != nil {
		src = base.Clone()
	} else {
		src = def.Clone()
	}
	if src.Dark == nil {
		cp := *def.Dark
		src.Dark = &cp
	}
	if src.Light == nil {
		cp := *def.Light
		src.Light = &cp
	}
	if src.Backdrop == "" {
		src.Backdrop = "adaptive"
	}
	if src.SidebarMaterial == "" {
		src.SidebarMaterial = "auto"
	}
	if asNew || themes.IsBuiltin(src.ID) {
		ed.editingExisting = false
		src.ID = a.nextCustomThemeID(src.ID)
		if themes.IsBuiltin(base.ID) && !asNew {
			src.Name = src.Name + " Custom"
		} else if asNew {
			src.Name = "My Theme"
		}
	} else {
		ed.editingExisting = true
	}
	ed.draft = src
	ed.open = true
	ed.showAdvanced = false
	ed.statusMsg = ""
	ed.statusErr = false
	ed.uploadName = ""
	if a.isDark(c) {
		ed.previewSide = "dark"
	} else {
		ed.previewSide = "light"
	}
	var osAccent style.Color
	if c != nil {
		osAccent = ui.Untrack(func() style.Color { return c.Preferences().Accent })
	}
	ed.syncSignalsFromDraft(osAccent)
	bumpSignal(a.sig.revThemeDraft)
}

func (a *App) closeThemeEditor() {
	if a.themeEd == nil {
		return
	}
	a.themeEd.open = false
	a.themeEd.previewSide = ""
	a.themeEd.statusMsg = ""
	a.themeEd.statusErr = false
	bumpSignal(a.sig.revThemeDraft)
}

func (a *App) nextCustomThemeID(seed string) string {
	base := slugifyThemeID(seed)
	if base == "" || themes.IsBuiltin(base) {
		if base == "" || base == "default" {
			base = "custom"
		} else {
			base = base + "-custom"
		}
	}
	used := map[string]bool{}
	for _, id := range themes.BuiltinIDs {
		used[id] = true
	}
	if a.Store != nil {
		for _, ct := range a.Store.Themes.Custom {
			used[ct.ID] = true
		}
	}
	if !used[base] {
		return base
	}
	for i := 2; i < 999; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !used[cand] {
			return cand
		}
	}
	return fmt.Sprintf("custom-%d", time.Now().Unix()%100000)
}

func slugifyThemeID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			b.WriteByte(ch)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// themeSettingsBlock renders the theme preset gallery, system day/night
// pairing, JSON share/import actions, and the in-place live Theme Studio.
func (a *App) themeSettingsBlock() {
	c := ui.Current()
	ed := a.ensureThemeEditor()

	// Header row: label + compact right-aligned status feedback (zero height jump).
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			ui.Text(locales.SettingsThemePresetLabel()).Style(style.FontSize(13), style.FontWeight(600), style.Grow(1))
			ui.DynamicOn(func() struct {
				msg string
				err bool
			} {
				_ = a.sig.revThemes.Get()
				_ = a.sig.revThemeDraft.Get()
				if ed.statusMsg != "" {
					return struct {
						msg string
						err bool
					}{msg: ed.statusMsg, err: ed.statusErr}
				}
				if a.Store != nil && a.Store.Themes.Err != "" {
					return struct {
						msg string
						err bool
					}{msg: a.Store.Themes.Err, err: true}
				}
				return struct {
					msg string
					err bool
				}{}
			}, func(st struct {
				msg string
				err bool
			}) {
				if st.msg == "" {
					return
				}
				col := adaptiveInk.OK
				if st.err {
					col = adaptiveInk.Bad
				}
				ui.Text(st.msg).Style(style.FontSize(11.5), style.TextColor(col), style.SingleLine(true), style.Ellipsis("…"))
			})
		})

		// Live-rendered theme preset + custom gallery cards. Key only on the
		// custom theme list revision (never on dark/light or active selection)
		// so Dark <-> Light flips and preset clicks rebuild 0 nodes.
		ui.DynamicOn(func() string {
			_ = a.sig.revThemes.Get()
			if a.Store == nil || len(a.Store.Themes.Custom) == 0 {
				return ""
			}
			var b strings.Builder
			for _, ct := range a.Store.Themes.Custom {
				fmt.Fprintf(&b, "%s:%d;", ct.ID, ct.UpdatedAt.UnixNano())
			}
			return b.String()
		}, func(_ string) {
			list := a.allThemes()
			ui.Row().Style(style.Wrap(true), style.Gap(10)).Children(func() {
				for i := range list {
					th := list[i]
					a.themePresetCard(&th, c)
				}
			})
		})

		// Weak action strip merged onto one clean row below the gallery.
		ui.Row().Style(style.Wrap(true), style.Gap(8), style.Align(style.Center)).Children(func() {
			button(buttonPlain, locales.SettingsThemeCustomize(), icPalette).OnClick(func() {
				if ed.open {
					a.closeThemeEditor()
					return
				}
				sel := a.activeThemeSelection()
				a.openThemeEditor(a.themeByID(sel.ThemeID), false, c)
			})
			button(buttonPlain, locales.SettingsThemeNew(), icPlus).OnClick(func() {
				a.openThemeEditor(BuiltinThemeByID("default"), true, c)
			})
			button(buttonGhost, locales.SettingsThemeCopyJSON(), icCopy).OnClick(func() {
				th := a.activeThemeDef()
				if th == nil {
					return
				}
				raw, err := json.MarshalIndent(th, "", "  ")
				if err != nil {
					return
				}
				if a.Act != nil {
					a.Act.CopyText(string(raw))
				}
				ed.statusMsg = locales.SettingsThemeCopied()
				ed.statusErr = false
				bumpSignal(a.sig.revThemeDraft)
			})
			button(buttonGhost, locales.SettingsThemeImportJSON(), icLink).OnClick(func() {
				a.importThemeFromClipboard(c)
			})
		})

		// Optional Day/Night pairing when Appearance == System.
		ui.Show(func() bool {
			_ = a.sig.revSettingsForm.Get()
			_ = a.sig.appRuntime.Get()
			return a.effectiveTheme() == "" || a.effectiveTheme() == "system"
		}, func() {
			a.themePairingRow()
		})

		// In-place live Theme Studio editor.
		ui.Show(func() bool {
			_ = a.sig.revThemeDraft.Get()
			return ed.open
		}, func() {
			ui.Column().Style(a.revealMotion()).Children(func() {
				a.themeStudio(c)
			})
		})
	})
}

func (a *App) themePresetCard(th *themes.Theme, c *ui.Context) {
	themeCopy := th.Clone()
	id := themeCopy.ID
	hasWall := ThemeHasWallpaper(&themeCopy)
	isCustom := !themes.IsBuiltin(id)

	isActive := ui.NewMemo(func() bool {
		_ = a.sig.revThemes.Get()
		return a.activeThemeSelection().ThemeID == id
	})
	previewMemo := ui.NewMemo(func() *ui.Theme {
		return PreviewTheme(&themeCopy, a.isDark(c), c.Preferences().Accent)
	})

	card := ui.ButtonBase().Key("theme-card-"+id).Label(themeCopy.Name).Style(
		style.Width(148),
		style.Radius(radiusControl),
		style.BorderWidth(func() float32 {
			if isActive.Get() {
				return 1.5
			}
			return 1
		}),
		style.BorderColor(func() style.Color {
			if isActive.Get() {
				return adaptiveInk.Accent
			}
			return adaptiveInk.Line
		}),
		style.Background(adaptiveInk.Raise),
		style.Overflow(style.Clip),
		style.Direction(style.Vertical),
		style.Cursor(style.CursorPointer),
		style.Hover(style.BorderColor(adaptiveInk.Accent)),
	)
	card.OnClick(func() {
		if a.themeEd != nil && a.themeEd.open {
			a.closeThemeEditor()
		}
		if a.Store != nil {
			sel := a.activeThemeSelection()
			sel.ThemeID = id
			a.Store.SetActiveTheme(sel)
		}
		a.Sync()
	})
	card.Children(func() {
		// Real miniature AMDL preview rendered inside reactive ui.Themed so
		// Dark <-> Light flips repaint in place with zero rebuilt nodes.
		previewAttrs := []style.Attr{
			style.Width(style.Fill),
			style.Height(62),
			style.Direction(style.Horizontal),
			style.Background(adaptiveInk.Ground),
			style.Overflow(style.Clip),
		}
		if hasWall {
			previewAttrs = append(previewAttrs, ui.GradientFill(ui.LinearGradient{
				From:  adaptiveInk.Accent.Alpha(0.42),
				To:    adaptiveInk.Skip.Alpha(0.36),
				Angle: 135,
			}))
		}
		ui.Themed(previewMemo.Get).Style(previewAttrs...).Children(func() {
			// Mini sidebar.
			ui.Column().Style(
				style.Width(28),
				style.Height(style.Fill),
				style.Padding(7, 6),
				style.Gap(5),
				style.Background(adaptiveInk.SidebarBg),
				style.BorderWidth(0, 1, 0, 0),
				style.BorderColor(adaptiveInk.Line),
			).Children(func() {
				for _, col := range []style.Color{adaptiveInk.TileHome, adaptiveInk.TileQueue, adaptiveInk.TileLibrary} {
					ui.Box().Style(style.Width(14), style.Height(6), style.Radius(3), style.Background(col))
				}
			})
			// Mini content area with floating card & accent pill.
			ui.Column().Style(
				style.Grow(1),
				style.Height(style.Fill),
				style.Padding(7, 8),
				style.Gap(5),
				style.Justify(style.SpaceBetween),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Justify(style.SpaceBetween)).Children(func() {
					ui.Box().Style(style.Width(38), style.Height(5), style.Radius(2.5), style.Background(adaptiveInk.Fg))
					if hasWall {
						ui.Icon(icImage).Style(style.FontSize(10), style.TextColor(adaptiveInk.Accent))
					} else {
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(adaptiveInk.OK))
					}
				})
				ui.Column().Style(
					style.Width(style.Fill),
					style.Padding(5, 6),
					style.Gap(4),
					style.Radius(5),
					style.Background(adaptiveInk.Raise),
					style.BorderWidth(1),
					style.BorderColor(adaptiveInk.Line),
				).Children(func() {
					ui.Box().Style(style.Width(54), style.Height(4), style.Radius(2), style.Background(adaptiveInk.Muted))
					ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Box().Style(style.Width(24), style.Height(7), style.Radius(3.5), style.Background(adaptiveInk.Accent))
						ui.Box().Style(style.Width(18), style.Height(7), style.Radius(3.5), style.Background(adaptiveInk.Pill))
					})
				})
			})
		})
		// Footer bar with name + active check / custom badge.
		ui.Row().Style(
			style.Width(style.Fill),
			style.Height(30),
			style.Padding(0, 9),
			style.Gap(6),
			style.Align(style.Center),
			style.BorderWidth(1, 0, 0, 0),
			style.BorderColor(adaptiveInk.Line),
		).Children(func() {
			ui.Text(themeCopy.Name).Style(
				style.FontSize(12), style.FontWeight(600),
				style.Grow(1), style.Shrink(1), style.SingleLine(true), style.Ellipsis("…"),
			)
			ui.Show(isActive.Get, func() {
				ui.Icon(icCheck).Style(style.FontSize(12), style.TextColor(adaptiveInk.Accent), style.NoShrink(true))
			}, func() {
				if isCustom {
					ui.Text(locales.SettingsThemeCustomBadge()).Style(style.FontSize(10), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
				}
			})
		})
	})
}

func (a *App) themePairingRow() {
	ui.DynamicOn(func() struct {
		rev     uint64
		lightID string
		darkID  string
	} {
		_ = a.sig.revThemes.Get()
		sel := a.activeThemeSelection()
		var rev uint64
		if a.Store != nil {
			rev = a.Store.Themes.Rev
		}
		return struct {
			rev     uint64
			lightID string
			darkID  string
		}{rev: rev, lightID: sel.LightThemeID, darkID: sel.DarkThemeID}
	}, func(st struct {
		rev     uint64
		lightID string
		darkID  string
	}) {
		list := a.allThemes()
		type opt struct {
			id    string
			label string
		}
		opts := make([]opt, 0, len(list)+1)
		opts = append(opts, opt{id: "", label: locales.SettingsThemePairingFollow()})
		for _, t := range list {
			opts = append(opts, opt{id: t.ID, label: t.Name})
		}
		labelFor := func(id string) string {
			for _, o := range opts {
				if o.id == id {
					return o.label
				}
			}
			return locales.SettingsThemePairingFollow()
		}
		picker := func(key, title, curID string, onPick func(id string)) {
			curSig := ui.NewSignal(labelFor(curID))
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(title).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
				sel := ui.SelectBase(curSig)
				trigger := sel.Trigger.Key(key).Label(title).Style(
					style.Width(156), style.Height(30), style.Padding(0, 10), style.Gap(6),
					style.Radius(radiusControl), style.Background(adaptiveInk.Raise2),
					style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
					style.Align(style.Center), style.Justify(style.SpaceBetween),
					style.Cursor(style.CursorPointer),
				)
				trigger.Children(func() {
					ui.Text(curSig).Style(style.FontSize(12), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
					ui.Icon(icChevron).Style(style.FontSize(11), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
				})
				sel.Popup(func(panel ui.Element) {
					panel.Style(
						style.MinWidth(164), style.Padding(padControl), style.Gap(1),
						style.Radius(radiusMenu), style.Background(adaptiveInk.Raise2),
						style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
						style.Shadow(style.BoxShadow{X: 0, Y: 8, Blur: 24, Spread: 0, Color: style.RGBA(0, 0, 0, 0.3)}),
					)
					for _, o := range opts {
						item := o
						styleSelectItem(sel.Item(item.label), item.label, func() bool { return curSig.Get() == item.label })
					}
				})
				trigger.OnChange(func() {
					chosen := curSig.Peek()
					for _, o := range opts {
						if o.label == chosen {
							onPick(o.id)
							break
						}
					}
				})
			})
		}

		ui.Row().Style(
			style.Padding(10, 14), style.Gap(14), style.Wrap(true),
			style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
			style.Align(style.Center), style.Justify(style.SpaceBetween),
		).Children(func() {
			ui.Text(locales.SettingsThemePairingTitle()).Style(style.FontSize(12.5), style.FontWeight(600))
			ui.Row().Style(style.Gap(14), style.Wrap(true), style.Align(style.Center)).Children(func() {
				picker("pair-light", locales.SettingsThemePairingLight(), st.lightID, func(id string) {
					if a.Store != nil {
						next := a.activeThemeSelection()
						next.LightThemeID = id
						a.Store.SetActiveTheme(next)
					}
				})
				picker("pair-dark", locales.SettingsThemePairingDark(), st.darkID, func(id string) {
					if a.Store != nil {
						next := a.activeThemeSelection()
						next.DarkThemeID = id
						a.Store.SetActiveTheme(next)
					}
				})
			})
		})
	})
}

func (a *App) themeStudio(c *ui.Context) {
	ed := a.ensureThemeEditor()

	notifyDraft := func() {
		bumpSignal(a.sig.revThemeDraft)
	}

	ui.Column().Style(
		style.Padding(padCard), style.Gap(14),
		style.Radius(radiusCard), style.Background(adaptiveInk.Raise),
		style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
	).Children(func() {
		// Studio Header: Name input + Dark/Light editing switch + live WCAG contrast + Save/Cancel.
		ui.Row().Style(style.Gap(10), style.Wrap(true), style.Align(style.Center)).Children(func() {
			nameIn := field("theme-studio-name", ed.nameSig, locales.SettingsThemeNamePlaceholder(), false)
			nameIn.Style(style.MinWidth(160), style.Grow(1))
			nameIn.OnChange(func() {
				ed.draft.Name = ed.nameSig.Peek()
			})

			sideTrack, _ := segmented("theme-studio-side", ed.sideSig, []string{
				locales.SettingsThemeEditDark(),
				locales.SettingsThemeEditLight(),
			}, nil)
			sideTrack.OnChange(func() {
				if ed.sideSig.Peek() == 1 {
					ed.previewSide = "light"
				} else {
					ed.previewSide = "dark"
				}
				ed.syncSignalsFromDraft(ui.Untrack(func() style.Color { return c.Preferences().Accent }))
				notifyDraft()
			})

			// Live WCAG contrast readout for Fg on Ground.
			ui.Text(func() string {
				_ = a.sig.revThemeDraft.Get()
				dark := ed.previewSide != "light"
				tok := CompileTokens(&ed.draft, dark, c.Preferences().Accent)
				ratio := Contrast(tok.Fg, tok.Ground)
				rStr := fmt.Sprintf("%.1f", ratio)
				if ratio >= 4.5 {
					return locales.SettingsThemeContrastOK(rStr)
				}
				return locales.SettingsThemeContrastLow(rStr)
			}).Style(style.FontSize(11.5), style.FontWeight(600), style.SingleLine(true), style.TextColor(func() style.Color {
				_ = a.sig.revThemeDraft.Get()
				dark := ed.previewSide != "light"
				tok := CompileTokens(&ed.draft, dark, c.Preferences().Accent)
				if Contrast(tok.Fg, tok.Ground) >= 4.5 {
					return adaptiveInk.OK
				}
				return adaptiveInk.Warn
			}))
		})

		// Core 6 colors section.
		ui.Column().Style(style.Gap(8)).Children(func() {
			label(locales.SettingsThemeCoreColors())
			ui.Row().Style(style.Wrap(true), style.Gap(10)).Children(func() {
				colorRow := func(key, title string, sig *ui.Signal[style.Color], apply func(hex string)) {
					ui.Row().Key(key).Style(
						style.MinWidth(210), style.Grow(1), style.Basis(210),
						style.Padding(6, 10), style.Gap(8),
						style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
						style.Align(style.Center),
					).Children(func() {
						ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(500), style.Grow(1), style.SingleLine(true))
						ui.Text(func() string { return FormatHex(sig.Get()) }).Style(monoStyle(11), style.TextColor(adaptiveInk.Faint))
						ui.ColorWell(sig).Label(title).OnChange(func() {
							apply(FormatHex(sig.Peek()))
							notifyDraft()
						})
					})
				}

				colorRow("c-ground", locales.SettingsThemeColorCanvas(), ed.colGround, func(h string) { ed.activeColors().Ground = h })
				colorRow("c-surface", locales.SettingsThemeColorCards(), ed.colSurface, func(h string) { ed.activeColors().Surface = h })
				colorRow("c-fg", locales.SettingsThemeColorText(), ed.colFg, func(h string) { ed.activeColors().Fg = h })
				colorRow("c-muted", locales.SettingsThemeColorMuted(), ed.colMuted, func(h string) { ed.activeColors().Muted = h })

				// Accent row with optional "Follow OS" chip.
				ui.Row().Key("c-accent").Style(
					style.MinWidth(210), style.Grow(1), style.Basis(210),
					style.Padding(6, 10), style.Gap(6),
					style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
					style.Align(style.Center),
				).Children(func() {
					ui.Text(locales.SettingsThemeColorAccent()).Style(style.FontSize(12.5), style.FontWeight(500), style.Grow(1), style.SingleLine(true))
					osBtn := ui.ButtonBase().Key("accent-os-chip").Label(locales.SettingsThemeFollowOSAccent()).Style(
						style.Height(22), style.Padding(0, 7), style.Radius(radiusInner),
						style.Align(style.Center), style.Justify(style.Center),
						style.Cursor(style.CursorPointer),
						style.Background(func() style.Color {
							if ed.osAccentSig.Get() {
								return adaptiveInk.Accent
							}
							return adaptiveInk.Track
						}),
					)
					osBtn.OnClick(func() {
						next := !ed.osAccentSig.Peek()
						ed.osAccentSig.Set(next)
						if next {
							ed.activeColors().Accent = "system"
							if acc := ui.Untrack(func() style.Color { return c.Preferences().Accent }); acc.IsSet() {
								ed.colAccent.Set(acc.Alpha(1))
							}
						} else {
							ed.activeColors().Accent = FormatHex(ed.colAccent.Peek())
						}
						notifyDraft()
					})
					osBtn.Children(func() {
						ui.Text(locales.SettingsThemeFollowOSAccent()).Style(style.FontSize(10.5), style.FontWeight(600), style.SingleLine(true), style.TextColor(func() style.Color {
							if ed.osAccentSig.Get() {
								return adaptiveInk.AccentInk
							}
							return adaptiveInk.Muted
						}))
					})
					ui.ColorWell(ed.colAccent).Label(locales.SettingsThemeColorAccent()).OnChange(func() {
						ed.osAccentSig.Set(false)
						ed.activeColors().Accent = FormatHex(ed.colAccent.Peek())
						notifyDraft()
					})
				})

				colorRow("c-pill", locales.SettingsThemeColorPill(), ed.colPill, func(h string) { ed.activeColors().Pill = h })
			})
		})

		// Background image & album glow controls.
		ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line))
		ui.Column().Style(style.Gap(10)).Children(func() {
			ui.Row().Style(style.Gap(12), style.Wrap(true), style.Align(style.Center)).Children(func() {
				ui.Text(locales.SettingsThemeBackground()).Style(style.FontSize(12.5), style.FontWeight(600), style.Grow(1))
				bgTrack, _ := segmented("theme-bg-mode", ed.bgModeSig, []string{
					locales.SettingsThemeBgNone(),
					locales.SettingsThemeBgImage(),
					locales.SettingsThemeBgAlbum(),
				}, nil)
				bgTrack.OnChange(func() {
					bg := ed.ensureBackground()
					switch ed.bgModeSig.Peek() {
					case 1:
						bg.Mode = "image"
					case 2:
						bg.Mode = "album"
					default:
						bg.Mode = "none"
					}
					notifyDraft()
					bumpSignal(a.sig.revWallpaper)
				})
			})

			// Custom image upload + URL input.
			ui.Show(func() bool { return ed.bgModeSig.Get() == 1 }, func() {
				ui.Column().Style(style.Gap(8), a.revealMotion()).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.DynamicOn(func() bool {
							_ = a.sig.revThemeDraft.Get()
							return ed.uploading
						}, func(up bool) {
							txt := locales.SettingsThemeChooseImage()
							if up {
								txt = locales.SettingsThemeUploading()
							}
							buttonRooms(buttonPlain, txt, icImage, up || a.PickImageFile == nil,
								locales.SettingsThemeChooseImage(), locales.SettingsThemeUploading(),
							).OnClick(func() {
								a.chooseAndUploadWallpaper(c)
							})
						})
						ui.Show(func() bool {
							_ = a.sig.revThemeDraft.Get()
							bg := ed.draft.Background
							return bg != nil && (bg.AssetID != "" || bg.ImageURL != "")
						}, func() {
							button(buttonGhost, locales.SettingsThemeClearImage(), icCross).OnClick(func() {
								bg := ed.ensureBackground()
								bg.AssetID = ""
								bg.ImageURL = ""
								ed.uploadName = ""
								ed.bgURLSig.Set("")
								notifyDraft()
								bumpSignal(a.sig.revWallpaper)
							})
						})
						ui.Text(func() string {
							_ = a.sig.revThemeDraft.Get()
							if ed.uploadName != "" {
								return ed.uploadName
							}
							if ed.draft.Background != nil && ed.draft.Background.AssetID != "" {
								return ed.draft.Background.AssetID[:12] + "…"
							}
							return ""
						}).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
					})

					urlIn := field("theme-bg-url", ed.bgURLSig, locales.SettingsThemeImageURLPlaceholder(), true)
					urlIn.OnChange(func() {
						bg := ed.ensureBackground()
						u := strings.TrimSpace(ed.bgURLSig.Peek())
						bg.ImageURL = u
						if u != "" {
							bg.AssetID = ""
							ed.uploadName = ""
						}
						notifyDraft()
						bumpSignal(a.sig.revWallpaper)
					})
				})
			})

			// Wallpaper sliders (Blur, Overlay Dim, Card Opacity).
			ui.Show(func() bool { return ed.bgModeSig.Get() != 0 }, func() {
				ui.Column().Style(style.Gap(8), a.revealMotion()).Children(func() {
					sliderRow := func(key, title string, sig *ui.Signal[float64], lo, hi float64, unit string, apply func(float64)) {
						ui.Row().Key(key).Style(style.Gap(12), style.Align(style.Center)).Children(func() {
							ui.Text(title).Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.Width(104), style.SingleLine(true))
							ui.Slider(sig, lo, hi).Label(title).Style(style.Grow(1)).OnChange(func() {
								apply(sig.Peek())
								notifyDraft()
							})
							ui.Text(func() string {
								return fmt.Sprintf("%.0f%s", math.Round(sig.Get()), unit)
							}).Style(monoStyle(11.5), style.TextColor(adaptiveInk.Muted), style.Width(42), style.TextAlign(style.End))
						})
					}
					sliderRow("bg-blur", locales.SettingsThemeBlur(), ed.blurSig, 0, 48, " px", func(v float64) {
						f := float32(math.Round(v))
						ed.ensureBackground().Blur = &f
					})
					sliderRow("bg-dim", locales.SettingsThemeDim(), ed.dimSig, 15, 90, "%", func(v float64) {
						f := float32(math.Round(v)) / 100
						ed.ensureBackground().Dim = &f
					})
					sliderRow("bg-card-op", locales.SettingsThemeCardOpacity(), ed.cardOpSig, 55, 100, "%", func(v float64) {
						f := float32(math.Round(v)) / 100
						ed.ensureBackground().CardOpacity = &f
					})
				})
			})

			// Album ambient glow mode.
			ui.Row().Style(style.Gap(12), style.Wrap(true), style.Align(style.Center)).Children(func() {
				ui.Text(locales.SettingsThemeGlow()).Style(style.FontSize(12.5), style.FontWeight(600), style.Grow(1))
				glowTrack, _ := segmented("theme-glow-mode", ed.glowSig, []string{
					locales.SettingsThemeGlowAdaptive(),
					locales.SettingsThemeGlowSubtle(),
					locales.SettingsThemeGlowOff(),
				}, nil)
				glowTrack.OnChange(func() {
					switch ed.glowSig.Peek() {
					case 1:
						ed.draft.Backdrop = "subtle"
					case 2:
						ed.draft.Backdrop = "off"
					default:
						ed.draft.Backdrop = "adaptive"
					}
					notifyDraft()
				})
			})
		})

		// Advanced colors collapsible toggle.
		ui.Box().Style(style.Height(1), style.Background(adaptiveInk.Line))
		advBtn := ui.ButtonBase().Key("theme-adv-toggle").Label(locales.SettingsThemeAdvancedColors()).Style(
			style.Padding(4, 0), style.Gap(6), style.Align(style.Center), style.Cursor(style.CursorPointer),
		)
		advBtn.OnClick(func() {
			ed.showAdvanced = !ed.showAdvanced
			notifyDraft()
		})
		advBtn.Children(func() {
			ui.DynamicOn(func() bool {
				_ = a.sig.revThemeDraft.Get()
				return ed.showAdvanced
			}, func(open bool) {
				ic := icChevron
				if open {
					ic = icChevronUp
				}
				ui.Icon(ic).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
			})
			ui.Text(locales.SettingsThemeAdvancedColors()).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(adaptiveInk.Muted))
		})

		ui.Show(func() bool {
			_ = a.sig.revThemeDraft.Get()
			return ed.showAdvanced
		}, func() {
			ui.Column().Style(style.Gap(10), a.revealMotion()).Children(func() {
				ui.Row().Style(style.Wrap(true), style.Gap(8)).Children(func() {
					advColor := func(key, title string, sig *ui.Signal[style.Color], apply func(hex string)) {
						ui.Row().Key(key).Style(
							style.MinWidth(196), style.Grow(1), style.Basis(196),
							style.Padding(5, 9), style.Gap(8),
							style.Radius(radiusControl), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line),
							style.Align(style.Center),
						).Children(func() {
							ui.Text(title).Style(style.FontSize(12), style.Grow(1), style.SingleLine(true))
							ui.Text(func() string { return FormatHex(sig.Get()) }).Style(monoStyle(10.5), style.TextColor(adaptiveInk.Faint))
							ui.ColorWell(sig).Label(title).OnChange(func() {
								apply(FormatHex(sig.Peek()))
								notifyDraft()
							})
						})
					}
					advColor("c-ink", locales.SettingsThemeColorInk(), ed.colInk, func(h string) { ed.activeColors().Ink = h })
					advColor("c-surf-alt", locales.SettingsThemeColorSurfaceAlt(), ed.colSurfaceAlt, func(h string) { ed.activeColors().SurfaceAlt = h })
					advColor("c-sidebar", locales.SettingsThemeColorSidebar(), ed.colSidebar, func(h string) { ed.activeColors().Sidebar = h })
					advColor("c-line", locales.SettingsThemeColorLine(), ed.colLine, func(h string) { ed.activeColors().Line = h })
					advColor("c-faint", locales.SettingsThemeColorFaint(), ed.colFaint, func(h string) { ed.activeColors().Faint = h })
					advColor("c-ok", locales.SettingsThemeColorOK(), ed.colOK, func(h string) { ed.activeColors().OK = h })
					advColor("c-warn", locales.SettingsThemeColorWarn(), ed.colWarn, func(h string) { ed.activeColors().Warn = h })
					advColor("c-bad", locales.SettingsThemeColorBad(), ed.colBad, func(h string) { ed.activeColors().Bad = h })
					advColor("c-skip", locales.SettingsThemeColorSkip(), ed.colSkip, func(h string) { ed.activeColors().Skip = h })
				})
				settingRow("theme-unified-tiles", ed.unifiedTilesSig, locales.SettingsThemeUnifiedTiles(), "").OnChange(func() {
					ed.activeColors().UnifiedTiles = ed.unifiedTilesSig.Peek()
					notifyDraft()
				})
			})
		})

		// Studio Footer: Delete (when editing existing custom theme) + Cancel + Save.
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			if ed.editingExisting {
				button(buttonGhost, locales.ActionDelete(), icTrash).Style(style.TextColor(adaptiveInk.Bad)).OnClick(func() {
					id := ed.draft.ID
					a.closeThemeEditor()
					if a.Store != nil {
						a.Store.DeleteCustomTheme(id, func(err error) {
							if err != nil {
								ed.statusMsg = err.Error()
								ed.statusErr = true
								bumpSignal(a.sig.revThemeDraft)
							}
						})
					}
				})
			}
			ui.Spacer()
			button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
				a.closeThemeEditor()
			})
			button(buttonPrimary, locales.ActionSave(), nil).OnClick(func() {
				a.saveThemeEditorDraft()
			})
		})
	})
}

func (a *App) chooseAndUploadWallpaper(c *ui.Context) {
	if a.PickImageFile == nil {
		return
	}
	ed := a.ensureThemeEditor()
	a.PickImageFile(func(name, contentType string, data []byte, errMsg string) {
		if errMsg != "" {
			ed.statusMsg = errMsg
			ed.statusErr = true
			bumpSignal(a.sig.revThemeDraft)
			return
		}
		if len(data) == 0 {
			return
		}
		ed.uploading = true
		ed.uploadName = name
		ed.statusMsg = ""
		ed.statusErr = false
		bumpSignal(a.sig.revThemeDraft)
		if a.Store == nil {
			ed.uploading = false
			bumpSignal(a.sig.revThemeDraft)
			return
		}
		a.Store.UploadThemeAsset(contentType, data, func(meta themes.AssetMeta, err error) {
			ed.uploading = false
			if err != nil {
				ed.statusMsg = err.Error()
				ed.statusErr = true
				bumpSignal(a.sig.revThemeDraft)
				return
			}
			bg := ed.ensureBackground()
			bg.Mode = "image"
			bg.AssetID = meta.AssetID
			bg.ImageURL = ""
			ed.bgURLSig.Set("")
			if a.wallpapers == nil {
				a.wallpapers = newWallpaperCache()
			}
			_, _ = a.wallpapers.putBytes(a.Store.ThemeAssetURL(meta.AssetID), data)
			bumpSignal(a.sig.revThemeDraft)
			bumpSignal(a.sig.revWallpaper)
		})
	})
}

func (a *App) saveThemeEditorDraft() {
	ed := a.ensureThemeEditor()
	draft := ed.draft.Clone()
	draft.Version = themes.SchemaVersion
	draft.Name = strings.TrimSpace(draft.Name)
	if draft.Name == "" {
		draft.Name = "Custom Theme"
	}
	if !ed.editingExisting {
		draft.ID = a.nextCustomThemeID(draft.Name)
	}
	if err := themes.NormalizeAndValidate(&draft); err != nil {
		ed.statusMsg = err.Error()
		ed.statusErr = true
		bumpSignal(a.sig.revThemeDraft)
		return
	}
	if a.Store == nil {
		a.closeThemeEditor()
		return
	}
	a.Store.SaveCustomTheme(draft, true, func(_ themes.Theme, err error) {
		if err != nil {
			ed.statusMsg = err.Error()
			ed.statusErr = true
			bumpSignal(a.sig.revThemeDraft)
			return
		}
		a.closeThemeEditor()
	})
}

func (a *App) importThemeFromClipboard(c *ui.Context) {
	ed := a.ensureThemeEditor()
	if a.Act == nil {
		return
	}
	raw := strings.TrimSpace(a.Act.ClipboardText())
	if raw == "" {
		ed.statusMsg = "Clipboard is empty"
		ed.statusErr = true
		bumpSignal(a.sig.revThemeDraft)
		return
	}
	var parsed themes.Theme
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		ed.statusMsg = "Invalid theme JSON"
		ed.statusErr = true
		bumpSignal(a.sig.revThemeDraft)
		return
	}
	if parsed.Name == "" {
		parsed.Name = "Imported Theme"
	}
	if parsed.ID == "" || themes.IsBuiltin(parsed.ID) {
		parsed.ID = a.nextCustomThemeID(parsed.Name)
	}
	if err := themes.NormalizeAndValidate(&parsed); err != nil {
		ed.statusMsg = err.Error()
		ed.statusErr = true
		bumpSignal(a.sig.revThemeDraft)
		return
	}
	if a.Store != nil {
		a.Store.SaveCustomTheme(parsed, true, func(_ themes.Theme, err error) {
			if err != nil {
				ed.statusMsg = err.Error()
				ed.statusErr = true
			} else {
				ed.statusMsg = locales.SettingsThemeImported()
				ed.statusErr = false
			}
			bumpSignal(a.sig.revThemeDraft)
		})
	}
}
