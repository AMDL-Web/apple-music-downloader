package ui

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	uitheme "amdl/apps/desktop/internal/ui/theme"
	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/apps/desktop/locales"
	"amdl/internal/convert"
	"amdl/internal/format"
)

// ConvertHost is what the Convert screen needs of this computer. Scan and Run
// are called off the UI thread.
type ConvertHost struct {
	Formats      []convert.Format
	Scan         func(ctx context.Context, root string) ([]convert.Album, error)
	Run          func(ctx context.Context, r convert.Request, report func(convert.Progress)) (convert.Progress, error)
	ChooseFolder func(title, start string, done func(dir string))
}

// convertState outlives the screen: a run goes on while others are shown.
type convertState struct {
	root     string // the folder albums were read from
	scanStop context.CancelFunc
	scanErr  error
	albums   []convert.Album
	rows     map[string]convertRowRef // by the key of the list's row
	// off holds the songs left out, by Rel, so that everything starts selected.
	off     map[string]bool
	open    map[string]bool // the albums showing their songs, by Key
	filter  string
	replace bool

	stop     context.CancelFunc // set while a run is under way
	progress convert.Progress
	ended    bool
	runErr   error
	runDest  string
}

// convertRowRef is where a row of the list is in albums: an album's own row,
// keyed by its Key, has track -1; its songs' are keyed by their Rel.
type convertRowRef struct{ album, track int }

func (s *convertState) setAlbums(albums []convert.Album) {
	s.albums, s.rows = albums, map[string]convertRowRef{}
	for i, al := range albums {
		s.rows[al.Key] = convertRowRef{i, -1}
		for j, tr := range al.Tracks {
			s.rows[tr.Rel] = convertRowRef{i, j}
		}
	}
}

// tracks are the songs the box of the row key stands for.
func (s *convertState) tracks(key string) []convert.Track {
	ref, ok := s.rows[key]
	switch {
	case !ok:
		return nil
	case ref.track < 0:
		return s.albums[ref.album].Tracks
	}
	return s.albums[ref.album].Tracks[ref.track : ref.track+1]
}

func (s *convertState) checked(key string) ui.CheckState {
	tracks, off := s.tracks(key), 0
	for _, tr := range tracks {
		if s.off[tr.Rel] {
			off++
		}
	}
	switch off {
	case 0:
		return ui.CheckOn
	case len(tracks):
		return ui.CheckOff
	}
	return ui.CheckMixed
}

func (s *convertState) check(key string, on bool) {
	for _, tr := range s.tracks(key) {
		if on {
			delete(s.off, tr.Rel)
		} else {
			s.off[tr.Rel] = true
		}
	}
	s.ended = false
}

// CanConvert reports whether this computer offers the Convert screen.
func (a *App) CanConvert() bool { return a.Convert != nil && len(a.Convert.Formats) > 0 }

func (a *App) convertReading() string {
	_ = a.sig.revConvert.Get()
	if s := &a.convert; s.stop != nil && s.progress.Total > 0 {
		return strconv.Itoa(s.progress.Finished()*100/s.progress.Total) + "%"
	}
	return ""
}

func (a *App) convertProfile() convert.Profile {
	c := a.Settings.Convert
	p := convert.Profile{Format: convert.Format(c.Format), Bitrate: c.Bitrate, SampleRate: c.SampleRate, Channels: c.Channels}
	if !slices.Contains(a.Convert.Formats, p.Format) {
		p.Format = a.Convert.Formats[0]
	}
	return p.Fit()
}

func (a *App) saveConvert(change func(*mode.ConvertSettings)) {
	next := a.Settings
	change(&next.Convert)
	if next == a.Settings {
		return
	}
	a.convert.ended = false
	a.Settings = next
	a.set.Draft.Convert = next.Convert
	if a.Act != nil {
		a.Act.ApplySettings(next)
	}
	bumpSignal(a.sig.revConvert)
}

