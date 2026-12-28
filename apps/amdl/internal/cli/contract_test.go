package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/amdl/internal/service"
	"amdl/internal/buildinfo"
	"amdl/internal/capability"
	"amdl/internal/client"
)

func TestCLISearchRejectsNonPositiveLimitWithoutPanic(t *testing.T) {
	for _, limit := range []string{"-1", "0"} {
		r := run(t, nil, "", "cli", "search", "--limit", limit, "download")
		if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
			t.Errorf("cli search --limit %s = %+v, want exit 2 usage_error", limit, r)
		}
	}
}

func TestDownloadCodecFallbackRejectsInvalidBool(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()

	r := run(t, srv, "", "download", "https://music.apple.com/us/album/x/1", "--codec-fallback=bogus")
	if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
		t.Fatalf("download --codec-fallback=bogus = %+v, want exit 2 usage_error", r)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid --codec-fallback sent %d requests, want 0", hits.Load())
	}
}

// withClosedDefaultURL redirects defaultURL to a live 404 loopback server held
// open until test cleanup so tests never probe a real amdl server on host port
// 18080 and never race on ephemeral port reuse (probe only accepts 200/503).
func withClosedDefaultURL(t *testing.T) {
	t.Helper()
	dead := httptest.NewServer(http.NotFoundHandler())
	orig := defaultURL
	defaultURL = dead.URL
	t.Cleanup(func() {
		defaultURL = orig
		dead.Close()
	})
}

func TestMetaCommandsSchemaSearchAndSetup(t *testing.T) {
	withClosedDefaultURL(t)
	// 1. cli commands emits non-empty JSON array covering every CLI capability.
	r := run(t, nil, "", "cli", "commands")
	var rows []map[string]any
	if r.code != exitOK || json.Unmarshal([]byte(r.stdout), &rows) != nil || len(rows) < 20 {
		t.Fatalf("cli commands = %+v", r)
	}

	// 2. schema summary slims body/output/param descriptions; --view full keeps them.
	sum := run(t, nil, "", "schema", "download")
	var sumObj map[string]any
	if sum.code != exitOK || json.Unmarshal([]byte(sum.stdout), &sumObj) != nil {
		t.Fatalf("schema download = %+v", sum)
	}
	sumOp := sumObj["operations"].([]any)[0].(map[string]any)
	if sumOp["body"] != nil || sumOp["output_schema"] != nil {
		t.Errorf("schema summary did not slim body/output_schema: %v", sumOp)
	}
	full := run(t, nil, "", "schema", "download", "--view", "full")
	var fullObj map[string]any
	if full.code != exitOK || json.Unmarshal([]byte(full.stdout), &fullObj) != nil {
		t.Fatalf("schema download --view full = %+v", full)
	}
	fullOp := fullObj["operations"].([]any)[0].(map[string]any)
	if fullOp["body"] == nil {
		t.Errorf("schema full missing body schema: %v", fullOp)
	}
	// Verify exitCodes mapping across distinct command classes.
	for _, tc := range []struct {
		cmd      string
		wantExit int
	}{
		{"rules check", exitInternal},
		{"rules set", exitConflict},
		{"rules delete", exitNotFound},
		{"jobs wait", exitWaitTimeout},
		{"jobs watch", exitWaitTimeout},
		{"library check", exitJobFailed},
		{"library check", exitWaitTimeout},
		{"library check-status", exitNotFound},
		{"library reset", exitConflict},
		{"library reset", exitNotFound},
		{"wrapper login", exitAuth},
		{"jobs delete", exitConfirm},
	} {
		c, ok := capability.Find(tc.cmd)
		if !ok {
			t.Fatalf("capability %q not found", tc.cmd)
		}
		if got := exitCodes(c); !slices.Contains(got, tc.wantExit) {
			t.Errorf("exitCodes(%q) = %v, want %d", tc.cmd, got, tc.wantExit)
		}
	}
	// schema validation errors.
	for _, args := range [][]string{{"schema"}, {"schema", "download", "--view", "compact"}, {"schema", "does", "not", "exist"}} {
		sr := run(t, nil, "", args...)
		if sr.code != exitInput || errorCode(t, sr.stderr) != "usage_error" {
			t.Errorf("amdl %v = %+v, want exit 2 usage_error", args, sr)
		}
	}

	// 3. cli search ranks hits, excludes cli search itself, caps by --limit, and returns [] on miss.
	sr := run(t, nil, "", "cli", "search", "--limit", "2", "retry failed download")
	var hits []map[string]any
	if sr.code != exitOK || json.Unmarshal([]byte(sr.stdout), &hits) != nil || len(hits) != 2 {
		t.Fatalf("cli search --limit 2 = %+v", sr)
	}
	for _, h := range hits {
		if strings.HasPrefix(h["command"].(string), "amdl cli search") {
			t.Errorf("cli search returned itself: %v", h)
		}
	}
	miss := run(t, nil, "", "cli", "search", "zzzzxyzzynotacommand")
	if miss.code != exitOK || strings.TrimSpace(miss.stdout) != "[]" {
		t.Fatalf("cli search miss = %+v, want []", miss)
	}
	noArg := run(t, nil, "", "cli", "search")
	if noArg.code != exitInput || errorCode(t, noArg.stderr) != "usage_error" {
		t.Fatalf("cli search empty = %+v", noArg)
	}

	// 4. cli setup handles explicit --server, embedded, desktop runtime, fallback hint, and ExePrefixArgs.
	emb := run(t, nil, "", "cli", "setup", "--server", "embedded")
	var setupOut map[string]any
	if emb.code != exitOK || json.Unmarshal([]byte(emb.stdout), &setupOut) != nil ||
		!strings.Contains(setupOut["claude_code"].(string), "mcp --server embedded") {
		t.Fatalf("cli setup --server embedded = %+v", emb)
	}
	// No server answering emits hint and defaults to defaultURL.
	isolateHome(t)
	var outBuf, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"cli", "setup"}, IO{
		Stdin:         strings.NewReader(""),
		Stdout:        &outBuf,
		Stderr:        &errBuf,
		Getenv:        func(string) string { return "" },
		Executable:    func() (string, error) { return "/usr/local/bin/amdl-desktop", nil },
		ExePrefixArgs: []string{"--cli"},
	})
	setupOut = nil
	if code != exitOK || json.Unmarshal(outBuf.Bytes(), &setupOut) != nil {
		t.Fatalf("cli setup fallback = code %d stdout=%s stderr=%s", code, outBuf.String(), errBuf.String())
	}
	if !strings.Contains(setupOut["claude_code"].(string), "/usr/local/bin/amdl-desktop --cli mcp --server "+defaultURL) {
		t.Errorf("ExePrefixArgs not applied: %v", setupOut["claude_code"])
	}
	if _, hasHint := setupOut["hint"]; !hasHint {
		t.Errorf("expected hint when no server answers: %v", setupOut)
	}
	// Desktop runtime leaves --server omitted so mcp auto-discovers the dynamic port.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer backend.Close()
	writeRuntime(t, backend.URL)
	desk := run(t, nil, "", "cli", "setup")
	setupOut = nil
	if desk.code != exitOK || json.Unmarshal([]byte(desk.stdout), &setupOut) != nil ||
		strings.Contains(setupOut["claude_code"].(string), "--server") {
		t.Fatalf("cli setup on desktop runtime should omit --server: %+v", desk)
	}
	// Extra positional arg fails.
	if bad := run(t, nil, "", "cli", "setup", "extra"); bad.code != exitInput {
		t.Fatalf("cli setup extra = %+v", bad)
	}
}

