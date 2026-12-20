package ui

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/drm"
)

// Fixed-step row geometry for the unified DRM credential pool, mirroring
// orderfield.go so drag-to-reorder, dual-block enable/disable, spring landing,
// and keyboard shortcuts behave identically to audio quality priority.
const (
	drmOrderRow  = 50
	drmOrderGap  = 4
	drmOrderHead = 30
)

type drmCredDrag string

type drmOrderDrag struct {
	item         string
	on, off      []string
	press        string
	grabX, grabY float32
	needGrab     bool
	lastAt       ui.Point
	dragW        float32
	dragAt       *ui.Signal[ui.Point]
	box          ui.Element
	dragRow      ui.Element
	landed       string
	land         s.Transform
	landAt       time.Time
	landGen      uint64
	cancelLand   func()
}

func (d *drmOrderDrag) ensureSignals() {
	if d.dragAt == nil {
		d.dragAt = ui.NewSignal(ui.Point{})
	}
}

func (d *drmOrderDrag) setDragAt(at ui.Point) {
	if d.needGrab && d.dragRow.Valid() {
		rb := d.dragRow.Bounds()
		if rb.W > 0 {
			d.grabX = clampDragGrab(at.X-rb.X, rb.W)
			d.grabY = clampDragGrab(at.Y-rb.Y, rb.H)
		}
		d.needGrab = false
	}
	d.lastAt = at
	if d.dragAt != nil {
		d.dragAt.Set(at)
	}
}

type drmOrderBlocks struct{ onH, offTop, offH float32 }

func drmBlocksFor(n, m int) drmOrderBlocks {
	span := func(k int) float32 {
		k = max(k, 1)
		return 2*padControl + float32(k)*drmOrderRow + float32(k-1)*drmOrderGap
	}
	b := drmOrderBlocks{onH: span(n), offH: span(m)}
	b.offTop = b.onH + drmOrderHead
	return b
}

func (b drmOrderBlocks) height() float32 { return b.offTop + b.offH }

func (b drmOrderBlocks) top(inUse bool, i int) float32 {
	y := padControl + float32(i)*(drmOrderRow+drmOrderGap)
	if !inUse {
		y += b.offTop
	}
	return y
}

func (d *drmOrderDrag) settle(now time.Time, on, off []string, px, py float32) {
	use, i := where(on, off, d.item)
	d.landGen++
	d.landed, d.landAt = d.item, now
	d.land = s.Transform{X: px - d.grabX - padControl, Y: py - d.grabY - drmBlocksFor(len(on), len(off)).top(use, i)}
	d.item = ""
	d.press = ""
	d.needGrab = false
}

func placeDRMCred(on, off []string, item string, y float32) ([]string, []string) {
	other := func(v string) bool { return v == item }
	on, off = slices.DeleteFunc(slices.Clone(on), other), slices.DeleteFunc(slices.Clone(off), other)
	best, inUse, at := math.Inf(1), true, len(on)
	try := func(use bool, i int) {
		n, m := len(on), len(off)
		if use {
			n++
		} else {
			m++
		}
		mid := drmBlocksFor(n, m).top(use, i) + drmOrderRow/2
		if dist := math.Abs(float64(mid - y)); dist < best {
			best, inUse, at = dist, use, i
		}
	}
	for i := range len(on) + 1 {
		try(true, i)
	}
	for i := range len(off) + 1 {
		try(false, i)
	}
	if inUse {
		return slices.Insert(on, at, item), off
	}
	return on, slices.Insert(off, at, item)
}

func (a *App) savedDRMLists() (on, off []string) {
	return a.Store.DRM.EnabledIDs(), a.Store.DRM.DisabledIDs()
}

func (a *App) canonicalUnusedDRMIDs(on []string) []string {
	var rest []string
	for _, c := range a.Store.DRM.Credentials {
		if !slices.Contains(on, c.ID) {
			rest = append(rest, c.ID)
		}
	}
	return rest
}

func (a *App) scheduleDRMLandClear(c *ui.Context) {
	d := &a.set.drmOrder
	if d.cancelLand != nil {
		d.cancelLand()
	}
	gen := d.landGen
	d.cancelLand = c.After(orderLanding, func() {
		if d.landGen == gen {
			d.landed = ""
			a.bumpDRMDrag()
		}
	})
}

func (a *App) bumpDRMDrag() {
	if a.sig.revDRMDrag != nil {
		bumpSignal(a.sig.revDRMDrag)
	}
}

func (a *App) cancelDRMDragAt(c *ui.Context, item string, at ui.Point) {
	d := &a.set.drmOrder
	if item == "" || (d.item != item && d.landed != item) || !d.box.Valid() {
		return
	}
	d.item = item
	d.setDragAt(at)
	origin := d.box.Bounds()
	px, py := at.X-origin.X, at.Y-origin.Y
	on, off := a.savedDRMLists()
	d.settle(c.Now(), on, off, px, py)
	a.scheduleDRMLandClear(c)
	a.bumpDRMDrag()
}

