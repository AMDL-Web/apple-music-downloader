package cli

import (
	"encoding/json"
	"flag"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"amdl/apps/amdl/internal/service"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/local"
	"amdl/internal/media"
	"amdl/internal/wrapperhost"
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
		srv, onThisMachine, runningFFmpeg, storageChk := e.serverCheck(dirs)
		checks := []check{srv}
		if srv.Detail["simulate"] == true {
			checks = append(checks, simulateCheck())
		}
		if storageChk != nil {
			checks = append(checks, *storageChk)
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
// runs (or would run) on this machine's local files, the ffmpeg path the
// running local backend reports when attached to one, and an optional
// non-required storage topology check when /system reports storage_relation.
func (e *env) serverCheck(dirs local.Dirs) (check, bool, string, *check) {
	c := check{Name: "server", Required: true, Detail: map[string]any{}}
	t, err := e.resolve()
	if err != nil {
		c.Detail["error"] = asCLIError(err).Message
		c.Hint = "amdl context add <name> <url> for a server elsewhere, or amdl service install to run one here"
		return c, true, "", nil
	}
	rt, localUp := local.ReadRuntime(e.ctx, dirs)
	if t.Embedded {
		if !localUp {
			_, statErr := os.Stat(local.Backend{Dirs: dirs}.ConfigPath())
			c.OK = statErr == nil
			c.Detail["mode"] = "embedded, started per command"
			if !c.OK {
				c.Hint = "the first --server embedded command needs --wrapper http://<host>:<port>"
			}
			return c, true, "", nil
		}
		t.URL = rt.URL
	}
	onThisMachine := t.Embedded || (localUp && t.URL == rt.URL)
	cl, err := client.New(t.URL)
	if err != nil {
		c.Detail["error"] = err.Error()
		return c, onThisMachine, "", nil
	}
	c.Detail["url"] = cl.Base()
	raw, err := cl.Call(e.ctx, http.MethodGet, "/api/v1/system", nil, nil)
	if err != nil {
		c.Detail["error"] = asCLIError(err).Message
		c.Hint = "is the backend running? amdl service status shows a local one"
		return c, onThisMachine, "", nil
	}
	var sys struct {
		Version         string                  `json:"version"`
		Simulate        bool                    `json:"simulate"`
		Tools           []domain.Capability     `json:"tools"`
		Storage         []client.Storage        `json:"storage"`
		StorageRelation *client.StorageRelation `json:"storage_relation"`
		Startup         struct {
			WrapperAddress string `json:"wrapper_address"`
		} `json:"startup"`
	}
	_ = json.Unmarshal(raw, &sys) // missing fields stay empty
	storageChk := storageTopologyCheck(sys.Storage, sys.StorageRelation, e.server)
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
			c.Detail["wrapper_address"] = sys.Startup.WrapperAddress
			c.Hint = "the wrapper at " + or(sys.Startup.WrapperAddress, "its configured address") +
				" does not answer; start it, or point the backend at another: " + restartWithWrapper
			if onThisMachine && localQEMUMissing(dirs) != "" {
				c.Hint = "this machine's wrapper is installed but cannot run without QEMU; see the local check"
			}
		}
	default:
		c.Detail["wrapper_ready"], c.Detail["wrapper_logged_in"], c.Detail["regions"] = w.Ready, w.LoggedIn, w.Regions
		if m := w.Managed; m != nil {
			c.Detail["wrapper_managed"] = m
			if m.LoginResidue {
				c.Hint = "the local wrapper's disk may still hold the last login's password; amdl clears it before the wrapper's next boot, and amdl wrapper logs says why when it could not"
			}
		}
		if sys.Simulate {
			break
		}
		if what, fix := w.Problem(); what != "" {
			c.OK, c.Hint = false, what+": "+fix
		}
	}
	return c, onThisMachine, runningFFmpeg, storageChk
}

