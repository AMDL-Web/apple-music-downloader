package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amdl/apps/amdl/internal/jobview"
	"amdl/apps/amdl/skill"
	"amdl/internal/capability"
)

func TestEveryCapabilityHasACommand(t *testing.T) {
	have := map[string]command{}
	for _, c := range commands() {
		have[c.Command] = c
	}
	for _, c := range capability.All {
		if c.Command != "" {
			if _, ok := have[c.Command]; !ok {
				t.Errorf("capability %q has no CLI command", c.Command)
			}
		}
	}
	// Every parameter and body field of a passthrough command is a flag or a
	// positional argument, so the CLI reaches all of the API.
	handwritten := custom()
	for _, c := range commands() {
		if _, ok := handwritten[c.Command]; ok || len(c.Ops) == 0 {
			continue
		}
		fs := flag.NewFlagSet(c.Command, flag.ContinueOnError)
		c.setup(fs)
		op := capability.Lookup(c.Ops[0])
		names := map[string]bool{}
		for _, a := range c.Args {
			names[a] = true
		}
		check := func(name string) {
			if !names[name] && fs.Lookup(flagName(name)) == nil {
				t.Errorf("amdl %s has no flag or argument for %s of %s", c.Command, name, op.ID)
			}
		}
		for _, p := range op.Params {
			check(p.Name)
		}
		for _, f := range op.BodyFields() {
			check(f.Name)
		}
	}
}

// A misspelled key is refused before the PUT, naming the key meant.
func TestConfigSetOfAMisspelledKeyNamesTheKey(t *testing.T) {
	var puts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts.Add(1)
		}
		fmt.Fprint(w, `{"config":{"simulate":{"enabled":false},"logging":{"level":"info"}},"persisted":true}`)
	}))
	defer srv.Close()
	r := run(t, srv, "", "config", "set", "simulate.enable=true")
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				DidYouMean []string `json:"did_you_mean"`
			} `json:"details"`
		} `json:"error"`
	}
	if r.code != exitNotFound || json.Unmarshal([]byte(r.stderr), &e) != nil || e.Error.Code != "config_key_not_found" ||
		len(e.Error.Details.DidYouMean) != 1 || e.Error.Details.DidYouMean[0] != "simulate.enabled" {
		t.Errorf("got %+v", r)
	}
	if puts.Load() != 0 {
		t.Errorf("a misspelled key reached the server")
	}
}

