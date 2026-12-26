package tui

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/format"
)

// Width breakpoints of the live region.
const (
	maxCols    = 160 // wider terminals keep this width rather than stretch overly wide
	wideCols   = 100 // track rows say why a track failed
	mediumCols = 72  // cards show full quality/speed and track rows carry full status words
	narrowCols = 48  // below this, cards drop their track rows
	boxCols    = 40  // below this, the prompt loses its border
)

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// contentWidth is the width the live region and scrollback are laid out in.
func (m *model) contentWidth() int { return min(max(m.width, 20), maxCols) }

func (m *model) View() tea.View {
	if m.quitting {
		return tea.NewView("")
	}
	w := m.contentWidth()
	var top []string
	if !m.headerDone {
		top = append(top, m.header(w))
	}
	prompt := m.prompt(w)
	promptH := strings.Count(prompt, "\n") + 1
	status := m.status(w)
	fixed := promptH + 1 + len(top)
	if len(top) > 0 {
		fixed += strings.Count(top[0], "\n")
	}
	room := max(1, m.height-1-fixed) // one row spare, so the region never fills the screen
	panel := m.panelView(w, room)
	if panel != "" {
		room -= strings.Count(panel, "\n") + 1
	}
	// The cards wait for the banner to go to the scrollback: printing it
	// above a region that holds both would scroll the banner's first rows
	// off a short terminal (println).
	if c := m.cards(w, room); c != "" && m.headerDone {
		top = append(top, c)
	}
	m.promptRow = 0
	for _, b := range top {
		m.promptRow += strings.Count(b, "\n") + 1
	}
	blocks := append(top, prompt)
	if panel != "" {
		blocks = append(blocks, panel)
	}
	blocks = append(blocks, status)
	v := tea.NewView(strings.Join(blocks, "\n"))
	if c := m.input.Cursor(); c != nil && m.busy == "" {
		c.X += m.promptInset
		c.Y += m.promptRow
		if promptH > 1 {
			c.Y++
		}
		v.Cursor = c
	}
	if pct, ok := m.overall(); ok {
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarDefault, pct)
	}
	return v
}

func (m *model) you(s string) string {
	return m.theme.style(m.theme.accent).Render("> ") + m.theme.style(m.theme.fg).Render(s)
}

func (m *model) reply(s string) string {
	return m.theme.style(m.theme.dim).Render("  ⎿ ") + s
}

func jobName(j domain.Job) string {
	if j.Title != "" {
		return j.Title
	}
	return linkName(j.Input)
}