// musicVideoSettings renders the Settings -> Music videos section: video
// quality controls (built-in FairPlay unlocks 1080p HEVC/HDR/multi-audio; 4K
// requires an enabled SL3000/L1 key) followed by the unified PlayReady/Widevine
// credential pool.
func (a *App) musicVideoSettings() {
	a.ensureSignals()
	cf := &a.Store.Config
	ui.DynamicOn(func() struct{ loaded, hasErr bool } {
		_ = a.sig.revConfig.Get()
		return struct{ loaded, hasErr bool }{
			loaded: cf.Values != nil,
			hasErr: cf.Err != "",
		}
	}, func(st struct{ loaded, hasErr bool }) {
		if !st.loaded {
			if st.hasErr {
				ui.Text(func() string {
					_ = a.sig.revConfig.Get()
					return locales.SettingsCouldNotRead(cf.Err)
				}).Style(s.FontSize(12.5), s.TextColor(adaptiveInk.Bad))
				return
			}
			skeletonCard().Style(s.Radius(radiusTile), s.Gap(12)).Children(func() {
				pulse := skeletonPulse()
				for i := range 4 {
					ui.Box().Key(i).Style(
						s.Height(14), s.Width(s.Percent(float32(42+9*(i%3)))),
						s.Radius(radiusInner), s.Background(adaptiveInk.Track),
						pulse,
					)
				}
			})
			return
		}
		a.mvQualityGroup()
		a.set.opening.afterGroup("music_video", func() {
			a.mvSubtitlesGroup()
			a.drmKeyPoolGroup()
			a.mvFilePathGroup()
		})
	})
}

func (a *App) mvQualityGroup() {
	all := fieldsOf("music_video")
	byKey := fieldsByKey(all)
	qField := byKey["download.music_video_quality"]
	cField := byKey["download.music_video_codec"]
	rField := byKey["download.music_video_dynamic_range"]
	aField := byKey["download.music_video_audio"]
	qualityFields := []*configField{qField, cField, rField, aField}

	ui.Column().Key("group-VideoQuality").Style(s.Gap(8)).Children(func() {
		a.groupHeading(fieldGroupLabel("VideoQuality"), qualityFields)
		settingsGroupCard("fields-VideoQuality").Children(func() {
			settingsRows(func() {
				a.mvFieldRow(qField, false, a.mvQualityHelp)
				a.mvFieldRow(cField, false, a.mvCodecHelp)
			})
			a.settingsChildren(func() bool {
				_ = a.sig.revConfig.Get()
				_ = a.sig.revDRM.Get()
				return a.mvEffectiveCodec() != "h264"
			}, func() {
				a.mvFieldRow(rField, true, a.mvRangeHelp)
			})
			ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(adaptiveInk.Line))
			a.mvFieldRow(aField, false, a.mvAudioHelp)
		})
	})
}

func (a *App) mvSubtitlesGroup() {
	byKey := fieldsByKey(fieldsOf("music_video"))
	embedField := byKey["download.music_video_embed_subtitles"]
	filesField := byKey["download.music_video_subtitle_files"]
	if embedField == nil || filesField == nil {
		return
	}
	subFields := []*configField{embedField, filesField}
	ui.Column().Key("group-MVSubtitles").Style(s.Gap(8)).Children(func() {
		a.groupHeading(fieldGroupLabel("MVSubtitles"), subFields)
		settingsGroupCard("fields-MVSubtitles").Children(func() {
			settingsRows(func() {
				a.fieldRow(embedField)
				a.fieldRow(filesField)
			})
		})
	})
}

func (a *App) mvFilePathGroup() {
	byKey := fieldsByKey(fieldsOf("music_video"))
	pField := byKey["download.music_video_path_format"]
	if pField == nil {
		return
	}
	ui.Column().Key("group-MVFileNames").Style(s.Gap(8)).Children(func() {
		a.groupHeading(fieldGroupLabel("File names"), []*configField{pField})
		settingsGroupCard("fields-MVFileNames").Children(func() {
			a.fieldRow(pField)
		})
	})
}

func (a *App) mvEffectiveQuality() string {
	raw := strings.ToLower(strings.TrimSpace(valueText(a.configVal("download.music_video_quality"))))
	if raw == "" || raw == "best" || raw == "4k" || raw == "2160p" {
		if a.Store.DRM.Capabilities.Can4K {
			return "2160p"
		}
		return "1080p"
	}
	return raw
}

func (a *App) mvEffectiveCodec() string {
	if a.mvEffectiveQuality() == "2160p" {
		return "hevc"
	}
	if strings.EqualFold(strings.TrimSpace(valueText(a.configVal("download.music_video_codec"))), "h264") {
		return "h264"
	}
	return "hevc"
}

func (a *App) mvQualityHelp() (string, bool) {
	_ = a.sig.revConfig.Get()
	_ = a.sig.revDRM.Get()
	caps := a.Store.DRM.Capabilities
	if !caps.HasEnabled {
		return locales.FieldMVQualityHelpNoKey(), false
	}
	if !caps.Can4K {
		return locales.FieldMVQualityHelpNo4K(), false
	}
	return locales.FieldMVQualityHelp(), false
}

func (a *App) mvCodecHelp() (string, bool) {
	_ = a.sig.revConfig.Get()
	_ = a.sig.revDRM.Get()
	if a.mvEffectiveQuality() == "2160p" {
		return locales.FieldMVCodecHelp4K(), false
	}
	if a.mvEffectiveCodec() == "h264" {
		return locales.FieldMVCodecHelpH264(), false
	}
	return locales.FieldMVCodecHelpHEVC(), false
}

func (a *App) mvRangeHelp() (string, bool) {
	_ = a.sig.revConfig.Get()
	_ = a.sig.revDRM.Get()
	switch strings.ToLower(valueText(a.configVal("download.music_video_dynamic_range"))) {
	case "dv":
		return locales.FieldMVRangeHelpDV(), false
	case "sdr":
		return locales.FieldMVRangeHelpSDR(), false
	default:
		return locales.FieldMVRangeHelpHDR(), false
	}
}

