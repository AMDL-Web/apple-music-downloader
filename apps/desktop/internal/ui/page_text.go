package ui

import (
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/format"
)

// Resolve the common faces after first paint. Shape whole labels with the
// same wrap options and ink as the destination. Both are cache keys.
type pageLabel struct {
	text  string
	attrs s.Attr
	ink   s.Color
}

func (a *App) primePageText(c *ui.Context) {
	if runtime.GOOS == "linux" {
		a.primeQueueOnShow(c)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		// Early navigation can interrupt the first batch on Pango and
		// Core Text, leaving the next page to shape all its labels at once.
		// Resume on the settled page, without polling during motion.
		prepared := false
		ui.Effect(func() {
			if runtime.GOOS == "linux" && c.PreparingGPU() {
				return
			}
			if !prepared && !c.WindowHidden().Get() && !a.scrolling() && a.sig.screen.Get() != ScreenSetup {
				a.preparePageLabels(c, func() { prepared = true })
			}
		})
		return
	}
	a.preparePageLabels(c, nil)
}

// Under Linux, a click can beat the second frame, while the window
// still paints in software. Resolve the queue's first Pango fallback
// faces once Home is visible. Leave glyph uploads for the GPU frames.
func (a *App) primeQueueOnShow(c *ui.Context) {
	var started bool
	var stop atomic.Bool
	ui.OnCleanup(func() { stop.Store(true) })
	ui.Effect(func() {
		if c.WindowHidden().Get() {
			stop.Store(true)
		}
	})
	ui.AfterFrame(func() {
		if started {
			return
		}
		started = true
		if c.WindowHidden().Peek() {
			return
		}
		family := c.Theme().Font
		// Cover all distinct font size/weight/family faces used across Queue,
		// Album Detail, Library, Settings, and Player so cold Pango/fontconfig
		// resolution finishes in the background before the user navigates.
		attrs := [...]s.Attr{
			s.Of(s.FontSize(12.5), s.FontWeight(650)),
			stPillText,
			displayStyle(heroTitle),
			s.FontSize(heroBy),
			tagTextStyle(),
			segmentLabel,
			s.FontSize(12),
			s.Of(s.FontSize(12.5), s.FontWeight(500)),
			displayStyle(22),
			// Album detail hero & track rows
			displayStyle(52),
			displayStyle(36),
			displayStyle(34),
			displayStyle(26),
			s.Of(s.FontSize(17), s.FontWeight(600)),
			s.Of(s.FontSize(14), s.FontWeight(600)),
			s.Of(s.FontSize(13), s.FontWeight(600)),
			s.Of(s.FontSize(13), s.FontWeight(500)),
			stRowTitle,
			stRowSub,
			monoStyle(11),
			// Settings headings & cards
			s.Of(s.FontSize(16), s.FontWeight(650)),
			displayStyle(20),
			displayStyle(30),
			s.Of(s.FontSize(11.5), s.FontWeight(600)),
			metaStyle(11),
			// Player queue
			s.Of(s.FontSize(17*1.35), s.FontWeight(700)),
			s.Of(s.FontSize(17*.84)),
			monoStyle(17 * .8),
		}
		var fonts [len(attrs)]ui.Font
		for i, attr := range attrs {
			st := s.Resolve(attr)
			name := st.Font()
			if name == "" {
				name = family
			}
			fonts[i] = ui.Font{
				Family: name, Size: st.FontSize(),
				Weight: int(st.FontWeight()), Features: st.FontFeatures(),
			}
		}
		// Keep the worker independent of the window. Shape serializes one
		// short sample at a time with foreground text work.
		sample := locales.NavQueue() + " A0"
		go func() {
			for _, font := range fonts {
				if stop.Load() {
					return
				}
				ui.Shape(sample, font)
				runtime.Gosched()
			}
		}()
	})
}

func (a *App) preparePageLabels(c *ui.Context, done func()) {
	start := a.Screen
	var pending []pageLabel
	first, queue := true, start == ScreenHome
	ui.OnFrame(func(ui.Frame) (again bool) {
		defer func() {
			if !again {
				pending = nil
			}
		}()
		if c.WindowHidden().Peek() || start != a.Screen || a.scrolling() {
			return false
		}
		if first {
			first = false
			return true
		}
		if pending == nil {
			pending = a.pageLabels()
		}
		t := time.Now()
		for count := 1; ; count++ {
			if len(pending) == 0 {
				if done != nil {
					done()
					done = nil
				}
				if !queue {
					return false
				}
				queue = false
				pending = a.queueLabels(c)
				if len(pending) == 0 {
					return false
				}
			}
			hint := pending[0]
			pending = pending[1:]
			if len(hint.text) == 0 || len(hint.text) > 256 {
				continue
			}
			l := c.ShapeText(hint.text, hint.attrs, 0)
			c.PrepareText(l, hint.ink)
			// A cold platform font match can take the whole allowance by
			// itself. Leave the rest of this frame for the current page.
			if count >= 4 || time.Since(t) >= 1200*time.Microsecond {
				return true
			}
		}
	})
}

