package cli

import (
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"amdl/apps/amdl/internal/service"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/local"
	"amdl/internal/media"
)

// check is one line of amdl doctor's report. A check that is not required
// is informational: its failure does not fail the command.
type check struct {
	Name     string         `json:"name"`
	OK       bool           `json:"ok"`
	Required bool           `json:"required"`
	Detail   map[string]any `json:"detail,omitempty"`
	Hint     string         `json:"hint,omitempty"`
}

// doctorCmd checks what a command needs: a server that answers with a ready
// wrapper. Optional local tools (such as ffmpeg for full integrity checks) are
// reported as non-required checks. A failed required check's hint is also the
// error's hint. It never starts a backend.
func doctorCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl doctor [--server name|url|embedded]")
		}
		dirs, err := local.DefaultDirs()
		if err != nil {
			return err
		}
		srv, onThisMachine, runningFFmpeg := e.serverCheck(dirs)
		checks := []check{srv}
		if srv.Detail["simulate"] == true {
			checks = append(checks, simulateCheck())
		}
		if onThisMachine {
			checks = append(checks, ffmpegCheck(e, dirs, runningFFmpeg))
		}
		checks = append(checks, localCheck(dirs))
		failed, hints := []string{}, []string{}
		for _, c := range checks {
			if c.Required && !c.OK {
				failed = append(failed, c.Name)
				if c.Hint != "" {
					hints = append(hints, c.Hint)
				}
			}
		}
		if err := e.out.result(map[string]any{"ok": len(failed) == 0, "checks": checks}); err != nil {
			return err
		}
		if len(failed) > 0 {
			return &cliError{Code: "checks_failed", exit: exitUnavailable,
				Message: "failed: " + strings.Join(failed, ", "), Hint: strings.Join(hints, "; ")}
		}
		return nil
	}
}

// serverCheck reports the server a command would use, whether that server
// runs (or would run) on this machine's local files, and the ffmpeg path the
// running local backend reports when attached to one.
func (e *env) serverCheck(dirs local.Dirs) (check, bool, string) {
	c := check{Name: "server", Required: true, Detail: map[string]any{}}
	t, err := e.resolve()
	if err != nil {
		c.Detail["error"] = asCLIError(err).Message
		c.Hint = "amdl context add <name> <url> for a server elsewhere, or amdl service install to run one here"
		return c, true, ""
	}
	rt, localUp := local.ReadRuntime(e.ctx, dirs)
	if t.Embedded {
		if !localUp {
			_, statErr := os.Stat(local.Backend{Dirs: dirs}.ConfigPath())
			c.OK = true
			c.Detail["mode"] = "embedded, started per command"
			c.Detail["configured"] = statErr == nil
			return c, true, ""
		}
		t.URL = rt.URL
	}
	onThisMachine := t.Embedded || (localUp && t.URL == rt.URL)
	cl, err := client.New(t.URL)
	if err != nil {
		c.Detail["error"] = err.Error()
		return c, onThisMachine, ""
	}
	c.Detail["url"] = cl.Base()
	raw, err := cl.Call(e.ctx, http.MethodGet, "/api/v1/system", nil, nil)
	if err != nil {
		c.Detail["error"] = asCLIError(err).Message
		c.Hint = "is the backend running? amdl service status shows a local one"
		return c, onThisMachine, ""
	}
	var sys struct {
		Version  string              `json:"version"`
		Simulate bool                `json:"simulate"`
		Tools    []domain.Capability `json:"tools"`
	}
	_ = json.Unmarshal(raw, &sys) // missing fields stay empty
	c.OK = true
	c.Detail["version"] = sys.Version
	if sys.Simulate {
		c.Detail["simulate"] = true
	}
	runningFFmpeg := ""
	for _, tool := range sys.Tools {
		c.Detail[tool.Name] = tool.Available
		if onThisMachine && tool.Name == "ffmpeg" && tool.Available && tool.Path != "" {
			runningFFmpeg = tool.Path
		}
	}
	// Simulate mode downloads nothing, so it needs no wrapper.
	w, err := cl.WrapperStatus(e.ctx)
	switch {
	case err != nil:
		c.Detail["wrapper_error"] = asCLIError(err).Message
		if !sys.Simulate {
			c.OK = false
			c.Hint = "native Apple Music account service did not answer; check server logs"
		}
	default:
		c.Detail["wrapper_ready"], c.Detail["wrapper_logged_in"], c.Detail["regions"] = w.Ready, w.LoggedIn, w.Regions
		if sys.Simulate {
			break
		}
		if what, fix := w.Problem(); what != "" {
			c.OK, c.Hint = false, what+": "+fix
		}
	}
	return c, onThisMachine, runningFFmpeg
}

// simulateCheck warns that the server only pretends to download: records and
// jobs complete, but no file is written. It is never required.
func simulateCheck() check {
	return check{Name: "simulate", Detail: map[string]any{"simulate": true},
		Hint: "simulate mode is on: downloads finish without writing any file; turn it off with amdl config set simulate.enabled=false"}
}

// ffmpegCheck reports whether optional ffmpeg is available for advanced uses
// (such as download.integrity_mode=full). It is never required for normal
// downloads because muxing, tagging and quick verification run in pure Go.
func ffmpegCheck(e *env, dirs local.Dirs, runningFFmpeg string) check {
	c := check{Name: "ffmpeg", Required: false, Detail: map[string]any{"optional": true}}
	if runningFFmpeg != "" {
		if path, err := exec.LookPath(runningFFmpeg); err == nil {
			c.OK = true
			c.Detail["source"] = "running_backend"
			c.Detail["path"] = path
			if v, err := media.FFmpegVersion(e.ctx, path); err == nil {
				c.Detail["version"] = v
			}
			return c
		}
	}
	name := config.Default().Tools.FFmpeg
	if cfg, err := config.Load(local.Backend{Dirs: dirs}.ConfigPath()); err == nil {
		name = cfg.Tools.FFmpeg
	}
	c.Detail["tools.ffmpeg"] = name
	path, err := exec.LookPath(name)
	if err != nil {
		c.Hint = "optional (only needed for download.integrity_mode=full): " + media.InstallHint()
		return c
	}
	c.OK = true
	c.Detail["path"] = path
	if v, err := media.FFmpegVersion(e.ctx, path); err == nil {
		c.Detail["version"] = v
	}
	return c
}

// localCheck describes this machine's local files and service; it is never
// required.
func localCheck(dirs local.Dirs) check {
	c := check{Name: "local", OK: true, Detail: map[string]any{"data_dir": dirs.ServerDir()}}
	if _, err := config.Load(local.Backend{Dirs: dirs}.ConfigPath()); err == nil {
		c.Detail["configured"] = true
	} else {
		c.Detail["configured"] = false
	}
	if st, err := service.Query(); err == nil {
		c.Detail["service"] = st
	}
	return c
}
