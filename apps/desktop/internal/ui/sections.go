package ui

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// backendSection is one of the backend's sections in Settings: what was
// fixed at startup, its fields and its actions. Its state is its tile on
// the status board above.
func (a *App) backendSection(k *Tokens, id string) {
	switch id {
	case "account":
		a.accountSession(k)
	case "hooks":
		a.hookList(k)
	}
	a.facts(k, id)
	a.sectionFields(k, id)
	switch id {
	case "library_sync":
		a.syncAccounts(k)
	case "server":
		a.configFile(k)
	}
}

// unfieldedLabel names the keys Settings sets outside configFields.
func unfieldedLabel(key string) string {
	if key == "wrapper.address" {
		return locales.SettingsWrapperAddressLabel()
	}
	return ""
}

// pendingLabels are the labels of the keys in pending, in its order; a key
// with no label keeps its dotted name.
func pendingLabels(pending []string) []string {
	out := make([]string, 0, len(pending))
	for _, key := range pending {
		label := key
		if l := unfieldedLabel(key); l != "" {
			label = l
		}
		for i := range configFields {
			if configFields[i].key == key {
				label = configFields[i].Label()
			}
		}
		out = append(out, label)
	}
	return out
}

type sectionFieldsKey struct {
	loaded bool
	hasErr bool
	hidden uint64
}

// sectionFields are the section's fields: those of no group first, then a
// card per group under its name.
func (a *App) sectionFields(k *Tokens, id string) {
	cf := &a.Store.Config
	allFields := fieldsOf(id)
	if len(allFields) == 0 {
		return
	}
	ui.DynamicOn(func() sectionFieldsKey {
		_ = a.sig.rev.Get()
		var mask uint64
		for i, f := range allFields {
			if i < 64 && a.fieldHidden(f) {
				mask |= 1 << uint(i)
			}
		}
		return sectionFieldsKey{
			loaded: cf.Values != nil,
			hasErr: cf.Err != "",
			hidden: mask,
		}
	}, func(key sectionFieldsKey) {
		var fields []*configField
		for i, f := range allFields {
			if i < 64 && key.hidden&(1<<uint(i)) != 0 {
				continue
			}
			fields = append(fields, f)
		}
		if len(fields) == 0 {
			return
		}
		if !key.loaded {
			if key.hasErr {
				ui.Text(func() string {
					_ = a.sig.rev.Get()
					return locales.SettingsCouldNotRead(cf.Err)
				}).Style(style.FontSize(12.5), style.TextColor(k.Bad))
				return
			}
			card(k).Style(style.Gap(12)).Children(func() {
				pulse := ui.Loop(1400*time.Millisecond, ui.Bounce(ui.EaseInOut))
				for i := range min(len(fields), 6) {
					ui.Box().Key(i).Style(
						style.Height(14), style.Width(style.Percent(float32(40+9*(i%3)))),
						style.Radius(radiusInner), style.Background(k.Track),
						ui.LiveOpacity(func() float32 { return 0.55 + 0.45*pulse.Get() }),
					)
				}
			})
			return
		}
		var groups []string
		for _, f := range fields {
			if f.group != "" && !containsString(groups, f.group) {
				groups = append(groups, f.group)
			}
		}
		for _, g := range append([]string{""}, groups...) {
			var in []*configField
			for _, f := range fields {
				if f.group == g {
					in = append(in, f)
				}
			}
			if len(in) == 0 {
				continue
			}
			if g != "" {
				label(k, fieldGroupLabel(g)).Style(style.Padding(6, 0, 0, 0))
			}
			ui.Column().Key("fields-"+g).Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(k.Raise)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
				for _, f := range in {
					a.fieldRow(k, f)
				}
			})
		}
	})
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// fact is a value fixed while the backend runs: from its config.yaml,
// built in, or neither, as its version.
type fact struct {
	label, value string
	from         factSource
	mono         bool
}

type factSource int

const (
	fromConfig factSource = iota
	fromBuild
	fromRun
)