func (a *App) mvAudioHelp() (string, bool) {
	_ = a.sig.revConfig.Get()
	_ = a.sig.revDRM.Get()
	switch strings.ToLower(strings.TrimSpace(valueText(a.configVal("download.music_video_audio")))) {
	case "atmos":
		return locales.FieldMVAudioHelpAtmos(), false
	case "ac3":
		return locales.FieldMVAudioHelpAC3(), false
	default:
		return locales.FieldMVAudioHelpAAC(), false
	}
}

// mvFieldRow renders one music-video setting row with fixed height (zero
// vertical jitter when keys are enabled/disabled) and dynamic help copy.
func (a *App) mvFieldRow(f *configField, child bool, helpFn func() (string, bool)) {
	if f == nil {
		return
	}
	c := ui.Current()
	a.set.edit.init()
	cf := &a.Store.Config
	lockedBy := func() string {
		_ = a.sig.revConfig.Get()
		return cf.LockedBy(f.key)
	}
	off := a.controlOff(f)

	ui.Column().Key(f.key).Style(
		s.Gap(6), s.Padding(8, 0), s.MinHeight(settingsHelpHeight), s.Justify(s.Center),
	).Children(func() {
		ui.Row().Style(s.Gap(12), s.Align(s.Center)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2), settingsLabelOpacity(off)).Children(func() {
				ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
					lbl := ui.Text(f.Label()).Style(s.FontSize(13), s.FontWeight(600), s.NoShrink(true))
					if child {
						lbl.Style(childLabel())
					}
					ui.DynamicOn(lockedBy, func(src string) {
						if src != "" {
							lockChip(src)
						}
					})
					ui.Show(func() bool {
						_ = a.sig.revConfig.Get()
						since, ok := cf.SavingFor(f.key, c.Now())
						if !ok {
							return false
						}
						return a.waited(true, c.Now().Add(-since))
					}, func() {
						ui.Text(locales.FieldSaving()).Style(s.FontSize(11.5), s.TextColor(adaptiveInk.Faint), s.NoShrink(true))
					})
				})
				ui.Show(func() bool {
					txt, _ := helpFn()
					return txt != ""
				}, func() {
					ui.Text(func() string {
						txt, _ := helpFn()
						return txt
					}).TooltipTruncated().Style(
						s.FontSize(12), s.SingleLine(true), s.Ellipsis("…"),
						s.TextColor(func() s.Color {
							_, warn := helpFn()
							if warn {
								return adaptiveInk.Warn
							}
							return adaptiveInk.Muted
						}),
					)
				})
			})
			a.fieldControl(f, off)
		})
		errMsg := func() string {
			_ = a.sig.revConfig.Get()
			return cf.Failed[f.key]
		}
		ui.Show(func() bool { return errMsg() != "" }, func() {
			ui.Text(errMsg).Style(s.FontSize(12), s.TextColor(adaptiveInk.Bad), s.LineHeight(1.45), a.revealMotion())
		})
	})
}

func (a *App) drmKeyPoolGroup() {
	ui.Column().Key("group-DRMKeys").Style(s.Gap(8)).Children(func() {
		ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
			settingsHeading(locales.FieldGroupDRMKeys())
			ui.Text(func() string {
				_ = a.sig.revDRM.Get()
				capMax := a.Store.DRM.MaxCredentials
				if capMax <= 0 {
					capMax = drm.MaxCredentials
				}
				return fmt.Sprintf("%d/%d", len(a.Store.DRM.Credentials), capMax)
			}).Style(s.Font(MonoFont), s.FontSize(11.5), s.FontFeatures("tnum"), s.TextColor(adaptiveInk.Faint), s.NoShrink(true))
			ui.Box().Style(s.Grow(1))
			ui.Text(locales.DrmPoolPrivacyHint()).TooltipTruncated().Style(
				s.FontSize(11.5), s.TextColor(adaptiveInk.Faint),
				s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0),
			)
		})

		settingsGroupCard("fields-drm-pool").Style(s.Padding(12, padCard, 14, padCard), s.Gap(10)).Children(func() {
			ui.DynamicOn(func() bool {
				_ = a.sig.revDRM.Get()
				return len(a.Store.DRM.Credentials) > 0
			}, func(hasAny bool) {
				if !hasAny {
					a.drmPoolEmptyRow()
					ui.Show(func() bool {
						_ = a.sig.revDRM.Get()
						return a.Store.DRM.Err != ""
					}, func() {
						ui.Text(func() string {
							_ = a.sig.revDRM.Get()
							return a.Store.DRM.Err
						}).Style(s.FontSize(12), s.TextColor(adaptiveInk.Bad), s.LineHeight(1.45), a.revealMotion())
					})
					return
				}
				a.drmPoolHeaderRow()
				ui.Show(func() bool {
					_ = a.sig.revDRM.Get()
					return a.Store.DRM.Err != ""
				}, func() {
					ui.Text(func() string {
						_ = a.sig.revDRM.Get()
						return a.Store.DRM.Err
					}).Style(s.FontSize(12), s.TextColor(adaptiveInk.Bad), s.LineHeight(1.45), a.revealMotion())
				})
				a.drmOrderField()
			})
		})
	})
}

