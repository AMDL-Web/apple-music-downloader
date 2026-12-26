package tui

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"charm.land/lipgloss/v2"

	"amdl/internal/format"
)

// menuRows bounds the / menu.
const menuRows = 6

// viewportFooter renders a unified scroll/count indicator when a list panel
// overflows its visible window.
func viewportFooter(t theme, start, shown, total, w int) string {
	if shown >= total || total <= 0 {
		return ""
	}
	var arrows string
	switch {
	case start > 0 && start+shown < total:
		arrows = " · ↑↓"
	case start > 0:
		arrows = " · ↑"
	default:
		arrows = " · ↓"
	}
	return truncStyled("  "+t.style(t.dim).Render(fmt.Sprintf("%d–%d / %d%s", start+1, start+shown, total, arrows)), w)
}

// rowStyle is a list row's palette: the selected row carries a background
// across its whole width, so every piece of it has to.
type rowStyle struct {
	t   theme
	sel bool
}

func (r rowStyle) s(c color.Color) lipgloss.Style {
	st := r.t.style(c)
	if r.sel {
		st = st.Background(r.t.sel)
	}
	return st
}

func (r rowStyle) bold(c color.Color) lipgloss.Style { return r.s(c).Bold(r.sel) }

// fill pads a row to w columns in the row's background.
func (r rowStyle) fill(line string, w int) string {
	if d := w - lipgloss.Width(line); d > 0 {
		line += r.s(r.t.fg).Render(strings.Repeat(" ", d))
	}
	return line
}

// panelView is what opens below the prompt, in at most room rows.
func (m *model) panelView(w, room int) string {
	t := m.theme
	switch m.panel {
	case panelPreview:
		return m.previewView(w)
	case panelResults:
		return m.resultsView(w, room)
	case panelConfirm:
		return "  " + t.style(t.bad).Render(trunc(m.confirm.prompt, w-2))
	case panelLogin:
		head := "sign in"
		if what := map[string]string{"username": "Apple ID", "password": "password", "code": "two-step code"}[m.loginSt.step]; what != "" {
			head += " · " + what
		}
		return "  " + t.style(t.dim).Render(trunc(head, w-2))
	case panelHelp:
		return m.helpView(w, room)
	case panelAsk:
		return m.askView(w)
	case panelPriority:
		return m.priorityView(w, room)
	case panelQueue:
		return m.queueView(w, room)
	}
	return m.menuView(w, room)
}

func (m *model) menuView(w, room int) string {
	ms := m.menu()
	if len(ms) == 0 {
		return ""
	}
	t := m.theme
	capRows := min(menuRows, max(1, room))
	overflow := len(ms) > capRows
	rows := min(len(ms), capRows)
	if overflow && room > 1 && rows == room {
		rows = max(1, room-1)
	}
	sel := min(m.menuSel, len(ms)-1)
	start := 0
	if sel >= rows {
		start = sel - rows + 1
	}
	var lines []string
	for i := start; i < start+rows; i++ {
		s := ms[i]
		r := rowStyle{t, i == sel}
		mark := "  "
		if r.sel {
			mark = "▸ "
		}
		line := "  " + r.s(t.accent).Render(mark) + r.bold(t.fg).Render(pad(s.name, 10))
		if w >= narrowCols {
			line += r.s(t.dim).Render(pad(s.args, 9) + trunc(s.help, w-25))
		}
		lines = append(lines, r.fill(line, w))
	}
	if footer := viewportFooter(t, start, rows, len(ms), w); footer != "" && len(lines) < room {
		lines = append(lines, footer)
	}
	return strings.Join(lines, "\n")
}

func (m *model) previewView(w int) string {
	t := m.theme
	var lines []string
	for _, p := range m.preview {
		if p.err != nil {
			lines = append(lines, truncStyled("  "+t.style(t.bad).Render("✗ ")+t.style(t.fg).Render(linkName(p.link))+t.style(t.dim).Render(" · "+errText(p.err)), w))
			continue
		}
		l := p.l
		accent := t.albumAccent(l.ArtworkBgColor)
		titleMax := min(w/2, max(10, w-20))
		line := "  " + t.style(accent).Render("◆ ") + t.bold().Render(trunc(l.Title, titleMax))
		var facts []string
		if l.ArtistName != "" {
			facts = append(facts, l.ArtistName)
		}
		facts = append(facts, l.Type)
		if len(l.ReleaseDate) >= 4 {
			facts = append(facts, l.ReleaseDate[:4])
		}
		if l.TrackCount > 0 {
			facts = append(facts, trackCount(l.TrackCount))
		}
		if l.AppleDigitalMaster && w >= wideCols {
			facts = append(facts, "Apple Digital Master")
		}
		lines = append(lines, truncStyled(line+t.style(t.dim).Render(" · "+strings.Join(facts, " · ")), w))
	}
	return strings.Join(lines, "\n")
}