// convertSource is the folder to convert from: the one chosen, or the download
// folder when the backend runs on this computer.
func (a *App) convertSource() string {
	if dir := a.Settings.Convert.Source; dir != "" {
		return dir
	}
	if a.Settings.Mode != mode.Standalone {
		return ""
	}
	if dir, _ := a.configVal("download.downloads_dir").(string); filepath.IsAbs(dir) {
		return dir
	}
	return ""
}

func (a *App) scanConvert(root string) {
	s, c := &a.convert, a.uiCtx()
	if s.scanStop != nil {
		s.scanStop()
		s.scanStop = nil
	}
	if s.root != root {
		s.off, s.open = map[string]bool{}, map[string]bool{}
		s.setAlbums(nil)
	}
	s.root, s.scanErr = root, nil
	if root != "" && c != nil {
		ctx, stop := context.WithCancel(context.Background())
		s.scanStop = stop
		scan := a.Convert.Scan
		go func() {
			albums, err := scan(ctx, root)
			c.Post(func() {
				if ctx.Err() != nil {
					return
				}
				stop()
				s.scanStop, s.scanErr = nil, err
				s.setAlbums(albums)
				bumpSignal(a.sig.revConvert)
			})
		}()
	}
	bumpSignal(a.sig.revConvert)
}

func (a *App) convertSelection() (tracks []convert.Track, size int64) {
	for _, al := range a.convert.albums {
		for _, tr := range al.Tracks {
			if !a.convert.off[tr.Rel] {
				tracks = append(tracks, tr)
				size += tr.Size
			}
		}
	}
	return tracks, size
}