func (a *App) drmPoolHeaderRow() {
	type headKey struct {
		count     int
		maxCount  int
		importing bool
		verifying bool
		canPick   bool
	}
	ui.DynamicOn(func() headKey {
		_ = a.sig.revDRM.Get()
		maxN := a.Store.DRM.MaxCredentials
		if maxN <= 0 {
			maxN = drm.MaxCredentials
		}
		return headKey{
			count:     len(a.Store.DRM.Credentials),
			maxCount:  maxN,
			importing: a.Store.DRM.Importing,
			verifying: a.Store.DRM.VerifyingAll,
			canPick:   a.PickDRMFile != nil,
		}
	}, func(hk headKey) {
		importLbl := locales.DrmPoolImport()
		if hk.importing {
			importLbl = locales.DrmPoolImporting()
		} else if hk.count >= hk.maxCount {
			importLbl = locales.DrmPoolLimitReached()
		}
		importOff := hk.importing || hk.count >= hk.maxCount || !hk.canPick
		ui.Row().Style(s.Gap(10), s.Align(s.Center)).Children(func() {
			buttonRooms(buttonPlain, importLbl, icPlus, importOff,
				locales.DrmPoolImport(), locales.DrmPoolImporting(), locales.DrmPoolLimitReached(),
			).Key("drm-import-btn").Style(s.Height(30)).OnClick(func() {
				if importOff {
					return
				}
				a.pickAndImportDRM()
			})
			if hk.count > 0 {
				ui.Text(locales.DrmPoolOrderHint()).TooltipTruncated().Style(
					s.FontSize(12), s.TextColor(adaptiveInk.Muted),
					s.Grow(1), s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"),
				)
				verLbl := locales.DrmPoolVerifyAll()
				if hk.verifying {
					verLbl = locales.DrmPoolVerifying()
				}
				buttonRooms(buttonGhost, verLbl, nil, hk.verifying,
					locales.DrmPoolVerifyAll(), locales.DrmPoolVerifying(),
				).Key("drm-verify-all-btn").Style(s.Height(30)).OnClick(func() {
					if !hk.verifying {
						a.Store.VerifyAllDRMCredentials()
						a.Sync()
					}
				})
			}
		})
	})
}

func (a *App) drmPoolEmptyRow() {
	type emptyKey struct {
		importing bool
		canPick   bool
	}
	ui.Row().Key("drm-pool-empty").Style(s.Gap(12), s.Align(s.Center), s.Padding(2, 0)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Text(locales.DrmPoolEmptyTitle()).Style(s.FontSize(13), s.FontWeight(600), s.SingleLine(true))
			ui.Text(locales.DrmPoolEmptyHelp()).TooltipTruncated().Style(
				s.FontSize(12), s.TextColor(adaptiveInk.Muted), s.SingleLine(true), s.Ellipsis("…"),
			)
		})
		ui.DynamicOn(func() emptyKey {
			_ = a.sig.revDRM.Get()
			return emptyKey{
				importing: a.Store.DRM.Importing,
				canPick:   a.PickDRMFile != nil,
			}
		}, func(ek emptyKey) {
			lbl := locales.DrmPoolImport()
			if ek.importing {
				lbl = locales.DrmPoolImporting()
			}
			off := ek.importing || !ek.canPick
			buttonRooms(buttonPlain, lbl, icPlus, off,
				locales.DrmPoolImport(), locales.DrmPoolImporting(),
			).Key("drm-import-empty-btn").Style(s.Height(30), s.NoShrink(true)).OnClick(func() {
				if !off {
					a.pickAndImportDRM()
				}
			})
		})
	})
}

func (a *App) pickAndImportDRM() {
	if a.PickDRMFile == nil {
		return
	}
	a.PickDRMFile(func(name string, data []byte, errMsg string) {
		if errMsg != "" {
			a.Store.DRM.Err = errMsg
			a.Sync()
			return
		}
		if len(data) == 0 {
			return
		}
		a.Store.ImportDRMCredential(name, data, true, nil)
		a.Sync()
	})
}

