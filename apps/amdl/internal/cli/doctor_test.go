package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"amdl/internal/local"
)

type doctorCheck struct {
	Name     string
	OK       bool
	Required bool
	Hint     string
}

// doctor reports each check of what a command needs; a failed required
// check is exit 5, and the error's hint is that check's next command.
func TestDoctor(t *testing.T) {
	const remote = `{"version":"2.0.0","simulate":false,"tools":[{"name":"ffmpeg","available":true}],"startup":{"wrapper_address":"http://wrapper.test:12340"}}`
	for _, c := range []struct {
		name, system, wrapper string // wrapper "" fails with wrapper_unreachable
		wantExit              int
		wantErrHint           string // substring; "" for none
		check                 func(t *testing.T, checks map[string]doctorCheck, errHint string)
	}{
		{name: "a server elsewhere whose wrapper is down", system: remote, wantExit: exitUnavailable, wantErrHint: "http://wrapper.test:12340",
			check: func(t *testing.T, checks map[string]doctorCheck, errHint string) {
				if _, ok := checks["ffmpeg"]; ok {
					t.Errorf("a server elsewhere got a local ffmpeg check")
				}
				if h := checks["server"].Hint; h != errHint || strings.Contains(h, "config get wrapper.address") {
					t.Errorf("server hint %q, error hint %q: want the wrapper address it uses, as the error's hint", h, errHint)
				}
			}},
		{name: "a wrapper with no account", system: remote, wrapper: `{"ready":true,"logged_in":false,"regions":[]}`,
			wantExit: exitUnavailable, wantErrHint: "amdl wrapper login",
			check: func(t *testing.T, checks map[string]doctorCheck, _ string) {
				if _, ok := checks["simulate"]; ok {
					t.Errorf("a simulate check while simulate is off")
				}
			}},
		{name: "remote server without ffmpeg still passes when wrapper is ready",
			system:  `{"version":"2.0.0","simulate":false,"tools":[{"name":"ffmpeg","available":false}],"startup":{}}`,
			wrapper: `{"ready":true,"logged_in":true,"regions":["us"]}`, wantExit: 0,
			check: func(t *testing.T, checks map[string]doctorCheck, _ string) {
				if !checks["server"].OK {
					t.Errorf("server check failed without optional ffmpeg: %+v", checks["server"])
				}
			}},
		{name: "simulate mode warns but needs no wrapper",
			system:  `{"version":"2.0.0","simulate":true,"tools":[{"name":"ffmpeg","available":false}],"startup":{}}`,
			wrapper: `{"ready":false,"logged_in":false,"regions":[]}`, wantExit: 0,
			check: func(t *testing.T, checks map[string]doctorCheck, _ string) {
				s, ok := checks["simulate"]
				if !ok || s.OK || s.Required || !strings.Contains(s.Hint, "simulate.enabled=false") {
					t.Errorf("simulate check = %+v (present %v)", s, ok)
				}
			}},
		{name: "same physical disk cross-volume reports non-required storage warning",
			system:  `{"version":"2.2.3","simulate":false,"tools":[],"storage":[{"name":"downloads_dir","path":"/mnt/d/music"},{"name":"temp_dir","path":"/mnt/c/tmp"}],"storage_relation":{"same_volume":false,"same_physical_disk":true,"recommendation":"move_temp_same_disk","suggested_temp_dir":"/mnt/d/amdl-tmp","probe_cached":false},"startup":{}}`,
			wrapper: `{"ready":true,"logged_in":true,"regions":["us"]}`, wantExit: 0,
			check: func(t *testing.T, checks map[string]doctorCheck, _ string) {
				st, ok := checks["storage"]
				if !ok || st.OK || st.Required || !strings.Contains(st.Hint, "/mnt/d/amdl-tmp") {
					t.Errorf("storage check = %+v (present %v)", st, ok)
				}
			}},
		{name: "fast temp on separate disk reports ok informational storage check",
			system:  `{"version":"2.2.3","simulate":false,"tools":[],"storage":[{"name":"downloads_dir","path":"/mnt/nas/music"},{"name":"temp_dir","path":"/var/tmp/amdl"}],"storage_relation":{"same_volume":false,"same_physical_disk":false,"recommendation":"keep_fast_temp","probe_cached":true},"startup":{}}`,
			wrapper: `{"ready":true,"logged_in":true,"regions":["us"]}`, wantExit: 0,
			check: func(t *testing.T, checks map[string]doctorCheck, _ string) {
				st, ok := checks["storage"]
				if !ok || !st.OK || st.Required || !strings.Contains(st.Hint, "keeping them separate") {
					t.Errorf("storage check = %+v (present %v)", st, ok)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/api/v1/system":
					fmt.Fprint(w, c.system)
				case r.URL.Path == "/api/v1/wrapper/status" && c.wrapper == "":
					http.Error(w, `{"error":{"code":"wrapper_unreachable","message":"down"}}`, http.StatusBadGateway)
				case r.URL.Path == "/api/v1/wrapper/status":
					fmt.Fprint(w, c.wrapper)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			r := run(t, srv, "", "doctor")
			var report struct {
				OK     bool
				Checks []doctorCheck
			}
			if err := json.Unmarshal([]byte(r.stdout), &report); err != nil || r.code != c.wantExit || report.OK != (c.wantExit == 0) {
				t.Fatalf("got %+v (%v), want exit %d", r, err, c.wantExit)
			}
			errHint := ""
			if c.wantExit != 0 {
				if code := errorCode(t, r.stderr); code != "checks_failed" {
					t.Errorf("error code %q", code)
				}
				errHint = errorHint(t, r.stderr)
			}
			if !strings.Contains(errHint, c.wantErrHint) {
				t.Errorf("error hint %q, want %q in it", errHint, c.wantErrHint)
			}
			checks := map[string]doctorCheck{}
			for _, ch := range report.Checks {
				checks[ch.Name] = ch
			}
			c.check(t, checks, errHint)
		})
	}
}

// When attached to a running local backend that provides a process-scoped
// ffmpeg (such as the desktop app's bundled binary), ffmpegCheck uses that
// executable instead of failing when PATH has no ffmpeg.
func TestDoctorFFmpegCheckUsesRunningBackend(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	dirs := local.Dirs{
		Data:  filepath.Join(root, "data"),
		Cache: filepath.Join(root, "cache"),
		Music: filepath.Join(root, "music"),
	}
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	bundled := filepath.Join(root, "bundle", "bin", name)
	if err := os.MkdirAll(filepath.Dir(bundled), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundled, []byte("stub"), 0o755); err != nil {
		t.Fatal(err)
	}

	e := &env{ctx: context.Background()}
	got := ffmpegCheck(e, dirs, bundled)
	if !got.OK || got.Detail["path"] != bundled || got.Detail["source"] != "running_backend" {
		t.Fatalf("ffmpegCheck with running backend = %+v, want OK with path %q", got, bundled)
	}

	// Without a running backend path or PATH ffmpeg, ffmpegCheck is non-required (optional).
	missing := ffmpegCheck(e, dirs, "")
	if missing.OK || missing.Required {
		t.Fatalf("ffmpegCheck without running backend or PATH = %+v, want non-required optional check", missing)
	}
}
