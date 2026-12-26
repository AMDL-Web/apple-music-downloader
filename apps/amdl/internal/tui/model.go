// Package tui is amdl's terminal interface for people, laid out like Claude
// Code's: it renders inline, so what is done (the banner, searches, finished
// downloads) goes into the terminal's own scrollback, and only the live region
// at the bottom is redrawn: the jobs in progress, the prompt, the panel of the
// moment below it and a status line. It talks to the server through
// internal/client.
package tui

import (
	"context"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"amdl/apps/amdl/internal/jobview"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/progress"
)

// Options are what the TUI needs from the command that starts it.
type Options struct {
	Client *client.Client
	// Target names the server in the header, such as "nas (http://…)".
	Target  string
	Version string
}

// Run shows the TUI until the person quits or ctx ends. Jobs keep running on
// the server after it exits.
func Run(ctx context.Context, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	_, err := New(ctx, opts).Run()
	return err
}

// New builds the TUI as a program and starts following the server's jobs,
// for the caller to run. A host that is not a terminal, such as the browser
// demo, passes its own input, output and window size as options.
func New(ctx context.Context, opts Options, popts ...tea.ProgramOption) *tea.Program {
	ctx, cancel := context.WithCancel(ctx)
	m := newModel(ctx, cancel, opts)
	if os.Getenv("NO_COLOR") != "" {
		// no-color.org: any non-empty value. colorprofile only honors values
		// that parse as true.
		m.profile = colorprofile.ASCII
		popts = append(popts, tea.WithColorProfile(colorprofile.ASCII))
	}
	p := tea.NewProgram(m, popts...)
	m.bus.p = p
	go followFeed(ctx, opts.Client, m.bus)
	return p
}

// maxFollowed bounds the jobs whose tracks the TUI streams at once; the
// others show their counters from the feed.
const maxFollowed = 3

// redrawDelay lets a terminal being dragged to a new width settle before the
// screen is redrawn.
const redrawDelay = 150 * time.Millisecond

// headerWait bounds how long the banner waits for the terminal's background
// and the job counts; it still waits for the server to answer.
const headerWait = 2 * time.Second

// maxTranscript bounds the entries kept for redrawing the scrollback.
const maxTranscript = 500

type jobState struct {
	job       domain.Job
	detail    *client.DownloadDetail
	index     map[string]int
	rate      progress.Rate
	following bool
}

type panelKind int

const (
	panelNone panelKind = iota
	panelPreview
	panelResults
	panelConfirm
	panelLogin
	panelHelp
	panelAsk
	panelPriority
	panelQueue
)

type pick struct {
	hit      client.SearchHit
	selected bool
	page     bool // read under its filter's tab, so shown there and not under all
}

type results struct {
	term   string
	filter int // index into filters
	items  []pick
	cursor int
	artist *client.SearchHit
	back   *results
	err    string
	// paged are the tabs read a page at a time, next the offset of each
	// one's next page (0 when none is left), loading a page in flight.
	paged   map[string]bool
	next    map[string]int
	loading bool
}

var filters = []string{"all", "album", "song", "playlist", "artist"}

func (r *results) visible() []int {
	f := filters[r.filter]
	var idx []int
	for i, p := range r.items {
		if f == "all" && !p.page || p.hit.Type == f && p.page == r.paged[f] {
			idx = append(idx, i)
		}
	}
	return idx
}

// entry is one block of scrollback, kept so a resize can print it again at
// the new width.
type entry func(w int) string