// Submitting a link whose job already runs is not a failure: the answer
// names the running job.
func TestDownloadOfRunningLinksSucceeds(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"urls":["https://music.apple.com/us/album/x/1"]`) {
			t.Errorf("body = %s", body)
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		fmt.Fprint(w, `{"error":{"code":"no_urls_accepted","message":"no URL was accepted","details":{"accepted":0,"rejected":1,
			"results":[{"url":"https://music.apple.com/us/album/x/1","status":"duplicate_active","existing_job_id":"job_a",
			"error":{"code":"duplicate_active","message":"already running"}}]}}}`)
	}))
	defer srv.Close()
	r := run(t, srv, "https://music.apple.com/us/album/x/1\n", "download", "-")
	if r.code != 0 || !strings.Contains(r.stdout, `"existing_job_id":"job_a"`) {
		t.Errorf("got %+v", r)
	}
}

// jobs wait on a failed job is exit 7 with the job's summary on stdout: album
// progress and each track, the failed one with its error.
func TestJobsWaitReportsAFailedJob(t *testing.T) {
	detail, err := os.ReadFile(filepath.Join("testdata", "job-failed.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(detail) }))
	defer srv.Close()
	r := run(t, srv, "", "jobs", "wait", "job_a")
	if r.code != exitJobFailed || errorCode(t, r.stderr) != "job_failed" || errorHint(t, r.stderr) != "amdl jobs retry job_a" {
		t.Fatalf("got %+v", r)
	}
	var s struct {
		Status        string                `json:"status"`
		AlbumProgress jobview.AlbumProgress `json:"album_progress"`
		Tracks        []jobview.Track       `json:"tracks"`
	}
	if err := json.Unmarshal([]byte(r.stdout), &s); err != nil {
		t.Fatal(err)
	}
	if s.Status != "failed" || s.AlbumProgress.Finished != 2 || len(s.Tracks) != 2 || s.Tracks[1].Error != "decrypt failed" {
		t.Errorf("summary = %+v", s)
	}
}

func TestStableExe(t *testing.T) {
	// Homebrew's and Scoop's layouts, as their docs describe them.
	sep := string(filepath.Separator)
	p := func(parts ...string) string { return strings.Join(parts, sep) }
	for in, want := range map[string]string{
		p("", "opt", "homebrew", "Cellar", "amdl", "2.0.1", "bin", "amdl"):                 p("", "opt", "homebrew", "opt", "amdl", "bin", "amdl"),
		p("", "home", "linuxbrew", ".linuxbrew", "Cellar", "amdl", "2.0.1", "bin", "amdl"): p("", "home", "linuxbrew", ".linuxbrew", "opt", "amdl", "bin", "amdl"),
		p("C:", "Users", "a", "scoop", "apps", "amdl", "2.0.1", "amdl.exe"):                p("C:", "Users", "a", "scoop", "apps", "amdl", "current", "amdl.exe"),
		p("C:", "Users", "a", "scoop", "apps", "amdl", "current", "amdl.exe"):              p("C:", "Users", "a", "scoop", "apps", "amdl", "current", "amdl.exe"),
		p("", "home", "a", ".local", "bin", "amdl"):                                        p("", "home", "a", ".local", "bin", "amdl"),
	} {
		if got := stableExe(in); got != want {
			t.Errorf("stableExe(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestSkillListsEveryExitCode(t *testing.T) {
	want := map[string]bool{}
	for _, c := range []int{exitOK, exitInternal, exitInput, exitNotFound, exitConflict, exitUnavailable,
		exitAuth, exitJobFailed, exitWaitTimeout, exitConfirm, exitInterrupted} {
		want[fmt.Sprint(c)] = true
	}
	_, table, _ := strings.Cut(skill.Text, "## Exit codes")
	table, _, _ = strings.Cut(table, "\n## ")
	got := map[string]bool{}
	for _, line := range strings.Split(table, "\n") {
		if f := strings.Split(line, "|"); len(f) > 2 {
			if code := strings.TrimSpace(f[1]); code != "" && code[0] >= '0' && code[0] <= '9' {
				got[code] = true
			}
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("SKILL.md lists exit codes %v, the CLI has %v", got, want)
	}
}

// A Windows console on a legacy code page shows UTF-8 punctuation as
// mojibake, so the help and usage text stays ASCII.
func TestHelpAndUsageAreASCII(t *testing.T) {
	ascii := func(what, s string) {
		t.Helper()
		for _, r := range s {
			if r > 0x7f {
				t.Fatalf("%s prints %q in %q", what, r, s)
			}
		}
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	var out, errb bytes.Buffer
	Run(context.Background(), []string{"--help"}, IO{Stdout: &out, Stderr: &errb, OutTTY: true, Getenv: func(string) string { return "" }})
	ascii("amdl --help", out.String()+errb.String())
	for _, c := range commands() {
		r := run(t, nil, "", append(strings.Fields(c.Command), "--help")...)
		ascii("amdl "+c.Command+" --help", r.stdout+r.stderr)
	}
	for _, args := range [][]string{{"download"}, {"config", "set"}} {
		r := run(t, nil, "", args...)
		ascii("amdl "+strings.Join(args, " "), r.stdout+r.stderr)
	}
}

// --fields keeps the named keys of an object that has one of them, and
// otherwise of each object in the arrays inside it: a list's jobs, each
// search group's hits.
func TestFieldsKeepOnlyTheNamedKeys(t *testing.T) {
	for _, c := range []struct{ in, fields, want string }{
		{`{"accepted":1,"rejected":0,"results":[{"url":"x"}]}`, "accepted,rejected", `{"accepted":1,"rejected":0}`},
		{`{"downloads":[{"id":"job_a","title":"IGOR","status":"failed","input":"x"}],"total":1}`, "id,title",
			`{"downloads":[{"id":"job_a","title":"IGOR"}],"total":1}`},
		{`{"term":"igor tyler","storefront":"us","albums":{"items":[{"id":"1","type":"album","name":"IGOR","url":"https://music.apple.com/us/album/igor/1","track_count":12}],"next_offset":3}}`,
			"name,url", `{"albums":{"items":[{"name":"IGOR","url":"https://music.apple.com/us/album/igor/1"}],"next_offset":3},"storefront":"us","term":"igor tyler"}`},
		{`[{"id":"1","name":"a"},{"id":"2","name":"b"}]`, "id", `[{"id":"1"},{"id":"2"}]`},
	} {
		got, err := project([]byte(c.in), strings.Split(c.fields, ","))
		if err != nil || string(got) != c.want {
			t.Errorf("project(%s, %s) = %s, %v; want %s", c.in, c.fields, got, err, c.want)
		}
	}
}

func TestClearQueueHelpShowsIncludePendingDefaultTrue(t *testing.T) {
	r := run(t, nil, "", "jobs", "clear-queue", "--help")
	if r.code != 0 {
		t.Fatalf("help exit %d: %s", r.code, r.stderr)
	}
	for _, line := range strings.Split(r.stdout, "\n") {
		if strings.Contains(line, "--include-pending") {
			lower := strings.ToLower(line)
			if !strings.Contains(lower, "default") || !strings.Contains(lower, "true") || strings.Contains(lower, "also drop") {
				t.Fatalf("--include-pending help line misleading: %q", line)
			}
			return
		}
	}
	t.Fatalf("--include-pending missing from help:\n%s", r.stdout)
}

func TestHelpDoesNotTruncateAbbreviationsOrLeadWithSemicolon(t *testing.T) {
	for _, c := range commands() {
		r := run(t, nil, "", append(strings.Fields(c.Command), "--help")...)
		if r.code != 0 {
			t.Fatalf("amdl %s --help exit %d: %s", c.Command, r.code, r.stderr)
		}
		for _, line := range strings.Split(r.stdout, "\n") {
			for _, bad := range []string{"(e.g", "(i.e", "(feat"} {
				if strings.HasSuffix(strings.TrimSpace(line), bad) {
					t.Errorf("amdl %s --help truncated abbreviation: %q", c.Command, line)
				}
			}
			if trimmed := strings.TrimSpace(line); strings.HasPrefix(trimmed, "-") {
				fields := strings.Fields(trimmed)
				if len(fields) >= 2 && strings.HasPrefix(fields[1], ";") {
					t.Errorf("amdl %s --help flag has leading semicolon: %q", c.Command, line)
				}
			}
		}
	}
}

func TestMigrateRunRequiresYesConfirmation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "unexpected request without --yes", http.StatusInternalServerError)
	}))
	defer srv.Close()

	r := run(t, srv, "", "migrate", "run", "alac-to-flac-v1", "--scope", "db")
	if r.code != exitConfirm || errorCode(t, r.stderr) != "confirmation_required" {
		t.Fatalf("migrate run without --yes: %+v", r)
	}
	rWait := run(t, srv, "", "migrate", "run", "alac-to-flac-v1", "--scope", "db", "--wait")
	if rWait.code != exitConfirm || errorCode(t, rWait.stderr) != "confirmation_required" {
		t.Fatalf("migrate run --wait without --yes: %+v", rWait)
	}
	if hits.Load() != 0 {
		t.Fatalf("unconfirmed migrate run sent %d HTTP requests, want 0", hits.Load())
	}
}

func TestNoContentDeleteOutputsJSONOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	for _, args := range [][]string{
		{"library", "delete", "albums", "1463409338", "--yes"},
		{"library", "pending", "delete", "7", "--yes"},
		{"cloud", "delete-job", "job_1", "--yes"},
	} {
		r := run(t, srv, "", args...)
		var out map[string]any
		if r.code != 0 || json.Unmarshal([]byte(r.stdout), &out) != nil || out["ok"] != true {
			t.Errorf("amdl %v on 204 No Content = %+v, want exit 0 with {\"ok\":true}", args, r)
		}
	}
}

func TestParentLeafAccountsHelpAndDevicesGroupRouting(t *testing.T) {
	r := run(t, nil, "", "accounts", "--help")
	if r.code != 0 {
		t.Fatalf("accounts --help exit %d: %s", r.code, r.stderr)
	}
	for _, want := range []string{"Subcommands:", "accounts set", "accounts delete", "accounts devices list", "accounts devices remove"} {
		if !strings.Contains(r.stdout, want) {
			t.Errorf("accounts --help missing %q:\n%s", want, r.stdout)
		}
	}

	for _, args := range [][]string{{"accounts", "devices"}, {"accounts", "devices", "--help"}} {
		gr := run(t, nil, "", args...)
		var out struct {
			Group    string      `json:"group"`
			Commands []helpEntry `json:"commands"`
		}
		if gr.code != 0 || json.Unmarshal([]byte(gr.stdout), &out) != nil || out.Group != "accounts devices" || len(out.Commands) != 2 {
			t.Fatalf("amdl %v = %+v, want groupHelp for accounts devices", args, gr)
		}
	}

	bad := run(t, nil, "", "accounts", "devices", "bogus")
	if bad.code != exitInput || errorCode(t, bad.stderr) != "usage_error" || !strings.Contains(bad.stderr, "accounts devices list") {
		t.Fatalf("accounts devices bogus = %+v, want unknown command suggesting accounts devices list", bad)
	}
}

func TestGlobalFlagsBeforeHelpAndCommandContracts(t *testing.T) {
	// --server before --help prints root help cleanly instead of usage_error.
	r := run(t, nil, "", "--server", "http://127.0.0.1:9", "--help")
	var root map[string]any
	if r.code != 0 || json.Unmarshal([]byte(r.stdout), &root) != nil || root["name"] != "amdl" {
		t.Fatalf("--server ... --help = %+v", r)
	}

	// Single-char shorthand -o must render with one dash, never --o.
	for _, args := range [][]string{{"config", "export", "--help"}, {"logs", "export", "--help"}} {
		hr := run(t, nil, "", args...)
		if hr.code != 0 || strings.Contains(hr.stdout, "--o ") || !strings.Contains(hr.stdout, "  -o ") {
			t.Errorf("amdl %v help flag prefix wrong:\n%s", args, hr.stdout)
		}
	}

	// tui rejects --dry-run and --fields; rules guide rejects --fields.
	for _, args := range [][]string{{"tui", "--dry-run"}, {"tui", "--fields", "id"}, {"rules", "guide", "--fields", "id"}} {
		ur := run(t, nil, "", args...)
		if ur.code != exitInput || errorCode(t, ur.stderr) != "usage_error" {
			t.Errorf("amdl %v = %+v, want exit 2 usage_error", args, ur)
		}
	}

	// config export --fields filters JSON written to stdout.
	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/config/export" {
			_, _ = w.Write([]byte(`{"schema":1,"config":{"download":{"lossless_format":"flac"}}}`))
			return
		}
		if r.URL.Path == "/api/v1/logs/export" {
			_, _ = w.Write([]byte("plain text log\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer cfgSrv.Close()
	fr := run(t, cfgSrv, "", "config", "export", "--fields", "schema")
	if fr.code != 0 || strings.TrimSpace(fr.stdout) != `{"schema":1}` {
		t.Fatalf("config export --fields schema = %+v, want {\"schema\":1}", fr)
	}
	lr := run(t, cfgSrv, "", "logs", "export", "--format", "text", "-o", "-", "--fields", "line")
	if lr.code != exitInput || errorCode(t, lr.stderr) != "usage_error" {
		t.Fatalf("logs export -o - --fields = %+v, want exit 2 usage_error", lr)
	}
}