// facts are the section's startup values. A value the backend did not
// report is left out rather than shown as a dash.
func (a *App) facts(k *Tokens, id string) {
	if id != "jobs" && id != "server" {
		return
	}
	ui.Dynamic(func() {
		_ = a.sig.rev.Get()
		sv := &a.Store.Server
		sys, st := sv.System, sv.Startup
		var fs []fact
		add := func(f fact) {
			if f.value != "" {
				fs = append(fs, f)
			}
		}
		switch id {
		case "jobs":
			if sys != nil {
				add(fact{label: locales.SettingsFactDecryptSlots(), value: fmt.Sprint(sys.Pools.Decrypts), from: fromBuild})
				add(fact{label: locales.SettingsFactWrapperReqs(), value: fmt.Sprint(sys.Pools.WrapperRequests), from: fromBuild})
			}
		case "server":
			if sys != nil {
				add(fact{label: locales.SettingsFactVersion(), value: versionText(sys.Version, sys.Commit), from: fromRun, mono: true})
				add(fact{label: locales.SettingsFactStarted(), value: locales.FormatDateTime(sys.StartedAt.Local()), from: fromRun})
			}
			if st != nil {
				add(fact{label: locales.SettingsFactListenAddr(), value: st.Listen, mono: true})
				add(fact{label: locales.SettingsFactDatabase(), value: st.DatabasePath, mono: true})
			}
		}
		if len(fs) == 0 {
			return
		}
		ui.Column().Key("facts").Style(style.Padding(4, padCard), style.Radius(radiusCard), style.Background(k.Raise)).Dividers(style.Rule{Width: 1, Color: k.Line}).Children(func() {
			for _, f := range fs {
				ui.Row().Key(f.label).Style(style.Height(40), style.Gap(12), style.Align(style.Center)).Children(func() {
					// The value takes the room the label leaves, so a long path
					// shortens instead of pushing the label out.
					ui.Text(f.label).Style(style.FontSize(13), style.FontWeight(500), style.NoShrink(true), style.SingleLine(true))
					vAttrs := []style.Attr{
						style.FontSize(12.5), style.TextColor(k.Muted), style.Grow(1),
						style.Basis(0), style.MinWidth(0), style.TextAlign(style.End),
						style.SingleLine(true), style.Ellipsis("…"),
					}
					if f.mono {
						vAttrs = append(vAttrs, style.Font(MonoFont), style.FontSize(11.5))
					}
					ui.Text(f.value).Style(vAttrs...)
					switch f.from {
					case fromBuild:
						chip(k, locales.SettingsBuiltIn(), style.Color{}).Style(style.NoShrink(true))
					case fromConfig:
						ui.Row().Style(style.NoShrink(true), style.Gap(4), style.Align(style.Center)).Tooltip(locales.SettingsConfigTooltip()).Children(func() {
							ui.Icon(icLock).Style(style.FontSize(11), style.TextColor(k.Faint))
							mono("config.yaml", 10.5).Style(style.TextColor(k.Faint))
						})
					}
				})
			}
		})
	})
}

// folderState is the free space of a saved folder, or why it cannot be
// read.
func (a *App) folderState(k *Tokens, key string) {
	ui.Row().Style(style.Height(16)).Children(func() {
		ui.Dynamic(func() {
			_ = a.sig.rev.Get()
			sv := &a.Store.Server
			st := sv.DownloadsStorage()
			if key == "download.temp_dir" {
				st = sv.TempStorage()
			}
			sameVol, sameKnown := sv.SameVolume()
			switch {
			case st == nil:
			case st.Error != "":
				ui.Text(locales.SettingsCantReadFolder(st.Error)).Style(style.FontSize(11.5), style.TextColor(k.Warn), style.SingleLine(true), style.Ellipsis("…"))
			case key == "download.temp_dir" && sameKnown && sameVol:
				ui.Text(locales.SettingsSameVolumeAsDownloads()).Style(style.FontSize(11.5), style.TextColor(k.Faint))
			case st.TotalBytes > 0:
				ui.Text(locales.SettingsFreeOfTotal(format.Bytes(st.FreeBytes), format.Bytes(st.TotalBytes))).Style(style.FontSize(11.5), style.TextColor(k.Faint))
			}
		})
	})
}

func formatMBps(v float64) string {
	if v <= 0 {
		return ""
	}
	if v >= 100 {
		return fmt.Sprintf("%.0f MB/s", v)
	}
	return fmt.Sprintf("%.1f MB/s", v)
}