func (a *App) pageLabels() []pageLabel {
	fg, muted := adaptiveInk.Fg, adaptiveInk.Muted
	const digits = "0123456789"
	single := func(size float32, weight s.Weight) s.Attr {
		return s.Of(s.FontSize(size), s.FontWeight(weight), s.SingleLine(true))
	}
	heading := func(size float32) s.Attr { return s.Of(displayStyle(size), s.SingleLine(true)) }
	page := single(13, 500)
	card := s.Of(single(13, 600), s.Ellipsis("…"))
	chip := s.Of(metaStyle(11), s.FontWeight(600), s.SingleLine(true), s.Ellipsis("…"))
	unit := single(30*.44, 600)
	foot := s.Of(stRowSub, s.FontFeatures("tnum"))
	labels := []pageLabel{
		{locales.NavLibrary(), displayStyle(22), fg},
		{locales.NavQueue(), heading(22), fg},
		{locales.QueueTabAll(), segmentLabel, fg},
		{locales.QueueNewestFirst(), s.FontSize(12), muted},
		{locales.ActionClear(), single(12.5, 500), muted},
		{locales.NavSettings(), s.Of(s.FontSize(16), s.FontWeight(650)), fg},
		{locales.SettingsNavStatus(), single(13, 600), fg},
		{locales.SettingsNavStatus(), heading(20), fg},
		{locales.StatusNeedsLook(), s.Of(heading(30), s.Ellipsis("…")), fg},
		{locales.StatusSignedOut(), s.Of(heading(30), s.Ellipsis("…")), fg},
		{locales.StatusLogInToDecrypt(), foot, muted},
		{locales.SettingsLogsNoErrors(), displayStyle(26), fg},
		{locales.ActivityFinished(), stPillText, muted},
		{locales.RecordStatusNotDownloaded(), stPillText, muted},
		{digits, s.Of(metaStyle(11), s.SingleLine(true)), muted},
		{digits, chip, muted},
		{locales.StatusAllGood(), s.Of(heading(30), s.Ellipsis("…")), fg},
		{locales.StatusOff(), displayStyle(26), fg},
		{locales.StatusNoHooks(), s.Of(heading(26), s.Ellipsis("…")), fg},
		{locales.ActionDetails(), single(12.5, 650), fg},
		{digits, heading(30), fg},
		{digits, foot, muted},
		{locales.SettingsTracksUnit(0), unit, muted},
	}
	if runtime.GOOS == "js" {
		// The same short captions recur on most boards, even before the
		// first server response tells us the values next to them.
		for _, v := range []string{locales.StatusQueueDepth(0, 0), locales.StatusIntervalMin(0), locales.StatusEngineRemote(), locales.StatusEngineNative(), locales.SettingsLogs24h()} {
			labels = append(labels, pageLabel{v, chip, muted})
		}
		for _, v := range []string{locales.StatusAllAnswerUptime(uptime(0)), locales.StatusDownloadPool(0), locales.StatusNoLibrarySync(), locales.StatusDays(store.StatsDays) + " · " + locales.StatusWritten(""), locales.StatusUsed("", 0), locales.SettingsLogsNoSay()} {
			labels = append(labels, pageLabel{v, foot, muted})
		}
		for _, v := range []string{locales.StatusOfBusy(0), locales.PanelFreeUnit("")} {
			labels = append(labels, pageLabel{v, unit, muted})
		}
		for _, v := range []string{locales.ActionTest(), locales.ActionTesting()} {
			labels = append(labels, pageLabel{v, single(12.5, 500), fg})
		}
	}
	if runtime.GOOS == "linux" {
		// Resolve Pango's fallback fonts before the queue opens.
		labels = append(labels, pageLabel{digits, displayStyle(heroTitle), fg}, pageLabel{digits, s.FontSize(heroBy), muted}, pageLabel{digits, stPillText, muted})
	}
	if runtime.GOOS == "windows" {
		return labels
	}
	for _, g := range settingsNav {
		if g.title != nil {
			labels = append(labels, pageLabel{g.title(), single(11.5, 600), muted})
		}
		for _, p := range g.pages {
			if p.id == "" || !a.showSettingsPage(p) {
				continue
			}
			labels = append(labels, pageLabel{p.label(), page, muted})
			if slices.Contains(statusBoardOrder, p.id) {
				labels = append(labels, pageLabel{p.label(), card, fg})
			}
			if runtime.GOOS == "linux" {
				continue
			}
			switch p.id {
			case "account", "library_sync", "quality":
				labels = append(labels, pageLabel{p.label(), heading(20), fg})
				for _, f := range fieldsOf(p.id) {
					labels = append(labels, pageLabel{f.Label(), s.Of(s.FontSize(13), s.FontWeight(600)), fg}, pageLabel{f.Help(), stRowSub, muted})
				}
			}
		}
	}
	return labels
}

