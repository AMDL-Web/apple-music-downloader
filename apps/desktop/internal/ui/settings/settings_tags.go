package settings

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/config"
)

const (
	disabledTagsConfigKey = "download.disabled_tags"
	AlacBrokenTagName     = "ALACBROKEN"
)

func withDisabledTag(items []string, tag string, disabled bool) []string {
	known := config.EmbeddedTagNames()
	next := make([]string, 0, len(items)+1)
	seen := false
	for _, k := range known {
		if k == tag {
			seen = true
			if disabled {
				next = append(next, k)
			}
			continue
		}
		if slices.Contains(items, k) {
			next = append(next, k)
		}
	}
	for _, item := range items {
		if item != tag && !slices.Contains(known, item) && !slices.Contains(next, item) {
			next = append(next, item)
		}
	}
	if !seen && disabled {
		next = append(next, tag)
	}
	return next
}

func (a View) setEmbeddedTag(tag string, enabled bool) {
	items := uikit.Strs(a.Store().Config.Value(disabledTagsConfigKey))
	a.Store().SetConfig(disabledTagsConfigKey, withDisabledTag(items, tag, !enabled))
	a.SyncStore()
}

func (a View) TagSettings(f *ConfigField) {
	off := a.controlOff(f)
	disabled := ui.NewSet(uikit.Strs(a.Store().Config.Value(f.Key))...)
	ui.WatchFunc(func() []string {
		return uikit.Strs(a.ConfigVal(f.Key))
	}, func(next, _ []string) {
		disabled.Replace(next...)
	}, slices.Equal)
	uikit.SettingsGroup("fields-"+f.Group, func() {
		ui.Column().Style(style.Padding(10, 0), style.Gap(8)).Children(func() {
			ui.Row().Style(style.Gap(12), style.MinHeight(26), style.Align(style.Center)).Children(func() {
				uikit.SettingsHelp(f.helpFn).Style(style.Grow(1), style.MinWidth(0))
				ui.Show(func() bool {
					return disabled.Len() > 0
				}, func() {
					uikit.Button(uikit.ButtonGhost, locales.SettingsTagResetDefaults(), nil).Key("reset-embedded-tags").Disabled(off).Style(style.Height(26), style.NoShrink(true)).OnClick(func() {
						a.Store().SetConfig(disabledTagsConfigKey, []string{})
						a.SyncStore()
					})
				})
				ui.Text(func() string {
					_ = disabled.Len()
					enabled := 0
					for _, opt := range f.options {
						if !disabled.PeekHas(uikit.ValueText(opt.value)) {
							enabled++
						}
					}
					return fmt.Sprintf("%d / %d", enabled, len(f.options))
				}).Style(uikit.MonoStyle(12), style.TextColor(uitheme.AdaptiveInk.Muted), style.NoShrink(true))
			})
			a.tagField(f, off, disabled)
			a.groupFieldStatus([]*ConfigField{f})
		})
	})
}

// tagField keeps every tag in a stable cell, including when unchecked.
// The on-disk list stores exclusions so new tags are enabled by default.
func (a View) tagField(f *ConfigField, off func() bool, disabled *ui.Set[string]) {
	ui.DynamicOn(func() int {
		width := a.SettingsWidth() - 2*uitheme.PadCard
		return max(1, min(5, int(width/148)))
	}, func(cols int) {
		ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(4)).Children(func() {
			for _, opt := range f.options {
				key := uikit.ValueText(opt.value)
				on := func() bool { return !disabled.Has(key) }
				b := ui.ButtonBase().Key(key).Label(key).Checked(on).Disabled(off).Style(style.Height(27), style.Justify(style.Start), style.Align(style.Center), style.Gap(7), uikit.StPointerCursor)
				b.OnClick(func() {
					a.setEmbeddedTag(key, disabled.PeekHas(key))
				})
				b.Children(func() {
					ui.Box().Style(style.Width(15), style.Height(15), style.Radius(uitheme.RadiusInner), style.BorderWidth(1), style.BorderColor(uitheme.AdaptiveInk.Line2),
						style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						ui.Icon(uitheme.IcCheck).Style(style.FontSize(12), style.TextColor(uitheme.AdaptiveInk.Accent), ui.LiveOpacity(func() float32 {
							if on() {
								return 1
							}
							return 0
						}))
					})
					uikit.Mono(key, 11.5)
				})
			}
		})
	})
}
