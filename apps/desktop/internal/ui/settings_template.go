package ui

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
	"amdl/internal/pathformat"
)

// Use the same example recording as the Console. Templates only affect future
// downloads, so editing the example never requires a catalog request.
var exampleTrack = map[string]string{
	"SongName": "Nikes", "SongId": "1146195597", "SongNumber": "1",
	"ArtistName": "Frank Ocean", "UrlArtistName": "Frank Ocean", "ArtistId": "442122051",
	"AlbumName": "Blonde", "AlbumId": "1146195596", "AlbumArtist": "Frank Ocean", "PrimaryAlbumArtist": "Frank Ocean",
	"ReleaseDate": "2016-08-20", "ReleaseYear": "2016", "UPC": "842812106966",
	"Copyright": "℗ 2016 Boys Don’t Cry", "RecordLabel": "Boys Don’t Cry",
	"DiscNumber": "1", "DiscCount": "1", "TrackNumber": "1", "TrackCount": "17",
	"Quality": "16-bit/44 kHz", "Tag": "",
}

func templateExampleLookup(key, lossless string) func(string) (string, bool) {
	isVideo := key == "download.music_video_path_format"
	codec := "ALAC"
	if isVideo {
		codec = "H264"
	} else if lossless == "flac" {
		codec = "FLAC"
	}
	return func(name string) (string, bool) {
		switch name {
		case "Codec":
			return codec, true
		case "Quality":
			if isVideo {
				return "1080p", true
			}
		case "PlaylistName", "StationName":
			switch key {
			case "download.playlist_path_format":
				return "Summer Mix", true
			case "download.station_path_format":
				return "Frank Ocean Radio", true
			}
			return "", true
		case "PlaylistId", "StationId":
			return "", true
		}
		v, ok := exampleTrack[name]
		return v, ok
	}
}

func templateVariableSample(key, token, lossless string) string {
	lookup := templateExampleLookup(key, lossless)
	sample := pathformat.Expand(token, func(name string) (string, bool) {
		switch name {
		case "PlaylistId":
			if key == "download.playlist_path_format" {
				return "pl.u-a1b2c3d4", true
			}
		case "StationId":
			if key == "download.station_path_format" {
				return "ra.123456789", true
			}
		}
		return lookup(name)
	})
	if sample == token {
		return ""
	}
	return sample
}

func templatePreview(key, pattern, lossless string) string {
	if pattern == "" {
		return "—"
	}
	isVideo := key == "download.music_video_path_format"
	ext := ".m4a"
	if isVideo {
		ext = ".m4v"
	} else if lossless == "flac" {
		ext = ".flac"
	}
	lookup := templateExampleLookup(key, lossless)
	parts := strings.Split(pattern, "/")
	for i, part := range parts {
		parts[i] = pathformat.Clean(pathformat.Expand(part, lookup))
	}
	return strings.Join(parts, "/") + ext
}

func (a *App) templateExample(f *configField) {
	preview := func() string {
		_ = a.sig.revSettingsForm.Get()
		_ = a.sig.revConfig.Get()
		pattern, ok := a.set.edit.text[f.key]
		if !ok {
			if v, refused := a.Store.Config.Refused[f.key]; refused {
				pattern = valueText(v)
			} else {
				pattern = valueText(a.configVal(f.key))
			}
		}
		return templatePreview(f.key, pattern, valueText(a.configVal("download.lossless_format")))
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(locales.FieldExample()).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
		ui.Text(preview).Key("example-"+f.key).Tooltip(preview).Style(style.FontSize(11.5), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1))
	})
}

func (a *App) templateVariables(f *configField, in *ui.TextInputElement, off func() bool) {
	b := button(buttonPlain, locales.FieldVariables(), icPlus).Key("variables-" + f.key).Label(locales.FieldVariables() + " · " + f.Label()).Disabled(off).Style(style.Height(32))
	b.PopoverMenuButton(func(m *ui.Menu) {
		lossless := valueText(a.configVal("download.lossless_format"))
		add := func(menu *ui.Menu, names ...string) {
			for _, name := range names {
				token := "{" + name + "}"
				item := menu.Item(token)
				if sample := templateVariableSample(f.key, token, lossless); sample != "" {
					item.Trailing(sample)
				}
				item.OnClick(func() {
					if off() {
						return
					}
					start, end := in.TextSelection()
					in.ReplaceText(start, end, token)
					in.Focus()
				})
			}
		}
		if f.key == "download.playlist_path_format" {
			add(m, "PlaylistName", "PlaylistId")
		}
		if f.key == "download.station_path_format" {
			add(m, "StationName", "StationId")
		}
		add(m, "SongName", "SongNumber:02d", "ArtistName", "AlbumName", "AlbumArtist", "ReleaseYear", "Codec", "Quality")
		m.Submenu(locales.ActionMoreActions(), func(sub *ui.Menu) {
			add(sub, "SongNumber", "TrackNumber", "TrackNumber:02d", "TrackCount", "DiscNumber", "DiscCount", "PrimaryAlbumArtist", "ReleaseDate", "ReleaseDate:YYYY.MM.DD", "RecordLabel", "Copyright", "UPC", "SongId", "AlbumId", "ArtistId")
		})
	})
}
