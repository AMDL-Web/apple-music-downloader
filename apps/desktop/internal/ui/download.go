package ui

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// downloadAsk is a download waiting for its sheet: which of two qualities
// to take, where the hit has both and the server's priority names both,
// and, for a hit amdl has downloaded, whether to download it again.
type downloadAsk struct {
	hit client.SearchHit
	// codecs are the choices in the server's priority order, the first
	// the default; nil asks nothing about quality.
	codecs   []string
	priority []string
	codec    int
	// again is how much of the hit is downloaded: MarkDone or MarkPartial,
	// MarkNone for nothing. A partial one chooses whether to fetch only
	// the missing tracks (all 0) or all of them again.
	again store.MarkState
	all   int
	open  bool
	// overwriteSig carries existing local file count, sample filenames, and
	// saved codecs so the sheet confirms what a redownload will overwrite.
	overwriteSig *ui.Signal[store.OverwriteInfo]
	losslessFmt  string
	mvQuality    string
	mvCodec      string
}

// download starts h, after a sheet when there is something to ask: the
// quality where the hit offers both lossless and Dolby and the server would
// take either, and whether to download again what is already downloaded.
// A paused hit resumes. An album whose record wants only the songs added
// one by one asks nothing about the library: its Download adds the whole
// album, and the tracks already downloaded stay.
func (a *App) download(h client.SearchHit) {
	a.downloadWith(h, false)
}

// downloadAgain opens the download-again confirmation sheet for h even when the
// store has not cached h's record mark yet (such as a completed job page opened
// before any resource_updated event arrives).
func (a *App) downloadAgain(h client.SearchHit) {
	a.downloadWith(h, true)
}

func (a *App) downloadWith(h client.SearchHit, forceAgain bool) {
	s := a.Store
	mark, _ := s.HitMark(h)
	r := s.HitRecord(h)
	if mark == store.MarkPaused && r != nil {
		s.Resume(domain.ResourceRef{Kind: r.Kind, ID: r.ID})
		a.Sync()
		return
	}
	priority := strs(s.Config.Value("download.quality_priority"))
	var codecs []string
	if h.Type != "music-video" {
		codecs = format.QualityChoices(h.AudioTraits, priority)
	}
	ask := downloadAsk{
		hit:         h,
		priority:    priority,
		codecs:      codecs,
		losslessFmt: strings.TrimSpace(valueText(s.Config.Value("download.lossless_format"))),
		mvQuality:   strings.TrimSpace(valueText(s.Config.Value("download.music_video_quality"))),
		mvCodec:     strings.TrimSpace(valueText(s.Config.Value("download.music_video_codec"))),
	}
	songsOnly := h.Type == "album" && r != nil && r.Kind == domain.ResourceAlbum && !r.WantedAll
	switch {
	case forceAgain:
		ask.again = store.MarkDone
	case mark == store.MarkDone || (mark == store.MarkPartial && !songsOnly):
		ask.again = mark
	}
	if ask.codecs == nil && ask.again == store.MarkNone {
		s.SubmitHit(h, nil)
		a.Sync()
		return
	}
	var ref domain.ResourceRef
	var hasRef bool
	songID := ""
	if ask.again != store.MarkNone {
		ref, hasRef = s.HitRef(h)
		if h.Type == "song" {
			songID = h.ID
		}
		localOv := s.LocalOverwrite(ref, songID)
		ask.overwriteSig = ui.NewSignalFunc(localOv, store.OverwriteInfoEqual)
	}
	ask.open = true
	target := &ask
	a.asking = target
	a.Sync()
	if hasRef && target.overwriteSig != nil && !target.overwriteSig.Peek().Loaded {
		s.InspectOverwrite(ref, songID, func(info store.OverwriteInfo) {
			if a.asking != target || !target.open {
				return
			}
			if info.Files > 0 || len(info.Samples) > 0 || len(info.Codecs) > 0 || info.Loaded {
				target.overwriteSig.Set(info)
				a.Sync()
			}
		})
	}
}

