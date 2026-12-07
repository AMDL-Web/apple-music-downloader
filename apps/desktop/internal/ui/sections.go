package ui

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ffmpeg"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/format"
)

// backendSection is one of the backend's sections in Settings: what was
// fixed at startup, its fields and its actions. Its state is its tile on
// the status board above.
func (a *App) backendSection(c *ui.Context, k *Tokens, id string) {
	switch id {
	case "account":
		a.accountSession(c, k)
	case "hooks":
		a.hookList(c, k)
	}
	a.facts(c, k, id)
	a.sectionFields(c, k, id)
	switch id {
	case "library_sync":
		a.syncAccounts(c, k)
	case "server":
		if a.Settings.Mode == mode.Standalone {
			a.optionalFFmpegCard(c, k)
		}
		a.configFile(c, k)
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

// sectionFields are the section's fields: those of no group first, then a
// card per group under its name.
func (a *App) sectionFields(c *ui.Context, k *Tokens, id string) {
	cf := &a.Store.Config
	var fields []*configField
	for _, f := range fieldsOf(id) {
		if !a.fieldHidden(f) {
			fields = append(fields, f)
		}
	}
	if len(fields) == 0 {
		return
	}
	if cf.Values == nil {
		if cf.Err != "" {
			ui.Text(c, locales.SettingsCouldNotRead(cf.Err)).FontSize(12.5).TextColor(k.Bad)
			return
		}
		card(c, k).Gap(12).Children(func() {
			for i := range min(len(fields), 6) {
				el := ui.Box(c.Key(i)).Height(14).WidthPercent(float32(40 + 9*(i%3))).Radius(radiusInner).Background(k.Track)
				el.Opacity(0.55 + 0.45*el.Loop("sk", 1400*time.Millisecond, ui.Bounce(ui.EaseInOut)))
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
			label(c, k, fieldGroupLabel(g)).Padding(6, 0, 0, 0)
		}
		ui.Column(c.Key("fields-"+g)).Padding(4, padCard).Radius(radiusCard).Background(k.Raise).Dividers(1, k.Line).Children(func() {
			for _, f := range in {
				a.fieldRow(c, k, f)
			}
		})
	}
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

// optionalFFmpegCard exposes tools.ffmpeg strictly as an optional advanced
// override in the Server section for standalone mode.
func (a *App) optionalFFmpegCard(c *ui.Context, k *Tokens) {
	d := &a.set.draft
	card(c, k).Gap(8).Children(func() {
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, "ffmpeg").FontSize(13).FontWeight(600)
			ui.Text(c, locales.SettingsFFmpegOptionalHelp()).FontSize(11.5).TextColor(k.Faint)
		})
		placeholder := locales.SettingsFactOptionalMissing()
		if p, src, err := ffmpeg.Find(""); err == nil {
			placeholder = fmt.Sprintf("%s · %s", src, p)
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			field(c, k, "ffmpeg-advanced", &d.FFmpeg, placeholder, true)
			if d.FFmpeg != a.Settings.FFmpeg {
				if button(c, k, buttonPrimary, locales.ActionApply(), nil).Clicked() {
					next := a.Settings
					next.FFmpeg = d.FFmpeg
					a.Act.ApplySettings(next)
				}
			}
		})
	})
}

// facts are the section's startup values. A value the backend did not
// report is left out rather than shown as a dash.
func (a *App) facts(c *ui.Context, k *Tokens, id string) {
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
			for _, t := range sys.Tools {
				if t.Available {
					add(fact{label: t.Name, value: t.Path, mono: true})
				} else {
					add(fact{label: t.Name, value: locales.SettingsFactOptionalMissing()})
				}
			}
		}
		if st != nil {
			add(fact{label: locales.SettingsFactListenAddr(), value: st.Listen, mono: true})
			add(fact{label: locales.SettingsFactDatabase(), value: st.DatabasePath, mono: true})
		}
	}
	if len(fs) == 0 {
		return
	}
	ui.Column(c.Key("facts")).Padding(4, padCard).Radius(radiusCard).Background(k.Raise).Dividers(1, k.Line).Children(func() {
		for _, f := range fs {
			ui.Row(c.Key(f.label)).Height(40).Gap(12).AlignItems(ui.Center).Children(func() {
				// The value takes the room the label leaves, so a long path
				// shortens instead of pushing the label out.
				ui.Text(c, f.label).FontSize(13).FontWeight(500).Shrink(0).SingleLine()
				v := ui.Text(c, f.value).FontSize(12.5).TextColor(k.Muted).Grow(1).Basis(0).MinWidth(0).TextAlign(ui.End).SingleLine().Ellipsis("…")
				if f.mono {
					v.Font(MonoFont).FontSize(11.5)
				}
				switch f.from {
				case fromBuild:
					chip(c, k, locales.SettingsBuiltIn(), ui.Color{}).Shrink(0)
				case fromConfig:
					ui.Row(c).Shrink(0).Gap(4).AlignItems(ui.Center).Tooltip(locales.SettingsConfigTooltip()).Children(func() {
						ui.Icon(c, icLock).FontSize(11).TextColor(k.Faint)
						mono(c, "config.yaml", 10.5).TextColor(k.Faint)
					})
				}
			})
		}
	})
}