// Sample only the first screen of the local feed. Finished jobs and the
// merged queue history can be entirely different lists. Do not open a tab,
// advance a cursor, or retain the queue after this pass.
func (a *App) queueLabels(c *ui.Context) []pageLabel {
	if a.Store == nil || !a.Store.Loaded {
		return nil
	}
	fg, muted := adaptiveInk.Fg, adaptiveInk.Muted
	labels := make([]pageLabel, 0, 48)
	for i, label := range []func(string) string{locales.QueueTabActive, locales.QueueTabDone, locales.QueueTabFailed} {
		n := a.Store.QueueCount(store.TabActive + store.Tab(i))
		labels = append(labels, pageLabel{label(strconv.Itoa(n)), segmentLabel, muted})
		if n < 100 {
			labels = append(labels, pageLabel{label(queueTabRoom(n)), segmentLabel, muted})
		}
	}
	if j := a.heroJob(); j != nil {
		colors := heroColorsFor(jobPalette(j, false), a.rawTokens(c))
		size := float32(heroTitle)
		if a.heroCompact() {
			size = heroTitleCompact
		}
		labels = append(labels, pageLabel{j.Name(), displayStyleFor(j.Name(), size), colors.title}, pageLabel{j.By(), s.Of(s.FontSize(heroBy), s.SingleLine(true), s.Ellipsis("…")), colors.meta})
		tag := s.Of(tagTextStyle(), s.SingleLine(true))
		if q := jobQuality(j); q != "" {
			labels = append(labels, pageLabel{q, tag, colors.meta})
		}
		if n := a.heroTrackCount(j); n > 0 {
			labels = append(labels, pageLabel{locales.CountTracks(n), tag, colors.meta})
		}
		if j.FinishedAt != nil && j.Bytes() > 0 {
			num, unit, _ := strings.Cut(format.Bytes(j.Bytes()), " ")
			labels = append(labels, pageLabel{num, s.Of(displayStyle(52), s.LetterSpacing(-1.5), s.FontFeatures("tnum")), colors.title}, pageLabel{unit, s.Of(s.FontSize(20), s.FontWeight(700)), colors.meta})
		}
		if size == heroTitle && len(j.Name()) <= 256 && runtime.GOOS != "windows" {
			page := a.pageWidth()
			d := pageHero(page, false)
			labels = append(labels, pageLabel{j.Name(), displayStyleFor(j.Name(), d.titleFor(j.Name())), fg})
		}
		if j.FinishedAt != nil {
			text, st := latestKicker(j), stLabelCJK
			if !isCJK() {
				text, st = strings.ToUpper(text), stLabelLatin
			}
			labels = append(labels, pageLabel{text, st, colors.label})
		}
	}
	tab := store.Tab(a.Tab)
	if tab < store.TabAll || tab > store.TabFailed {
		return labels
	}
	rows, _ := a.Store.QueueRows(tab)
	for _, r := range rows[:min(9, len(rows))] {
		var name, sub string
		switch {
		case r.Record != nil:
			name, sub = recordName(*r.Record), a.recordSub(r.Record)
			if r.Record.TracksWanted > 0 {
				count := strconv.Itoa(r.Record.TracksDone) + "/" + strconv.Itoa(r.Record.TracksWanted)
				labels = append(labels, pageLabel{count, monoStyle(11), muted})
			}
		case r.Run != nil:
			name, sub = r.Run.Name(), a.jobSubtitle(r.Run)
		default:
			continue
		}
		labels = append(labels, pageLabel{name, stRowTitle, fg}, pageLabel{sub, stRowSub, muted})
	}
	return labels
}