func (m *model) resultsView(w, room int) string {
	t := m.theme
	r := m.res
	head := "search · " + r.term
	if r.artist != nil {
		head = r.artist.Name + " · albums"
	}
	vis := r.visible()
	line := "  " + t.style(t.fg).Render(trunc(head, max(8, w/2)))
	if r.artist == nil && w >= narrowCols {
		var tabs []string
		for i, f := range filters {
			s := t.style(t.dim)
			if i == r.filter {
				s = t.bold().Underline(true)
			}
			tabs = append(tabs, s.Render(f))
		}
		line += "   " + strings.Join(tabs, "  ")
	}
	if r.loading {
		line += t.style(t.dim).Render("  · loading…")
	}
	lines := []string{truncStyled(line, w)}
	if r.err != "" {
		lines = append(lines, "  "+t.style(t.bad).Render(trunc(r.err, w-2)))
	}
	if len(vis) == 0 && r.err == "" && !r.loading {
		none := "nothing found for “" + r.term + "”"
		if r.artist != nil {
			none = "no albums"
		}
		lines = append(lines, "  "+t.style(t.dim).Render(trunc(none, w-2)))
	}
	avail := max(1, room-len(lines))
	needFooter := len(vis) > avail && avail > 1
	if needFooter {
		avail--
	}
	maxRows := min(len(vis), avail)
	start := 0
	if r.cursor >= maxRows {
		start = r.cursor - maxRows + 1
	}
	typeW := 9
	if w < 54 {
		typeW = 6
	}
	prefixW := 2 + 2 + 2 + typeW // "  " + mark + box + type
	rem := max(10, w-prefixW)
	nameW := min(max(12, rem*38/100), 46)
	if rem < 22 {
		nameW = rem
	}
	for row := start; row < start+maxRows && row < len(vis); row++ {
		p := r.items[vis[row]]
		h := p.hit
		rs := rowStyle{t, row == r.cursor}
		mark := "  "
		if rs.sel {
			mark = "▸ "
		}
		box := rs.s(t.dim).Render("○ ")
		if p.selected {
			box = rs.s(t.accent).Render("● ")
		}
		typeLabel := h.Type
		if typeW < 9 {
			switch h.Type {
			case "playlist":
				typeLabel = "list"
			case "artist":
				typeLabel = "art"
			}
		}
		line := "  " + rs.s(t.accent).Render(mark) + box + rs.s(t.dim).Render(pad(trunc(typeLabel, typeW-1), typeW)) + rs.bold(t.fg).Render(pad(trunc(h.Name, nameW), nameW))
		var facts []string
		if h.ArtistName != "" && h.Type != "artist" {
			facts = append(facts, h.ArtistName)
		}
		if len(h.ReleaseDate) >= 4 {
			facts = append(facts, h.ReleaseDate[:4])
		}
		if h.TrackCount > 0 && w >= 64 {
			facts = append(facts, trackCount(h.TrackCount))
		}
		if h.DurationMS > 0 && w >= 64 {
			facts = append(facts, format.Duration(time.Duration(h.DurationMS)*time.Millisecond))
		}
		hmark := hitMark(h)
		if w < mediumCols && hmark == "✓ in library" {
			hmark = "✓"
		} else if w < mediumCols && hmark == "↻ downloading" {
			hmark = "↻"
		}
		markReserve := 0
		if hmark != "" {
			markReserve = lipgloss.Width(hmark) + 2
		}
		factW := w - lipgloss.Width(line) - 2 - markReserve
		if factW >= 6 {
			line += rs.s(t.dim).Render("  " + pad(trunc(strings.Join(facts, " · "), factW), factW))
			if hmark != "" {
				line += rs.s(t.ok).Render("  " + hmark)
			}
		} else if hmark != "" && w-lipgloss.Width(line)-2 >= lipgloss.Width(hmark) {
			line += rs.s(t.ok).Render("  " + hmark)
		}
		lines = append(lines, rs.fill(truncStyled(line, w), w))
	}
	if needFooter {
		if footer := viewportFooter(t, start, maxRows, len(vis), w); footer != "" {
			lines = append(lines, footer)
		}
	}
	return strings.Join(lines, "\n")
}

func (m *model) helpView(w, room int) string {
	t := m.theme
	keys := [][2]string{
		{"enter", "search, or open a link"},
		{"↑ ↓", "history; move in a list"},
		{"tab", "complete; change the filter"},
		{"space", "select in search"},
		{"shift+↑ ↓", "move in /quality and /queue"},
		{"shift+home", "move to the first place"},
		{"shift+end", "move to the last place"},
		{"ctrl+o", "all tracks of the first job"},
		{"ctrl+t", "every job in progress"},
		{"/", "commands"},
		{"ctrl+l", "clear and reprint the session"},
		{"esc", "close the panel or clear"},
		{"ctrl+c ×2", "quit; downloads go on"},
	}
	// Only split shortcuts into 2 columns when each column fits every
	// description without truncation.
	cols := 1
	if w >= 88 {
		cols = 2
	}
	colW := (w - 2) / cols
	all := []string{"  " + t.bold().Render("shortcuts")}
	for i := 0; i < len(keys); i += cols {
		line := "  "
		for c := 0; c < cols && i+c < len(keys); c++ {
			k := keys[i+c]
			cell := t.style(t.fg).Render(pad(k[0], 11)) + t.style(t.dim).Render(trunc(k[1], max(6, colW-13)))
			if c < cols-1 {
				cell = pad(cell, colW)
			}
			line += cell
		}
		all = append(all, truncStyled(line, w))
	}
	all = append(all, "  "+t.bold().Render("commands"))
	for _, s := range slashes {
		line := "  " + t.style(t.fg).Render(pad(s.name, 11))
		if w >= narrowCols {
			line += t.style(t.dim).Render(pad(s.args, 9) + trunc(s.help, max(6, w-22)))
		} else {
			line += t.style(t.dim).Render(trunc(s.help, max(6, w-13)))
		}
		all = append(all, truncStyled(line, w))
	}
	if room <= 0 || len(all) <= room {
		m.helpScroll = 0
		return strings.Join(all, "\n")
	}
	visRows := max(1, room-1)
	maxStart := max(0, len(all)-visRows)
	m.helpScroll = min(max(0, m.helpScroll), maxStart)
	shown := make([]string, 0, visRows+1)
	shown = append(shown, all[m.helpScroll:m.helpScroll+visRows]...)
	if footer := viewportFooter(t, m.helpScroll, visRows, len(all), w); footer != "" {
		shown = append(shown, footer)
	}
	return strings.Join(shown, "\n")
}
