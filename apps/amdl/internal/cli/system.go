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
	"path/filepath"
	"sort"
	"strings"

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
	hint := "amdl config get lists the keys it can change; server.listen and database.path are under startup in amdl system get and change only in the file"
	ce := &cliError{Code: "config_key_not_found", exit: exitNotFound,
		Message: key + " is not a config key the API can change", Hint: hint}
	best, bestCost := "", 3 // more edits than this is not a misspelling
	for _, k := range configKeys(cfg, "") {
		if d := capability.EditDistance(key, k); d <= bestCost {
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

func configExportCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	var outPath string
	fs.StringVar(&outPath, "out", "", "destination file path (default: stdout)")
	fs.StringVar(&outPath, "o", "", "shorthand for --out")
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl config export [--out <path>]")
		}
		data, _, err := e.c.ExportConfig(e.ctx)
		if err != nil {
			return err
		}
		if outPath == "" || outPath == "-" {
			if len(e.out.fields) > 0 {
				return e.out.result(json.RawMessage(data))
			}
			_, err = e.Stdout.Write(data)
			return err
		}
		if dir := filepath.Dir(outPath); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(outPath, data, 0o600); err != nil {
			return err
		}
		abs, _ := filepath.Abs(outPath)
		if abs == "" {
			abs = outPath
		}
		return e.out.result(map[string]any{
			"path":  abs,
			"bytes": len(data),
		})
	}
}

func configImportCmd(*flag.FlagSet) func(e *env, args []string) error {
	return func(e *env, args []string) error {
		if len(args) != 1 {
			return usageErr("usage: amdl config import <path|->")
		}
		var raw []byte
		var err error
		if args[0] == "-" {
			raw, err = io.ReadAll(io.LimitReader(e.Stdin, config.MaxPortableExportBytes+1))
			if err != nil {
				return err
			}
		} else {
			f, openErr := os.Open(args[0])
			if openErr != nil {
				return &cliError{Code: "file_not_found", exit: exitInput, Message: openErr.Error()}
			}
			defer f.Close()
			raw, err = io.ReadAll(io.LimitReader(f, config.MaxPortableExportBytes+1))
			if err != nil {
				return err
			}
		}
		if len(raw) > config.MaxPortableExportBytes {
			return usageErr("portable config exceeds %d bytes", config.MaxPortableExportBytes)
		}
		if e.dry {
			var parsed any
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return usageErr("invalid JSON: %v", err)
			}
			return e.out.result(map[string]any{
				"method": http.MethodPost,
				"url":    e.c.Base() + "/api/v1/config/import",
				"body":   parsed,
			})
		}
		res, err := e.c.ImportConfig(e.ctx, raw)
		if err != nil {
			return err
		}
		applied := res.AppliedKeys
		if applied == nil {
			applied = []string{}
		}
		skipped := res.SkippedLockedKeys
		if skipped == nil {
			skipped = []string{}
		}
		pending := res.PendingRestart
		if pending == nil {
			pending = []string{}
		}
		return e.out.result(map[string]any{
			"applied_keys":        applied,
			"skipped_locked_keys": skipped,
			"pending_restart":     pending,
			"persisted":           res.Persisted,
		})
	}
}