type model struct {
	ctx    context.Context
	cancel context.CancelFunc
	c      *client.Client
	opts   Options
	bus    *bus

	width, height int
	profile       colorprofile.Profile
	sized         bool
	resizeGen     int
	theme         theme
	input         textinput.Model
	history       []string
	histPos       int

	system      *client.SystemInfo
	wrapper     *client.WrapperStatus
	connErr     error
	conn        client.ConnState
	counts      domain.JobStatusCounts
	gotCounts   bool
	bgKnown     bool
	headerWait  bool
	headerDone  bool
	held        []entry // printed before the banner, which comes first
	transcript  []entry
	promptRow   int
	promptInset int

	jobs            map[string]*jobState
	known           map[string]domain.Job
	printed         map[string]bool
	num             map[string]int // chronological order tie-breaker for active/queued cards
	nums            int
	started         map[string]int // the order jobs were first seen out of the queue, from 1
	starts          int
	pending         []domain.PendingAdd
	trackedPending  map[int64]domain.PendingAdd
	pendingStatuses map[int64]domain.PendingStatus
	failedPending   map[int64]bool
	pendingGen      int
	pendingInFlight bool
	pendingDirty    bool
	pendingTicking  bool
	expanded        bool
	showAll         bool

	panel        panelKind
	menuSel      int
	helpScroll   int
	quitting     bool
	preview      []lookupResult
	links        []string
	res          *results
	ask          *ask
	priority     *priorityEdit
	queue        *queueEdit
	moves        queueMoves
	confirm      struct{ prompt, id string }
	removeGen    int
	removeTarget string
	loginSt      struct{ step, username, password, loginID string }
	quitHint     time.Time
	now          func() time.Time
	busy         string
	reqGen       int
	reading      bool // busy is a read that esc can drop
	spinning     bool
	spin         int
	etaTicking   bool
	// titles names links whose title a preview or search already showed, for
	// the queued line, since a new job has no title until it resolves.
	titles map[string]string
}

func newModel(ctx context.Context, cancel context.CancelFunc, opts Options) *model {
	in := textinput.New()
	in.Prompt = ""
	in.SetVirtualCursor(false) // the terminal's own cursor, where an IME composes
	in.Focus()
	m := &model{ctx: ctx, cancel: cancel, c: opts.Client, opts: opts, bus: &bus{},
		width: 100, height: 30, now: time.Now, profile: colorprofile.TrueColor, theme: newTheme(true, nil), input: in, headerWait: true,
		jobs: map[string]*jobState{}, known: map[string]domain.Job{}, printed: map[string]bool{}, num: map[string]int{},
		started: map[string]int{}, trackedPending: map[int64]domain.PendingAdd{}, pendingStatuses: map[int64]domain.PendingStatus{},
		failedPending: map[int64]bool{}, titles: map[string]string{}}
	m.restyleInput()
	return m
}

func (m *model) restyleInput() {
	s := textinput.DefaultStyles(m.theme.dark)
	s.Focused.Text = m.theme.style(m.theme.fg)
	s.Focused.Placeholder = m.theme.style(m.theme.dim)
	s.Cursor.Color = m.theme.accent
	m.input.SetStyles(s)
}

type (
	resizedMsg     struct{ gen int }
	headerTimedOut struct{}
	spinMsg        struct{}
	etaTickMsg     struct{}
	pendingTickMsg struct{}
)

func (m *model) Init() tea.Cmd {
	return tea.Batch(connect(m.ctx, m.c), tea.RequestBackgroundColor,
		tea.Tick(headerWait, func(time.Time) tea.Msg { return headerTimedOut{} }))
}

func jsonInto(raw []byte, v any) error { return json.Unmarshal(raw, v) }

func (m *model) hasRunningJob() bool {
	for _, st := range m.jobs {
		if st.job.Status == domain.JobRunning {
			return true
		}
	}
	return false
}

func (m *model) activePendingCount() int {
	n := 0
	for _, p := range m.pending {
		if p.State == "" || p.State == domain.PendingAddPending {
			n++
		}
	}
	return n
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	wasBusy := m.busy != ""
	cmd := m.update(msg)
	if m.busy != "" && !wasBusy {
		m.spin = 0
	}
	if m.busy != "" && !m.spinning {
		m.spinning = true
		cmd = tea.Batch(cmd, spinTick())
	}
	if m.hasRunningJob() && !m.etaTicking {
		m.etaTicking = true
		cmd = tea.Batch(cmd, etaTick())
	}
	if m.activePendingCount() > 0 && !m.pendingTicking {
		m.pendingTicking = true
		cmd = tea.Batch(cmd, pendingTick())
	}
	return m, cmd
}

func spinTick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return spinMsg{} })
}

func etaTick() tea.Cmd {
	return tea.Tick(2*time.Second, func(time.Time) tea.Msg { return etaTickMsg{} })
}

func pendingTick() tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return pendingTickMsg{} })
}

