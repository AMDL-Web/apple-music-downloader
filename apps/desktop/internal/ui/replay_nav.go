package ui

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/ui/uikit"
	"amdl/internal/domain"
)

type replayDashboardPhase int

const (
	replayDashEmpty replayDashboardPhase = iota
	replayDashLoading
	replayDashError
	replayDashReady
)

// replayContentSection normalizes a.replay.section for replayView's primary
// scroll stage. Only drill-in screens ("milestones" and "view:<name>") swap
// out the dashboard; the Highlight Reel ("highlights") renders as an overlay
// above the preserved dashboard.
func replayContentSection(raw string) string {
	if raw == "milestones" {
		return "milestones"
	}
	if viewName, ok := strings.CutPrefix(raw, "view:"); ok && viewName != "" {
		return raw
	}
	return ""
}

func parseReplayPeriodMonth(id string) int {
	rest, ok := strings.CutPrefix(id, "month-")
	if !ok {
		return 0
	}
	_, mPart, ok := strings.Cut(rest, "-")
	if !ok {
		return 0
	}
	m, err := strconv.Atoi(mPart)
	if err != nil || m < 1 || m > 12 {
		return 0
	}
	return m
}

func replaySkeletonKind(periodID string) string {
	if periodID == "all-time" {
		return "all-time"
	}
	if strings.HasPrefix(periodID, "month-") {
		return "month"
	}
	return "year"
}

func replaySkeletonPeriodForKind(kind string) string {
	switch kind {
	case "all-time":
		return "all-time"
	case "month":
		return "month-0-0"
	default:
		return ""
	}
}

func replayMonthsHasRhythm(m *domain.ReplayMonthIndex) bool {
	if m == nil {
		return false
	}
	for _, it := range m.Months {
		if it.ListenTimeInMinutes > 0 {
			return true
		}
	}
	return false
}

// replayPeriodDirection computes the visual relative direction (-1 leftward,
// +1 rightward, 0 none) between prevID and nextID based on the rendered order
// of the top period strip (All Time, latest year..oldest year) and the
// secondary year sub-range strip (Full Year, months in strip order).
func (a *App) replayPeriodDirection(prevID, nextID string) int {
	prevID = strings.TrimSpace(prevID)
	nextID = strings.TrimSpace(nextID)
	if prevID == "" || nextID == "" || prevID == nextID {
		return 0
	}

	var idx *domain.ReplayIndex
	if a.Store != nil {
		idx = a.Store.Replay.Index.Data
	}
	tabs := buildReplayPeriodTabs(idx)
	topIdx := func(id string) int {
		if len(tabs) == 0 {
			return -1
		}
		if id == "all-time" {
			for i, t := range tabs {
				if t.id == "all-time" {
					return i
				}
			}
			return -1
		}
		y := parseReplayPeriodYear(id)
		for i, t := range tabs {
			if t.id == id || (y > 0 && t.year == y) {
				return i
			}
		}
		return -1
	}

	if prevTop, nextTop := topIdx(prevID), topIdx(nextID); prevTop >= 0 && nextTop >= 0 && prevTop != nextTop {
		return uikit.SwitchDir(prevTop, nextTop)
	}

	prevYear := parseReplayPeriodYear(prevID)
	nextYear := parseReplayPeriodYear(nextID)
	if prevID == "all-time" && nextID != "all-time" {
		return 1
	}
	if nextID == "all-time" && prevID != "all-time" {
		return -1
	}
	if prevYear > 0 && nextYear > 0 && prevYear != nextYear {
		// Years are laid out descending left-to-right (e.g. 2026 then 2025).
		if nextYear < prevYear {
			return 1
		}
		return -1
	}

	if prevYear > 0 && prevYear == nextYear {
		yearID := fmt.Sprintf("year-%d", prevYear)
		var mIdx *domain.ReplayMonthIndex
		if a.Store != nil {
			mIdx = a.Store.Replay.Months[prevYear].Data
		}
		subIdx := func(id string) int {
			if id == yearID {
				return 0
			}
			if mIdx != nil && len(mIdx.Months) > 0 {
				wantMonth := parseReplayPeriodMonth(id)
				for i, m := range mIdx.Months {
					if m.ID == id || (wantMonth > 0 && m.Month == wantMonth) {
						return i + 1
					}
				}
			}
			if m := parseReplayPeriodMonth(id); m > 0 {
				return m
			}
			return -1
		}
		if prevSub, nextSub := subIdx(prevID), subIdx(nextID); prevSub >= 0 && nextSub >= 0 && prevSub != nextSub {
			return uikit.SwitchDir(prevSub, nextSub)
		}
	}

	return 0
}

func (a *App) replayCurrentScrollY() float32 {
	st := a.scrolls["replay"]
	if st == nil {
		return 0
	}
	if _, ty, ok := st.Target(); ok {
		return ty
	}
	return st.Y()
}

func (a *App) resetReplayScroll() {
	a.replay.scrollRestore = false
	if st := a.scrolls["replay"]; st != nil {
		st.ScrollTo(0, 0)
		if a.scrollSeen != nil {
			a.scrollSeen["replay"] = 0
		}
	}
}

func (a *App) clearSavedReplayScroll() {
	a.replay.scrollY = 0
	a.replay.scrollSavedAccount = ""
	a.replay.scrollSavedPeriod = ""
	a.replay.scrollRestore = false
}