// storageTopologyCheck turns GET /api/v1/system's storage_relation into a
// non-required doctor check so CLI users also get cross-volume guidance.
func storageTopologyCheck(storage []client.Storage, rel *client.StorageRelation, serverFlag string) *check {
	if rel == nil || rel.Recommendation == "" || rel.Recommendation == "unknown" {
		return nil
	}
	detail := map[string]any{
		"recommendation": rel.Recommendation,
	}
	if rel.SameVolume != nil {
		detail["same_volume"] = *rel.SameVolume
	}
	if rel.SamePhysicalDisk != nil {
		detail["same_physical_disk"] = *rel.SamePhysicalDisk
	}
	if rel.SameFilesystem != nil {
		detail["same_filesystem"] = *rel.SameFilesystem
	}
	if rel.SuggestedTempDir != "" {
		detail["suggested_temp_dir"] = rel.SuggestedTempDir
	}
	for _, s := range storage {
		if s.Name == "downloads_dir" || s.Name == "temp_dir" {
			detail[s.Name] = s.Path
		}
	}
	setTempCmd := func(dir string) string {
		arg := "download.temp_dir=" + dir
		if strings.ContainsAny(dir, " \t\"'\\") {
			arg = "download.temp_dir=" + strconv.Quote(dir)
		}
		if serverFlag != "" {
			srv := serverFlag
			if strings.ContainsAny(srv, " \t\"'\\") {
				srv = strconv.Quote(srv)
			}
			return "amdl config set --server " + srv + " " + arg
		}
		return "amdl config set " + arg
	}
	c := check{Name: "storage", Required: false, Detail: detail}
	switch rel.Recommendation {
	case "same_volume":
		c.OK = true
	case "keep_fast_temp":
		c.OK = true
		c.Hint = "downloads_dir and temp_dir are on different volumes, but temp_dir is faster (or local vs network downloads); keeping them separate is recommended"
	case "move_temp_same_disk":
		c.OK = false
		if rel.SuggestedTempDir != "" {
			c.Hint = "downloads_dir and temp_dir are on different volumes/mounts of the same physical disk, causing unnecessary copies; move temp_dir to the Downloads volume: " + setTempCmd(rel.SuggestedTempDir)
		} else {
			c.Hint = "downloads_dir and temp_dir are on different volumes/mounts of the same physical disk, causing unnecessary copies; move temp_dir onto the Downloads volume"
		}
	case "move_temp_to_downloads":
		c.OK = false
		if rel.SuggestedTempDir != "" {
			c.Hint = "downloads_dir and temp_dir are on different volumes with comparable speed; move temp_dir to the Downloads volume for instant atomic moves: " + setTempCmd(rel.SuggestedTempDir)
		} else {
			c.Hint = "downloads_dir and temp_dir are on different volumes with comparable speed; move temp_dir onto the Downloads volume for instant atomic moves"
		}
	case "cross_volume_untested":
		c.OK = true
		c.Hint = "downloads_dir and temp_dir are on different volumes (finished tracks will copy instead of rename); test disk speed in Settings or POST /api/v1/system/storage-probe to check whether moving temp_dir helps"
	default:
		return nil
	}
	return &c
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
	if cfg, err := config.Load(local.Backend{Dirs: dirs}.ConfigPath()); err == nil {
		c.Detail["configured"] = true
		c.Detail["wrapper"] = cfg.Wrapper.Address
	} else {
		c.Detail["configured"] = false
	}
	if st, err := service.Query(); err == nil {
		c.Detail["service"] = st
	}
	if in, err := (wrapperhost.Home{Dir: dirs.WrapperDir()}).Current(); err == nil && in.NativeLiteIncompatible() {
		c.Detail["needs_update"] = true
		c.Hint = "the installed native-lite runtime uses an older protocol; run: amdl wrapper update (signed-in accounts are preserved)"
	} else if fix := localQEMUMissing(dirs); fix != "" {
		c.Hint = "the local wrapper is installed but QEMU is not found, so the backend runs no wrapper: " + fix
		if wrapperhost.NativeLiteHost(runtime.GOOS, runtime.GOARCH) {
			c.Detail["native_available"] = true
			c.Hint = "native-lite runtime is available (no QEMU needed, keeps signed-in accounts); run: amdl wrapper switch --native"
		}
	} else if (wrapperhost.Home{Dir: dirs.WrapperDir()}).NativeAvailable(runtime.GOOS, runtime.GOARCH) {
		c.Detail["native_available"] = true
		c.Hint = "native-lite runtime is available (no QEMU needed, keeps signed-in accounts); run: amdl wrapper switch --native"
	}
	return c
}

// localQEMUMissing returns how to install QEMU when this machine's wrapper
// is installed and the backend would find no QEMU to run it, else "".
func localQEMUMissing(dirs local.Dirs) string {
	in, err := wrapperhost.Home{Dir: dirs.WrapperDir()}.Current()
	if err != nil || in.QEMU != "" || in.Native() {
		return ""
	}
	if _, err := wrapperhost.FindQEMU("", runtime.GOOS, exec.LookPath, exists); err == nil {
		return ""
	}
	cmd, _ := wrapperhost.QEMUInstall(runtime.GOOS, func(name string) bool { _, err := exec.LookPath(name); return err == nil })
	return cmd
}