func systemTestNetworkCmd(fs *flag.FlagSet) func(e *env, args []string) error {
	var (
		value    string
		valueSet bool
	)
	fs.Func("value", "candidate proxy URL, media CDN IP(s), or remote decryption backend URL (omit to probe the saved config without exposing credentials; pass \"\" to test direct/system DNS)", func(s string) error {
		value = s
		valueSet = true
		return nil
	})
	tokenStdin := fs.Bool("token-stdin", false, "for remote_wrapper: read a candidate Bearer token from the first line of stdin")
	const usage = "usage: amdl system test-network <catalog_proxy|media_cdn_ip|remote_wrapper> [--value <value>] [--token-stdin]"
	return func(e *env, args []string) error {
		if len(args) != 1 {
			return usageErr(usage)
		}
		target := args[0]
		switch target {
		case "catalog_proxy", "media_cdn_ip", "remote_wrapper", "alac_repair_remote":
		default:
			return usageErr("target must be catalog_proxy, media_cdn_ip, remote_wrapper, or alac_repair_remote; %s", usage)
		}
		if *tokenStdin && target != "remote_wrapper" && target != "alac_repair_remote" {
			return usageErr("--token-stdin only applies to remote_wrapper or alac_repair_remote; %s", usage)
		}
		body := map[string]any{"target": target}
		if valueSet {
			body["value"] = value
		} else {
			raw, err := e.c.Call(e.ctx, http.MethodGet, "/api/v1/config", nil, nil)
			if err != nil {
				return err
			}
			var resp struct {
				Config map[string]any `json:"config"`
			}
			if err := json.Unmarshal(raw, &resp); err != nil {
				return err
			}
			switch target {
			case "catalog_proxy":
				if v, ok := dig(resp.Config, "catalog.proxy"); ok {
					if s, ok := v.(string); ok {
						body["value"] = s
					}
				}
			case "media_cdn_ip":
				if v, ok := dig(resp.Config, "download.media_cdn_ip"); ok {
					if s, ok := v.(string); ok {
						body["value"] = s
					}
				}
			case "remote_wrapper":
				if v, ok := dig(resp.Config, "wrapper.address"); ok {
					if s, ok := v.(string); ok {
						body["value"] = s
					}
				}
				if !*tokenStdin {
					if v, ok := dig(resp.Config, "wrapper.token"); ok {
						if s, ok := v.(string); ok && s != "" {
							body["token"] = s
						}
					}
				}
			case "alac_repair_remote":
				if v, ok := dig(resp.Config, "download.alac_repair_remote_url"); ok {
					if s, ok := v.(string); ok {
						body["value"] = s
					}
				}
				if !*tokenStdin {
					if v, ok := dig(resp.Config, "download.alac_repair_remote_token"); ok {
						if s, ok := v.(string); ok && s != "" {
							body["token"] = s
						}
					}
				}
			}
		}
		if *tokenStdin {
			tok, err := e.firstLine("token")
			if err != nil {
				return err
			}
			body["token"] = tok
		}
		return e.send(capability.Request{Method: http.MethodPost, Path: "/api/v1/config/test-network", Body: body}, nil)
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
	cfg := fs.String("config", "", "optional config.yaml for bootstrap or read-only overrides (default $AMDL_CONFIG, else configs/config.yaml)")
	hooks := fs.String("hooks", "", "optional hooks.yaml for read-only exec hooks and legacy migration (default $AMDL_HOOKS_CONFIG, else configs/hooks.yaml)")
	dbPath := fs.String("db", "", "SQLite database path (overrides database.path from config.yaml and AMDL_DATABASE_PATH)")
	noConsole := fs.Bool("no-console", false, "serve the API without the web console")
	wasmDir := fs.String("wasm-dir", "", "optional directory containing a pre-built WebAssembly console bundle (default $AMDL_WASM_DIR)")
	onLocal := fs.Bool("local", false, "use this machine's local files, the desktop app's, instead of --config and --hooks")
	background := fs.Bool("background", false, "with --local: log to the log file instead of the terminal, as amdl service runs it")
	listen := fs.String("listen", "", "HTTP listen address (overrides server.listen; with --local defaults to a free loopback port)")
	var seeds []config.Seed
	fs.Func("init", "key=value seeded once when initializing a new amdl.db; repeatable (a loopback server.listen in an existing config.yaml is also repaired)", func(s string) error {
		seed, err := config.ParseSeed(s)
		if err == nil {
			seeds = append(seeds, seed)
		}
		return err
	})
	return func(e *env, args []string) error {
		if len(args) > 0 {
			return usageErr("usage: amdl serve [--listen addr] [--db path] [--config path] [--hooks path] [--init key=value]... | amdl serve --local [--background] [--listen addr]")
		}
		buildinfo.SetApp("server")
		if *onLocal {
			if len(seeds) > 0 {
				return usageErr("--init goes without --local; the local backend seeds its own amdl.db")
			}
			if *dbPath != "" {
				return usageErr("--db goes without --local; the local backend uses its data directory's amdl.db")
			}
			return serveLocal(e, *background, *listen, !*noConsole, *wasmDir)
		}
		if *background {
			return usageErr("--background goes with --local")
		}
		opts := serveOptions(e.Getenv, *cfg, *hooks, !*noConsole, *wasmDir)
		opts.Init = seeds
		opts.Listen = *listen
		opts.DatabasePath = *dbPath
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
func serveLocal(e *env, background bool, listen string, withConsole bool, wasmDir string) error {
	dirs, err := local.DefaultDirs()
	if err != nil {
		return err
	}
	b := local.Backend{
		Dirs:            dirs,
		LogOutput:       os.Stdout,
		WASMDir:         or(wasmDir, e.Getenv("AMDL_WASM_DIR")),
		WASMBaseURL:     e.Getenv("AMDL_WASM_BASE_URL"),
		CredentialVault: e.CredentialVault,
	}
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
	if err != nil {
		fmt.Fprintf(b.LogOutput, "amdl backend failed: %v\n", err)
		return &cliError{Code: "serve_failed", Message: err.Error(), exit: exitInternal}
	}
	return nil
}

// serveOptions takes the config paths from the flags, else AMDL_CONFIG and
// AMDL_HOOKS_CONFIG, else configs/ under the working directory.
func serveOptions(getenv func(string) string, cfg, hooks string, withConsole bool, wasmDir string) server.Options {
	opts := server.Options{
		ConfigPath:  or(cfg, or(getenv("AMDL_CONFIG"), "configs/config.yaml")),
		HooksPath:   or(hooks, or(getenv("AMDL_HOOKS_CONFIG"), "configs/hooks.yaml")),
		WASMDir:     or(wasmDir, getenv("AMDL_WASM_DIR")),
		WASMBaseURL: getenv("AMDL_WASM_BASE_URL"),
	}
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