func (a *App) startConvert() {
	s, c := &a.convert, a.uiCtx()
	tracks, _ := a.convertSelection()
	dest := a.Settings.Convert.Dest
	if s.stop != nil || c == nil || len(tracks) == 0 || dest == "" {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	s.stop, s.ended, s.runErr, s.runDest = stop, false, nil, dest
	s.progress = convert.Progress{Total: len(tracks)}
	req := convert.Request{Root: s.root, Dest: dest, Tracks: tracks, Profile: a.convertProfile(), Replace: s.replace}
	run := a.Convert.Run
	go func() {
		p, err := run(ctx, req, func(p convert.Progress) {
			c.Post(func() {
				if s.stop != nil {
					s.progress = p
					bumpSignal(a.sig.revConvert)
				}
			})
		})
		c.Post(func() {
			stop()
			s.stop, s.progress, s.ended, s.runErr = nil, p, true, err
			bumpSignal(a.sig.revConvert)
		})
	}()
	bumpSignal(a.sig.revConvert)
}

func (a *App) convertScreen() {
	if !a.CanConvert() {
		return
	}
	s, rev := &a.convert, a.sig.revConvert
	source := ui.NewMemo(func() string {
		_ = rev.Get()
		return a.convertSource()
	})
	// Reading again on every visit picks up what was downloaded since.
	a.scanConvert(source.Peek())
	ui.Watch(source.Get, func(next, _ string) { a.scanConvert(next) })
	running := ui.NewMemo(func() bool {
		_ = rev.Get()
		return s.stop != nil
	})

	ui.Row().Style(style.Height(56), style.Align(style.Center), style.Padding(0, uikit.HeroPad)).Children(func() {
		uikit.Display(locales.NavConvert(), 22).Style(style.SingleLine(true))
	})
	ui.Column().Style(style.Padding(0, uikit.HeroPad), style.NoShrink(true)).Children(func() {
		uikit.SettingsGroup("convert-options", func() { a.convertOptions(source.Get, running.Get) })
	})
	a.convertAlbums(running.Get)
	a.convertFooter(running.Get)
}

func (a *App) convertOptions(source func() string, running func() bool) {
	rev := a.sig.revConvert
	folder := func(key, title string, path func() string, chosen func(string)) {
		uikit.SettingsRowInline(title, nil, func() {
			ui.Text(func() string {
				if p := path(); p != "" {
					return p
				}
				return locales.ConvertNoFolder()
			}).TooltipTruncated().Style(style.FontSize(12.5), style.TextColor(adaptiveInk.Muted), style.SingleLine(true),
				style.Ellipsis("…"), style.MinWidth(0), style.Shrink(1), style.MaxWidth(style.Percent(65)))
			button(buttonPlain, locales.ConvertChoose(), icFolder).Key(key).Label(title).Disabled(running).OnClick(func() {
				a.Convert.ChooseFolder(title, path(), chosen)
			})
		})
	}
	folder("convert-from", locales.ConvertFrom(), source, func(dir string) {
		a.saveConvert(func(c *mode.ConvertSettings) { c.Source = dir })
	})
	folder("convert-to", locales.ConvertTo(), func() string {
		_ = rev.Get()
		return a.Settings.Convert.Dest
	}, func(dir string) {
		a.saveConvert(func(c *mode.ConvertSettings) { c.Dest = dir })
	})

	p := a.convertProfile()
	formats := a.Convert.Formats
	names := map[convert.Format]string{
		convert.AAC: "AAC", convert.HEAAC: "HE-AAC", convert.MP3: "MP3", convert.ALAC: "Apple Lossless",
		convert.FLAC: "FLAC", convert.AIFF: "AIFF", convert.WAV: "WAV",
	}
	labels := make([]string, len(formats))
	for i, f := range formats {
		labels[i] = names[f]
	}
	type choice struct {
		format, channels int
		bitrate, rate    string
	}
	formatSig := ui.NewSignal(max(0, slices.Index(formats, p.Format)))
	channels := []int{2, 1, convert.Original}
	channelSig := ui.NewSignal(slices.Index(channels, p.Channels))
	bitrateSig := ui.NewSignal(strconv.Itoa(p.Bitrate))
	rateSig := ui.NewSignal(strconv.Itoa(p.SampleRate))
	profile := func(c choice) convert.Profile {
		bitrate, _ := strconv.Atoi(c.bitrate)
		rate, _ := strconv.Atoi(c.rate)
		return convert.Profile{Format: formats[c.format], Bitrate: bitrate, SampleRate: rate, Channels: channels[c.channels]}.Fit()
	}
	current := func() choice {
		return choice{formatSig.Get(), channelSig.Get(), bitrateSig.Get(), rateSig.Get()}
	}
	ui.Watch(current, func(next, _ choice) {
		p := profile(next)
		// The encoder may not take the old values with the new choices.
		rateSig.Set(strconv.Itoa(p.SampleRate))
		bitrateSig.Set(strconv.Itoa(p.Bitrate))
		channelSig.Set(slices.Index(channels, p.Channels))
		a.saveConvert(func(c *mode.ConvertSettings) {
			c.Format, c.Bitrate, c.SampleRate, c.Channels = string(p.Format), p.Bitrate, p.SampleRate, p.Channels
		})
	})
	uikit.SettingsRowInline(locales.ConvertFormat(), nil, func() {
		uikit.SettingsSegmentsDisabled("convert-format", formatSig, labels, func(int) bool { return running() })
	})
	uikit.SettingsRowInline(locales.ConvertQuality(), nil, func() {
		ui.Show(func() bool { return formats[formatSig.Get()].Lossy() }, func() {
			uikit.SettingsSelectOptions("convert-bitrate", locales.ConvertBitrate(), 116, bitrateSig, ui.SelectBase(bitrateSig), func() []settingsChoice {
				var out []settingsChoice
				for _, r := range profile(current()).Bitrates() {
					out = append(out, settingsChoice{Value: strconv.Itoa(r), Label: strconv.Itoa(r) + " kbps"})
				}
				return out
			}).Disabled(running)
		})
		uikit.SettingsSelectOptions("convert-rate", locales.ConvertSampleRate(), 116, rateSig, ui.SelectBase(rateSig), func() []settingsChoice {
			var out []settingsChoice
			for _, r := range formats[formatSig.Get()].SampleRates() {
				out = append(out, settingsChoice{Value: strconv.Itoa(r), Label: strconv.FormatFloat(float64(r)/1000, 'f', -1, 64) + " kHz"})
			}
			return out
		}).Disabled(running)
		uikit.SettingsSegmentsDisabled("convert-channels", channelSig, []string{locales.ConvertStereo(), locales.ConvertMono(), locales.ConvertOriginal()}, func(i int) bool {
			return running() || !slices.Contains(formats[formatSig.Get()].Channels(), channels[i])
		})
	})
	replace := ui.NewSignal(a.convert.replace)
	ui.Watch(replace.Get, func(next, _ bool) { a.convert.replace = next })
	uikit.SettingsSwitchDisabled("convert-replace", replace, locales.ConvertReplace(), "", running)
}

func (a *App) convertAlbums(running func() bool) {
	s, rev := &a.convert, a.sig.revConvert
	filter := ui.NewSignal(s.filter)
	ui.Watch(filter.Get, func(next, _ string) { s.filter = next })
	shown := ui.NewMemoFunc(func() []string {
		_ = rev.Get()
		q := strings.ToLower(strings.TrimSpace(filter.Get()))
		keys := []string{}
		for _, al := range s.albums {
			if q != "" && !strings.Contains(strings.ToLower(al.Group+" "+al.Title), q) {
				continue
			}
			keys = append(keys, al.Key)
			if s.open[al.Key] {
				for _, tr := range al.Tracks {
					keys = append(keys, tr.Rel)
				}
			}
		}
		return keys
	}, slices.Equal)
	selectShown := func(on bool) {
		for _, key := range shown.Peek() {
			s.check(key, on)
		}
		bumpSignal(rev)
	}
	// Above the list, whose top edge reaches up behind this row.
	ui.Row().Style(style.ZIndex(1), style.Padding(12, uikit.HeroPad, 8, uikit.HeroPad), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		box, _ := fieldBox("convert-filter", filter, locales.ConvertFilter(), false)
		box.Style(style.Grow(1), style.Shrink(1), style.MinWidth(0))
		button(buttonPlain, locales.ConvertSelectAll(), nil).Key("convert-all").Disabled(running).OnClick(func() { selectShown(true) })
		button(buttonPlain, locales.ConvertSelectNone(), nil).Key("convert-none").Disabled(running).OnClick(func() { selectShown(false) })
	})

	area := ui.Box().Key("convert-area").Style(style.Grow(1), style.MinHeight(0))
	area.Children(func() {
		notice := func() string {
			_ = rev.Get()
			switch {
			case s.scanErr != nil:
				return locales.ConvertScanFailed()
			case len(s.albums) > 0:
				return ""
			case s.scanStop != nil:
				return locales.ConvertScanning()
			case s.root == "":
				return locales.ConvertNoFolder()
			}
			return locales.ConvertEmpty()
		}
		ui.Show(func() bool { return notice() != "" }, func() {
			ui.Column().Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
				style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text(notice).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
			})
		}, func() {
			st := a.scrollState("convert")
			list := ui.List(shown, func(k string) string { return k }, func(k string, _ ui.ListRow) { a.convertRow(k, running) }).EstimatedRowHeight(convertRowHeight)
			el := list.Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0)).Key("convert-list").TrackScroll(st)
			a.bindScrollbar(el)
			a.watchScroll("convert", st)
			a.toolbarListEdges(el, uitheme.ScrollFadeRow, 0)
		})
	})
}