func boolPtrEqual(a, b *bool) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// storageAdviceCard renders the cross-volume topology & speed-probe advisory
// directly beneath the Temporary folder field.
func (a *App) storageAdviceCard(k *Tokens) {
	ui.Dynamic(func() {
		_ = a.sig.rev.Get()
		sv := &a.Store.Server
		if sv.System == nil || sv.System.StorageRelation == nil {
			return
		}
		dl, tmp := sv.DownloadsStorage(), sv.TempStorage()
		if dl == nil || tmp == nil || dl.Error != "" || tmp.Error != "" {
			return
		}
		rel := sv.System.StorageRelation
		var probe *client.StorageProbeResult
		if p := sv.StorageProbe.Result; p != nil &&
			p.Downloads.Path == dl.Path &&
			p.Temp.Path == tmp.Path &&
			(p.Downloads.VolumeID == "" || dl.VolumeID == "" || p.Downloads.VolumeID == dl.VolumeID) &&
			(p.Temp.VolumeID == "" || tmp.VolumeID == "" || p.Temp.VolumeID == tmp.VolumeID) &&
			boolPtrEqual(p.SameVolume, rel.SameVolume) &&
			boolPtrEqual(p.SamePhysicalDisk, rel.SamePhysicalDisk) {
			probe = p
		} else if rel.CachedProbe != nil {
			probe = rel.CachedProbe
		}
		rec := rel.Recommendation
		if probe != nil && probe.Recommendation != "" {
			rec = probe.Recommendation
		}
		if rec == "" || rec == "same_volume" || rec == "unknown" {
			return
		}
		// Always use the freshly evaluated suggested_temp_dir from /system rather
		// than an older cached probe's snapshot.
		suggested := rel.SuggestedTempDir
		dlNet := dl.IsNetwork != nil && *dl.IsNetwork
		sameFS := rel.SameFilesystem != nil && *rel.SameFilesystem
		sameVol := rel.SameVolume != nil && *rel.SameVolume

		var title, body string
		warn := false
		canProbe := false
		canMove := false
		switch rec {
		case "move_temp_same_disk":
			warn = true
			title = locales.StorageSameDiskTitle()
			if sameFS && !sameVol {
				body = locales.StorageSameFSBody()
			} else {
				body = locales.StorageSameDiskBody()
			}
			canMove = suggested != ""
		case "keep_fast_temp":
			if dlNet {
				title = locales.StorageKeepNetworkTempTitle()
				body = locales.StorageKeepNetworkTempBody()
			} else {
				title = locales.StorageKeepFastTempTitle()
				body = locales.StorageKeepFastTempBody()
				canProbe = true
			}
		case "move_temp_to_downloads":
			warn = true
			title = locales.StorageMoveToDownloadsTitle()
			body = locales.StorageMoveToDownloadsBody()
			canProbe = true
			canMove = suggested != ""
		case "cross_volume_untested":
			title = locales.StorageUntestedTitle()
			body = locales.StorageUntestedBody()
			canProbe = true
			canMove = suggested != ""
		default:
			return
		}

		var metrics string
		if probe != nil && probe.Downloads.WriteMBps > 0 && probe.Temp.WriteMBps > 0 {
			metrics = locales.StorageProbeMetrics(
				formatMBps(probe.Temp.WriteMBps),
				formatMBps(probe.Temp.ReadMBps),
				formatMBps(probe.Downloads.WriteMBps),
				formatMBps(probe.Downloads.ReadMBps),
			)
			if probe.ActiveDownloads {
				metrics = locales.StorageProbeActiveNote(metrics)
			}
		}
		probeErr := sv.StorageProbe.Err
		if probeErr == "" && probe != nil {
			if probe.Downloads.Error != "" {
				probeErr = probe.Downloads.Error
			} else if probe.Temp.Error != "" {
				probeErr = probe.Temp.Error
			}
		}

		bg := k.Raise2
		border := k.Line
		ic := icInfo
		icCol := k.Muted
		if warn {
			bg = k.Warn.Alpha(0.10)
			border = k.Warn.Alpha(0.32)
			ic = icWarn
			icCol = k.Warn
		}

		ui.Column().Key("storage-advice").Style(style.Padding(10, 12), style.Gap(6), style.Radius(radiusInner), style.Background(bg), style.BorderWidth(1), style.BorderColor(border)).Children(func() {
			ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
				ui.Icon(ic).Style(style.FontSize(13), style.TextColor(icCol), style.NoShrink(true))
				ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(k.Fg), style.Grow(1), style.Shrink(1))
			})
			ui.Text(body).Style(style.FontSize(12), style.TextColor(k.Muted), style.LineHeight(1.45))
			if metrics != "" {
				mono(metrics, 11.5).Style(style.TextColor(k.Faint))
			}
			if probeErr != "" {
				ui.Text(probeErr).Style(style.FontSize(11.5), style.TextColor(k.Bad), style.LineHeight(1.4))
			}
			if canMove || canProbe {
				ui.Row().Style(style.Gap(8), style.Padding(2, 0, 0, 0), style.Align(style.Center)).Children(func() {
					if canMove {
						button(k, buttonPlain, locales.StorageActionMoveTemp(), nil).Style(style.Height(28)).OnClick(func() {
							a.confirmMoveTempDir(suggested)
						})
					}
					if canProbe {
						testing := sv.StorageProbe.Testing
						verb := locales.StorageActionTestSpeed()
						if testing {
							verb = locales.StorageActionTesting()
						} else if metrics != "" {
							verb = locales.StorageActionRetestSpeed()
						}
						force := metrics != ""
						buttonOff(k, buttonGhost, verb, nil, testing).Style(style.Height(28)).OnClick(func() {
							if !sv.StorageProbe.Testing {
								a.Store.ProbeStorage(force)
								a.Sync()
							}
						})
					}
				})
			}
		})
	})
}