// folderState is the free space of a saved folder, or why it cannot be
// read.
func (a *App) folderState(c *ui.Context, k *Tokens, key string) {
	sv := &a.Store.Server
	st := sv.DownloadsStorage()
	if key == "download.temp_dir" {
		st = sv.TempStorage()
	}
	sameVol, sameKnown := sv.SameVolume()
	ui.Row(c).Height(16).Children(func() {
		switch {
		case st == nil:
		case st.Error != "":
			ui.Text(c, locales.SettingsCantReadFolder(st.Error)).FontSize(11.5).TextColor(k.Warn).SingleLine().Ellipsis("…")
		case key == "download.temp_dir" && sameKnown && sameVol:
			ui.Text(c, locales.SettingsSameVolumeAsDownloads()).FontSize(11.5).TextColor(k.Faint)
		case st.TotalBytes > 0:
			ui.Text(c, locales.SettingsFreeOfTotal(format.Bytes(st.FreeBytes), format.Bytes(st.TotalBytes))).FontSize(11.5).TextColor(k.Faint)
		}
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
func (a *App) storageAdviceCard(c *ui.Context, k *Tokens) {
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
	suggested := rel.SuggestedTempDir
	if probe != nil && probe.SuggestedTempDir != "" {
		suggested = probe.SuggestedTempDir
	}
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

	ui.Column(c.Key("storage-advice")).Padding(10, 12).Gap(6).Radius(radiusInner).Background(bg).Border(1, border).Children(func() {
		ui.Row(c).Gap(7).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, ic).FontSize(13).TextColor(icCol).Shrink(0)
			ui.Text(c, title).FontSize(12.5).FontWeight(600).TextColor(k.Fg).Grow(1).Shrink(1)
		})
		ui.Text(c, body).FontSize(12).TextColor(k.Muted).LineHeight(1.45)
		if metrics != "" {
			mono(c, metrics, 11.5).TextColor(k.Faint)
		}
		if probeErr != "" {
			ui.Text(c, probeErr).FontSize(11.5).TextColor(k.Bad).LineHeight(1.4)
		}
		if canMove || canProbe {
			ui.Row(c).Gap(8).Padding(2, 0, 0, 0).AlignItems(ui.Center).Children(func() {
				if canMove {
					if button(c, k, buttonPlain, locales.StorageActionMoveTemp(), nil).Height(28).Clicked() {
						a.confirmMoveTempDir(suggested)
					}
				}
				if canProbe {
					testing := sv.StorageProbe.Testing
					verb := locales.StorageActionTestSpeed()
					if testing {
						verb = locales.StorageActionTesting()
					} else if metrics != "" {
						verb = locales.StorageActionRetestSpeed()
					}
					if buttonOff(c, k, buttonGhost, verb, nil, testing).Height(28).Clicked() && !testing {
						a.Store.ProbeStorage(metrics != "")
					}
				}
			})
		}
	})
}

// actionRow is an action that is not a setting, beside what it does.
func actionRow(c *ui.Context, k *Tokens, what, verb string, do func()) {
	ui.Row(c).Padding(padCard).Gap(12).Radius(radiusCard).Background(k.Raise).AlignItems(ui.Center).Children(func() {
		ui.Text(c, what).FontSize(13).Grow(1).Shrink(1)
		if button(c, k, buttonPlain, verb, nil).Clicked() {
			do()
		}
	})
}

// configFile is Server's Configuration file group: whether changes reach
// config.yaml, and reading it again after a hand edit.
func (a *App) configFile(c *ui.Context, k *Tokens) {
	cf := &a.Store.Config
	if cf.Values == nil {
		return
	}
	label(c, k, locales.SettingsConfigFile()).Padding(6, 0, 0, 0)
	ui.Column(c).Padding(padCard).Gap(10).Radius(radiusCard).Background(k.Raise).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Shrink(1).Gap(3).Children(func() {
				ui.Text(c, locales.SettingsReloadFromFile()).FontSize(13).FontWeight(600)
				if !cf.Persisted {
					ui.Text(c, locales.SettingsNoConfigFile()).FontSize(11.5).TextColor(k.Faint)
				}
			})
			wait := waited(c, cf.Reloading, cf.ReloadSince)
			text := locales.ActionReload()
			if wait {
				text = locales.ActionReloading()
			}
			if buttonRoom(c, k, buttonPlain, text, locales.ActionReloading(), nil, wait).Clicked() && !cf.Reloading {
				a.Store.ReloadConfig()
			}
		})
		if cf.ReloadErr != "" {
			ui.Text(c, locales.SettingsConfigNotUsed(cf.ReloadErr)).FontSize(12).TextColor(k.Bad).LineHeight(1.45)
		}
	})
}

// logsCard is the backend's errors of the last day, by hour.
func logsCard(c *ui.Context, k *Tokens, sv *store.Server, span int) ui.Element {
	e := sv.Errors
	return moleCard(c, k, "logs", span, k.TileSettings, icClock, locales.SettingsNavLogging(), ui.Color{}, []string{locales.SettingsLogs24h()}, func() {
		switch {
		case e == nil:
			bigValue(c, k, "—", "", 34)
			cardFoot(c, k, locales.SettingsLogsNoSay())
			return
		case e.Off:
			display(c, locales.SettingsLogsOff(), 24)
			cardFoot(c, k, locales.SettingsLogsBufferZero())
			return
		}
		n := fmt.Sprint(len(e.Times))
		if e.Full {
			n += "+"
		}
		if len(e.Times) == 0 {
			bigValue(c, k, locales.SettingsLogsNoErrors(), "", 34)
		} else {
			bigValue(c, k, n, locales.SettingsLogsErrorsUnit(), 34)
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
		bars(c, k, vals, 24, k.Bad)
		if e.Last != "" {
			cardFoot(c, k, locales.SettingsLogsLastError(e.Last))
		} else {
			cardFoot(c, k, locales.SettingsLogsNothingWrong())
		}
	})
}

// codecName is a codec of download.quality_priority in a word.
func codecName(v string) string {
	return locales.CodecName(v)
}