// drmOrderField renders the unified PlayReady/Widevine credential list in two
// blocks (Enabled / In use above, Not used below), matching orderfield.go's
// exact drag-and-drop, spring landing, dashed slot, and keyboard physics.
func (a *App) drmOrderField() {
	c := ui.Current()
	d := &a.set.drmOrder
	d.ensureSignals()

	curLists := func() (on, off []string) {
		_ = a.sig.revDRM.Get()
		_ = a.sig.revDRMDrag.Get()
		if d.item != "" {
			return d.on, d.off
		}
		return a.savedDRMLists()
	}
	blocks := func() drmOrderBlocks {
		on, off := curLists()
		return drmBlocksFor(len(on), len(off))
	}

	ui.OnCleanup(func() {
		if d.cancelLand != nil {
			d.cancelLand()
			d.cancelLand = nil
		}
	})
	scheduleLandClear := func() {
		a.scheduleDRMLandClear(c)
	}

	boxH := ui.AnimateTo(func() float32 { return blocks().height() }, orderMotion)
	box := ui.Box().Key("drm-pool-order").Ref(&d.box).FocusGroup(ui.Vertical).Style(
		s.Height(func() s.Length { return s.Px(snapAnimatedHeight(c, boxH.Get(), boxH.Target())) }),
	)

	place := func(on, off []string, item string, y float32) ([]string, []string) {
		nextOn, _ := placeDRMCred(on, off, item, y)
		return nextOn, a.canonicalUnusedDRMIDs(nextOn)
	}

	box.OnDragMove(func(v drmCredDrag, at ui.Point) {
		if string(v) != d.item {
			return
		}
		d.setDragAt(at)
		origin := box.Bounds()
		py := at.Y - origin.Y
		nextOn, nextOff := place(d.on, d.off, d.item, py-d.grabY+drmOrderRow/2)
		if !slices.Equal(nextOn, d.on) || !slices.Equal(nextOff, d.off) {
			d.on, d.off = nextOn, nextOff
			a.bumpDRMDrag()
		}
	})
	box.OnDrop(func(v drmCredDrag, at ui.Point) {
		item := string(v)
		if item == "" || (d.item != item && d.landed != item) {
			return
		}
		d.item = item
		d.setDragAt(at)
		origin := box.Bounds()
		px, py := at.X-origin.X, at.Y-origin.Y
		d.on, d.off = place(d.on, d.off, item, py-d.grabY+drmOrderRow/2)
		on, off := d.on, d.off
		d.settle(c.Now(), on, off, px, py)
		scheduleLandClear()
		saved, _ := a.savedDRMLists()
		if !slices.Equal(on, saved) {
			a.Store.SetDRMOrder(slices.Clone(on))
		}
		a.bumpDRMDrag()
		a.Sync()
	})

	box.Children(func() {
		// Dashed drop target when the enabled list is empty (min = 0).
		ui.Show(func() bool {
			on, _ := curLists()
			return len(on) == 0
		}, func() {
			ui.Box().Key("drm-used-empty").Style(
				s.Position(s.Absolute), s.Top(padControl),
				s.Left(padControl), s.Right(padControl), s.Height(drmOrderRow),
				s.Radius(radiusControl), s.BorderWidth(1), s.BorderStyle(s.Dashed), s.BorderColor(adaptiveInk.Line2),
			).PassThrough(true)
		})

		ui.Text(locales.FieldNotUsed()).Key("drm-not-used").Style(
			s.FontSize(12), s.FontWeight(600), s.TextColor(adaptiveInk.Muted),
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(blocks().onH + 9) }),
			s.Left(0),
			ui.Animate(orderSlide),
		)

		ui.Show(func() bool {
			_, off := curLists()
			return len(off) == 0
		}, func() {
			ui.Box().Key("drm-unused-empty").Style(
				s.Position(s.Absolute), s.Top(func() s.Length { return s.Px(blocks().offTop + padControl) }),
				s.Left(padControl), s.Right(padControl), s.Height(drmOrderRow),
				s.Radius(radiusControl), s.BorderWidth(1), s.BorderStyle(s.Dashed), s.BorderColor(adaptiveInk.Line2),
			).PassThrough(true)
		})

		// Keep every credential row mounted by its stable ID across reorders.
		ui.For(func() []string {
			_ = a.sig.revDRM.Get()
			ids := make([]string, len(a.Store.DRM.Credentials))
			for i, cred := range a.Store.DRM.Credentials {
				ids[i] = cred.ID
			}
			// Keep a deterministic mount key order sorted by ID so MyGo never
			// remounts rows when priority order changes.
			slices.Sort(ids)
			return ids
		}, func(id string) string { return id }, func(id string) {
			a.drmCredRow(box, id, curLists, scheduleLandClear)
		})

		ui.Show(func() bool {
			_ = a.sig.revDRM.Get()
			_ = a.sig.revDRMDrag.Get()
			return d.item != ""
		}, func() {
			ui.Box().Key("drm-slot").Style(
				s.Position(s.Absolute),
				s.Top(func() s.Length {
					_ = a.sig.revDRM.Get()
					_ = a.sig.revDRMDrag.Get()
					if d.item == "" {
						return s.Px(0)
					}
					use, i := where(d.on, d.off, d.item)
					return s.Px(drmBlocksFor(len(d.on), len(d.off)).top(use, i))
				}),
				s.Left(padControl), s.Right(padControl), s.Height(drmOrderRow),
				s.Radius(radiusControl), s.Background(adaptiveInk.AccentSoft),
				s.BorderWidth(1.5), s.BorderColor(adaptiveInk.Accent), s.BorderStyle(s.Dashed),
				ui.Animate(orderSlide),
			).PassThrough(true)
		})
	})
}