// openOrDownload opens the download in the queue a hit's mark names, or
// else downloads the hit.
func (a *App) openOrDownload(h client.SearchHit) {
	s := a.Store
	if mark, job := s.HitMark(h); mark == store.MarkActive && s.Job(job) != nil {
		a.OpenJob(job)
		return
	}
	if _, on := s.Search.Starting[store.HitKey(h)]; !on {
		a.download(h)
	}
}

// codecOrder is the chosen codec first, then the rest of the server's
// priority in its order; nil when the sheet asked nothing about quality.
func (d *downloadAsk) codecOrder() []string {
	if d.codecs == nil {
		return nil
	}
	first := d.codecs[d.codec]
	list := []string{first}
	for _, c := range d.priority {
		if c != first {
			list = append(list, c)
		}
	}
	return list
}

// overrides are a submit's: the codec order, nil without a choice.
func (d *downloadAsk) overrides() *config.DownloadOverrides {
	list := d.codecOrder()
	if list == nil {
		return nil
	}
	return &config.DownloadOverrides{QualityPriority: &list}
}

// replaces reports whether the answer downloads again what is downloaded,
// a reset of the hit's record, rather than adding what it lacks.
func (d *downloadAsk) replaces() bool {
	return d.again == store.MarkDone || (d.again == store.MarkPartial && d.all == 1)
}

// start does what the sheet's answer asks: a reset of the hit's record,
// a song's track alone, or a submit of the hit.
func (a *App) start(d *downloadAsk) {
	s := a.Store
	if !d.replaces() {
		s.SubmitHit(d.hit, d.overrides())
		return
	}
	ref, ok := s.HitRef(d.hit)
	if !ok {
		s.SubmitHit(d.hit, d.overrides())
		return
	}
	var songs []string
	if d.hit.Type == "song" {
		songs = []string{d.hit.ID}
	}
	s.Reset(ref, songs, d.codecOrder(), hitName(d.hit))
}

// downloadSheet asks what download waits on: its quality, or whether to
// replace the files on disk, or both in one sheet.
func (a *App) downloadSheet() {
	a.ensureSignals()
	ui.Watch(a.sig.downloadOpen.Get, func(open, _ bool) {
		if !open {
			if a.asking != nil {
				a.asking.open = false
			}
			a.asking = nil
		}
	})
	a.dialogBase(a.sig.downloadOpen, func(_, panel ui.Element) {
		panel.Key("download").Label(func() string {
			d := a.sig.downloadAsk.Get()
			if d == nil {
				return locales.ActionDownload()
			}
			name := clip(hitName(d.hit), 44)
			if d.again == store.MarkDone {
				return locales.DownloadSheetTitleAgain(name)
			}
			return locales.DownloadSheetTitle(name)
		}).Style(a.dialogWidth(420), style.Gap(16))
		ui.DynamicOn(a.sig.downloadAsk.Get, func(d *downloadAsk) {
			if d == nil {
				return
			}
			codecSig := ui.NewSignal(d.codec)
			allSig := ui.NewSignal(d.all)
			ui.Watch(codecSig.Get, func(v, _ int) { d.codec = v })
			ui.Watch(allSig.Get, func(v, _ int) { d.all = v })

			name := clip(hitName(d.hit), 44)
			title := locales.DownloadSheetTitle(name)
			if d.again == store.MarkDone {
				title = locales.DownloadSheetTitleAgain(name)
			}
			ui.Text(title).Style(style.FontSize(15), style.FontWeight(650), style.MaxLines(2), style.Ellipsis("…"))
			if d.codecs != nil {
				ui.Column().Style(style.Gap(8)).Children(func() {
					label(locales.DownloadSheetQuality())
					names := make([]string, len(d.codecs))
					for i, cd := range d.codecs {
						names[i] = downloadCodecName(cd)
					}
					// A row, so the track is as wide as its choices.
					ui.Row().Style(style.Wrap(true)).Children(func() { segmented("codec", codecSig, names, nil) })
				})
			}
			if d.again == store.MarkPartial {
				ui.Column().Style(style.Gap(8)).Children(func() {
					label(locales.DownloadSheetInLibrary())
					ui.Row().Style(style.Wrap(true)).Children(func() {
						segmented("all", allSig, []string{locales.DownloadSheetMissingTracks(), locales.DownloadSheetAllTracks()}, nil)
					})
				})
			}
			ui.Show(func() bool {
				return d.again == store.MarkDone || (d.again == store.MarkPartial && allSig.Get() == 1)
			}, func() {
				a.downloadOverwriteSummary(d, codecSig)
			})
			ui.Row().Style(style.Gap(8), style.Wrap(true), style.Justify(style.End), style.Padding(4, 0, 0, 0)).Children(func() {
				button(buttonPlain, locales.ActionCancel(), nil).OnClick(func() {
					d.open = false
					a.asking = nil
					a.Sync()
				})
				ui.DynamicOn(func() bool {
					return d.again == store.MarkDone || (d.again == store.MarkPartial && allSig.Get() == 1)
				}, func(replaces bool) {
					text := locales.ActionDownload()
					if replaces {
						text = locales.ActionDownloadAgain()
					}
					buttonRooms(buttonPrimary, text, icDown, false, locales.ActionDownload(), locales.ActionDownloadAgain()).OnClick(func() {
						d.codec = codecSig.Peek()
						d.all = allSig.Peek()
						a.start(d)
						d.open = false
						a.asking = nil
						a.Sync()
					})
				})
			})
		})
	})
}