const (
	convertRowHeight  = 46
	convertSongHeight = 34
	convertOpenWidth  = 28
)

// convertRow is an album, or a song of one that is open. An album's box
// chooses it and the rest of its row opens it; a song's whole row chooses it.
func (a *App) convertRow(key string, running func() bool) {
	s, rev := &a.convert, a.sig.revConvert
	ref, ok := s.rows[key]
	if !ok {
		return
	}
	al, song := s.albums[ref.album], ref.track >= 0
	label := uikit.JoinParts([]string{al.Title, al.Group})
	if song {
		name := filepath.Base(key)
		label = strings.TrimSuffix(name, filepath.Ext(name))
	}
	on := ui.NewSignal(s.checked(key))
	ui.Watch(func() ui.CheckState {
		_ = rev.Get()
		return s.checked(key)
	}, func(next, _ ui.CheckState) { on.Set(next) })
	ui.Watch(on.Get, func(next, _ ui.CheckState) {
		if next != s.checked(key) {
			s.check(key, next == ui.CheckOn)
			bumpSignal(rev)
		}
	})
	size := func() {
		ui.Text(func() string {
			_ = rev.Get()
			var size int64
			tracks := s.tracks(key)
			for _, tr := range tracks {
				size += tr.Size
			}
			if song {
				return format.Bytes(size)
			}
			return uikit.JoinParts([]string{locales.ConvertSongs(len(tracks)), format.Bytes(size)})
		}).Style(style.FontSize(12), style.FontFeatures("tnum"), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.NoShrink(true))
	}
	if song {
		ui.Box().Style(style.Padding(0, uikit.HeroPad-10)).Children(func() {
			ui.CheckboxStateBase(on).Label(label).Disabled(running).Style(
				style.Width(style.Fill), style.Height(convertSongHeight), style.Padding(0, 0, 0, 38), style.Gap(12), style.Align(style.Center),
				style.Radius(radiusControl), style.Cursor(style.CursorPointer), style.Hover(style.Background(adaptiveInk.Wash)),
			).Children(func() {
				convertBox(on)
				ui.Text(label).TooltipTruncated().Style(style.FontSize(13), style.Grow(1), style.Shrink(1), style.MinWidth(0), style.SingleLine(true), style.Ellipsis("…"))
				size()
				ui.Box().Style(style.Width(convertOpenWidth), style.NoShrink(true)) // keeps sizes in one column
			})
		})
		return
	}
	open := func() bool {
		_ = rev.Get()
		return s.open[key]
	}
	ui.Box().Style(style.Padding(0, uikit.HeroPad-10)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(convertRowHeight), style.Radius(radiusControl), style.Hover(style.Background(adaptiveInk.Wash))).Children(func() {
			ui.CheckboxStateBase(on).Label(label).Disabled(running).Style(
				style.Width(38), style.Height(style.Fill), style.NoShrink(true), style.Padding(0, 12, 0, 10), style.Align(style.Center),
				style.Radius(radiusControl), style.Cursor(style.CursorPointer),
			).Children(func() { convertBox(on) })
			ui.ButtonBase().Label(uikit.JoinParts([]string{locales.ConvertSongs(len(al.Tracks)), label})).Expanded(open).Style(
				style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Height(style.Fill), style.Gap(12), style.Align(style.Center),
				style.Radius(radiusControl), style.Cursor(style.CursorPointer),
			).OnClick(func() {
				s.open[key] = !s.open[key]
				bumpSignal(rev)
			}).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(1)).Children(func() {
					ui.Text(al.Title).TooltipTruncated().Style(style.FontSize(13), style.FontWeight(550), style.SingleLine(true), style.Ellipsis("…"))
					if al.Group != "" {
						ui.Text(al.Group).TooltipTruncated().Style(style.FontSize(12), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
					}
				})
				size()
				ui.Box().Style(style.Width(convertOpenWidth), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Icon(icChevron).Style(style.FontSize(14), style.TextColor(adaptiveInk.Muted), style.Dynamic(func() style.Attr {
						if open() {
							return style.Rotate(180)
						}
						return style.Rotate(0)
					}))
				})
			})
		})
	})
}