func (a *App) drmCredRow(
	box ui.Element,
	id string,
	curLists func() ([]string, []string),
	scheduleLandClear func(),
) {
	c := ui.Current()
	d := &a.set.drmOrder
	credOf := func() drm.Credential {
		_ = a.sig.revDRM.Get()
		if cr := a.Store.DRM.ByID(id); cr != nil {
			return *cr
		}
		return drm.Credential{ID: id}
	}
	pos := func() (use bool, i int, on, off []string) {
		on, off = curLists()
		use, i = where(on, off, id)
		return use, i, on, off
	}
	targetTop := func() float32 {
		use, i, on, off := pos()
		return drmBlocksFor(len(on), len(off)).top(use, i)
	}

	animX := ui.NewAnimated(0, orderMotion)
	animY := ui.NewAnimated(0, orderMotion)
	prevTop := ui.Untrack(targetTop)
	var seenLandGen uint64
	type rowAnimState struct {
		top     float32
		landGen uint64
		dragged bool
	}
	ui.Watch(func() rowAnimState {
		top := targetTop()
		var gen uint64
		if d.landed == id {
			gen = d.landGen
		}
		return rowAnimState{top: top, landGen: gen, dragged: d.item == id}
	}, func(st, _ rowAnimState) {
		switch {
		case st.landGen != 0 && st.landGen != seenLandGen:
			seenLandGen = st.landGen
			prevTop = st.top
			animX.Jump(d.land.X)
			animY.Jump(d.land.Y)
			animX.Set(0)
			animY.Set(0)
		case st.dragged:
			prevTop = st.top
			animX.Jump(0)
			animY.Jump(0)
		case st.top != prevTop:
			delta := (prevTop + animY.Peek()) - st.top
			prevTop = st.top
			animY.Jump(delta)
			animY.Set(0)
		}
	})

	row := ui.Row().Key("drm-row-"+id).Focusable().
		Label(func() string { return credOf().Name }).
		Description(moveHint()).
		Value(func() string {
			use, i, on, _ := pos()
			if use {
				return locales.FieldOrderInUse(i+1, len(on))
			}
			return locales.FieldNotUsed()
		}).
		Style(
			s.Position(s.Absolute),
			s.Top(func() s.Length { return s.Px(targetTop()) }),
			s.Left(padControl), s.Right(padControl), s.Height(drmOrderRow),
			s.Padding(0, 12), s.Gap(10), s.Radius(radiusControl),
			s.Align(s.Center), s.Background(func() s.Color {
				if use, _, _, _ := pos(); use {
					return adaptiveInk.Raise2
				}
				return s.Transparent
			}),
			s.Cursor(s.CursorGrab),
			s.ZIndex(func() int {
				_ = a.sig.revDRM.Get()
				_ = a.sig.revDRMDrag.Get()
				if d.landed == id && c.Now().Sub(d.landAt) < orderLanding {
					return 2
				}
				return 1
			}),
			ui.LiveOpacity(func() float32 {
				_ = a.sig.revDRMDrag.Get()
				if d.item == id {
					return 0
				}
				return 1
			}),
			ui.LivePose(ui.AnimatedPose{X: animX, Y: animY}),
			s.Dynamic(func() s.Attr {
				_ = a.sig.revDRMDrag.Get()
				if d.item == "" {
					return s.Hover(s.Background(adaptiveInk.Track))
				}
				return s.Of()
			}),
			ui.Animate(orderColor),
		).Drag(drmCredDrag(id))

	row.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			d.press, d.grabX, d.grabY = id, ev.X, ev.Y
			d.lastAt = ev.Window
		case ui.PointerRelease:
			if d.press == id && d.item == "" {
				d.press = ""
			}
		}
	})
	row.OnDragging(func(dragging bool) {
		switch {
		case dragging && d.item == "":
			on, off := a.savedDRMLists()
			d.item, d.on, d.off, d.landed = id, slices.Clone(on), slices.Clone(off), ""
			d.dragRow = row
			rb := row.Bounds()
			d.dragW = rb.W
			if d.press != id {
				d.needGrab = true
				d.grabX, d.grabY = rb.W/2, drmOrderRow/2
				if d.grabX <= 0 {
					d.grabX = drmOrderRow
				}
				d.lastAt = ui.Point{X: rb.X + d.grabX, Y: rb.Y + d.grabY}
			} else {
				d.needGrab = false
			}
			if d.dragAt != nil {
				d.dragAt.Set(d.lastAt)
			}
			a.bumpDRMDrag()
		case !dragging && d.item == id:
			origin := box.Bounds()
			px, py := d.lastAt.X-origin.X, d.lastAt.Y-origin.Y
			on, off := a.savedDRMLists()
			d.settle(c.Now(), on, off, px, py)
			scheduleLandClear()
			a.bumpDRMDrag()
		}
	})
	row.OnDragMissed(func(at ui.Point) {
		a.cancelDRMDragAt(c, id, at)
	})
	for _, mv := range []struct {
		key ui.Key
		by  int
	}{{ui.KeyUp, -1}, {ui.KeyDown, 1}} {
		by := mv.by
		row.OnShortcut(ui.Alt, mv.key, func() {
			if d.item != "" {
				return
			}
			on, off := a.savedDRMLists()
			if next, _, ok := moveCodec(on, off, id, by, 0); ok {
				a.Store.SetDRMOrder(next)
				a.Sync()
			}
		})
	}

	row.Children(func() {
		// Rank number (same as codecRow).
		ui.Text(func() string {
			use, i, _, _ := pos()
			if !use {
				return ""
			}
			return strconv.Itoa(i + 1)
		}).Style(
			s.Font(MonoFont), s.FontSize(11.5), s.FontWeight(500),
			s.FontFeatures("tnum"), s.SingleLine(true),
			s.TextColor(adaptiveInk.Accent), s.Width(14),
		)

		// Center 2-line body: device name + protocol/level on line 1, verification status + tier + latency on line 2.
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(7), s.Align(s.Center), s.MinWidth(0)).Children(func() {
				ui.Box().Style(
					s.Width(6), s.Height(6), s.Radius(3), s.NoShrink(true),
					s.Background(func() s.Color {
						return drmStatusColor(credOf(), a.isDRMVerifying(id))
					}),
				)
				ui.Text(func() string { return credOf().Name }).TooltipTruncated().Style(
					s.FontSize(12.5), s.FontWeight(550),
					s.TextColor(func() s.Color {
						if use, _, _, _ := pos(); use && credOf().Status != drm.StatusRejected {
							return adaptiveInk.Fg
						}
						return adaptiveInk.Muted
					}),
					s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"),
				)
				ui.Text(func() string {
					return drmKindTag(credOf())
				}).Style(
					s.Font(MonoFont), s.FontSize(10.5), s.FontFeatures("tnum"),
					s.TextColor(adaptiveInk.Faint), s.NoShrink(true), s.SingleLine(true),
				)
			})
			ui.Text(func() string {
				return drmSubtitle(credOf(), a.isDRMVerifying(id))
			}).TooltipTruncated().Style(
				s.FontSize(11.5), s.SingleLine(true), s.Ellipsis("…"),
				s.TextColor(func() s.Color {
					if c := credOf(); c.Status == drm.StatusRejected && !c.VerifyIncomplete && !a.isDRMVerifying(id) {
						return adaptiveInk.Bad
					}
					return adaptiveInk.Faint
				}),
			)
		})

		// Up / Down arrows when enabled and >1 enabled keys (identical to codecRow).
		ui.Show(func() bool {
			use, _, on, _ := pos()
			return use && len(on) > 1
		}, func() {
			moveBtn := func(key, lbl string, ic *ui.SVG, by int, disabledFn func() bool) {
				b := ui.ButtonBase().Key(key).Label(lbl).Tooltip(lbl).Disabled(disabledFn).DimDisabled(false).Style(
					s.Width(22), s.Height(22), s.Radius(radiusInner),
					s.Align(s.Center), s.Justify(s.Center),
					ui.LiveOpacity(func() float32 {
						if disabledFn() {
							return 0.3
						}
						return 1
					}),
					s.Dynamic(func() s.Attr {
						if disabledFn() {
							return s.Of()
						}
						return s.Of(s.Cursor(s.CursorPointer), s.Hover(s.Background(adaptiveInk.Track)))
					}),
				)
				b.OnClick(func() {
					if disabledFn() {
						return
					}
					on, off := a.savedDRMLists()
					if next, _, ok := moveCodec(on, off, id, by, 0); ok {
						a.Store.SetDRMOrder(next)
						a.Sync()
					}
				})
				b.Children(func() {
					ui.Icon(ic).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
				})
			}
			moveBtn("drm-up-"+id, locales.FieldOrderMoveUp(credOf().Name), icChevronUp, -1, func() bool {
				_, i, _, _ := pos()
				return i == 0
			})
			moveBtn("drm-down-"+id, locales.FieldOrderMoveDown(credOf().Name), icChevron, 1, func() bool {
				_, i, on, _ := pos()
				return i == len(on)-1
			})
		})

		// Verify single credential.
		verOff := func() bool { return a.isDRMVerifying(id) }
		verLbl := func() string { return locales.DrmActionVerify(credOf().Name) }
		verBtn := ui.ButtonBase().Key("drm-verify-"+id).Label(verLbl).Tooltip(verLbl).Disabled(verOff).DimDisabled(false).Style(
			s.Width(22), s.Height(22), s.Radius(radiusInner),
			s.Align(s.Center), s.Justify(s.Center),
			ui.LiveOpacity(func() float32 {
				if verOff() {
					return 0.35
				}
				return 1
			}),
			s.Dynamic(func() s.Attr {
				if verOff() {
					return s.Of()
				}
				return s.Of(s.Cursor(s.CursorPointer), s.Hover(s.Background(adaptiveInk.Track)))
			}),
		)
		verBtn.OnClick(func() {
			if !verOff() {
				a.Store.VerifyDRMCredential(id)
				a.Sync()
			}
		})
		verBtn.Children(func() {
			ui.Icon(icSync).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
		})

		// Enable / disable toggle (identical to codecRow's icMinus / icPlus, with min = 0).
		togLbl := func() string {
			use, _, _, _ := pos()
			if use {
				return locales.FieldOrderDisable(credOf().Name)
			}
			return locales.FieldOrderEnable(credOf().Name)
		}
		tog := ui.ButtonBase().Key("drm-toggle-"+id).Label(togLbl).Tooltip(togLbl).Style(
			s.Width(22), s.Height(22), s.Radius(radiusInner),
			s.Align(s.Center), s.Justify(s.Center),
			s.Cursor(s.CursorPointer), s.Hover(s.Background(adaptiveInk.Track)),
		)
		tog.OnClick(func() {
			use, _, on, _ := pos()
			if use {
				next := slices.DeleteFunc(slices.Clone(on), func(x string) bool { return x == id })
				a.Store.SetDRMOrder(next)
			} else {
				next := append(slices.Clone(on), id)
				a.Store.SetDRMOrder(next)
			}
			a.Sync()
		})
		tog.Children(func() {
			ui.Icon(func() *ui.SVG {
				use, _, _, _ := pos()
				if use {
					return icMinus
				}
				return icPlus
			}).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
		})

		// Remove credential.
		delLbl := func() string { return locales.DrmActionRemove(credOf().Name) }
		del := ui.ButtonBase().Key("drm-remove-"+id).Label(delLbl).Tooltip(delLbl).Style(
			s.Width(22), s.Height(22), s.Radius(radiusInner),
			s.Align(s.Center), s.Justify(s.Center),
			s.Cursor(s.CursorPointer), s.Hover(s.Background(adaptiveInk.Track)),
		)
		del.OnClick(func() {
			a.Store.DeleteDRMCredential(id)
			a.Sync()
		})
		del.Children(func() {
			ui.Icon(icTrash).Style(s.FontSize(12), s.TextColor(adaptiveInk.Muted))
		})

		ui.Icon(icGrip).Style(s.FontSize(13), s.TextColor(adaptiveInk.Faint))
	})
}