func (a *App) downloadOverwriteSummary(d *downloadAsk, codecSig *ui.Signal[int]) {
	readOv := func() store.OverwriteInfo {
		if d.overwriteSig == nil {
			return store.OverwriteInfo{}
		}
		return d.overwriteSig.Get()
	}
	type ovKey struct {
		files     int
		samples   string
		saved     string
		target    string
		downgrade bool
	}
	keyMemo := ui.NewMemo(func() ovKey {
		ov := readOv()
		saved := a.formatOverwriteSaved(d, ov)
		target, targetRaw := formatOverwriteTarget(d, codecSig.Get())
		return ovKey{
			files:     ov.Files,
			samples:   strings.Join(ov.Samples, "\x00"),
			saved:     saved,
			target:    target,
			downgrade: isCodecDowngrade(ov, targetRaw),
		}
	})

	ui.DynamicOn(keyMemo.Get, func(k ovKey) {
		ov := ui.Untrack(readOv)
		headline := locales.DownloadSheetReplacesFiles()
		if k.files == 1 {
			headline = locales.DownloadSheetOverwriteOne()
		} else if k.files > 1 {
			headline = locales.DownloadSheetOverwriteMany(k.files)
		}
		hasDetails := len(ov.Samples) > 0 || k.saved != "" || k.target != ""
		if !hasDetails {
			ui.Text(headline).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
			return
		}
		ui.Column().Key("overwrite-summary").Style(
			style.Width(style.Fill),
			style.Padding(12, 0),
			style.Gap(8),
			style.BorderWidth(1, 0, 1, 0),
			style.BorderColor(adaptiveInk.Line),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(7), style.MinWidth(0)).Children(func() {
				ui.Icon(icWarn).Style(style.FontSize(13), style.TextColor(adaptiveInk.Warn), style.NoShrink(true))
				ui.Text(headline).Style(
					style.FontSize(12.5), style.FontWeight(600), style.TextColor(adaptiveInk.Fg),
					style.Grow(1), style.Shrink(1), style.MinWidth(0),
				)
			})
			if len(ov.Samples) > 0 {
				ui.Column().Key("overwrite-samples").Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
					for i, p := range ov.Samples {
						_, base := splitDisplayPath(p)
						if base == "" {
							base = p
						}
						mono(base, 11.5).Key(i).Tooltip(p).Style(
							style.TextColor(adaptiveInk.Muted),
							style.SingleLine(true), style.Ellipsis("…"), style.MinWidth(0),
						)
					}
					if extra := k.files - len(ov.Samples); extra > 0 {
						ui.Text(locales.DownloadSheetMoreFiles(extra)).Style(
							style.FontSize(11.5), style.TextColor(adaptiveInk.Faint), style.SingleLine(true),
						)
					}
				})
			}
			if k.saved != "" || k.target != "" {
				savedText := k.saved
				if savedText == "" {
					savedText = "—"
				}
				targetText := k.target
				if targetText == "" {
					targetText = "—"
				}
				targetCol := adaptiveInk.Fg
				if k.downgrade {
					targetCol = adaptiveInk.Warn
				} else if k.saved != "" && k.saved == k.target {
					targetCol = adaptiveInk.Muted
				}
				ui.Row().Key("overwrite-codecs").Style(
					style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(10),
				).Children(func() {
					label(locales.DownloadSheetFormatChange())
					ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Shrink(1), style.MinWidth(0)).Children(func() {
						metaText(savedText, 12).Style(style.FontWeight(500), style.TextColor(adaptiveInk.Muted), style.SingleLine(true), style.Ellipsis("…"))
						metaText("→", 12).Style(style.TextColor(adaptiveInk.Faint), style.NoShrink(true))
						metaText(targetText, 12).Style(style.FontWeight(650), style.TextColor(targetCol), style.SingleLine(true), style.Ellipsis("…"))
					})
				})
			}
		})
	})
}