// convertBox draws a check box: a check, or a dash where only some of an
// album's songs are chosen.
func convertBox(on *ui.Signal[ui.CheckState]) {
	ui.Box().Style(style.Width(16), style.Height(16), style.Radius(radiusInner), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center),
		style.BorderWidth(1), style.Dynamic(func() style.Attr {
			if on.Get() != ui.CheckOff {
				return style.Of(style.Background(adaptiveInk.Accent), style.BorderColor(adaptiveInk.Accent))
			}
			return style.BorderColor(adaptiveInk.Line2)
		})).Children(func() {
		ui.DynamicOn(on.Get, func(state ui.CheckState) {
			icon := icCheck
			switch state {
			case ui.CheckOff:
				return
			case ui.CheckMixed:
				icon = icMinus
			}
			ui.Icon(icon).Style(style.FontSize(12), style.TextColor(adaptiveInk.AccentInk))
		})
	})
}

// convertStatus is the footer's line, and whether it reports a problem.
func (a *App) convertStatus() (text string, bad bool) {
	s := &a.convert
	p := s.progress
	switch {
	case s.stop != nil:
		return locales.ConvertProgress(p.Finished(), p.Total, filepath.Base(cmp.Or(p.Current, s.root))), false
	case s.ended && errors.Is(s.runErr, convert.ErrInsideLibrary):
		return locales.ConvertInside(), true
	case s.ended && s.runErr != nil && !errors.Is(s.runErr, context.Canceled):
		return s.runErr.Error(), true
	case s.ended:
		var parts []string
		if s.runErr != nil {
			parts = append(parts, locales.ConvertStopped())
		}
		parts = append(parts, locales.ConvertDone(p.Done))
		if p.Skipped > 0 {
			parts = append(parts, locales.ConvertSkipped(p.Skipped))
		}
		if p.Failed > 0 {
			parts = append(parts, locales.ConvertFailed(p.Failed, p.Err))
		}
		return uikit.JoinParts(parts), p.Failed > 0
	}
	tracks, size := a.convertSelection()
	return locales.ConvertSelected(len(tracks), format.Bytes(size)), false
}