func (a *App) bindDRMOrderRoot(root ui.Element) {
	c := ui.Current()
	d := &a.set.drmOrder
	d.ensureSignals()
	root.OnDragMove(func(v drmCredDrag, at ui.Point) {
		if string(v) != d.item {
			return
		}
		d.setDragAt(at)
	})
	root.OnDrop(func(v drmCredDrag, at ui.Point) {
		a.cancelDRMDragAt(c, string(v), at)
	})
}

func (a *App) drmDragGhost() {
	d := &a.set.drmOrder
	d.ensureSignals()
	ui.Show(func() bool {
		_ = a.sig.revDRM.Get()
		_ = a.sig.revDRMDrag.Get()
		return d.item != ""
	}, func() {
		pos := func() (id string, use bool, i int) {
			_ = a.sig.revDRM.Get()
			_ = a.sig.revDRMDrag.Get()
			id = d.item
			use, i = where(d.on, d.off, id)
			return id, use, i
		}
		credOf := func() drm.Credential {
			_ = a.sig.revDRM.Get()
			_ = a.sig.revDRMDrag.Get()
			if cr := a.Store.DRM.ByID(d.item); cr != nil {
				return *cr
			}
			return drm.Credential{ID: d.item, Name: d.item}
		}
		ui.Row().Key("drm-drag-ghost").IgnoreInput(true).Style(
			s.Position(s.Absolute), s.Top(0), s.Left(0),
			s.Width(func() s.Length {
				_ = a.sig.revDRMDrag.Get()
				return s.Px(d.dragW)
			}),
			s.Height(drmOrderRow),
			s.Padding(0, 12), s.Gap(10), s.Radius(radiusControl),
			s.Align(s.Center), s.Background(adaptiveInk.Raise2),
			s.BorderWidth(1), s.BorderColor(adaptiveInk.Line2),
			s.Shadow(s.BoxShadow{X: 0, Y: 12, Blur: 32, Spread: 0, Color: s.RGBA(0, 0, 0, 0.35)}),
			s.Opacity(0.85),
			s.ZIndex(50),
			ui.LivePose(func() s.Transform {
				p := d.dragAt.Get()
				return s.Transform{X: p.X - d.grabX, Y: p.Y - d.grabY}
			}),
		).Children(func() {
			ui.Text(func() string {
				_, use, i := pos()
				if !use {
					return ""
				}
				return strconv.Itoa(i + 1)
			}).Style(
				s.Font(MonoFont), s.FontSize(11.5), s.FontWeight(500),
				s.FontFeatures("tnum"), s.SingleLine(true),
				s.TextColor(adaptiveInk.Accent), s.Width(14),
			)
			ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
				ui.Row().Style(s.Gap(7), s.Align(s.Center)).Children(func() {
					ui.Text(func() string { return credOf().Name }).Style(
						s.FontSize(12.5), s.FontWeight(550), s.TextColor(adaptiveInk.Fg),
						s.Shrink(1), s.MinWidth(0), s.SingleLine(true), s.Ellipsis("…"),
					)
					ui.Text(func() string { return drmKindTag(credOf()) }).Style(
						s.Font(MonoFont), s.FontSize(10.5), s.FontFeatures("tnum"),
						s.TextColor(adaptiveInk.Faint), s.NoShrink(true),
					)
				})
				ui.Text(func() string { return drmSubtitle(credOf(), false) }).Style(
					s.FontSize(11.5), s.TextColor(adaptiveInk.Faint), s.SingleLine(true), s.Ellipsis("…"),
				)
			})
			ui.Icon(icGrip).Style(s.FontSize(13), s.TextColor(adaptiveInk.Faint))
		})
	})
}

