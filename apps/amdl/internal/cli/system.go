package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"amdl/apps/amdl/internal/mcpserver"
	"amdl/apps/amdl/internal/tui"
	"amdl/apps/console"
	"amdl/internal/buildinfo"
	"amdl/internal/capability"
	"amdl/internal/config"
	"amdl/internal/local"
	"amdl/internal/server"
	"amdl/internal/sysproc"
	"amdl/internal/wrapperhost"
)

func version() string { return buildinfo.Version }

func configGetCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		raw, err := e.c.Call(e.ctx, http.MethodGet, "/api/v1/config", nil, nil)
		if err != nil || len(args) == 0 {
			if err != nil {
				return err
			}
			return e.out.result(raw)
		}
		var resp struct {
			Config map[string]any `json:"config"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return err
		}
		out := map[string]any{}
		for _, key := range args {
			v, ok := dig(resp.Config, key)
			if !ok {
				return unknownConfigKey(key, resp.Config)
			}
			out[key] = v
		}
		return e.out.result(out)
	}
}

// unknownConfigKey is the error for a key the runtime config does not have,
// naming the closest runtime key when one is a likely misspelling.
func unknownConfigKey(key string, cfg map[string]any) error {
	hint := "amdl config get lists the keys it can change; server.listen, database.path and tools.ffmpeg are under startup in amdl system get and change only in the file"
	ce := &cliError{Code: "config_key_not_found", exit: exitNotFound,
		Message: key + " is not a config key the API can change", Hint: hint}
	best, bestCost := "", 3 // more edits than this is not a misspelling
	for _, k := range configKeys(cfg, "") {
		if d := editDistance(key, k); d <= bestCost {
			best, bestCost = k, d
		}
	}
	if best != "" {
		ce.Message += "; did you mean " + best + "?"
		ce.Details = mustJSON(map[string]any{"did_you_mean": []string{best}})
	}
	return ce
}

// configKeys lists the dotted keys of cfg's leaves, in order.
func configKeys(cfg map[string]any, prefix string) []string {
	names := make([]string, 0, len(cfg))
	for k := range cfg {
		names = append(names, k)
	}
	sort.Strings(names)
	var keys []string
	for _, k := range names {
		if sub, ok := cfg[k].(map[string]any); ok {
			keys = append(keys, configKeys(sub, prefix+k+".")...)
			continue
		}
		keys = append(keys, prefix+k)
	}
	return keys
}

func dig(m map[string]any, key string) (any, bool) {
	var cur any = m
	for _, part := range strings.Split(key, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func configSetCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		if len(args) == 0 {
			return usageErr("usage: amdl config set <key=value>... (values are YAML: true, 3, [alac, aac])")
		}
		patch := map[string]any{}
		var keys []string
		for _, a := range args {
			key, val, ok := strings.Cut(a, "=")
			if !ok || key == "" {
				return usageErr("%q is not key=value", a)
			}
			var v any
			if err := yaml.Unmarshal([]byte(val), &v); err != nil {
				return usageErr("%s: %v", key, err)
			}
			if val == "" {
				v = ""
			}
			parts := strings.Split(key, ".")
			node := patch
			for _, p := range parts[:len(parts)-1] {
				next, ok := node[p].(map[string]any)
				if !ok {
					next = map[string]any{}
					node[p] = next
				}
				node = next
			}
			node[parts[len(parts)-1]] = v
			keys = append(keys, key)
		}
		// The server refuses an unknown key with the decoder's "unknown
		// field"; checking first names the whole key and its likely spelling.
		if !e.dry {
			raw, err := e.c.Call(e.ctx, http.MethodGet, "/api/v1/config", nil, nil)
			if err != nil {
				return err
			}
			var cur struct {
				Config map[string]any `json:"config"`
			}
			if err := json.Unmarshal(raw, &cur); err != nil {
				return err
			}
			for _, key := range keys {
				if _, ok := dig(cur.Config, key); !ok {
					return unknownConfigKey(key, cur.Config)
				}
			}
		}
		// The answer is the whole runtime config; echo only the keys set.
		return e.send(capability.Request{Method: http.MethodPut, Path: "/api/v1/config", Body: patch}, func(raw []byte) error {
			var resp struct {
				Config         map[string]any `json:"config"`
				Persisted      bool           `json:"persisted"`
				PendingRestart []string       `json:"pending_restart"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return err
			}
			set := map[string]any{}
			for _, key := range keys {
				if v, ok := dig(resp.Config, key); ok {
					set[key] = v
				}
			}
			pending := resp.PendingRestart
			if pending == nil {
				pending = []string{}
			}
			return e.out.result(map[string]any{"config": set, "persisted": resp.Persisted, "pending_restart": pending})
		})
	}
}

func versionCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		out := map[string]any{"client": map[string]string{
			"version": buildinfo.Version, "commit": buildinfo.Commit, "build_date": buildinfo.BuildDate}}
		c, err := e.connect()
		if err == nil {
			e.c = c
			raw, cerr := c.Call(e.ctx, http.MethodGet, "/api/v1/system", nil, nil)
			if cerr == nil {
				var s struct {
					Version   string `json:"version"`
					Commit    string `json:"commit"`
					BuildDate string `json:"build_date"`
				}
				_ = json.Unmarshal(raw, &s) // missing fields stay empty
				out["server"] = map[string]string{"url": c.Base(), "version": s.Version, "commit": s.Commit, "build_date": s.BuildDate}
			} else {
				err = cerr
			}
		}
		if err != nil {
			out["server"] = map[string]string{"error": asCLIError(err).Message}
		}
		return e.out.result(out)
	}
}

func serveCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	cfg := fs.String("config", "", "config.yaml; created from the built-in example when missing (default $AMDL_CONFIG, else configs/config.yaml)")
	hooks := fs.String("hooks", "", "hooks.yaml; missing disables hooks (default $AMDL_HOOKS_CONFIG, else configs/hooks.yaml)")
	noConsole := fs.Bool("no-console", false, "serve the API without the web console")
	onLocal := fs.Bool("local", false, "use this machine's local files, the desktop app's, instead of --config and --hooks")
	background := fs.Bool("background", false, "with --local: log to the log file instead of the terminal, as amdl service runs it")
	listen := fs.String("listen", "", "with --local: the loopback address to listen on (default a free port)")
	wrapperDir := fs.String("wrapper-dir", "", "run a managed native-lite wrapper in this directory (for all-in-one server/container installs)")
	wrapperBundle := fs.String("wrapper-bundle", "", "with --wrapper-dir: native-runtime archive or directory imported when missing or updated")
	var seeds []config.Seed
	fs.Func("init", "key=value written into config.yaml when serve creates it; repeatable (a loopback server.listen in an existing file is also rewritten to a server.listen given here)", func(s string) error {
		seed, err := config.ParseSeed(s)
		if err == nil {
			seeds = append(seeds, seed)
		}
		return err
	})
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl serve [--config path] [--hooks path] [--init key=value]... [--wrapper-dir dir [--wrapper-bundle path]] | amdl serve --local [--background] [--listen addr]")
		}
		if *onLocal {
			if len(seeds) > 0 {
				return usageErr("--init goes without --local; the local backend writes its own config.yaml")
			}
			if *wrapperDir != "" || *wrapperBundle != "" {
				return usageErr("--wrapper-dir and --wrapper-bundle go without --local; --local manages its own wrapper directory")
			}
			return serveLocal(e, *background, *listen, !*noConsole)
		}
		if *background || *listen != "" {
			return usageErr("--background and --listen go with --local; elsewhere server.listen in the config sets the address")
		}
		if *wrapperBundle != "" && *wrapperDir == "" {
			return usageErr("--wrapper-bundle requires --wrapper-dir")
		}
		opts := serveOptions(e.Getenv, *cfg, *hooks, !*noConsole)
		opts.Init = seeds
		if *wrapperDir != "" {
			host, stopHost, err := startManagedWrapper(e.ctx, *wrapperDir, *wrapperBundle)
			if err != nil {
				fmt.Fprintf(os.Stderr, "amdl managed wrapper failed: %v\n", err)
				return &cliError{Code: "serve_failed", Message: err.Error(), exit: exitInternal}
			}
			defer stopHost()
			opts.WrapperHost = host
			opts.Init = withSeed(opts.Init, config.Seed{Key: "wrapper.address", Value: host.URL()})
		}
		if err := runRestarting(e.ctx, opts); err != nil {
			if !server.Logged(err) {
				fmt.Fprintf(os.Stderr, "amdl backend failed: %v\n", err)
			}
			return &cliError{Code: "serve_failed", Message: err.Error(), exit: exitInternal}
		}
		return nil
	}
}

// runRestarting runs the backend until ctx ends, starting it again each time
// POST /api/v1/system/restart stops it (server.ErrRestart). A signal that
// lands while a restart is shutting down ends it cleanly, like the local
// backend's run.
func runRestarting(ctx context.Context, opts server.Options) error {
	return runRestartingWith(ctx, opts, server.Run)
}