func TestTTYOutputColorJSONFailAndGroupHelp(t *testing.T) {
	t.Parallel()
	ansiRE := regexp.MustCompile(`\x1b\[[0-9;]*m`)

	// colorJSON must preserve exact JSON content once ANSI escapes are stripped.
	sample := map[string]any{
		"key":    "hello \"world\" \\ path",
		"neg":    -42.5,
		"exp":    1.25e3,
		"yes":    true,
		"no":     false,
		"empty":  nil,
		"nested": []any{1, "two"},
	}
	var prettyBuf bytes.Buffer
	p := &printer{w: &prettyBuf, pretty: true, color: true}
	if err := p.result(sample); err != nil {
		t.Fatalf("printer.result(color=true): %v", err)
	}
	colored := prettyBuf.String()
	if !strings.Contains(colored, ansiKey) || !strings.Contains(colored, ansiNumber) || !strings.Contains(colored, ansiOther) {
		t.Fatalf("expected ANSI color codes in %q", colored)
	}
	stripped := ansiRE.ReplaceAllString(colored, "")
	var roundTrip map[string]any
	if err := json.Unmarshal([]byte(stripped), &roundTrip); err != nil {
		t.Fatalf("stripped colorJSON is invalid JSON: %v\n%s", err, stripped)
	}
	if roundTrip["key"] != sample["key"] || roundTrip["neg"] != sample["neg"] || roundTrip["yes"] != true || roundTrip["no"] != false || roundTrip["empty"] != nil {
		t.Errorf("round-trip mismatch: %v", roundTrip)
	}

	// NO_COLOR=1 disables ANSI in TTY mode while keeping indented JSON.
	var noColorOut, noColorErr bytes.Buffer
	code := Run(context.Background(), []string{"cli", "commands", "--fields", "command"}, IO{
		Stdin:  strings.NewReader(""),
		Stdout: &noColorOut,
		Stderr: &noColorErr,
		OutTTY: true,
		ErrTTY: true,
		Getenv: func(k string) string {
			if k == "NO_COLOR" {
				return "1"
			}
			return ""
		},
	})
	if code != exitOK || strings.Contains(noColorOut.String(), "\x1b[") || !strings.Contains(noColorOut.String(), "\n  {") {
		t.Fatalf("NO_COLOR TTY output = code %d stdout=%q", code, noColorOut.String())
	}

	// fail on ErrTTY prints human-readable error, details, and hint instead of JSON.
	var ttyErr bytes.Buffer
	ec := fail(IO{Stderr: &ttyErr, ErrTTY: true}, &cliError{
		Code:    "usage_error",
		Message: "bad input",
		Details: mustJSON(map[string]any{"did_you_mean": []string{"--limit"}}),
		Hint:    "amdl jobs list --help",
		exit:    exitInput,
	})
	if ec != exitInput || !strings.Contains(ttyErr.String(), "error: bad input (usage_error)") ||
		!strings.Contains(ttyErr.String(), "details:") || !strings.Contains(ttyErr.String(), "hint: amdl jobs list --help") {
		t.Fatalf("TTY fail = code %d stderr=%q", ec, ttyErr.String())
	}

	// groupHelp on TTY prints aligned human listing; non-TTY prints JSON.
	var grpTTY, grpPipe bytes.Buffer
	Run(context.Background(), []string{"jobs"}, IO{Stdin: strings.NewReader(""), Stdout: &grpTTY, Stderr: io.Discard, OutTTY: true, Getenv: func(string) string { return "" }})
	if !strings.Contains(grpTTY.String(), "amdl jobs commands:") || !strings.Contains(grpTTY.String(), "amdl jobs list") {
		t.Errorf("TTY groupHelp = %q", grpTTY.String())
	}
	Run(context.Background(), []string{"jobs"}, IO{Stdin: strings.NewReader(""), Stdout: &grpPipe, Stderr: io.Discard, Getenv: func(string) string { return "" }})
	var grpJSON map[string]any
	if err := json.Unmarshal(grpPipe.Bytes(), &grpJSON); err != nil || grpJSON["group"] != "jobs" {
		t.Errorf("non-TTY groupHelp = %q (%v)", grpPipe.String(), err)
	}
}