func (a *App) isDRMVerifying(id string) bool {
	_ = a.sig.revDRM.Get()
	return a.Store.DRM.VerifyingAll || a.Store.DRM.Verifying[id]
}

func drmKindTag(c drm.Credential) string {
	kind := "Widevine"
	if c.Kind == drm.KindPlayReady {
		kind = "PlayReady"
	}
	if c.SecurityLevel != "" {
		return kind + " · " + c.SecurityLevel
	}
	return kind
}

func drmStatusColor(c drm.Credential, verifying bool) s.Color {
	if verifying {
		return adaptiveInk.Muted
	}
	if c.VerifyIncomplete {
		return adaptiveInk.Warn
	}
	switch c.Status {
	case drm.StatusVerified:
		return adaptiveInk.OK
	case drm.StatusRejected:
		return adaptiveInk.Bad
	case drm.StatusError:
		return adaptiveInk.Warn
	default:
		return adaptiveInk.Warn
	}
}

func drmSubtitle(c drm.Credential, verifying bool) string {
	if verifying {
		return locales.DrmPoolVerifying()
	}
	if c.VerifyIncomplete {
		return locales.DrmStatusIncomplete()
	}
	withLatency := func(text string) string {
		if c.VerifyLatencyMS > 0 {
			return fmt.Sprintf("%s · %d ms", text, c.VerifyLatencyMS)
		}
		return text
	}
	switch c.Status {
	case drm.StatusVerified:
		if c.VerifyDetail == "4K tier rejected; verified up to 1080p" {
			return withLatency(locales.DrmDetailCapped1080p())
		}
		tier := locales.DrmStatus1080p()
		if c.MaxQuality == drm.Quality2160p {
			tier = locales.DrmStatus4K()
		}
		return withLatency(locales.DrmDetailAppleOK() + " · " + tier)
	case drm.StatusRejected:
		if code := strings.TrimSpace(c.VerifyErrorCode); code != "" {
			return fmt.Sprintf("%s (%s)", locales.DrmStatusRejected(), code)
		}
		if errMsg := strings.TrimSpace(c.VerifyError); errMsg != "" {
			return errMsg
		}
		return locales.DrmStatusRejected()
	case drm.StatusError:
		if errMsg := strings.TrimSpace(c.VerifyError); errMsg != "" {
			return locales.DrmStatusError() + " · " + errMsg
		}
		return locales.DrmStatusError()
	default:
		return locales.DrmStatusLocalOnly() + " · " + localizeDRMDetail(c.VerifyDetail, c.Kind)
	}
}

func localizeDRMDetail(raw string, kind drm.Kind) string {
	switch raw {
	case "", "Microsoft root chain verified":
		if raw == "" && kind == drm.KindWidevine {
			return locales.DrmDetailWVDKeyPair()
		}
		return locales.DrmDetailPRChain()
	case "WVD v2 key pair verified":
		return locales.DrmDetailWVDKeyPair()
	case "Apple license verified":
		return locales.DrmDetailAppleOK()
	case "4K tier rejected; verified up to 1080p":
		return locales.DrmDetailCapped1080p()
	default:
		return raw
	}
}