// actionRow is an action that is not a setting, beside what it does.
func actionRow(k *Tokens, what, verb string, do func()) {
	ui.Row().Style(style.Padding(padCard), style.Gap(12), style.Radius(radiusCard), style.Background(k.Raise), style.Align(style.Center)).Children(func() {
		ui.Text(what).Style(style.FontSize(13), style.Grow(1), style.Shrink(1))
		button(k, buttonPlain, verb, nil).OnClick(func() {
			do()
		})
	})
}

// configFile is Server's Configuration file group: whether changes reach
// config.yaml, and reading it again after a hand edit.
func (a *App) configFile(k *Tokens) {
	cf := &a.Store.Config
	ui.Dynamic(func() {
		_ = a.sig.rev.Get()
		if cf.Values == nil {
			return
		}
		label(k, locales.SettingsConfigFile()).Style(style.Padding(6, 0, 0, 0))
		ui.Column().Style(style.Padding(padCard), style.Gap(10), style.Radius(radiusCard), style.Background(k.Raise)).Children(func() {
			ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(3)).Children(func() {
					ui.Text(locales.SettingsReloadFromFile()).Style(style.FontSize(13), style.FontWeight(600))
					if !cf.Persisted {
						ui.Text(locales.SettingsNoConfigFile()).Style(style.FontSize(11.5), style.TextColor(k.Faint))
					}
				})
				wait := a.waited(cf.Reloading, cf.ReloadSince)
				text := locales.ActionReload()
				if wait {
					text = locales.ActionReloading()
				}
				buttonRoom(k, buttonPlain, text, locales.ActionReloading(), nil, wait).OnClick(func() {
					if !cf.Reloading {
						a.Store.ReloadConfig()
						a.Sync()
					}
				})
			})
			if cf.ReloadErr != "" {
				ui.Text(locales.SettingsConfigNotUsed(cf.ReloadErr)).Style(style.FontSize(12), style.TextColor(k.Bad), style.LineHeight(1.45))
			}
		})
	})
}

// logsCard is the backend's errors of the last day, by hour.
func logsCard(k *Tokens, sv *store.Server, span int) ui.Element {
	e := sv.Errors
	return moleCard(k, "logs", span, k.TileSettings, icClock, locales.SettingsNavLogging(), style.Color{}, []string{locales.SettingsLogs24h()}, func() {
		switch {
		case e == nil:
			bigValue(k, "—", "", 34)
			cardFoot(k, locales.SettingsLogsNoSay())
			return
		case e.Off:
			display(locales.SettingsLogsOff(), 24)
			cardFoot(k, locales.SettingsLogsBufferZero())
			return
		}
		n := fmt.Sprint(len(e.Times))
		if e.Full {
			n += "+"
		}
		if len(e.Times) == 0 {
			bigValue(k, locales.SettingsLogsNoErrors(), "", 34)
		} else {
			bigValue(k, n, locales.SettingsLogsErrorsUnit(), 34)
		}
		var per [24]float64
		top := 1.0
		now := time.Now()
		for _, t := range e.Times {
			if h := 23 - int(now.Sub(t).Hours()); h >= 0 && h < 24 {
				per[h]++
				top = max(top, per[h])
			}
		}
		vals := make([]float64, 24)
		for i := range per {
			vals[i] = per[i] / top
		}
		bars(k, vals, 24, k.Bad)
		if e.Last != "" {
			cardFoot(k, locales.SettingsLogsLastError(e.Last))
		} else {
			cardFoot(k, locales.SettingsLogsNothingWrong())
		}
	})
}

// codecName is a codec of download.quality_priority in a word.
func codecName(v string) string {
	return locales.CodecName(v)
}