// linkName is what a link names before its title is known: the slug of an
// Apple Music link, "nothing-here" for music.apple.com/cn/album/nothing-here/1,
// else the link.
func linkName(link string) string {
	u, err := url.Parse(link)
	if err != nil || !strings.HasSuffix(u.Host, "music.apple.com") {
		return link
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 4 && parts[2] != "" {
		if s, err := url.PathUnescape(parts[2]); err == nil {
			return s
		}
	}
	return link
}

// ref is how a person names a job to the commands: its stable short job ID
// (expanded beyond 6 characters automatically if two known jobs collide), so
// references never shift when earlier jobs are removed or the TUI restarts.
func (m *model) ref(id string) string {
	return m.shortRef(id)
}

func (m *model) shortRef(id string) string {
	s := strings.TrimPrefix(id, "job_")
	if s == "" {
		return id
	}
	n := min(6, len(s))
	for n < len(s) {
		prefix := s[:n]
		collision := false
		for other := range m.known {
			if other != id && strings.HasPrefix(strings.TrimPrefix(other, "job_"), prefix) {
				collision = true
				break
			}
		}
		if !collision {
			for other := range m.jobs {
				if other != id && strings.HasPrefix(strings.TrimPrefix(other, "job_"), prefix) {
					collision = true
					break
				}
			}
		}
		if !collision {
			break
		}
		n++
	}
	return s[:n]
}

// finishedLine is what goes into scrollback when a job ends.
func (m *model) finishedLine(j domain.Job, d *client.DownloadDetail, n int) string {
	t := m.theme
	mark, c := "✓ ", t.ok
	switch j.Status {
	case domain.JobFailed:
		mark, c = "✗ ", t.bad
	case domain.JobCancelled:
		mark, c = "⊘ ", t.dim
	}
	dim := t.style(t.dim)
	var parts []string
	if j.TotalItems > 0 {
		saved := dim.Render(fmt.Sprintf("%d/%d saved", j.CompletedItems+j.SkippedItems, j.TotalItems))
		if j.FailedItems > 0 {
			saved += " " + t.style(t.bad).Render(fmt.Sprintf("✗%d", j.FailedItems))
		}
		parts = append(parts, saved)
	}
	if j.SkippedItems > 0 {
		parts = append(parts, dim.Render(fmt.Sprintf("%d already on disk", j.SkippedItems)))
	}
	if d != nil {
		var size int64
		quality := ""
		damagedFrames := 0
		patchedOnlyPackets := 0
		var downgradedCodecs []string
		var lateralCodecs []string
		for _, it := range d.Items {
			size += it.FileSize
			if quality == "" && it.Finished() {
				quality = format.Quality(it.Codec, it.BitDepth, it.SampleRate, it.Bitrate)
			}
			if it.ALACDamage.HasEscapeDamage() {
				damagedFrames += it.ALACDamage.DamagedEscapeFrames
			} else if it.ALACDamage.HasDamage() {
				patchedOnlyPackets += it.ALACDamage.PatchedPackets
			}
			if it.Status == domain.ItemCompleted && it.CodecFallback.HasFallback() {
				if it.CodecFallback.IsLossyDowngrade() {
					downgradedCodecs = append(downgradedCodecs, it.CodecFallback.ActualCodec)
				} else {
					lateralCodecs = append(lateralCodecs, it.CodecFallback.ActualCodec)
				}
			}
		}
		if quality != "" {
			parts = append(parts, dim.Render(quality))
		}
		if size > 0 {
			parts = append(parts, dim.Render(format.Bytes(size)))
		}
		if damagedFrames > 0 {
			noun := "frames"
			if damagedFrames == 1 {
				noun = "frame"
			}
			parts = append(parts, t.style(t.warn).Render(fmt.Sprintf("⚠ %d ALAC escape %s damaged upstream", damagedFrames, noun)))
		} else if patchedOnlyPackets > 0 {
			noun := "packets"
			if patchedOnlyPackets == 1 {
				noun = "packet"
			}
			parts = append(parts, t.style(t.warn).Render(fmt.Sprintf("⚠ %d ALAC %s patched (END tags)", patchedOnlyPackets, noun)))
		}
		if n := len(downgradedCodecs); n > 0 {
			noun := "tracks"
			if n == 1 {
				noun = "track"
			}
			uniform := downgradedCodecs[0]
			for _, c := range downgradedCodecs[1:] {
				if c != uniform {
					uniform = ""
					break
				}
			}
			if uniform != "" {
				parts = append(parts, t.style(t.warn).Render(fmt.Sprintf("⚠ %d %s downgraded to %s", n, noun, domain.CodecDisplayName(uniform))))
			} else {
				parts = append(parts, t.style(t.warn).Render(fmt.Sprintf("⚠ %d %s downgraded", n, noun)))
			}
		} else if n := len(lateralCodecs); n > 0 {
			noun := "tracks"
			if n == 1 {
				noun = "track"
			}
			uniform := lateralCodecs[0]
			for _, c := range lateralCodecs[1:] {
				if c != uniform {
					uniform = ""
					break
				}
			}
			if uniform != "" {
				parts = append(parts, dim.Render(fmt.Sprintf("%d %s fell back to %s", n, noun, domain.CodecDisplayName(uniform))))
			} else {
				parts = append(parts, dim.Render(fmt.Sprintf("%d %s fell back", n, noun)))
			}
		}
	}
	if j.StartedAt != nil && j.FinishedAt != nil && j.FinishedAt.Sub(*j.StartedAt) >= time.Second {
		parts = append(parts, dim.Render(format.Duration(j.FinishedAt.Sub(*j.StartedAt))))
	}
	jobRef := m.ref(j.ID)
	parts = append(parts, dim.Render(jobRef))
	name := t.bold().Render(jobName(j))
	if j.ArtistName != "" {
		name += dim.Render(" — " + j.ArtistName)
	}
	sep := dim.Render(" · ")
	line := t.style(c).Render(mark) + name + sep + strings.Join(parts, sep)
	if j.FailedItems > 0 || j.Status == domain.JobFailed || j.Status == domain.JobCancelled {
		line += "\n  "
		if j.Error != "" {
			line += t.style(t.bad).Render(j.Error) + sep
		}
		line += dim.Render("/retry " + jobRef)
	}
	return line
}

func (m *model) submitted(msg submitMsg) string {
	t := m.theme
	if msg.err != nil {
		return t.style(t.bad).Render("  ⎿ ") + errText(msg.err)
	}
	resultName := func(r domain.SubmitResult) string {
		if r.Job != nil && r.Job.Title != "" {
			return r.Job.Title
		}
		if title := m.titles[r.URL]; title != "" {
			return title
		}
		return linkName(r.URL)
	}
	var lines []string
	for _, r := range msg.batch.Results {
		switch {
		case r.Job != nil:
			lines = append(lines, "queued "+t.bold().Render(resultName(r))+t.style(t.dim).Render(" · "+m.ref(r.Job.ID)))
		case r.ExistingJobID != "":
			m.number(r.ExistingJobID) // so /cancel takes the number shown
			lines = append(lines, t.style(t.dim).Render("already downloading "+m.ref(r.ExistingJobID)))
		case r.Status == domain.SubmitPending:
			line := "resolving " + t.bold().Render(resultName(r)) + "…"
			if r.PendingID > 0 {
				line += t.style(t.dim).Render(fmt.Sprintf(" (pending #%d)", r.PendingID))
			}
			lines = append(lines, line)
		case r.Status == domain.SubmitAlreadyDownloaded:
			lines = append(lines, t.style(t.dim).Render("already downloaded ")+t.bold().Render(resultName(r)))
		case r.Status == domain.SubmitAccepted:
			lines = append(lines, "added "+t.bold().Render(resultName(r))+t.style(t.dim).Render(" (waiting for queue)"))
		case r.Error != nil:
			lines = append(lines, t.style(t.bad).Render(r.Error.Message))
		default:
			lines = append(lines, t.style(t.dim).Render(string(r.Status)+" "+resultName(r)))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, t.style(t.dim).Render("done"))
	}
	return t.style(t.dim).Render("  ⎿ ") + strings.Join(lines, "\n    ")
}

// jobTable lists jobs one a line alongside their stable short job IDs (plus
// any active/failed pending adds waiting on catalog resolution). Jobs are
// numbered chronologically so numbers do not invert across restarts.
func (m *model) jobTable(jobs []domain.Job) string {
	if len(jobs) == 0 && len(m.pending) == 0 {
		return "none"
	}
	t := m.theme
	for _, j := range sortChronological(jobs) {
		m.rememberJob(j)
	}
	nameW := 0
	for _, j := range jobs {
		nameW = max(nameW, lipgloss.Width(trunc(jobName(j), 40)))
	}
	for _, p := range m.pending {
		label := string(p.Kind) + " " + p.CatalogID
		nameW = max(nameW, lipgloss.Width(trunc(label, 40)))
	}
	var b strings.Builder
	wrote := false
	for _, p := range m.pending {
		if wrote {
			b.WriteString("\n    ")
		}
		wrote = true
		status, c := "resolving", t.accent
		if p.State == domain.PendingAddFailed {
			status, c = "failed", t.bad
		} else if p.ID > 0 && m.pendingStatuses[p.ID] == domain.PendingStatusQueuedForPicker {
			status, c = "queued", t.dim
		}
		pid := "-"
		if p.ID > 0 {
			pid = fmt.Sprintf("p#%d", p.ID)
		}
		label := strings.TrimSpace(string(p.Kind) + " " + p.CatalogID)
		b.WriteString(t.style(c).Render(fmt.Sprintf("%-9s", status)) + " " +
			t.style(t.dim).Render(fmt.Sprintf("%-8s", pid)) + " " +
			t.style(t.fg).Render(pad(trunc(label, 40), nameW)))
		if p.State == domain.PendingAddFailed && p.LastError != "" {
			b.WriteString("  " + t.style(t.bad).Render(trunc(p.LastError, 32)))
		}
	}
	for _, j := range jobs {
		if wrote {
			b.WriteString("\n    ")
		}
		wrote = true
		c := t.dim
		switch j.Status {
		case domain.JobCompleted:
			c = t.ok
		case domain.JobFailed:
			c = t.bad
		case domain.JobRunning:
			c = t.accent
		}
		refCol := fmt.Sprintf("%-8s", m.ref(j.ID))
		b.WriteString(t.style(c).Render(fmt.Sprintf("%-9s", j.Status)) + " " +
			t.style(t.dim).Render(refCol) + " " +
			t.style(t.fg).Render(pad(trunc(jobName(j), 40), nameW)) +
			t.style(t.dim).Render(fmt.Sprintf("  %d/%d", j.CompletedItems+j.SkippedItems, j.TotalItems)))
		if j.FailedItems > 0 {
			b.WriteString(" " + t.style(t.bad).Render(fmt.Sprintf("✗%d", j.FailedItems)))
		}
	}
	return b.String()
}

func (m *model) prompt(w int) string {
	t := m.theme
	ph := "link, search or /"
	if m.panel == panelLogin {
		ph = map[string]string{"username": "Apple ID", "password": "password", "code": "code"}[m.loginSt.step]
	}
	m.input.Placeholder = ph
	prefix := t.style(t.accent).Render("> ")
	if m.busy != "" {
		prefix = t.style(t.accent).Render(spinner[m.spin%len(spinner)] + " ")
	}
	if w < boxCols {
		m.input.SetWidth(max(4, w-3))
		m.promptInset = 2
		return prefix + m.input.View()
	}
	m.input.SetWidth(max(4, w-7))
	m.promptInset = 4
	return lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(t.faint).
		Width(w).Padding(0, 1).Render(prefix + m.input.View())
}

// status is the one row under everything: the connection and the jobs on the
// left, the keys that matter right now on the right.
func (m *model) status(w int) string {
	t := m.theme
	running, queued := 0, 0
	for _, st := range m.jobs {
		if st.job.Status == domain.JobRunning {
			running++
		} else {
			queued++
		}
	}
	resolving := m.activePendingCount()
	var left string
	switch {
	case m.conn.Phase == client.Offline:
		left = t.style(t.warn).Render("○ offline")
	case m.conn.Phase == client.Connecting && m.system == nil:
		left = t.style(t.dim).Render("◌ connecting…")
	case w < 56:
		counts := fmt.Sprintf(" %dr · %dq", running, queued)
		if resolving > 0 {
			counts += fmt.Sprintf(" · %dp", resolving)
		}
		left = t.style(t.ok).Render("●") + t.style(t.dim).Render(counts)
	default:
		counts := fmt.Sprintf(" %d running · %d queued", running, queued)
		if resolving > 0 {
			counts += fmt.Sprintf(" · %d resolving", resolving)
		}
		left = t.style(t.ok).Render("●") + t.style(t.dim).Render(counts)
	}
	if m.busy != "" {
		left += t.style(t.dim).Render(" · " + m.busy + "…")
	}
	left = "  " + left
	if !m.quitHint.IsZero() {
		quit := t.style(t.bad).Render("press ctrl+c again to quit")
		if w-lipgloss.Width(quit)-1 < lipgloss.Width(left) {
			return truncStyled("  "+quit, w)
		}
		return pad(left, w-lipgloss.Width(quit)-1) + quit
	}
	room := w - lipgloss.Width(left) - 3
	fitHints := func(hs []string) (string, int) {
		var right string
		count := 0
		for _, h := range hs {
			next := h
			if right != "" {
				next = right + " · " + h
			}
			if lipgloss.Width(next) > room {
				break
			}
			right = next
			count++
		}
		return right, count
	}
	hints := m.hints()
	right, count := fitHints(hints)
	if len(hints) > 0 && count < len(hints) {
		if compact, cCount := fitHints(m.compactHints()); cCount > count {
			right = compact
		}
	}
	if right == "" {
		return truncStyled(left, w)
	}
	return pad(left, w-lipgloss.Width(right)-1) + t.style(t.dim).Render(right)
}

func (m *model) compactHints() []string {
	switch m.panel {
	case panelResults:
		h := []string{"↵ dl", "␣ sel"}
		if m.res != nil && m.res.artist != nil {
			return append(h, "← back")
		}
		return append(h, "tab")
	case panelPreview:
		return []string{"↵ dl"}
	case panelConfirm:
		return []string{"y del", "n keep"}
	case panelPriority:
		return []string{"↵ save", "␣ toggle", "S-↑↓"}
	case panelQueue:
		return []string{"S-↑↓ move"}
	case panelAsk:
		return []string{"↵ dl", "←→ pick"}
	case panelHelp:
		return []string{"↑↓", "esc"}
	}
	if len(m.menu()) > 0 {
		return []string{"tab"}
	}
	if strings.TrimSpace(m.input.Value()) != "" {
		return nil
	}
	return []string{"? help"}
}

// hints are the keys of the moment that a person would not guess, most
// useful first: esc, ↑↓ in a list and enter on a typed line go without
// saying, and the rest are in /help.
func (m *model) hints() []string {
	switch m.panel {
	case panelResults:
		h := []string{"enter downloads", "space selects"}
		r := m.res
		if r == nil {
			return h
		}
		if r.artist != nil {
			return append(h, "← back")
		}
		h = append(h, "tab filters")
		if vis := r.visible(); r.cursor < len(vis) && r.items[vis[r.cursor]].hit.Type == "artist" {
			h = append(h, "→ albums")
		}
		return h
	case panelPreview:
		return []string{"enter downloads"}
	case panelConfirm:
		return []string{"y deletes", "n cancels"}
	case panelPriority:
		return []string{"enter saves", "space turns on/off", "shift+↑↓ moves"}
	case panelQueue:
		return []string{"shift+↑↓ moves"}
	case panelAsk:
		h := []string{"enter downloads", "←→ chooses"}
		if m.ask != nil && m.ask.codecs != nil && m.ask.again {
			h = append(h, "↑↓ question")
		}
		return h
	case panelHelp:
		return []string{"↑↓ scrolls", "esc closes"}
	case panelLogin:
		return nil
	}
	if len(m.menu()) > 0 {
		return []string{"tab completes"}
	}
	if strings.TrimSpace(m.input.Value()) != "" {
		return nil
	}
	h := []string{"? shortcuts"}
	if len(m.jobs) > 0 {
		h = append(h, "ctrl+o tracks")
	}
	if len(m.queuedIDs()) > 1 {
		h = append(h, "/queue reorders")
	}
	return h
}

func trackCount(n int) string {
	if n == 1 {
		return "1 track"
	}
	return fmt.Sprintf("%d tracks", n)
}

func pad(s string, w int) string {
	if d := w - lipgloss.Width(s); d > 0 {
		return s + strings.Repeat(" ", d)
	}
	return s
}

// trunc cuts s to w columns with an ellipsis.
func trunc(s string, w int) string {
	if w <= 1 || lipgloss.Width(s) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r))+1 > w {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}
