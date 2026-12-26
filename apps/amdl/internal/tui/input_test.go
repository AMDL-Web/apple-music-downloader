package tui

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestPanelsOpenBelowThePrompt(t *testing.T) {
	t.Parallel()
	m := sample(t)
	before := strings.Split(stripANSI(render(m, 100)), "\n")
	withResults(m)
	after := strings.Split(stripANSI(render(m, 100)), "\n")
	row := func(lines []string) int {
		for i, l := range lines {
			if strings.HasPrefix(l, "╭") {
				return i
			}
		}
		return -1
	}
	if row(before) < 0 || row(before) != row(after) {
		t.Errorf("the prompt moved from row %d to %d when the results opened", row(before), row(after))
	}
	if !strings.Contains(strings.Join(after[row(after):], "\n"), "search · igor") {
		t.Error("the results open below the prompt")
	}
}

func TestLinksAreTakenFromALine(t *testing.T) {
	t.Parallel()
	got := linksIn("https://music.apple.com/us/album/a/1, https://music.apple.com/cn/album/b/2 igor")
	if len(got) != 2 || got[1] != "https://music.apple.com/cn/album/b/2" {
		t.Errorf("links = %v", got)
	}
	if linksIn("tyler igor") != nil {
		t.Error("plain text has no links")
	}
	got = linksIn("isrc:tw-k97-03-00503, https://music.apple.com/cn/song/x/1; isrc:JP:JPP302300157 isrc:bad")
	want := []string{"isrc:TWK970300503", "https://music.apple.com/cn/song/x/1", "isrc:jp:JPP302300157"}
	if len(got) != len(want) {
		t.Fatalf("linksIn = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("linksIn[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestQuitNeedsCtrlCTwice(t *testing.T) {
	t.Parallel()
	m := sample(t)
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	m.onKey(ctrlC)
	if m.quitHint.IsZero() || m.ctx.Err() != nil {
		t.Fatal("the first ctrl+c only warns")
	}
	if s := stripANSI(m.status(40)); !strings.Contains(s, "ctrl+c again") || lipgloss.Width(m.status(40)) > 40 {
		t.Errorf("the warning fits a narrow footer: %q", s)
	}
	m.onKey(ctrlC)
	if m.ctx.Err() == nil {
		t.Error("the second ctrl+c quits")
	}
}

func typeText(m *model, s string) {
	for _, r := range s {
		m.onKey(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestMenuRunsOrCompletesTheChosenCommand(t *testing.T) {
	t.Parallel()
	m := sample(t)
	typeText(m, "/jo")
	if out := stripANSI(render(m, 100)); !strings.Contains(out, "▸ /jobs") {
		t.Fatalf("the menu marks its choice:\n%s", out)
	}
	m.onKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.busy == "" || m.input.Value() != "" {
		t.Errorf("enter runs /jobs: busy %q, prompt %q", m.busy, m.input.Value())
	}
	m.busy = ""
	typeText(m, "/ca")
	m.onKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := m.input.Value(); got != "/cancel " {
		t.Errorf("enter completes a command that needs an argument, prompt %q", got)
	}
}

func TestAMistypedCodeKeepsTheLogin(t *testing.T) {
	t.Parallel()
	m := sample(t)
	m.panel = panelLogin
	m.loginSt.step, m.loginSt.loginID = "waiting", "login_1"
	m.onLogin(loginMsg{err: &client.APIError{Status: 400, Code: "invalid_request", Message: "a two-step code is six digits"}})
	if m.loginSt.step != "code" || m.loginSt.loginID != "login_1" || m.panel != panelLogin {
		t.Fatalf("after a mistyped code: step %q, login %q, panel %v", m.loginSt.step, m.loginSt.loginID, m.panel)
	}
	m.onLogin(loginMsg{err: &client.APIError{Status: 401, Code: "authentication_failed", Message: "wrong code"}})
	if m.loginSt.loginID != "" || m.panel == panelLogin {
		t.Fatal("a refused code still waits for another")
	}
}

func TestEscDropsASearchInFlight(t *testing.T) {
	t.Parallel()
	m := sample(t)
	typeText(m, "igor")
	m.onKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	gen := m.reqGen
	m.onKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.busy != "" {
		t.Errorf("esc stops waiting, busy %q", m.busy)
	}
	m.update(searchMsg{gen: gen, term: "igor"})
	if m.panel == panelResults {
		t.Error("results that arrive after esc stay closed")
	}
}

// The terminal's own cursor sits right after the prompt's "> ", wherever the
// prompt is, so an input method composes in place.
func TestCursorSitsInThePrompt(t *testing.T) {
	t.Parallel()
	m := sample(t)
	check := func(name string, w int) {
		t.Helper()
		m.width = w
		v := m.View()
		if v.Cursor == nil {
			t.Fatalf("%s: no cursor", name)
		}
		lines := strings.Split(stripANSI(v.Content), "\n")
		y, x := v.Cursor.Position.Y, v.Cursor.Position.X
		if y < 0 || y >= len(lines) {
			t.Fatalf("%s: cursor row %d of %d lines", name, y, len(lines))
		}
		line := []rune(lines[y])
		want := strings.Index(lines[y], "> ")
		if want < 0 {
			t.Fatalf("%s: cursor row %d is %q, not the prompt", name, y, lines[y])
		}
		want = lipgloss.Width(lines[y][:want]) + 2 + lipgloss.Width(m.input.Value())
		if x != want {
			t.Errorf("%s: cursor at column %d, want %d in %q", name, x, want, string(line))
		}
	}
	check("cards", 100)
	typeText(m, "igor")
	check("typed", 100)
	withResults(m)
	check("results open", 100)
	check("no border", 30)
	m.headerDone = false
	check("banner still live", 100)
}

// /jobs lists jobs this session has not seen by session numbers too, so
// /retry takes what it shows; a job with failed tracks counts them.
func TestListedJobsTakeTheirNumbers(t *testing.T) {
	t.Parallel()
	m := sample(t)
	old := domain.Job{ID: "job_0dcf5820011d64ff", Status: domain.JobFailed, Title: "Old Album", TotalItems: 12, CompletedItems: 4, FailedItems: 8}
	out := stripANSI(m.jobTable([]domain.Job{old}))
	if !strings.Contains(out, "#3") || !strings.Contains(out, "4/12 ✗8") {
		t.Errorf("table %q", out)
	}
	if got := m.jobRef("3"); got != old.ID {
		t.Errorf("jobRef(3) = %q, want the listed job", got)
	}
}

func TestRemoveConfirmRequiresExplicitYAndEscapesIDWithRecordTrue(t *testing.T) {
	t.Parallel()
	var deletes atomic.Int32
	var gotPath, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes.Add(1)
			gotPath = r.URL.RawPath
			if gotPath == "" {
				gotPath = r.URL.Path
			}
			gotQuery = r.URL.RawQuery
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"deleted"}`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	m := sample(t)
	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	m.c = c

	// Invalid slash ref must be refused before opening panelConfirm.
	m.command("/remove /quality")
	if m.panel == panelConfirm {
		t.Fatal("/remove /quality opened panelConfirm")
	}

	// Register a finished job and run /remove on it.
	doneJob := domain.Job{ID: "job_0dcf5820011d64ff", Status: domain.JobCompleted, Title: "THE BOOK", CreatedAt: at(10)}
	m.jobTable([]domain.Job{doneJob})
	m.command("/remove 0dcf58")
	if m.panel != panelConfirm {
		t.Fatalf("expected panelConfirm for known finished job, got %v", m.panel)
	}

	// Enter must NOT confirm deletion.
	m.onKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.panel != panelNone {
		t.Fatalf("enter should close panelConfirm, got %v", m.panel)
	}
	if deletes.Load() != 0 {
		t.Fatalf("enter triggered %d DELETE requests, want 0", deletes.Load())
	}

	// Explicit 'y' confirms and sends DELETE with ?record=true.
	m.command("/remove 0dcf58")
	cmd := m.onKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("y on panelConfirm returned nil cmd")
	}
	_ = cmd()
	if deletes.Load() != 1 {
		t.Fatalf("DELETE calls = %d, want 1", deletes.Load())
	}
	if gotPath != "/api/v1/downloads/job_0dcf5820011d64ff" || gotQuery != "record=true" {
		t.Errorf("DELETE %s?%s, want /api/v1/downloads/job_0dcf5820011d64ff?record=true", gotPath, gotQuery)
	}
}

func TestJobNumbersStayChronologicalAcrossRestartAndShowShortID(t *testing.T) {
	t.Parallel()
	m := sample(t)
	// Fresh session state as after a TUI restart.
	m.jobs = map[string]*jobState{}
	m.num = map[string]int{}
	m.nums = 0
	m.printed = map[string]bool{}

	older := domain.Job{ID: "job_111111aaaaaaaaaa", Status: domain.JobCompleted, Title: "THE BOOK", CreatedAt: at(10)}
	newer := domain.Job{ID: "job_222222bbbbbbbbbb", Status: domain.JobCompleted, Title: "Idol", CreatedAt: at(20)}

	// Backend returns newest-first in both snapshot and /jobs.
	m.onSnapshot(client.DownloadList{Downloads: []domain.Job{newer, older}})
	out := stripANSI(m.jobTable([]domain.Job{newer, older}))

	if m.num[older.ID] != 1 || m.num[newer.ID] != 2 {
		t.Fatalf("numbers reversed after restart: older=%d newer=%d, want 1 and 2", m.num[older.ID], m.num[newer.ID])
	}
	if !strings.Contains(out, "111111") || !strings.Contains(out, "222222") {
		t.Errorf("jobTable missing stable short job IDs:\n%s", out)
	}
	if got := m.jobRef("111111"); got != older.ID {
		t.Errorf("jobRef(111111) = %q, want %q", got, older.ID)
	}
}

func TestSubmittedHandlesPendingAndAlreadyDownloadedWithoutBlankLine(t *testing.T) {
	t.Parallel()
	m := sample(t)
	pend := stripANSI(m.submitted(submitMsg{batch: domain.BatchSubmitResponse{
		Accepted: 1,
		Results:  []domain.SubmitResult{{URL: "https://music.apple.com/us/song/idol/1680872726", Status: domain.SubmitPending, PendingID: 42}},
	}}))
	if strings.TrimSpace(strings.TrimPrefix(pend, "  ⎿")) == "" || !strings.Contains(strings.ToLower(pend), "resolving") {
		t.Errorf("pending submit rendered %q, want non-empty resolving feedback", pend)
	}

	already := stripANSI(m.submitted(submitMsg{batch: domain.BatchSubmitResponse{
		Accepted: 1,
		Results:  []domain.SubmitResult{{URL: "https://music.apple.com/us/album/igor/1463409338", Status: domain.SubmitAlreadyDownloaded}},
	}}))
	if !strings.Contains(strings.ToLower(already), "already downloaded") {
		t.Errorf("already_downloaded submit rendered %q", already)
	}

	// Updating with submitMsg carrying pending should show resolving in status bar.
	m.update(submitMsg{batch: domain.BatchSubmitResponse{
		Accepted: 1,
		Results:  []domain.SubmitResult{{URL: "https://music.apple.com/us/song/idol/1680872726", Status: domain.SubmitPending, PendingID: 42}},
	}})
	if st := stripANSI(m.status(100)); !strings.Contains(st, "resolving") {
		t.Errorf("status bar missing resolving count: %q", st)
	}
}

func TestNarrow60ColPreservesArtistQualityAndTrackStatus(t *testing.T) {
	t.Parallel()
	m := sample(t)
	withResults(m)
	resOut := stripANSI(m.resultsView(60, 12))
	if !strings.Contains(resOut, "Tyler") {
		t.Errorf("resultsView(60) dropped artist:\n%s", resOut)
	}
	for _, l := range strings.Split(resOut, "\n") {
		if lipgloss.Width(l) > 60 {
			t.Errorf("resultsView(60) line overflows (%d cols): %q", lipgloss.Width(l), l)
		}
	}

	m.preview = []lookupResult{{link: "https://music.apple.com/us/song/idol/1", l: client.Lookup{
		Title: "Idol", ArtistName: "YOASOBI", Type: "song", ReleaseDate: "2023-04-12",
	}}}
	prevOut := stripANSI(m.previewView(60))
	if !strings.Contains(prevOut, "YOASOBI") {
		t.Errorf("previewView(60) dropped artist: %q", prevOut)
	}

	cardOut := stripANSI(m.card(m.theme, 60, "job_a", 3))
	if !strings.Contains(cardOut, "Tyler") && !strings.Contains(cardOut, "ALAC") {
		t.Errorf("card(60) dropped both artist and quality:\n%s", cardOut)
	}
	if !strings.Contains(cardOut, "DL") && !strings.Contains(cardOut, "Download") {
		t.Errorf("card(60) dropped track download status:\n%s", cardOut)
	}
	for _, l := range strings.Split(cardOut, "\n") {
		if lipgloss.Width(l) > 60 {
			t.Errorf("card(60) line overflows (%d cols): %q", lipgloss.Width(l), l)
		}
	}

	m.panel = panelPriority
	m.priority = &priorityEdit{on: []string{"alac", "aac"}}
	st50 := stripANSI(m.status(50))
	if lipgloss.Width(st50) > 50 {
		t.Errorf("status(50) overflows (%d cols): %q", lipgloss.Width(st50), st50)
	}
	if !strings.Contains(st50, "↑↓") {
		t.Errorf("status(50) dropped move hint on priority panel: %q", st50)
	}
}

func TestHelpListsSlashCommandsAndListsShowOverflowIndicator(t *testing.T) {
	t.Parallel()
	m := sample(t)
	m.command("/help")
	if m.panel != panelHelp {
		t.Fatalf("/help panel = %v, want panelHelp", m.panel)
	}
	helpOut := stripANSI(m.helpView(100, 40))
	for _, want := range []string{"/search", "/download", "/jobs", "/remove", "/quit"} {
		if !strings.Contains(helpOut, want) {
			t.Errorf("/help missing slash command %q:\n%s", want, helpOut)
		}
	}

	// '/' menu shows overflow footer when more commands exist than menuRows.
	m.panel = panelNone
	m.input.SetValue("/")
	menuOut := stripANSI(m.menuView(80, 10))
	if !strings.Contains(menuOut, "/ 18") || !strings.Contains(menuOut, "↓") {
		t.Errorf("menuView(/) missing overflow indicator:\n%s", menuOut)
	}

	// Narrow 72-col help uses single column so shortcut descriptions do not truncate.
	h72 := stripANSI(m.helpView(72, 40))
	for _, want := range []string{"move in /quality and /queue", "clear and reprint the session"} {
		if !strings.Contains(h72, want) {
			t.Errorf("helpView(72) truncated shortcut %q:\n%s", want, h72)
		}
	}
	// Overflowing results, priority, and queue lists render viewport footers.
	withResults(m)
	if resOv := stripANSI(m.resultsView(80, 4)); !strings.Contains(resOv, "/ 5") {
		t.Errorf("resultsView overflow missing footer:\n%s", resOv)
	}
	m.priority = &priorityEdit{on: []string{"alac", "aac"}}
	if priOv := stripANSI(m.priorityView(80, 5)); !strings.Contains(priOv, "↓") {
		t.Errorf("priorityView overflow missing footer:\n%s", priOv)
	}
}

func TestLayoutIndentQuitClearsViewAndHeaderErrorConcise(t *testing.T) {
	t.Parallel()
	// 1. recordLines hanging indent and track denominator parity with search.
	recOut := recordLines(client.AlbumRecords{
		Total: 2,
		Items: []client.AlbumRecord{
			{Album: domain.Album{ID: "1", Name: "THE BOOK", ArtistName: "YOASOBI", WantedAll: false, ReleaseTrackCount: 9, Rollup: domain.Rollup{TracksDone: 1, TracksWanted: 1}}},
			{Album: domain.Album{ID: "2", Name: "Idol", ArtistName: "YOASOBI", WantedAll: true, ReleaseTrackCount: 4, Rollup: domain.Rollup{TracksDone: 4, TracksWanted: 4}}},
		},
	})
	if !strings.Contains(recOut, "\n    Idol") {
		t.Errorf("recordLines missing 4-space hanging indent:\n%s", recOut)
	}
	if !strings.Contains(recOut, "1/9") {
		t.Errorf("recordLines partial album track count should match search (1/9):\n%s", recOut)
	}

	// 2. printLines preserves hanging indent when wrapping long /system reply.
	m := sample(t)
	m.width = 48
	sysLines := m.printLines(func(int) string {
		return m.reply("amdl v2.8.0 · linux/amd64 · up 12m · 0/4 workers busy · queue 0/256")
	})
	if len(sysLines) < 2 || !strings.HasPrefix(stripANSI(sysLines[1]), "    ") {
		t.Errorf("wrapped reply line lost 4-space hanging indent: %q", sysLines)
	}

	// 3. quit() clears final View() so inline prompt box leaves no artifact.
	m.quit()
	if got := m.View().Content; got != "" {
		t.Errorf("View() after quit() = %q, want empty string", got)
	}

	// 4. header left-truncates path to keep free space, concise net error, no trailing newline.
	m2 := sample(t)
	m2.system = &client.SystemInfo{Storage: []client.Storage{{
		Name: "downloads_dir", Path: "/very/long/mount/point/path/to/my/apple-music/downloads",
		FreeBytes: 1500_000_000_000, TotalBytes: 4000_000_000_000,
	}}}
	h80 := stripANSI(m2.header(80))
	if strings.HasSuffix(h80, "\n") {
		t.Errorf("header(80) has spurious trailing newline: %q", h80)
	}
	if !strings.Contains(h80, "free") {
		t.Errorf("header(80) truncated free space:\n%s", h80)
	}
	m2.system = nil
	m2.connErr = &url.Error{
		Op:  "Get",
		URL: "http://127.0.0.1:19999/api/v1/system",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")},
	}
	hErr := stripANSI(m2.header(80))
	if !strings.Contains(hErr, "connection refused") {
		t.Errorf("header(80) unreachable error lost root cause:\n%s", hErr)
	}
}