func TestFlagHoistingErrorsInterspersedAndConfirm(t *testing.T) {
	// 1. Global flags before the command (--server=, --fields, --quiet, --yes, --dry-run) hoist cleanly.
	srv, seen := recordingServer(t, `{"id":"job_a","status":"deleted"}`)
	r := run(t, nil, "", "--server="+srv.URL, "--quiet", "--yes", "--fields", "status", "jobs", "delete", "job_a")
	if r.code != exitOK || strings.TrimSpace(r.stdout) != `{"status":"deleted"}` || len(seen()) != 1 {
		t.Fatalf("hoisted globals = %+v seen=%v", r, seen())
	}

	// Bare global flags with no command fail cleanly.
	noCmd := run(t, nil, "", "--quiet", "--yes")
	if noCmd.code != exitInput || errorCode(t, noCmd.stderr) != "usage_error" || !strings.Contains(noCmd.stderr, "no command given") {
		t.Fatalf("bare global flags = %+v", noCmd)
	}

	// 2. Unknown flag reports did_you_mean + own flags; bad duration without unit reports unit hint.
	unk := run(t, srv, "", "jobs", "list", "--statuz", "failed")
	ue := errorOf(t, unk.stderr)
	if unk.code != exitInput || ue.Error.Code != "usage_error" || !strings.Contains(string(ue.Error.Details), `"--status"`) {
		t.Fatalf("unknown flag = %+v", unk)
	}
	badDur := run(t, srv, "", "jobs", "wait", "job_a", "--timeout", "30")
	if badDur.code != exitInput || !strings.Contains(errorHint(t, badDur.stderr), "30s, 10m or 2h") {
		t.Fatalf("bad duration = %+v", badDur)
	}

	// 3. Interspersed flags and "--" separator preserve positional args.
	var gotQ string
	searchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQ = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"albums":{"items":[]}}`))
	}))
	defer searchSrv.Close()
	inter := run(t, searchSrv, "", "search", "--limit", "2", "--", "-weird-term")
	if inter.code != exitOK || !strings.Contains(gotQ, "term=-weird-term") || !strings.Contains(gotQ, "limit=2") {
		t.Fatalf("interspersed with -- = %+v query=%q", inter, gotQ)
	}

	// 4. Passthrough too many positional args & missing required flags emit usageLine.
	tooMany := run(t, srv, "", "jobs", "retry", "job_1", "job_2")
	if tooMany.code != exitInput || !strings.Contains(tooMany.stderr, "too many arguments") {
		t.Fatalf("too many args = %+v", tooMany)
	}
	missingReq := run(t, srv, "", "cloud", "delete", "--yes")
	if missingReq.code != exitInput || !strings.Contains(missingReq.stderr, "--account-id") {
		t.Fatalf("missing required flags = %+v", missingReq)
	}

	// 5. Interactive TTY confirmation: "y" proceeds, "n" and EOF abort with exitConfirm (10).
	srvDel, seenDel := recordingServer(t, `{"status":"deleted"}`)
	yesRes := runWith(t, opts{srv: srvDel, tty: true, stdin: "y\n"}, "jobs", "delete", "job_a")
	if yesRes.code != exitOK || len(seenDel()) != 1 {
		t.Fatalf("TTY confirm y = %+v seen=%v", yesRes, seenDel())
	}
	noRes := runWith(t, opts{srv: srvDel, tty: true, stdin: "n\n"}, "jobs", "delete", "job_a")
	if noRes.code != exitConfirm || len(seenDel()) != 1 {
		t.Fatalf("TTY confirm n = %+v seen=%v", noRes, seenDel())
	}
	eofRes := runWith(t, opts{srv: srvDel, tty: true, stdin: ""}, "jobs", "delete", "job_a")
	if eofRes.code != exitConfirm || len(seenDel()) != 1 {
		t.Fatalf("TTY confirm EOF = %+v seen=%v", eofRes, seenDel())
	}
}

func TestAsCLIErrorMappingsAndHints(t *testing.T) {
	t.Parallel()

	// Watchdog and network *url.Error map to server_unreachable (exit 5).
	for _, err := range []error{client.ErrWatchdog, &url.Error{Op: "Get", URL: "http://127.0.0.1:9", Err: errors.New("refused")}} {
		ce := asCLIError(err)
		if ce.Code != "server_unreachable" || ce.exit != exitUnavailable || !strings.Contains(ce.Hint, "context list") {
			t.Errorf("asCLIError(%v) = %+v, want server_unreachable exit 5", err, ce)
		}
	}

	// API errors invalid_rule and rule_already_exists attach actionable hints.
	inv := asCLIError(&client.APIError{Status: 400, Code: "invalid_rule", Message: "bad"})
	if inv.exit != exitInput || !strings.Contains(inv.Hint, "rules check") {
		t.Errorf("invalid_rule = %+v", inv)
	}
	exists := asCLIError(&client.APIError{Status: 409, Code: "rule_already_exists", Message: "dup"})
	if exists.exit != exitConflict || !strings.Contains(exists.Hint, "--create-only") {
		t.Errorf("rule_already_exists = %+v", exists)
	}

	// Unknown generic error maps to internal_error (exit 1).
	gen := asCLIError(errors.New("unexpected boom"))
	if gen.Code != "internal_error" || gen.exit != exitInternal {
		t.Errorf("generic error = %+v", gen)
	}
}

// A preview must not even send a health check or look up an account.
// recordingServer deliberately omits account lookups from its request log.
func TestDryRunDoesNotContactBackend(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"accounts", "set", "JP", "--default"}, "/api/v1/accounts/JP"},
		{[]string{"apple-library", "sync", "--account", "b@icloud.com"}, `"account":"b@icloud.com"`},
		{[]string{"wrapper", "logout", "--account-id", "b2"}, `"account_id":"b2"`},
		{[]string{"library", "reset", "albums", "7", "--what", "audio", "--replace-slots", ""}, `"replace_slots":[]`},
		{[]string{"jobs", "retry", "job_x", "--server", "embedded"}, "/api/v1/downloads/job_x/retry"},
		{[]string{"service", "install"}, "4242"},
		{[]string{"service", "uninstall"}, `"action":"uninstall"`},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("dry run sent %s %s", r.Method, r.URL)
				_, _ = io.WriteString(w, accountsBody)
			}))
			t.Cleanup(srv.Close)
			writeRuntime(t, srv.URL)
			calls := fakeManager(t, service.State{Installed: true})
			r := run(t, nil, "", append(tc.args, "--dry-run")...)
			if r.code != exitOK || !strings.Contains(r.stdout, tc.want) || len(*calls) != 0 {
				t.Fatalf("dry run = %+v, manager calls %v", r, *calls)
			}
			if tc.args[0] != "service" && !strings.Contains(r.stdout, srv.URL+"/api/v1/") {
				t.Errorf("preview lost the recorded backend URL: %s", r.stdout)
			}
		})
	}
}

func TestServerPrecedenceAndContextLifecycle(t *testing.T) {
	withClosedDefaultURL(t)
	// Start two distinguishable mock servers.
	makeSrv := func(tag string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/health" {
				_, _ = w.Write([]byte(`{"status":"ok"}`))
				return
			}
			fmt.Fprintf(w, `{"version":%q}`, tag)
		}))
		t.Cleanup(s.Close)
		return s
	}
	ctxSrv := makeSrv("from-context")
	envSrv := makeSrv("from-env")
	flagSrv := makeSrv("from-flag")

	// 1. context add reachable sets current=true and reachable=true.
	addOK := run(t, nil, "", "context", "add", "home", ctxSrv.URL)
	var addOut map[string]any
	if addOK.code != exitOK || json.Unmarshal([]byte(addOK.stdout), &addOut) != nil ||
		addOut["current"] != true || addOut["reachable"] != true {
		t.Fatalf("context add reachable = %+v", addOK)
	}

	// 2. context add unreachable saves without stealing current and emits hint.
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	addDead := run(t, nil, "", "context", "add", "deadbox", deadURL)
	addOut = nil
	if addDead.code != exitOK || json.Unmarshal([]byte(addDead.stdout), &addOut) != nil ||
		addOut["current"] != false || addOut["reachable"] != false || addOut["hint"] == nil {
		t.Fatalf("context add unreachable = %+v", addDead)
	}

	// 3. Precedence: current context -> AMDL_URL (URL or context name) -> --server.
	rCtx := run(t, nil, "", "system", "get")
	if rCtx.code != exitOK || !strings.Contains(rCtx.stdout, `"from-context"`) {
		t.Fatalf("default current context = %+v", rCtx)
	}
	rEnv := runWith(t, opts{env: map[string]string{"AMDL_URL": envSrv.URL}}, "system", "get")
	if rEnv.code != exitOK || !strings.Contains(rEnv.stdout, `"from-env"`) {
		t.Fatalf("AMDL_URL precedence = %+v", rEnv)
	}
	rFlag := runWith(t, opts{env: map[string]string{"AMDL_URL": envSrv.URL}}, "system", "get", "--server", flagSrv.URL)
	if rFlag.code != exitOK || !strings.Contains(rFlag.stdout, `"from-flag"`) {
		t.Fatalf("--server precedence over AMDL_URL = %+v", rFlag)
	}
	// AMDL_URL naming a saved context resolves to that context.
	rEnvNamed := runWith(t, opts{env: map[string]string{"AMDL_URL": "home"}}, "system", "get")
	if rEnvNamed.code != exitOK || !strings.Contains(rEnvNamed.stdout, `"from-context"`) {
		t.Fatalf("AMDL_URL by context name = %+v", rEnvNamed)
	}

	// 4. Unknown --server name returns context_not_found (exit 3); invalid URL returns exit 2.
	unk := run(t, nil, "", "system", "get", "--server", "ghost")
	if unk.code != exitNotFound || errorCode(t, unk.stderr) != "context_not_found" {
		t.Fatalf("unknown --server name = %+v", unk)
	}
	badURL := run(t, nil, "", "system", "get", "--server", "http://bad host:18080")
	if badURL.code != exitInput || errorCode(t, badURL.stderr) != "usage_error" {
		t.Fatalf("bad --server URL = %+v", badURL)
	}

	// 5. context use unknown fails exit 3; context remove clears current when removing current.
	useBad := run(t, nil, "", "context", "use", "nope")
	if useBad.code != exitNotFound || errorCode(t, useBad.stderr) != "context_not_found" {
		t.Fatalf("context use nope = %+v", useBad)
	}
	rmNonCur := run(t, nil, "", "context", "remove", "deadbox")
	if rmNonCur.code != exitOK || !strings.Contains(rmNonCur.stdout, `"removed":true`) {
		t.Fatalf("context remove deadbox = %+v", rmNonCur)
	}
	rmCur := run(t, nil, "", "context", "remove", "home")
	if rmCur.code != exitOK {
		t.Fatalf("context remove home = %+v", rmCur)
	}
	rmMissing := run(t, nil, "", "context", "remove", "home")
	if rmMissing.code != exitNotFound || errorCode(t, rmMissing.stderr) != "context_not_found" {
		t.Fatalf("context remove missing = %+v", rmMissing)
	}
	if badRm := run(t, nil, "", "context", "remove"); badRm.code != exitInput {
		t.Fatalf("context remove no args = %+v", badRm)
	}

	// 6. With no context/runtime/default server, server_not_configured exits 5.
	noSrv := run(t, nil, "", "system", "get")
	if noSrv.code != exitUnavailable || errorCode(t, noSrv.stderr) != "server_not_configured" {
		t.Fatalf("no server configured = %+v", noSrv)
	}

	// 7. Corrupted cli.yaml fails cleanly rather than panicking.
	path, err := contextsPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(":::not-yaml\n\t[\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	corrupt := run(t, nil, "", "context", "list")
	if corrupt.code != exitInternal {
		t.Fatalf("corrupt cli.yaml = %+v, want exit 1", corrupt)
	}
}

func TestConfigGetSetVersionServeTUIAndMCPContracts(t *testing.T) {
	var lastPut map[string]any
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/config":
			gets.Add(1)
			fmt.Fprint(w, `{"config":{"logging":{"level":"info","access_log":false},"download":{"quality_priority":["alac"],"alac_repair_remote_url":"https://r.local","alac_repair_remote_token":"tok123"}}}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/config":
			raw, _ := io.ReadAll(r.Body)
			lastPut = nil
			_ = json.Unmarshal(raw, &lastPut)
			fmt.Fprint(w, `{"config":{"logging":{"level":"debug","access_log":true},"download":{"quality_priority":["aac","alac"]}},"persisted":true,"pending_restart":["server.listen"]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/config/test-network":
			raw, _ := io.ReadAll(r.Body)
			lastPut = nil
			_ = json.Unmarshal(raw, &lastPut)
			fmt.Fprint(w, `{"succeeded":true}`)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/system":
			fmt.Fprint(w, `{"version":"2.7.0","commit":"abc1234","build_date":"2026-12-26"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. config get: full, specific dotted keys, and unknown key with did_you_mean.
	all := run(t, srv, "", "config", "get")
	if all.code != exitOK || !strings.Contains(all.stdout, `"access_log":false`) {
		t.Fatalf("config get all = %+v", all)
	}
	keys := run(t, srv, "", "config", "get", "logging.level", "download.quality_priority")
	var kv map[string]any
	if keys.code != exitOK || json.Unmarshal([]byte(keys.stdout), &kv) != nil || kv["logging.level"] != "info" {
		t.Fatalf("config get keys = %+v", keys)
	}
	unkKey := run(t, srv, "", "config", "get", "logging.levl")
	if unkKey.code != exitNotFound || errorCode(t, unkKey.stderr) != "config_key_not_found" || !strings.Contains(unkKey.stderr, "logging.level") {
		t.Fatalf("config get unknown key = %+v", unkKey)
	}

	// 2. config set: YAML parsing, --dry-run skips GET, live PUT echoes only set keys.
	gets.Store(0)
	drySet := run(t, srv, "", "config", "set", "logging.level=debug", "download.quality_priority=[aac, alac]", "--dry-run")
	if drySet.code != exitOK || gets.Load() != 0 || !strings.Contains(drySet.stdout, `"PUT"`) {
		t.Fatalf("config set --dry-run = %+v (gets=%d)", drySet, gets.Load())
	}
	liveSet := run(t, srv, "", "config", "set", "logging.level=debug", "logging.access_log=true", "--yes")
	var setOut map[string]any
	if liveSet.code != exitOK || json.Unmarshal([]byte(liveSet.stdout), &setOut) != nil {
		t.Fatalf("config set live = %+v", liveSet)
	}
	if cfg := setOut["config"].(map[string]any); len(cfg) != 2 || cfg["logging.level"] != "debug" || cfg["logging.access_log"] != true {
		t.Errorf("config set echo = %v", cfg)
	}
	if setOut["persisted"] != true || len(setOut["pending_restart"].([]any)) != 1 {
		t.Errorf("config set metadata = %v", setOut)
	}
	if badSet := run(t, srv, "", "config", "set", "not-a-pair"); badSet.code != exitInput {
		t.Fatalf("config set malformed = %+v", badSet)
	}

	// 3. system test-network alac_repair_remote reuses saved token and accepts --token-stdin.
	tnSaved := run(t, srv, "", "system", "test-network", "alac_repair_remote")
	if tnSaved.code != exitOK || lastPut["value"] != "https://r.local" || lastPut["token"] != "tok123" {
		t.Fatalf("test-network alac_repair_remote saved = %+v body=%v", tnSaved, lastPut)
	}
	tnStdin := run(t, srv, "new-tok\n", "system", "test-network", "alac_repair_remote", "--token-stdin")
	if tnStdin.code != exitOK || lastPut["token"] != "new-tok" {
		t.Fatalf("test-network alac_repair_remote stdin = %+v body=%v", tnStdin, lastPut)
	}

	// 4. version (-v alias) reports both client and reachable server, and still exits 0 when server is unreachable.
	verOK := run(t, srv, "", "-v")
	var verObj map[string]any
	if verOK.code != exitOK || json.Unmarshal([]byte(verOK.stdout), &verObj) != nil ||
		verObj["server"].(map[string]any)["version"] != "2.7.0" {
		t.Fatalf("-v with server = %+v", verOK)
	}
	failingSrv := httptest.NewServer(http.NotFoundHandler())
	defer failingSrv.Close()
	verDead := run(t, nil, "", "version", "--server", failingSrv.URL)
	verObj = nil
	if verDead.code != exitOK || json.Unmarshal([]byte(verDead.stdout), &verObj) != nil ||
		verObj["server"].(map[string]any)["error"] == nil {
		t.Fatalf("version unreachable = %+v, want exit 0 with server.error", verDead)
	}

	// 5. serveOptions precedence and serve invalid flag combinations.
	envMap := map[string]string{
		"AMDL_CONFIG":        "/env/config.yaml",
		"AMDL_HOOKS_CONFIG":  "/env/hooks.yaml",
		"AMDL_WASM_DIR":      "/env/wasm",
		"AMDL_WASM_BASE_URL": "https://cdn.example/wasm",
	}
	fromEnv := serveOptions(func(k string) string { return envMap[k] }, "", "", false, "")
	if fromEnv.ConfigPath != "/env/config.yaml" || fromEnv.HooksPath != "/env/hooks.yaml" ||
		fromEnv.WASMDir != "/env/wasm" || fromEnv.WASMBaseURL != "https://cdn.example/wasm" || fromEnv.Console != nil {
		t.Errorf("serveOptions from env = %+v", fromEnv)
	}
	fromFlags := serveOptions(func(k string) string { return envMap[k] }, "/flag/c.yaml", "/flag/h.yaml", true, "/flag/w")
	if fromFlags.ConfigPath != "/flag/c.yaml" || fromFlags.HooksPath != "/flag/h.yaml" || fromFlags.WASMDir != "/flag/w" || fromFlags.Console == nil {
		t.Errorf("serveOptions from flags = %+v", fromFlags)
	}
	fromDef := serveOptions(func(string) string { return "" }, "", "", false, "")
	if fromDef.ConfigPath != "configs/config.yaml" || fromDef.HooksPath != "configs/hooks.yaml" {
		t.Errorf("serveOptions defaults = %+v", fromDef)
	}
	origApp := buildinfo.App()
	t.Cleanup(func() { buildinfo.SetApp(origApp) })
	for _, args := range [][]string{
		{"serve", "extra"},
		{"serve", "--background"},
		{"serve", "--local", "--db", "/tmp/x.db"},
		{"serve", "--local", "--init", "logging.level=debug"},
	} {
		sr := run(t, nil, "", args...)
		if sr.code != exitInput || errorCode(t, sr.stderr) != "usage_error" {
			t.Errorf("amdl %v = %+v, want exit 2 usage_error", args, sr)
		}
	}

	// 6. tui rejects non-TTY and extra args; mcp rejects extra args and runs live stdio handshake.
	for _, args := range [][]string{{"tui"}, {"tui", "extra"}, {"mcp", "extra"}} {
		tr := run(t, srv, "", args...)
		if tr.code != exitInput || errorCode(t, tr.stderr) != "usage_error" {
			t.Errorf("amdl %v = %+v, want exit 2 usage_error", args, tr)
		}
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan int, 1)
	go func() {
		defer outW.Close()
		done <- Run(ctx, []string{"mcp", "--server", srv.URL}, IO{
			Stdin:  inR,
			Stdout: outW,
			Stderr: io.Discard,
			Getenv: func(string) string { return "" },
		})
	}()
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"cli-test","version":"0"}}}`+"\n")
	sc := bufio.NewScanner(outR)
	if !sc.Scan() || !strings.Contains(sc.Text(), `"serverInfo"`) {
		t.Fatalf("amdl mcp initialize response = %q (err=%v)", sc.Text(), sc.Err())
	}
	_ = inW.Close()
	if code := <-done; code != exitOK {
		t.Fatalf("amdl mcp exited %d on clean EOF, want 0", code)
	}
}

func TestServiceStartStatusErrorsAndDoctorEdgeCases(t *testing.T) {
	// 1. service status reports manager state and running backend.
	q, i, u, st, sp := serviceQuery, serviceInstall, serviceUninstall, serviceStart, serviceStop
	t.Cleanup(func() { serviceQuery, serviceInstall, serviceUninstall, serviceStart, serviceStop = q, i, u, st, sp })

	startServeLocalBackend(t)
	serviceQuery = func() (service.State, error) {
		return service.State{Manager: "systemd", Installed: true, Active: true, Status: "active"}, nil
	}
	statusRes := run(t, nil, "", "service", "status")
	var stOut serviceStatus
	if statusRes.code != exitOK || json.Unmarshal([]byte(statusRes.stdout), &stOut) != nil || !stOut.Running || stOut.Backend == nil {
		t.Fatalf("service status = %+v", statusRes)
	}
	if bad := run(t, nil, "", "service", "status", "extra"); bad.code != exitInput {
		t.Fatalf("service status extra = %+v", bad)
	}

	// 2. service start succeeds when backend is up; maps ErrUnsupported -> exit 2 and other errors -> exit 1.
	var started atomic.Int32
	serviceStart = func() error { started.Add(1); return nil }
	startOK := run(t, nil, "", "service", "start")
	if startOK.code != exitOK || started.Load() != 1 {
		t.Fatalf("service start = %+v (started=%d)", startOK, started.Load())
	}
	serviceStart = func() error { return service.ErrUnsupported }
	startUnsup := run(t, nil, "", "service", "start")
	if startUnsup.code != exitInput || errorCode(t, startUnsup.stderr) != "unsupported" {
		t.Fatalf("service start unsupported = %+v", startUnsup)
	}
	serviceStart = func() error { return errors.New("systemctl failed") }
	startFail := run(t, nil, "", "service", "start")
	if startFail.code != exitInternal || errorCode(t, startFail.stderr) != "service_failed" {
		t.Fatalf("service start failed = %+v", startFail)
	}

	// 3. service uninstall when installed-but-stopped reports "the service was not running".
	serviceQuery = func() (service.State, error) {
		return service.State{Manager: "systemd", Installed: true, Active: false, Status: "inactive"}, nil
	}
	serviceUninstall = func() error { return nil }
	uninst := run(t, nil, "", "service", "uninstall")
	if uninst.code != exitOK || !strings.Contains(uninst.stdout, "was not running") {
		t.Fatalf("service uninstall stopped = %+v", uninst)
	}
}

func TestDoctorEmbeddedUnconfiguredAndStorageTopology(t *testing.T) {
	withClosedDefaultURL(t)
	embDoc := run(t, nil, "", "doctor", "--server", "embedded")
	if embDoc.code != exitOK || !strings.Contains(embDoc.stdout, `"embedded, started per command"`) {
		t.Fatalf("doctor --server embedded = %+v", embDoc)
	}
	noSrvDoc := run(t, nil, "", "doctor")
	if noSrvDoc.code != exitUnavailable || errorCode(t, noSrvDoc.stderr) != "checks_failed" {
		t.Fatalf("doctor without server = %+v", noSrvDoc)
	}
	if bad := run(t, nil, "", "doctor", "extra"); bad.code != exitInput {
		t.Fatalf("doctor extra = %+v", bad)
	}

	// storageTopologyCheck covers move_temp_to_downloads, cross_volume_untested, same_volume, and unsafe control chars.
	f := false
	tr := true
	move := storageTopologyCheck(nil, &client.StorageRelation{
		SameVolume: &f, SameFilesystem: &f, Recommendation: "move_temp_to_downloads", SuggestedTempDir: "/data/tmp",
	}, "nas")
	if move == nil || move.OK || !strings.Contains(move.Hint, "--server nas") || !strings.Contains(move.Hint, "download.temp_dir=/data/tmp") {
		t.Errorf("move_temp_to_downloads = %+v", move)
	}
	unsafe := storageTopologyCheck(nil, &client.StorageRelation{
		SameVolume: &f, Recommendation: "move_temp_to_downloads", SuggestedTempDir: "/data/\x1b[31mbad",
	}, "")
	if unsafe == nil || unsafe.OK || strings.Contains(unsafe.Hint, "config set") {
		t.Errorf("unsafe SuggestedTempDir should suppress command hint: %+v", unsafe)
	}
	untested := storageTopologyCheck(nil, &client.StorageRelation{SameVolume: &f, Recommendation: "cross_volume_untested"}, "")
	if untested == nil || !untested.OK || !strings.Contains(untested.Hint, "storage-probe") {
		t.Errorf("cross_volume_untested = %+v", untested)
	}
	same := storageTopologyCheck(nil, &client.StorageRelation{SameVolume: &tr, Recommendation: "same_volume"}, "")
	if same == nil || !same.OK || same.Hint != "" {
		t.Errorf("same_volume = %+v", same)
	}
}

func TestWrapperTwoStepDryRunAndTTYInteractiveLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/wrapper/login":
			fmt.Fprint(w, `{"status":"needs_2fa","login_id":"lg_1"}`)
		case "/api/v1/wrapper/login/lg_1/2fa":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["two_step_code"] != "654321" {
				t.Errorf("2fa body = %v", body)
			}
			fmt.Fprint(w, `{"status":"authenticated","account_id":"a1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. wrapper 2fa --dry-run (pipe and TTY) and live stdin submission.
	dryPipe := run(t, srv, "", "wrapper", "2fa", "lg_1", "--dry-run")
	if dryPipe.code != exitOK || !strings.Contains(dryPipe.stdout, `"(from stdin)"`) {
		t.Fatalf("wrapper 2fa --dry-run pipe = %+v", dryPipe)
	}
	dryTTY := runWith(t, opts{srv: srv, tty: true}, "wrapper", "2fa", "lg_1", "--dry-run")
	if dryTTY.code != exitOK || !strings.Contains(dryTTY.stdout, `"(asked)"`) {
		t.Fatalf("wrapper 2fa --dry-run tty = %+v", dryTTY)
	}
	live2FA := run(t, srv, "654321\n", "wrapper", "2fa", "lg_1")
	if live2FA.code != exitOK || !strings.Contains(live2FA.stdout, `"authenticated"`) {
		t.Fatalf("wrapper 2fa stdin = %+v", live2FA)
	}
	empty2FA := run(t, srv, "   \n", "wrapper", "2fa", "lg_1")
	if empty2FA.code != exitInput || errorCode(t, empty2FA.stderr) != "usage_error" {
		t.Fatalf("wrapper 2fa empty code = %+v", empty2FA)
	}

	// 2. Interactive TTY wrapper login asks for Apple ID, password, and 2FA code in order.
	loginRes := runWith(t, opts{
		srv:     srv,
		tty:     true,
		stdin:   "alice@icloud.com\n",
		secrets: []string{"pw-secret", "654321"},
	}, "wrapper", "login")
	if loginRes.code != exitOK || !strings.Contains(loginRes.stdout, `"authenticated"`) {
		t.Fatalf("TTY wrapper login + 2fa = %+v", loginRes)
	}
}