func (a *App) formatOverwriteSaved(d *downloadAsk, ov store.OverwriteInfo) string {
	if d.hit.Type == "music-video" {
		var codecTxt string
		if len(ov.Codecs) > 0 {
			codecTxt = a.qualityText(ov.Codecs[0], 0, 0, 0)
		}
		return videoFacts(ov.QualityLabel, codecTxt)
	}
	if len(ov.Codecs) == 1 {
		return a.qualityText(ov.Codecs[0], ov.BitDepth, ov.SampleRate, ov.Bitrate)
	}
	if len(ov.Codecs) > 1 {
		parts := make([]string, 0, len(ov.Codecs))
		for _, c := range ov.Codecs {
			name := locales.CodecName(c)
			if name != "" && !slices.Contains(parts, name) {
				parts = append(parts, name)
			}
		}
		return strings.Join(parts, " · ")
	}
	return ""
}

func formatOverwriteTarget(d *downloadAsk, codecIdx int) (label, raw string) {
	if d.hit.Type == "music-video" {
		var q, c string
		if v := strings.TrimSpace(d.mvQuality); v != "" && !strings.EqualFold(v, "best") && !strings.EqualFold(v, "auto") {
			q = v
		}
		switch strings.ToLower(strings.TrimSpace(d.mvCodec)) {
		case "hevc", "h265":
			c, raw = "HEVC", "hevc"
		case "avc", "h264":
			c, raw = "H.264", "avc"
		case "auto", "":
		default:
			c, raw = strings.ToUpper(d.mvCodec), strings.ToLower(d.mvCodec)
		}
		return videoFacts(q, c), raw
	}
	var tok string
	if len(d.codecs) > 0 && codecIdx >= 0 && codecIdx < len(d.codecs) {
		tok = d.codecs[codecIdx]
	} else if len(d.priority) > 0 {
		tok = d.priority[0]
	}
	if tok == "" {
		return "", ""
	}
	low := strings.ToLower(strings.TrimSpace(tok))
	if low == "alac" && strings.EqualFold(d.losslessFmt, "flac") {
		return locales.CodecName("flac"), "flac"
	}
	return downloadTargetCodecName(low), low
}

func downloadTargetCodecName(cd string) string {
	switch cd {
	case "alac":
		return locales.CodecName("alac")
	case "ec3", "atmos":
		return locales.QualityDolbyAtmos()
	case "ac3":
		return "Dolby Digital"
	case "aac", "aac-classic":
		return "AAC 256"
	case "aac-he":
		return "HE-AAC"
	default:
		return locales.CodecName(cd)
	}
}

func isLosslessCodecToken(cd string) bool {
	low := strings.ToLower(strings.TrimSpace(cd))
	return strings.HasPrefix(low, "alac") || strings.HasPrefix(low, "flac")
}

func isCodecDowngrade(ov store.OverwriteInfo, targetRaw string) bool {
	if targetRaw == "" || isLosslessCodecToken(targetRaw) {
		return false
	}
	for _, c := range ov.Codecs {
		if isLosslessCodecToken(c) {
			return true
		}
	}
	return false
}

func downloadCodecName(cd string) string {
	switch cd {
	case "alac":
		return locales.QualityLossless()
	case "ec3":
		return locales.QualityDolbyAtmos()
	case "ac3":
		return "Dolby Digital"
	default:
		return locales.CodecName(cd)
	}
}