func runRestartingWith(ctx context.Context, opts server.Options, run func(context.Context, server.Options) error) error {
	for {
		err := run(ctx, opts)
		if !errors.Is(err, server.ErrRestart) {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// serveLocal runs the backend on this machine's local files in the
// foreground: what amdl service registers with the OS.
func serveLocal(e *env, background bool, listen string, withConsole bool) error {
	dirs, err := local.DefaultDirs()
	if err != nil {
		return err
	}
	b := local.Backend{Dirs: dirs, Wrapper: e.wrapper, LogOutput: os.Stdout, ManageWrapper: true}
	if withConsole {
		b.Console = console.Handler()
	}
	if background {
		f, err := local.OpenLog(dirs)
		if err != nil {
			return err
		}
		defer f.Close()
		b.LogOutput, b.LogFile = f, f.Name()
		sysproc.DetachConsole()
	}
	err = b.Serve(e.ctx, or(listen, "127.0.0.1:0"))
	if errors.Is(err, local.ErrNoWrapper) {
		return errNoWrapper()
	}
	if err != nil {
		fmt.Fprintf(b.LogOutput, "amdl backend failed: %v\n", err)
		return &cliError{Code: "serve_failed", Message: err.Error(), exit: exitInternal}
	}
	return nil
}

// serveOptions takes the config paths from the flags, else AMDL_CONFIG and
// AMDL_HOOKS_CONFIG, else configs/ under the working directory.
func serveOptions(getenv func(string) string, cfg, hooks string, withConsole bool) server.Options {
	opts := server.Options{ConfigPath: or(cfg, or(getenv("AMDL_CONFIG"), "configs/config.yaml")),
		HooksPath: or(hooks, or(getenv("AMDL_HOOKS_CONFIG"), "configs/hooks.yaml"))}
	if withConsole {
		opts.Console = console.Handler()
	}
	return opts
}

func mcpCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl mcp [--server url]")
		}
		return mcpserver.Run(e.ctx, e.c, version(), e.Stdin, e.Stdout)
	}
}

func tuiCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl tui [--server url]")
		}
		if !e.InTTY || !e.OutTTY {
			return usageErr("amdl tui needs a terminal; agents and scripts use the other commands")
		}
		return tui.Run(e.ctx, tui.Options{Client: e.c, Target: e.target, Version: version()})
	}
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

const managedWrapperStopTimeout = 20 * time.Second

func startManagedWrapper(ctx context.Context, dir, bundle string) (*wrapperhost.Supervisor, func(), error) {
	if !wrapperhost.NativeLiteHost(runtime.GOOS, runtime.GOARCH) {
		return nil, nil, fmt.Errorf("managed native-lite wrapper is not supported on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
	h := wrapperhost.Home{Dir: dir}
	if bundle != "" {
		in, updated, err := h.EnsureNativeLiteBundle(bundle, runtime.GOOS, runtime.GOARCH, time.Now())
		if err != nil {
			return nil, nil, fmt.Errorf("prepare native-lite runtime from %s: %w", bundle, err)
		}
		if updated {
			fmt.Fprintf(os.Stderr, "managed native-lite runtime ready id=%s port=%d\n", in.ID, in.Port)
		}
	}
	in, err := h.Current()
	if err != nil {
		return nil, nil, fmt.Errorf("no native-lite runtime installed in %s (pass --wrapper-bundle to import one): %w", dir, err)
	}
	if !in.NativeLite() {
		return nil, nil, fmt.Errorf("wrapper in %s uses runner %q; --wrapper-dir requires native-lite", dir, in.Runner)
	}
	logFile, err := os.OpenFile(h.LogPath(), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	var logWriter io.Writer = io.Discard
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not open managed wrapper log %s: %v\n", h.LogPath(), err)
	} else {
		logWriter = logFile
	}
	sup, err := wrapperhost.NewSupervisor(h, "", wrapperhost.NativeAccel, logWriter)
	if err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return nil, nil, fmt.Errorf("start managed wrapper supervisor: %w", err)
	}
	hostCtx, hostCancel := context.WithCancel(ctx)
	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)
		sup.Run(hostCtx)
	}()
	stop := func() {
		hostCancel()
		select {
		case <-hostDone:
		case <-time.After(managedWrapperStopTimeout):
		}
		if logFile != nil {
			_ = logFile.Close()
		}
	}
	return sup, stop, nil
}

func withSeed(seeds []config.Seed, seed config.Seed) []config.Seed {
	out := make([]config.Seed, 0, len(seeds)+1)
	replaced := false
	for _, s := range seeds {
		if s.Key == seed.Key {
			out = append(out, seed)
			replaced = true
			continue
		}
		out = append(out, s)
	}
	if !replaced {
		out = append(out, seed)
	}
	return out
}