func (m *model) trackedPendingIDs() []int64 {
	if len(m.trackedPending) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(m.trackedPending))
	for id := range m.trackedPending {
		if id > 0 {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (m *model) requestPending(force bool) tea.Cmd {
	if m.c == nil {
		return nil
	}
	if !force && m.pendingInFlight {
		return nil
	}
	m.pendingGen++
	m.pendingInFlight = true
	m.pendingDirty = false
	return fetchPending(m.ctx, m.c, m.pendingGen, m.trackedPendingIDs())
}

// refreshPending coalesces feed-triggered refreshes while a fetch is already
// in flight instead of bumping pendingGen and discarding valid in-flight
// outcomes (such as job_created) on unrelated SSE traffic.
func (m *model) refreshPending() tea.Cmd {
	if m.c == nil || m.activePendingCount() == 0 {
		return nil
	}
	if m.pendingInFlight {
		m.pendingDirty = true
		return nil
	}
	return m.requestPending(false)
}

func (m *model) applyPendingSnapshot(items []domain.PendingAdd, tracked map[int64]trackedPendingResult) tea.Cmd {
	if m.pendingStatuses == nil {
		m.pendingStatuses = map[int64]domain.PendingStatus{}
	}
	merged := make([]domain.PendingAdd, 0, len(items)+len(m.trackedPending))
	inList := make(map[int64]bool, len(items))
	var cmds []tea.Cmd
	for _, p := range items {
		merged = append(merged, p)
		if p.ID > 0 {
			inList[p.ID] = true
			if p.State == domain.PendingAddFailed {
				m.pendingStatuses[p.ID] = domain.PendingStatusFailed
				delete(m.trackedPending, p.ID)
				if !m.failedPending[p.ID] {
					m.failedPending[p.ID] = true
					detail := p.LastError
					if detail == "" {
						detail = "catalog resolution failed"
					}
					cmds = append(cmds, m.fail(errorString("pending "+string(p.Kind)+" "+p.CatalogID+": "+detail)))
				}
			} else {
				m.pendingStatuses[p.ID] = domain.PendingStatusResolving
				if _, ok := m.trackedPending[p.ID]; ok {
					m.trackedPending[p.ID] = p
				}
			}
		}
	}
	for _, id := range m.trackedPendingIDs() {
		if inList[id] {
			continue
		}
		placeholder := m.trackedPending[id]
		res, queried := tracked[id]
		if !queried {
			merged = append(merged, placeholder)
			continue
		}
		if res.notFound {
			delete(m.trackedPending, id)
			delete(m.pendingStatuses, id)
			continue
		}
		if res.err != nil {
			// Keep the placeholder active on transient errors so polling retries.
			merged = append(merged, placeholder)
			continue
		}
		st := res.status
		if st.Kind != "" {
			placeholder.Kind = st.Kind
		}
		if st.CatalogID != "" {
			placeholder.CatalogID = st.CatalogID
		}
		switch st.Status {
		case domain.PendingStatusResolving, domain.PendingStatusQueuedForPicker:
			placeholder.State = domain.PendingAddPending
			m.trackedPending[id] = placeholder
			m.pendingStatuses[id] = st.Status
			merged = append(merged, placeholder)
		case domain.PendingStatusFailed:
			delete(m.trackedPending, id)
			delete(m.pendingStatuses, id)
			if !m.failedPending[id] {
				m.failedPending[id] = true
				detail := st.Error
				if detail == "" {
					detail = "catalog resolution failed"
				}
				cmds = append(cmds, m.fail(errorString("pending "+string(placeholder.Kind)+" "+placeholder.CatalogID+": "+detail)))
			}
		case domain.PendingStatusCompleted:
			delete(m.trackedPending, id)
			delete(m.pendingStatuses, id)
			if st.AlreadyDownloaded {
				label := strings.TrimSpace(string(placeholder.Kind) + " " + placeholder.CatalogID)
				cmds = append(cmds, m.say("already downloaded "+label))
			}
		default:
			// job_created or removed: no longer pending.
			delete(m.trackedPending, id)
			delete(m.pendingStatuses, id)
		}
	}
	m.pending = merged
	return tea.Batch(cmds...)
}

func (m *model) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case etaTickMsg:
		if !m.hasRunningJob() {
			m.etaTicking = false
			return nil
		}
		return etaTick()
	case pendingTickMsg:
		if m.activePendingCount() == 0 {
			m.pendingTicking = false
			return nil
		}
		return tea.Batch(m.requestPending(false), pendingTick())
	case pendingMsg:
		if msg.gen != m.pendingGen {
			return nil
		}
		m.pendingInFlight = false
		dirty := m.pendingDirty
		m.pendingDirty = false
		if msg.err != nil {
			if dirty && m.activePendingCount() > 0 {
				return m.requestPending(false)
			}
			return nil
		}
		cmd := m.applyPendingSnapshot(msg.items, msg.tracked)
		if dirty && m.activePendingCount() > 0 {
			return tea.Batch(cmd, m.requestPending(false))
		}
		return cmd
	case removeCheckMsg:
		if msg.gen != m.reqGen || msg.removeGen != m.removeGen || msg.targetID != m.removeTarget || m.panel != panelNone {
			return nil
		}
		m.removeTarget = ""
		m.busy, m.reading = "", false
		if msg.err != nil {
			return m.fail(msg.err)
		}
		m.rememberJob(msg.job)
		if !msg.job.Status.IsTerminal() {
			ref := m.ref(msg.job.ID)
			return m.say(ref + " has not finished; /cancel " + ref + " stops it")
		}
		m.confirm.id, m.confirm.prompt = msg.job.ID, m.confirmRemovePrompt(msg.job.ID)
		m.panel = panelConfirm
		return nil
	case tea.WindowSizeMsg:
		widthChanged := m.sized && msg.Width != m.width
		m.width, m.height, m.sized = msg.Width, msg.Height, true
		if !widthChanged {
			return nil
		}
		m.resizeGen++
		gen := m.resizeGen
		return tea.Tick(redrawDelay, func(time.Time) tea.Msg { return resizedMsg{gen} })
	case resizedMsg:
		if msg.gen != m.resizeGen {
			return nil
		}
		return m.redraw()
	case spinMsg:
		if m.busy == "" {
			m.spinning = false
			return nil
		}
		m.spin++
		return spinTick()
	case tea.ColorProfileMsg:
		m.profile = msg.Profile
		return nil
	case tea.BackgroundColorMsg:
		m.theme, m.bgKnown = newTheme(msg.IsDark(), msg.Color), true
		m.restyleInput()
		return m.commitHeader()
	case connectedMsg:
		if msg.err != nil {
			if m.headerDone {
				return m.println(func(int) string {
					return m.theme.style(m.theme.bad).Render("✗ ") + "cannot reach " + targetName(m.opts.Target) + ": " + errText(msg.err)
				})
			}
			m.connErr = msg.err
			return m.commitHeader()
		}
		reconnected := m.headerDone && m.system == nil
		m.connErr, m.system, m.wrapper = nil, &msg.system, msg.wrapper
		if reconnected {
			line := m.serverLine()
			return tea.Batch(m.println(func(int) string { return m.theme.style(m.theme.ok).Render("● ") + line }), m.requestPending(true))
		}
		return tea.Batch(m.commitHeader(), m.requestPending(false))
	case headerTimedOut:
		m.headerWait = false
		return m.commitHeader()
	case snapshotMsg:
		m.counts, m.gotCounts = msg.list.StatusCounts, true
		pendCmd := m.requestPending(false)
		if pendCmd == nil && m.pendingInFlight && m.activePendingCount() > 0 {
			m.pendingDirty = true
		}
		return tea.Batch(m.onSnapshot(msg.list), m.commitHeader(), pendCmd)
	case feedMsg:
		cmd := m.onFeed(msg.m)
		if m.activePendingCount() > 0 && (msg.m.Type == "download_upserted" || msg.m.Type == "resource_updated" || msg.m.Type == "state_invalidated") {
			return tea.Batch(cmd, m.refreshPending())
		}
		return cmd
	case feedBatchMsg:
		var cmds []tea.Cmd
		refreshPending := false
		for _, fm := range msg.ms {
			if cmd := m.onFeed(fm); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if m.activePendingCount() > 0 && (fm.Type == "download_upserted" || fm.Type == "resource_updated" || fm.Type == "state_invalidated") {
				refreshPending = true
			}
		}
		if refreshPending {
			cmds = append(cmds, m.refreshPending())
		}
		return tea.Batch(cmds...)
	case connMsg:
		was := m.conn.Phase
		m.conn = msg.s
		if msg.s.Phase == client.Live && was != client.Live && m.headerDone && m.system == nil {
			return connect(m.ctx, m.c)
		}
		return nil
	case detailMsg:
		if st := m.jobs[msg.d.Job.ID]; st != nil {
			d := msg.d
			st.detail, st.index, st.job = &d, jobview.Index(d), d.Job
			st.rate.AddWork(m.now(), progress.JobWork(d.Job, d.Items))
		}
		return nil
	case eventMsg:
		if st := m.jobs[msg.ev.JobID]; st != nil && st.detail != nil {
			jobview.Apply(st.detail, st.index, msg.ev)
			st.job = st.detail.Job
			st.rate.AddWork(m.now(), progress.JobWork(st.job, st.detail.Items))
		}
		return nil
	case eventBatchMsg:
		var touched *jobState
		for _, ev := range msg.evs {
			if st := m.jobs[ev.JobID]; st != nil && st.detail != nil {
				jobview.Apply(st.detail, st.index, ev)
				st.job = st.detail.Job
				touched = st
			}
		}
		if touched != nil {
			touched.rate.AddWork(m.now(), progress.JobWork(touched.job, touched.detail.Items))
		}
		return nil
	case followedMsg:
		if st := m.jobs[msg.id]; st != nil {
			st.following = false
		}
		return m.followMore()
	case lookupMsg:
		if msg.gen != m.reqGen {
			return nil
		}
		m.busy, m.reading = "", false
		m.panel, m.preview, m.links = panelPreview, msg.lookups, msg.links
		for _, l := range msg.lookups {
			if l.err == nil && l.l.Title != "" {
				m.titles[l.link] = l.l.Title
			}
		}
		return nil
	case searchMsg:
		if msg.gen != m.reqGen {
			return nil
		}
		m.reading = false
		return m.onSearch(msg)
	case pageMsg:
		return m.onPage(msg)
	case choicesMsg:
		return m.onChoices(msg)
	case priorityMsg:
		return m.onPriority(msg)
	case movedMsg:
		return m.onMoved(msg)
	case queueReadMsg:
		return m.onQueueRead(msg)
	case albumsMsg:
		if msg.gen != m.reqGen {
			return nil
		}
		m.reading = false
		return m.onAlbums(msg)
	case submitMsg:
		m.busy = ""
		hasPending := false
		for _, r := range msg.batch.Results {
			if r.Job != nil {
				m.rememberJob(*r.Job)
			}
			if r.Status == domain.SubmitPending {
				hasPending = true
				m.recordPendingPlaceholder(r)
			}
		}
		cmd := m.println(func(int) string { return m.submitted(msg) })
		if hasPending {
			// Always invalidate earlier in-flight pending snapshots so an older
			// empty response cannot wipe the new placeholder and stop polling.
			return tea.Batch(cmd, m.requestPending(true))
		}
		return cmd
	case doneMsg:
		m.busy = ""
		if msg.err != nil {
			return m.fail(msg.err)
		}
		if msg.clip != "" {
			return tea.Batch(tea.SetClipboard(msg.clip), m.say(msg.out))
		}
		return m.say(msg.out)
	case jobsMsg:
		if msg.gen != m.reqGen {
			return nil
		}
		m.busy, m.reading = "", false
		if msg.err != nil {
			return m.fail(msg.err)
		}
		var pendingCmd tea.Cmd
		if msg.hasPending && msg.pendingGen == m.pendingGen {
			pendingCmd = m.applyPendingSnapshot(msg.pending, msg.tracked)
		}
		return tea.Batch(pendingCmd, m.say(m.jobTable(msg.jobs)))
	case loginMsg:
		return m.onLogin(msg)
	case tea.PasteMsg:
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(tea.PasteMsg{Content: strings.Join(strings.Fields(msg.Content), " ")})
		return cmd
	case tea.KeyPressMsg:
		return m.onKey(msg)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return cmd
}

// fail prints an error under the line the person entered.
func (m *model) fail(err error) tea.Cmd {
	text := m.theme.style(m.theme.bad).Render("  ⎿ ") + errText(err)
	return m.println(func(int) string { return text })
}

// println puts a block into scrollback and keeps it for redraws.
func (m *model) println(e entry) tea.Cmd {
	if !m.headerDone {
		m.held = append(m.held, e)
		return nil
	}
	m.transcript = append(m.transcript, e)
	if len(m.transcript) > maxTranscript {
		m.transcript = m.transcript[len(m.transcript)-maxTranscript:]
	}
	// One row per print. bubbletea scrolls the screen by the rows it prints
	// above the live region, a line the terminal wraps counting as several,
	// before it moves up to write them; when the region and those rows are
	// taller than the screen, the region's top rows go into the scrollback,
	// where it cannot erase them. View keeps the region a row short of the
	// screen, so one row always fits.
	lines := m.printLines(e)
	cmds := make([]tea.Cmd, len(lines))
	for i, l := range lines {
		cmds[i] = tea.Println(l)
	}
	return tea.Sequence(cmds...)
}

// printLines is e as it goes to the scrollback: in the terminal's colors,
// wrapped here to the content width rather than by the terminal (preserving
// hanging indentation on continuation lines), and with a space for a blank
// line, since bubbletea prints nothing for an empty one.
func (m *model) printLines(e entry) []string {
	w := m.contentWidth()
	raw := m.downsample(e(w))
	var lines []string
	for _, logical := range strings.Split(raw, "\n") {
		if logical == "" {
			lines = append(lines, " ")
			continue
		}
		if ansi.StringWidth(logical) <= w {
			lines = append(lines, logical)
			continue
		}
		indent := hangingIndent(ansi.Strip(logical))
		wrapped := strings.Split(ansi.Wrap(logical, w, ""), "\n")
		if indent == "" || len(wrapped) <= 1 || w <= len(indent)+4 {
			lines = append(lines, wrapped...)
			continue
		}
		lines = append(lines, wrapped[0])
		contW := w - len(indent)
		for _, rest := range wrapped[1:] {
			rest = strings.TrimLeft(rest, " ")
			for _, sub := range strings.Split(ansi.Wrap(rest, contW, ""), "\n") {
				lines = append(lines, indent+sub)
			}
		}
	}
	return lines
}

func hangingIndent(plain string) string {
	switch {
	case strings.HasPrefix(plain, "  ⎿ "), strings.HasPrefix(plain, "    "):
		return "    "
	case strings.HasPrefix(plain, "  "), strings.HasPrefix(plain, "> "):
		return "  "
	}
	return ""
}

// downsample fits printed text to the terminal's colors, as the renderer
// does for the live region; tea.Println writes its text as given.
func (m *model) downsample(s string) string {
	if m.profile == colorprofile.TrueColor || m.profile == colorprofile.Unknown {
		return s
	}
	var b strings.Builder
	w := colorprofile.Writer{Forward: &b, Profile: m.profile}
	_, _ = w.WriteString(s) // a strings.Builder does not fail
	return b.String()
}

// redraw clears the screen and its scrollback and prints the session's
// scrollback again at the current width. A terminal that rewraps its lines
// on a resize moves the live region where the renderer cannot follow it, and
// the old region would stay on screen. The clear rides in the same write as
// the reprint, which the renderer makes at once, so no frame lands in between;
// the renderer still holds the frame it drew before the clear and would only
// paint what changed, so ClearScreen makes it paint the whole region again.
func (m *model) redraw() tea.Cmd {
	blocks := make([]string, 0, len(m.transcript))
	for _, e := range m.transcript {
		blocks = append(blocks, strings.Join(m.printLines(e), "\n"))
	}
	const clear = "\x1b[H\x1b[2J\x1b[3J" // home, erase the screen, erase the scrollback
	return tea.Sequence(tea.Println(clear+strings.Join(blocks, "\n")), tea.ClearScreen)
}

// commitHeader moves the banner from the live region into scrollback once
// the server has answered, the terminal has said its background (the banner
// is printed in the matching palette) and the job counts are in, or the wait
// for the last two has run out.
func (m *model) commitHeader() tea.Cmd {
	if m.headerDone || (m.connErr == nil && m.system == nil) {
		return nil
	}
	if m.headerWait && !(m.bgKnown && (m.gotCounts || m.connErr != nil)) {
		return nil
	}
	m.headerDone = true
	cmds := []tea.Cmd{m.println(m.header)}
	for _, e := range m.held {
		cmds = append(cmds, m.println(e))
	}
	m.held = nil
	return tea.Sequence(cmds...)
}

// number gives a job its session number the first time it is seen.
func (m *model) number(id string) int {
	if n, ok := m.num[id]; ok {
		return n
	}
	m.nums++
	m.num[id] = m.nums
	return m.nums
}

func (m *model) rememberJob(j domain.Job) int {
	if j.ID == "" {
		return 0
	}
	if m.known == nil {
		m.known = map[string]domain.Job{}
	}
	m.known[j.ID] = j
	return m.number(j.ID)
}

func (m *model) recordPendingPlaceholder(r domain.SubmitResult) {
	placeholder := domain.PendingAdd{
		ID:        r.PendingID,
		Kind:      domain.PendingSong,
		CatalogID: linkName(r.URL),
		State:     domain.PendingAddPending,
	}
	if r.PendingID > 0 {
		if m.trackedPending == nil {
			m.trackedPending = map[int64]domain.PendingAdd{}
		}
		m.trackedPending[r.PendingID] = placeholder
		if m.pendingStatuses == nil {
			m.pendingStatuses = map[int64]domain.PendingStatus{}
		}
		m.pendingStatuses[r.PendingID] = domain.PendingStatusResolving
	}
	for _, p := range m.pending {
		if r.PendingID > 0 && p.ID == r.PendingID {
			return
		}
	}
	m.pending = append(m.pending, placeholder)
}

func sortChronological(jobs []domain.Job) []domain.Job {
	ordered := make([]domain.Job, len(jobs))
	copy(ordered, jobs)
	sort.SliceStable(ordered, func(i, k int) bool {
		if !ordered[i].CreatedAt.Equal(ordered[k].CreatedAt) {
			return ordered[i].CreatedAt.Before(ordered[k].CreatedAt)
		}
		return ordered[i].ID < ordered[k].ID
	})
	return ordered
}

func (m *model) onSnapshot(l client.DownloadList) tea.Cmd {
	m.jobs = map[string]*jobState{}
	// Number every job (active and terminal) in chronological creation order so
	// session numbers stay stable across restarts instead of inverting.
	for _, j := range sortChronological(l.Downloads) {
		m.rememberJob(j)
		if client.Terminal(j.Status) {
			m.printed[j.ID] = true
			continue
		}
		delete(m.printed, j.ID)
		m.jobs[j.ID] = &jobState{job: j}
	}
	return m.followMore()
}

func (m *model) onFeed(f domain.DownloadFeedMessage) tea.Cmd {
	if f.Type == "download_deleted" {
		delete(m.jobs, f.JobID)
		delete(m.known, f.JobID)
		return nil
	}
	if f.Job == nil {
		return nil
	}
	j := *f.Job
	st := m.jobs[j.ID]
	if client.Terminal(j.Status) {
		m.rememberJob(j)
		if m.printed[j.ID] {
			delete(m.jobs, j.ID)
			return nil
		}
		m.printed[j.ID] = true
		var d *client.DownloadDetail
		if st != nil {
			d = st.detail
		}
		delete(m.jobs, j.ID)
		n := m.number(j.ID)
		return tea.Batch(m.println(func(int) string { return m.finishedLine(j, d, n) }), m.followMore())
	}
	// A retried job runs again under its ID and finishes again.
	delete(m.printed, j.ID)
	m.rememberJob(j)
	if st == nil {
		st = &jobState{}
		m.jobs[j.ID] = st
	}
	if st.detail == nil {
		st.job = j
	} else {
		st.job.Status, st.job.Title, st.job.TotalItems = j.Status, j.Title, j.TotalItems
		st.job.ArtistName, st.job.ArtworkBgColor = j.ArtistName, j.ArtworkBgColor
		st.job.QueueOrder, st.job.StartedAt = j.QueueOrder, j.StartedAt
	}
	return m.followMore()
}

// followMore starts streaming the tracks of running jobs, in card order, up to
// maxFollowed.
func (m *model) followMore() tea.Cmd {
	n := 0
	for _, st := range m.jobs {
		if st.following {
			n++
		}
	}
	for _, id := range m.activeIDs() {
		st := m.jobs[id]
		if n >= maxFollowed {
			break
		}
		if !st.following && st.job.Status == domain.JobRunning {
			st.following = true
			n++
			go followJob(m.ctx, m.c, m.bus, id)
		}
	}
	return nil
}

// activeIDs orders the jobs in progress as the server runs them: the
// running ones in the order this session first saw them out of the queue,
// then the queue (queuedIDs). The job a worker starts next is the queue's
// first, so it becomes the last running card without moving.
func (m *model) activeIDs() []string {
	var ids, fresh []string
	for id, st := range m.jobs {
		switch {
		case st.job.Status == domain.JobQueued:
			delete(m.started, id)
		case m.started[id] == 0:
			fresh = append(fresh, id)
		default:
			ids = append(ids, id)
		}
	}
	sort.Slice(fresh, func(i, k int) bool {
		x, y := m.jobs[fresh[i]].job.StartedAt, m.jobs[fresh[k]].job.StartedAt
		switch {
		case x != nil && y != nil && !x.Equal(*y):
			return x.Before(*y)
		case (x == nil) != (y == nil):
			return x != nil
		}
		return m.num[fresh[i]] < m.num[fresh[k]]
	})
	for _, id := range fresh {
		m.starts++
		m.started[id] = m.starts
	}
	ids = append(ids, fresh...)
	sort.Slice(ids, func(i, k int) bool { return m.started[ids[i]] < m.started[ids[k]] })
	return append(ids, m.queuedIDs()...)
}

func (m *model) onSearch(msg searchMsg) tea.Cmd {
	m.busy = ""
	r := &results{term: msg.term}
	if msg.err != nil {
		r.err = errText(msg.err)
	}
	for _, g := range []*client.HitGroup{msg.res.Albums, msg.res.Songs, msg.res.Playlists, msg.res.Artists} {
		if g == nil {
			continue
		}
		for _, h := range g.Items {
			r.items = append(r.items, pick{hit: h})
		}
	}
	m.res, m.panel = r, panelResults
	return nil
}

func (m *model) onAlbums(msg albumsMsg) tea.Cmd {
	m.busy = ""
	artist := msg.artist
	r := &results{term: artist.Name, artist: &artist, back: m.res}
	if msg.err != nil {
		r.err = errText(msg.err)
	}
	for _, h := range msg.res.Albums.Items {
		r.items = append(r.items, pick{hit: h})
	}
	m.res, m.panel = r, panelResults
	return nil
}

func (m *model) onLogin(msg loginMsg) tea.Cmd {
	m.busy = ""
	ls := &m.loginSt
	bad := m.theme.style(m.theme.bad).Render("  ⎿ ")
	switch {
	case msg.err != nil && ls.loginID != "" && isAPIError(msg.err, "invalid_request"):
		// A mistyped code: the login still waits for the right one.
		ls.step = "code"
		text := errText(msg.err)
		return m.println(func(int) string { return bad + text + "; enter the code again" })
	case msg.err != nil:
		m.endLogin()
		text := errText(msg.err)
		return m.println(func(int) string { return bad + "sign-in failed: " + text })
	case msg.status == "needs_2fa":
		ls.step, ls.loginID = "code", msg.loginID
		m.input.EchoMode = textinput.EchoNormal
		m.input.SetValue("")
		return nil
	}
	m.endLogin()
	ok := m.theme.style(m.theme.ok).Render("  ⎿ ")
	return tea.Batch(m.println(func(int) string { return ok + "signed in" }), connect(m.ctx, m.c))
}

func (m *model) endLogin() {
	m.loginSt = struct{ step, username, password, loginID string }{}
	m.panel = panelNone
	m.input.EchoMode = textinput.EchoNormal
	m.input.SetValue("")
}
