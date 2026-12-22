package ui

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/config"
)

const (
	disabledTagsConfigKey = "download.disabled_tags"
	alacBrokenTagName     = "ALACBROKEN"
)

func embeddedTagMeta(key string) (label, tip string, ok bool) {
	switch key {
	case "TITLE":
		return locales.TagTitleLabel(), locales.TagTitleTip(), true
	case "ARTIST":
		return locales.TagArtistLabel(), locales.TagArtistTip(), true
	case "ALBUM":
		return locales.TagAlbumLabel(), locales.TagAlbumTip(), true
	case "ALBUMARTIST":
		return locales.TagAlbumArtistLabel(), locales.TagAlbumArtistTip(), true
	case "COMPOSER":
		return locales.TagComposerLabel(), locales.TagComposerTip(), true
	case "GENRE":
		return locales.TagGenreLabel(), locales.TagGenreTip(), true
	case "TRACKNUMBER":
		return locales.TagTrackNumberLabel(), locales.TagTrackNumberTip(), true
	case "TRACKTOTAL":
		return locales.TagTrackTotalLabel(), locales.TagTrackTotalTip(), true
	case "DISCNUMBER":
		return locales.TagDiscNumberLabel(), locales.TagDiscNumberTip(), true
	case "DISCTOTAL":
		return locales.TagDiscTotalLabel(), locales.TagDiscTotalTip(), true
	case "DATE":
		return locales.TagDateLabel(), locales.TagDateTip(), true
	case "RELEASETIME":
		return locales.TagReleaseTimeLabel(), locales.TagReleaseTimeTip(), true
	case "LABEL":
		return locales.TagLabelLabel(), locales.TagLabelTip(), true
	case "PUBLISHER":
		return locales.TagPublisherLabel(), locales.TagPublisherTip(), true
	case "PERFORMER":
		return locales.TagPerformerLabel(), locales.TagPerformerTip(), true
	case "ARTISTS":
		return locales.TagArtistsLabel(), locales.TagArtistsTip(), true
	case "ALBUMARTISTS":
		return locales.TagAlbumArtistsLabel(), locales.TagAlbumArtistsTip(), true
	case "ISRC":
		return locales.TagISRCLabel(), locales.TagISRCTip(), true
	case "UPC":
		return locales.TagUPCLabel(), locales.TagUPCTip(), true
	case "COPYRIGHT":
		return locales.TagCopyrightLabel(), locales.TagCopyrightTip(), true
	case "TITLESORT":
		return locales.TagTitleSortLabel(), locales.TagTitleSortTip(), true
	case "ARTISTSORT":
		return locales.TagArtistSortLabel(), locales.TagArtistSortTip(), true
	case "ALBUMSORT":
		return locales.TagAlbumSortLabel(), locales.TagAlbumSortTip(), true
	case "ALBUMARTISTSORT":
		return locales.TagAlbumArtistSortLabel(), locales.TagAlbumArtistSortTip(), true
	case "COMPOSERSORT":
		return locales.TagComposerSortLabel(), locales.TagComposerSortTip(), true
	case "ITUNESALBUMID":
		return locales.TagITunesAlbumIDLabel(), locales.TagITunesAlbumIDTip(), true
	case "ITUNESARTISTID":
		return locales.TagITunesArtistIDLabel(), locales.TagITunesArtistIDTip(), true
	case "ITUNESCATALOGID":
		return locales.TagITunesCatalogIDLabel(), locales.TagITunesCatalogIDTip(), true
	case "ITUNESADVISORY":
		return locales.TagITunesAdvisoryLabel(), locales.TagITunesAdvisoryTip(), true
	case "ALACBROKEN":
		return locales.TagALACBrokenLabel(), locales.TagALACBrokenTip(), true
	default:
		return key, "", false
	}
}

func embeddedTagLabel(key string) string {
	label, _, _ := embeddedTagMeta(key)
	return label
}

func embeddedTagTooltip(key string) string {
	_, tip, ok := embeddedTagMeta(key)
	if !ok || tip == "" {
		return key
	}
	return key + " · " + tip
}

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

func (a *App) setEmbeddedTag(tag string, enabled bool) {
	items := strs(a.Store.Config.Value(disabledTagsConfigKey))
	a.Store.SetConfig(disabledTagsConfigKey, withDisabledTag(items, tag, !enabled))
	a.Sync()
}

func (a *App) tagSettings(f *configField) {
	off := a.controlOff(f)
	settingsGroup("fields-"+f.group, func() {
		ui.Column().Style(style.Padding(10, 0), style.Gap(8)).Children(func() {
			ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
				settingsHelp(f.helpFn).Style(style.Grow(1), style.MinWidth(0))
				ui.Text(func() string {
					disabled := strs(a.configVal(f.key))
					enabled := 0
					for _, opt := range f.options {
						if !slices.Contains(disabled, valueText(opt.value)) {
							enabled++
						}
					}
					return fmt.Sprintf("%d / %d", enabled, len(f.options))
				}).Style(monoStyle(12), style.TextColor(adaptiveInk.Muted), style.NoShrink(true))
			})
			a.tagField(f, off)
			a.groupFieldStatus([]*configField{f})
		})
	})
}

// tagField keeps every tag in a stable cell, including when unchecked.
// The on-disk list stores exclusions so new tags are enabled by default.
func (a *App) tagField(f *configField, off func() bool) {
	ui.DynamicOn(func() int {
		width := a.settingsWidth() - 2*padCard
		return max(1, min(5, int(width/148)))
	}, func(cols int) {
		ui.Box().Style(style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(4)).Children(func() {
			for _, opt := range f.options {
				key := valueText(opt.value)
				on := func() bool { return !slices.Contains(strs(a.configVal(f.key)), key) }
				b := ui.ButtonBase().Key(key).Label(opt.Label).Tooltip(opt.Tooltip).Checked(on).Disabled(off).Style(style.Height(27), style.MinWidth(0), style.Justify(style.Start), style.Align(style.Center), style.Gap(7), style.Cursor(style.CursorPointer))
				b.OnClick(func() {
					a.setEmbeddedTag(key, !on())
				})
				b.Children(func() {
					ui.Box().Style(style.Width(15), style.Height(15), style.NoShrink(true), style.Radius(radiusInner), style.BorderWidth(1), style.BorderColor(adaptiveInk.Line2),
						style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						ui.Icon(icCheck).Style(style.FontSize(12), style.TextColor(adaptiveInk.Accent), ui.LiveOpacity(func() float32 {
							if on() {
								return 1
							}
							return 0
						}))
					})
					ui.Text(opt.Label).Style(style.FontSize(12), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
				})
			}
		})
	})
}
