package ui

import (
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
	ask := downloadAsk{hit: h, priority: priority, codecs: codecs}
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
	ask.open = true
	a.asking = &ask
	a.Sync()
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
			switch d.again {
			case store.MarkPartial:
				ui.Column().Style(style.Gap(8)).Children(func() {
					label(locales.DownloadSheetInLibrary())
					ui.Row().Style(style.Wrap(true)).Children(func() {
						segmented("all", allSig, []string{locales.DownloadSheetMissingTracks(), locales.DownloadSheetAllTracks()}, nil)
					})
				})
			case store.MarkDone:
				ui.Text(locales.DownloadSheetReplacesFiles()).Style(style.FontSize(13), style.TextColor(adaptiveInk.Muted))
			}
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