func (a *App) saveReplayDashboardScroll(periodID string) {
	acct := a.activeReplayAccount()
	periodID = strings.TrimSpace(periodID)
	if periodID == "" {
		a.clearSavedReplayScroll()
		return
	}
	y := a.replayCurrentScrollY()
	if y == 0 && a.replay.scrollRestore && a.replay.scrollSavedAccount == acct && a.replay.scrollSavedPeriod == periodID && a.replay.scrollY > 0 {
		y = a.replay.scrollY
	}
	a.replay.scrollY = y
	a.replay.scrollSavedAccount = acct
	a.replay.scrollSavedPeriod = periodID
	a.replay.scrollRestore = false
}

func (a *App) hasSavedReplayDashboardScroll() bool {
	return a.replay.scrollY > 0 &&
		a.replay.scrollSavedPeriod != "" &&
		a.replay.scrollSavedAccount == a.activeReplayAccount() &&
		a.replay.scrollSavedPeriod == a.activeReplayPeriodID()
}

func (a *App) applyReplayScrollRestoreNow() {
	if !a.replay.scrollRestore || !a.hasSavedReplayDashboardScroll() {
		return
	}
	if st := a.scrolls["replay"]; st != nil {
		st.ScrollTo(0, a.replay.scrollY)
		if a.scrollSeen != nil {
			a.scrollSeen["replay"] = a.replay.scrollY
		}
	}
}

// bindReplayScrollRestoreEffect restores the saved dashboard scroll position
// once the returned dashboard has laid out its real content height, preventing
// premature clamping against a short drill-in view or loading skeleton.
func (a *App) bindReplayScrollRestoreEffect(st *ui.ScrollState) {
	if st == nil {
		return
	}
	ui.Effect(func() {
		_ = a.sig.revReplayUI.Get()
		_ = a.sig.revReplay.Get()
		maxY := st.MaxY()
		if !a.replay.scrollRestore {
			return
		}
		if replayContentSection(a.replay.section) != "" {
			return
		}
		if !a.hasSavedReplayDashboardScroll() {
			a.replay.scrollRestore = false
			return
		}
		if a.Store == nil {
			return
		}
		periodID := a.activeReplayPeriodID()
		pSt := a.Store.Replay.Periods[periodID]
		if pSt.Data == nil {
			return
		}
		if maxY <= 0 {
			return
		}
		target := min(a.replay.scrollY, maxY)
		if st.Y() != target {
			if a.scrollSeen != nil {
				a.scrollSeen["replay"] = target
			}
			st.ScrollTo(0, target)
		}
		if strings.HasPrefix(periodID, "year-") && maxY < a.replay.scrollY {
			if year := parseReplayPeriodYear(periodID); year > 0 && a.Store.Replay.Months[year].Loading {
				return
			}
		}
		a.replay.scrollRestore = false
	})
}

// bindReplayMonthPillSelection animates the active capsule fill smoothly
// beneath the retained secondary month pills in the exact visual direction,
// snapping immediately when PageMotion is false or ReduceMotion is enabled.
func (a *App) bindReplayMonthPillSelection(row ui.Element, selected *ui.Signal[int], pills []ui.Element) func() bool {
	c := ui.Current()
	phase := ui.NewAnimated(1, uikit.SegmentSlide)
	var from ui.Rect
	local := func(i int) ui.Rect {
		if i < 0 || i >= len(pills) || !pills[i].Valid() || !row.Valid() {
			return ui.Rect{}
		}
		r, parent := pills[i].LayoutBounds(), row.LayoutBounds()
		r.X -= parent.X
		r.Y -= parent.Y
		return r
	}
	rowSize := row.Size()
	type layoutEpoch struct {
		locale string
		width  float32
	}
	lastLocale := c.Locale()
	ui.Watch(func() layoutEpoch {
		return layoutEpoch{locale: c.Locale(), width: rowSize.Get().Width}
	}, func(next, prev layoutEpoch) {
		if next != prev {
			lastLocale = next.locale
			from = ui.Rect{}
			phase.Jump(1)
			row.Repaint()
		}
	})
	ui.Watch(selected.Get, func(next, prev int) {
		if !a.PageMotion || c.Preferences().ReduceMotion || c.Locale() != lastLocale {
			lastLocale = c.Locale()
			from = ui.Rect{}
			phase.Jump(1)
			return
		}
		start := local(prev)
		if phase.Peek() < 1 && !start.Empty() {
			start = uikit.SelectionBox(from, start, phase.Peek())
		}
		from = start
		target := local(next)
		if from.Empty() || target.Empty() || from == target {
			phase.Jump(1)
			return
		}
		phase.Jump(0)
		phase.Animate(1, uikit.ControlMotion(c, "Selection", uikit.SegmentSlide))
	})
	ui.Effect(func() {
		_ = phase.Get()
		row.Repaint()
	})
	row.Draw(func(p *ui.Painter, at ui.Rect) {
		t := phase.Peek()
		if t >= 1 {
			return
		}
		target := local(selected.Peek())
		if target.Empty() {
			return
		}
		r := uikit.SelectionBox(from, target, t)
		r.X += at.X
		r.Y += at.Y
		p.Fill(r, adaptiveInk.Track, radiusFull)
	})
	still := ui.NewMemo(func() bool { return phase.Get() >= 1 })
	return still.Get
}