func (a *App) convertFooter(running func() bool) {
	s, rev := &a.convert, a.sig.revConvert
	ui.Column().Style(style.NoShrink(true), style.BorderColor(adaptiveInk.Line), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Box().Style(style.Height(3)).Children(func() {
			ui.Show(running, func() {
				appleProgressBar(func() float32 {
					_ = rev.Get()
					return float32(s.progress.Finished()) / float32(max(1, s.progress.Total))
				}, 3)
			})
		})
		ui.Row().Style(style.Height(57), style.Padding(0, uikit.HeroPad), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(func() string {
				_ = rev.Get()
				text, _ := a.convertStatus()
				return text
			}).TooltipTruncated().Style(style.FontSize(13), style.FontFeatures("tnum"), style.Grow(1), style.Shrink(1), style.MinWidth(0),
				style.SingleLine(true), style.Ellipsis("…"), style.TextColor(func() style.Color {
					_ = rev.Get()
					if _, bad := a.convertStatus(); bad {
						return adaptiveInk.Bad
					}
					return adaptiveInk.Muted
				}))
			ui.Show(func() bool {
				_ = rev.Get()
				return s.ended && s.progress.Done+s.progress.Skipped > 0
			}, func() {
				button(buttonPlain, revealLabel(), icFolder).Key("convert-show").OnClick(func() { a.Act.Reveal(s.runDest) })
			})
			ui.DynamicOn(running, func(on bool) {
				if on {
					uikit.ButtonRooms(buttonPlain, locales.ConvertStop(), nil, false, locales.ConvertStart()).Key("convert-stop").OnClick(func() {
						if s.stop != nil {
							s.stop()
						}
					})
					return
				}
				uikit.ButtonRooms(buttonPrimary, locales.ConvertStart(), nil, false, locales.ConvertStop()).Key("convert-start").Disabled(func() bool {
					_ = rev.Get()
					tracks, _ := a.convertSelection()
					return len(tracks) == 0 || a.Settings.Convert.Dest == ""
				}).OnClick(a.startConvert)
			})
		})
	})
}
