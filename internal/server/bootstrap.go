package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"amdl/configs"
	"amdl/internal/browserturn"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/hooks"
	"amdl/internal/outputrule"
)

type bootstrapResult struct {
	store          *db.Store
	cfg            config.Config
	dbBaseline     config.Config
	watchCfgPath   string
	activeCfgPath  string
	fileCfg        config.Config
	fileExplicit   map[string]bool
	envOverrides   map[string]json.RawMessage
	activeEnv      []config.EnvOverride
	cliOverrides   map[string]json.RawMessage
	retiredKeys    []config.RetiredKey
	droppedKeys    []string
	ignoredDBKeys  []string
	hooksCfg       hooks.Config
	execHooks      []hooks.Entry
	outputRules    []outputrule.Rule
	ignoredHooks   []string
	hookCollisions []string
	migrationNotes []string
	migrationWarns []string
}

type dbHooksStore struct {
	s *db.Store
}

func (a dbHooksStore) LoadHooksState(ctx context.Context) (bool, bool, []hooks.StoredWebhook, error) {
	enabled, set, rows, err := a.s.LoadHooksState(ctx)
	if err != nil {
		return false, false, nil, err
	}
	out := make([]hooks.StoredWebhook, len(rows))
	for i, r := range rows {
		out[i] = hooks.StoredWebhook{
			Name:      r.Name,
			Position:  r.Position,
			EntryJSON: r.EntryJSON,
		}
	}
	return enabled, set, out, nil
}

func (a dbHooksStore) SetHooksEnabled(ctx context.Context, enabled bool) error {
	return a.s.SetHooksEnabled(ctx, enabled)
}

func (a dbHooksStore) UpsertWebhookHook(ctx context.Context, name string, entryJSON []byte) error {
	return a.s.UpsertWebhookHook(ctx, name, entryJSON)
}

func (a dbHooksStore) DeleteWebhookHook(ctx context.Context, name string) (bool, error) {
	return a.s.DeleteWebhookHook(ctx, name)
}

type dbRulesStore struct {
	s *db.Store
}

func (a dbRulesStore) LoadOutputRules(ctx context.Context) ([]outputrule.StoredRule, error) {
	rows, err := a.s.LoadOutputRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]outputrule.StoredRule, len(rows))
	for i, r := range rows {
		out[i] = outputrule.StoredRule{ID: r.ID, Position: r.Position, RuleJSON: r.RuleJSON}
	}
	return out, nil
}

func (a dbRulesStore) UpsertOutputRule(ctx context.Context, id string, ruleJSON []byte) error {
	return a.s.UpsertOutputRule(ctx, id, ruleJSON)
}

func (a dbRulesStore) UpsertOutputRules(ctx context.Context, entries []outputrule.StoredRule) error {
	rows := make([]db.OutputRuleRow, len(entries))
	for i, e := range entries {
		rows[i] = db.OutputRuleRow{ID: e.ID, Position: e.Position, RuleJSON: e.RuleJSON}
	}
	return a.s.UpsertOutputRules(ctx, rows)
}

func (a dbRulesStore) DeleteOutputRule(ctx context.Context, id string) (bool, error) {
	return a.s.DeleteOutputRule(ctx, id)
}

func (a dbRulesStore) ReorderOutputRules(ctx context.Context, ids []string) error {
	return a.s.ReorderOutputRules(ctx, ids)
}

// bootstrapState resolves bootstrap layers, opens amdl.db, performs one-time
// idempotent legacy YAML migrations, applies initial seeds, and assembles the
// effective Config and hooks state. On error any opened DB is closed before
// returning.
func bootstrapState(ctx context.Context, opts Options, bootLog *slog.Logger) (*bootstrapResult, error) {
	res := &bootstrapResult{}

	// 1. Parse AMDL_* environment overrides (fail fast on malformed values).
	envOverrides, activeEnv, err := config.LoadEnv(os.Environ())
	if err != nil {
		return nil, fmt.Errorf("load environment config: %w", err)
	}
	res.envOverrides = envOverrides
	res.activeEnv = activeEnv

	// 2. Collect --init seeds (split into bootstrap vs editable).
	var seedListen, seedDBPath string
	editableSeeds := map[string]json.RawMessage{}
	for _, seed := range opts.Init {
		switch seed.Key {
		case "server.listen":
			seedListen = seed.Value
		case "database.path":
			seedDBPath = seed.Value
		default:
			encoded, err := config.EncodeSeedValue(seed)
			if err != nil {
				return nil, fmt.Errorf("bootstrap config: %w", err)
			}
			editableSeeds[seed.Key] = encoded
		}
	}
	if len(opts.SeedPortableJSON) > 0 {
		portable, _, err := config.ParsePortableExport(opts.SeedPortableJSON)
		if err != nil {
			return nil, fmt.Errorf("bootstrap portable seed config: %w", err)
		}
		for section, body := range portable {
			secMap, _ := body.(map[string]any)
			for leaf, val := range secMap {
				encoded, err := json.Marshal(val)
				if err != nil {
					return nil, fmt.Errorf("encode portable seed %s.%s: %w", section, leaf, err)
				}
				editableSeeds[section+"."+leaf] = encoded
			}
		}
	}

	// 3. Inspect optional config.yaml if present on disk.
	var (
		fileExists   bool
		fileRaw      []byte
		fileIsGen    bool
		fileCfg      = config.Default()
		fileExplicit map[string]bool
	)
	fileRaw, fileExists, err = readOptionalFile(opts.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if fileExists {
		fileIsGen = config.IsGeneratedFile(fileRaw)
		parsed, err := config.ParsePartial(opts.ConfigPath, fileRaw, opts.LocalMode && fileIsGen)
		if err != nil {
			return nil, fmt.Errorf("load config: %w", err)
		}
		fileCfg, fileExplicit = parsed.Config, parsed.Explicit
		res.retiredKeys, res.droppedKeys = parsed.Retired, parsed.Dropped
	}

	// Loopback server.listen repair (e.g. Docker container upgrading an old
	// config.yaml that held 127.0.0.1:18080 when --init supplies :18080).
	repairedFileListen := fileCfg.Server.Listen
	if fileExists && fileExplicit["server.listen"] && seedListen != "" &&
		config.LoopbackListen(fileCfg.Server.Listen) && !config.LoopbackListen(seedListen) {
		bootLog.Warn("config key on a loopback address that cannot be reached here; repairing it",
			"key", "server.listen", "was", fileCfg.Server.Listen, "now", seedListen, "path", opts.ConfigPath)
		repairedFileListen = seedListen
		fileCfg.Server.Listen = seedListen
	}

	// 4. Validate optional hooks.yaml early so a broken hooks file fails fast
	// before creating data directories or opening amdl.db.
	var parsedHooks hooks.Config
	hooksRaw, hooksFileExists, err := readOptionalFile(opts.HooksPath)
	if err == nil && hooksFileExists {
		parsedHooks, err = hooks.ParseConfig(hooksRaw)
	}
	if err != nil {
		return nil, fmt.Errorf("load hooks config %s: %w", opts.HooksPath, err)
	}

	// 5. Resolve bootstrap keys (CLI > env > config.yaml > --init > Default).
	cliOverrides := map[string]json.RawMessage{}
	listen := config.Default().Server.Listen
	dbPath := config.Default().Database.Path
	if seedListen != "" {
		listen = seedListen
	}
	if seedDBPath != "" {
		dbPath = seedDBPath
	}
	if fileExists && fileExplicit["server.listen"] {
		listen = repairedFileListen
	}
	if fileExists && fileExplicit["database.path"] {
		dbPath = fileCfg.Database.Path
	}
	if raw, ok := envOverrides["server.listen"]; ok {
		var v string
		if json.Unmarshal(raw, &v) == nil && v != "" {
			listen = v
		}
	}
	if raw, ok := envOverrides["database.path"]; ok {
		var v string
		if json.Unmarshal(raw, &v) == nil && v != "" {
			dbPath = v
		}
	}
	if opts.Listen != "" {
		listen = opts.Listen
		b, _ := json.Marshal(listen)
		cliOverrides["server.listen"] = b
	}
	if opts.DatabasePath != "" {
		if !opts.LocalMode || !fileExists || !fileExplicit["database.path"] {
			dbPath = opts.DatabasePath
			b, _ := json.Marshal(dbPath)
			cliOverrides["database.path"] = b
		}
	}
	res.cliOverrides = cliOverrides

	// If --init supplied non-default bootstrap keys on a fresh server install
	// (no config.yaml yet, not overridden by --listen/--db/env), persist only
	// those bootstrap keys to config.yaml so a subsequent bare `amdl serve`
	// keeps the same listen address and database path.
	if !opts.LocalMode && !fileExists && opts.ConfigPath != "" {
		var writeListen, writeDB string
		if seedListen != "" && seedListen != config.Default().Server.Listen && opts.Listen == "" && envOverrides["server.listen"] == nil {
			writeListen = seedListen
		}
		if seedDBPath != "" && seedDBPath != config.Default().Database.Path && opts.DatabasePath == "" && envOverrides["database.path"] == nil {
			writeDB = seedDBPath
		}
		if writeListen != "" || writeDB != "" {
			if err := config.WriteBootstrapFile(opts.ConfigPath, writeListen, writeDB); err != nil {
				return nil, fmt.Errorf("write bootstrap config %s: %w", opts.ConfigPath, err)
			}
			fileExists = true
			fileExplicit = map[string]bool{}
			if writeListen != "" {
				fileCfg.Server.Listen = writeListen
				fileExplicit["server.listen"] = true
			}
			if writeDB != "" {
				fileCfg.Database.Path = writeDB
				fileExplicit["database.path"] = true
			}
		}
	}

	// Detect whether --db or AMDL_DATABASE_PATH redirected this start away from
	// the installation's original database path. When running against an
	// alternate database we must never strip or archive the shared legacy
	// config.yaml / hooks.yaml so the original database can still migrate them.
	legacyTargetDB := config.Default().Database.Path
	if opts.LocalMode && opts.DatabasePath != "" {
		legacyTargetDB = opts.DatabasePath
	} else if seedDBPath != "" {
		legacyTargetDB = seedDBPath
	}
	if fileExists && fileExplicit["database.path"] && fileCfg.Database.Path != "" {
		legacyTargetDB = fileCfg.Database.Path
	}
	alternateDB := false
	if fileExists && fileExplicit["database.path"] && !sameFilePath(dbPath, fileCfg.Database.Path) {
		alternateDB = true
	} else if !opts.LocalMode && (opts.DatabasePath != "" || envOverrides["database.path"] != nil) && !sameFilePath(dbPath, legacyTargetDB) {
		if _, statErr := os.Stat(legacyTargetDB); statErr == nil {
			alternateDB = true
		}
	}

	// Provisional downloadsDir for legacy schema <6 migrations inside OpenWith.
	provisionalDownloadsDir := config.Default().Download.DownloadsDir
	if opts.LocalDownloadsDir != "" {
		provisionalDownloadsDir = opts.LocalDownloadsDir
	}
	if fileExists && fileExplicit["download.downloads_dir"] && fileCfg.Download.DownloadsDir != "" {
		provisionalDownloadsDir = fileCfg.Download.DownloadsDir
	}
	if raw, ok := envOverrides["download.downloads_dir"]; ok {
		var v string
		if json.Unmarshal(raw, &v) == nil && v != "" {
			provisionalDownloadsDir = v
		}
	}

	// 6. Open SQLite database (amdl.db).
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("create database dir: %w", err)
	}
	store, err := db.OpenWith(dbPath, db.Options{DownloadsDir: provisionalDownloadsDir})
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	closeOnErr := true
	defer func() {
		if closeOnErr {
			_ = store.Close()
		}
	}()
	res.store = store

	// The first open also initializes SQLite. Let the browser paint
	// before loading the remaining configuration from the open store.
	browserturn.Yield(ctx)
	_, sepMigrated, err := store.GetConfigMeta(ctx, db.MetaArtistSeparatorImported)
	if err != nil {
		return nil, fmt.Errorf("check download.artist_separator migration: %w", err)
	}

	validateCandidate := func(candidate map[string]json.RawMessage, includeFile bool) error {
		existingDB, err := store.LoadRuntimeConfig(ctx)
		if err != nil {
			return fmt.Errorf("load runtime config before writing: %w", err)
		}
		trialEntries := maps.Clone(candidate)
		if trialEntries == nil {
			trialEntries = map[string]json.RawMessage{}
		}
		// INSERT OR IGNORE semantics: existing DB keys take precedence.
		maps.Copy(trialEntries, existingDB)
		trialCfg, _, err := config.ApplyDBEntries(config.Default(), trialEntries)
		if err != nil {
			return fmt.Errorf("apply candidate config: %w", err)
		}
		if includeFile && len(fileExplicit) > 0 {
			config.CopyKeys(&trialCfg, fileCfg, func(key string) bool { return fileExplicit[key] })
		}
		if trialCfg, err = config.ApplyOverrideEntries(trialCfg, envOverrides); err != nil {
			return fmt.Errorf("apply environment config: %w", err)
		}
		if trialCfg, err = config.ApplyOverrideEntries(trialCfg, cliOverrides); err != nil {
			return fmt.Errorf("apply CLI config: %w", err)
		}
		trialCfg.Server.Listen = listen
		trialCfg.Database.Path = dbPath
		config.ClampLimits(&trialCfg)
		if sepMigrated {
			trialCfg.Download.ArtistSeparator = ""
		}
		return trialCfg.Validate()
	}

	// 7. One-time idempotent legacy config.yaml import + crash-safe slimming
	// for files generated by earlier AMDL versions (example / managed / local).
	// Hand-written operator config.yaml files (in server or local mode) act
	// strictly as read-only file override layers and never leak into amdl.db.
	// When --db / AMDL_DATABASE_PATH points at an alternate database, keep the
	// shared legacy file intact on disk so the original DB can still migrate it.
	activeCfgPath := ""
	if fileExists {
		activeCfgPath = opts.ConfigPath
		if fileIsGen && alternateDB {
			res.migrationWarns = append(res.migrationWarns, fmt.Sprintf("keeping legacy %s intact because database.path targets an alternate database (%s)", opts.ConfigPath, dbPath))
		} else if fileIsGen {
			allEditable, err := config.EditableEntries(fileCfg)
			if err != nil {
				return nil, fmt.Errorf("encode legacy config: %w", err)
			}
			// Validate candidate merged config BEFORE committing the import
			// marker or archiving the legacy file so a bad YAML value can be
			// fixed and retried cleanly.
			if err := validateCandidate(allEditable, false); err != nil {
				return nil, fmt.Errorf("validate legacy config %s: %w", opts.ConfigPath, err)
			}
			imported, err := store.ImportLegacyConfig(ctx, allEditable)
			if err != nil {
				return nil, fmt.Errorf("import legacy config into database: %w", err)
			}
			if imported {
				res.migrationNotes = append(res.migrationNotes, "imported legacy config.yaml settings into amdl.db")
			}

			// Slim or remove generated config.yaml whenever legacy import has
			// completed (also recovers cleanly if a prior run crashed between DB
			// commit and file slimming).
			_, alreadyImported, metaErr := store.GetConfigMeta(ctx, db.MetaLegacyConfigImport)
			if metaErr == nil && alreadyImported {
				slimPath, slimExplicit, warn := archiveAndSlimLegacyConfig(opts, fileCfg, fileExplicit, fileRaw)
				if warn != "" {
					res.migrationWarns = append(res.migrationWarns, warn)
				} else {
					activeCfgPath = slimPath
					fileExplicit = slimExplicit
				}
			}
		}
	}

	// 8. First-time DB initialization (--init editable seeds & LocalMode defaults).
	_, initialized, err := store.GetConfigMeta(ctx, db.MetaConfigInitialized)
	if err != nil {
		return nil, fmt.Errorf("check config initialization: %w", err)
	}
	if !initialized {
		initialSeeds := map[string]json.RawMessage{}
		if opts.LocalMode {
			// Start new local installs from the shipped example defaults so
			// path formats stay consistent with configs/config.example.yaml.
			exCfg, exErr := config.FromExample(configs.Example)
			if exErr != nil {
				return nil, fmt.Errorf("parse example config: %w", exErr)
			}
			if opts.LocalDownloadsDir != "" {
				exCfg.Download.DownloadsDir = opts.LocalDownloadsDir
			}
			if opts.LocalTempDir != "" {
				exCfg.Download.TempDir = opts.LocalTempDir
			}
			initialSeeds, err = config.EditableEntries(exCfg)
			if err != nil {
				return nil, fmt.Errorf("encode local initial config: %w", err)
			}
		}
		for k, v := range editableSeeds {
			initialSeeds[k] = v
		}
		// Validate the seeded effective configuration BEFORE committing
		// initialSeeds and config_initialized to SQLite so an invalid --init
		// value never bricks an empty database on retry.
		if len(initialSeeds) > 0 {
			if err := validateCandidate(initialSeeds, activeCfgPath != ""); err != nil {
				return nil, fmt.Errorf("validate initial config: %w", err)
			}
		}
		if _, err := store.SeedInitialConfig(ctx, initialSeeds); err != nil {
			return nil, fmt.Errorf("seed initial config in database: %w", err)
		}
	}

	// 8b. One-time backfill: existing installs whose saved quality_priority
	// already includes HLS AAC ("aac") get "aac-classic" appended right after it.
	backfilledClassicAAC, err := store.BackfillClassicAACQualityPriority(ctx)
	if err != nil {
		return nil, fmt.Errorf("backfill aac-classic in runtime config: %w", err)
	}
	if backfilledClassicAAC {
		res.migrationNotes = append(res.migrationNotes, "added aac-classic after aac in download.quality_priority")
	}

	// 9. Assemble effective Config (defaults <- amdl.db <- optional config.yaml <- env <- CLI).
	dbEntries, err := store.LoadRuntimeConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load runtime config from database: %w", err)
	}
	dbBaseline, ignoredDB, err := config.ApplyDBEntries(config.Default(), dbEntries)
	if err != nil {
		return nil, fmt.Errorf("apply runtime config from database: %w", err)
	}
	dbBaseline.Server.Listen = listen
	dbBaseline.Database.Path = dbPath
	res.dbBaseline = dbBaseline
	res.ignoredDBKeys = ignoredDB

	effective := dbBaseline.Clone()
	if activeCfgPath != "" && len(fileExplicit) > 0 {
		config.CopyKeys(&effective, fileCfg, func(key string) bool { return fileExplicit[key] })
	}
	if effective, err = config.ApplyOverrideEntries(effective, envOverrides); err != nil {
		return nil, fmt.Errorf("apply environment config: %w", err)
	}
	if effective, err = config.ApplyOverrideEntries(effective, cliOverrides); err != nil {
		return nil, fmt.Errorf("apply CLI config: %w", err)
	}
	effective.Server.Listen = listen
	effective.Database.Path = dbPath
	config.ClampLimits(&effective)
	_, hasLegacySepDB := dbEntries["download.artist_separator"]
	hasLegacySepOverride := fileExplicit["download.artist_separator"] ||
		envOverrides["download.artist_separator"] != nil ||
		cliOverrides["download.artist_separator"] != nil
	if sepMigrated {
		if effective.Download.ArtistSeparator != "" {
			res.migrationWarns = append(res.migrationWarns, "download.artist_separator was already migrated; edit it in Processing rules")
		}
		effective.Download.ArtistSeparator = ""
		res.dbBaseline.Download.ArtistSeparator = ""
	}
	if err := effective.Validate(); err != nil {
		return nil, fmt.Errorf("validate effective config: %w", err)
	}
	res.cfg = effective
	res.watchCfgPath = opts.ConfigPath
	res.activeCfgPath = activeCfgPath
	res.fileCfg = fileCfg
	res.fileExplicit = fileExplicit

	// 10. Hooks: migrate legacy hooks.yaml once into SQLite, keep exec hooks read-only.
	var execEntries []hooks.Entry
	var hooksImported bool
	if hooksFileExists {
		var fileWebhooks []hooks.Entry
		execEntries, fileWebhooks = hooks.SplitEntries(parsedHooks)
		rows := make([]db.WebhookRow, 0, len(fileWebhooks))
		for i, w := range fileWebhooks {
			raw, err := hooks.EncodeEntry(w)
			if err != nil {
				return nil, fmt.Errorf("encode legacy webhook %q: %w", w.Name, err)
			}
			rows = append(rows, db.WebhookRow{Name: w.Name, Position: i + 1, EntryJSON: raw})
		}
		var err error
		hooksImported, err = store.ImportLegacyHooks(ctx, parsedHooks.Enabled, rows)
		if err != nil {
			return nil, fmt.Errorf("import legacy hooks into database: %w", err)
		}
		if hooksImported {
			res.migrationNotes = append(res.migrationNotes, "imported legacy hooks.yaml into amdl.db")
		}
		if len(execEntries) == 0 && !alternateDB {
			// Safe to archive hooks.yaml when it contains no exec hooks and we
			// are migrating the installation's primary database.
			if err := archiveMigratedFile(opts.HooksPath, hooksRaw); err != nil {
				res.migrationWarns = append(res.migrationWarns, fmt.Sprintf("could not archive %s after migrating webhooks to amdl.db: %v", opts.HooksPath, err))
			}
		} else if len(execEntries) == 0 && alternateDB {
			res.migrationWarns = append(res.migrationWarns, fmt.Sprintf("keeping legacy %s intact because database.path targets an alternate database (%s)", opts.HooksPath, dbPath))
		} else if !hooksImported && len(fileWebhooks) > 0 {
			for _, w := range fileWebhooks {
				res.ignoredHooks = append(res.ignoredHooks, w.Name)
			}
		}
	}

	hooksEnabled, _, storedWebhooks, err := store.LoadHooksState(ctx)
	if err != nil {
		return nil, fmt.Errorf("load hooks from database: %w", err)
	}
	if hooksFileExists && !hooksImported && len(execEntries) > 0 && parsedHooks.Enabled != hooksEnabled {
		res.migrationWarns = append(res.migrationWarns, fmt.Sprintf(
			"enabled=%v in %s is ignored because the hooks master switch is managed in amdl.db (currently enabled=%v); toggle hooks in Settings or via PUT /api/v1/hooks",
			parsedHooks.Enabled, opts.HooksPath, hooksEnabled,
		))
	}
	dbWebhooks := make([]hooks.Entry, 0, len(storedWebhooks))
	for _, r := range storedWebhooks {
		e, err := hooks.DecodeEntry(r.EntryJSON)
		if err != nil {
			return nil, fmt.Errorf("decode webhook %q from database: %w", r.Name, err)
		}
		if e.Name == "" {
			e.Name = r.Name
		}
		e.Type = "webhook"
		dbWebhooks = append(dbWebhooks, e)
	}
	res.execHooks = execEntries
	res.hooksCfg, res.hookCollisions = hooks.MergeConfig(hooksEnabled, execEntries, dbWebhooks)

	storedRules, err := store.LoadOutputRules(ctx)
	if err != nil {
		return nil, fmt.Errorf("load processing rules from database: %w", err)
	}
	rules := make([]outputrule.Rule, 0, len(storedRules))
	for _, r := range storedRules {
		rule, err := outputrule.DecodeRule(r.RuleJSON)
		if err != nil {
			return nil, fmt.Errorf("decode processing rule %q from database: %w", r.ID, err)
		}
		if rule.ID == "" {
			rule.ID = r.ID
		}
		rules = append(rules, rule)
	}
	// Import the effective legacy value once, including read-only overrides.
	// Preserve all user-created rule IDs and never replace a customized rule.
	// When an explicit empty override masks an older DB value, still record the
	// one-time marker and drop the stale DB key without creating a rule so
	// removing the override later never resurrects the old separator.
	if !sepMigrated && (effective.Download.ArtistSeparator != "" || dbBaseline.Download.ArtistSeparator != "" || hasLegacySepOverride) {
		if sep := effective.Download.ArtistSeparator; sep != "" {
			used := make(map[string]bool, len(storedRules))
			for _, row := range storedRules {
				used[row.ID] = true
			}
			id := "artist-separator"
			for i := 2; used[id]; i++ {
				id = fmt.Sprintf("artist-separator-%d", i)
			}
			rule, err := outputrule.NormalizeRule(outputrule.ArtistSeparatorRule(id, sep))
			if err != nil {
				return nil, fmt.Errorf("convert download.artist_separator: %w", err)
			}
			candidate := append(append([]outputrule.Rule(nil), rules...), rule)
			if err := outputrule.CheckRuleSetBounds(candidate); err != nil {
				res.migrationWarns = append(res.migrationWarns, fmt.Sprintf("could not migrate download.artist_separator: %v", err))
			} else {
				raw, err := outputrule.EncodeRule(rule)
				if err != nil {
					return nil, fmt.Errorf("encode artist separator rule: %w", err)
				}
				imported, err := store.ImportArtistSeparator(ctx, id, raw)
				if err != nil {
					return nil, fmt.Errorf("migrate download.artist_separator: %w", err)
				}
				if imported {
					res.migrationNotes = append(res.migrationNotes, "moved download.artist_separator to processing rule "+id)
					rules = candidate
				} else {
					res.migrationWarns = append(res.migrationWarns, "download.artist_separator was already migrated; edit it in Processing rules")
				}
			}
		} else {
			if _, err := store.ImportArtistSeparator(ctx, "", nil); err != nil {
				return nil, fmt.Errorf("clear legacy download.artist_separator: %w", err)
			}
		}
		res.cfg.Download.ArtistSeparator = ""
		res.dbBaseline.Download.ArtistSeparator = ""
	} else if sepMigrated && hasLegacySepDB {
		if _, err := store.ImportArtistSeparator(ctx, "", nil); err != nil {
			return nil, fmt.Errorf("cleanup legacy download.artist_separator: %w", err)
		}
	}
	res.outputRules = rules

	closeOnErr = false
	return res, nil
}

// archiveAndSlimLegacyConfig backs up opts.ConfigPath to <path>.migrated and
// removes it (or slims it down to non-default bootstrap keys only). On
// read-only / bind-mounted paths it returns a warning and leaves the file intact.
func archiveAndSlimLegacyConfig(opts Options, fileCfg config.Config, fileExplicit map[string]bool, raw []byte) (activePath string, remainingExplicit map[string]bool, warn string) {
	path := opts.ConfigPath
	if err := config.BackupMigration(path, raw); err != nil {
		return path, fileExplicit, fmt.Sprintf("migrated settings to amdl.db, but could not back up %s (%v); keys in %s remain active as read-only file overrides until removed", path, err, path)
	}

	var keepListen, keepDB string
	if opts.LocalMode {
		if fileExplicit["database.path"] && opts.DatabasePath != "" && !sameFilePath(fileCfg.Database.Path, opts.DatabasePath) {
			keepDB = fileCfg.Database.Path
		}
	} else {
		def := config.Default()
		if fileExplicit["server.listen"] && fileCfg.Server.Listen != def.Server.Listen {
			keepListen = fileCfg.Server.Listen
		}
		if fileExplicit["database.path"] && !sameFilePath(fileCfg.Database.Path, def.Database.Path) {
			keepDB = fileCfg.Database.Path
		}
	}

	if keepListen == "" && keepDB == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return path, fileExplicit, fmt.Sprintf("migrated settings to amdl.db, but could not remove %s (%v); keys in %s remain active as read-only file overrides until removed", path, err, path)
		}
		return "", nil, ""
	}

	if err := config.WriteBootstrapFile(path, keepListen, keepDB); err != nil {
		return path, fileExplicit, fmt.Sprintf("migrated settings to amdl.db, but could not slim %s to bootstrap keys (%v); keys in %s remain active as read-only file overrides until slimmed", path, err, path)
	}
	next := map[string]bool{}
	if keepListen != "" {
		next["server.listen"] = true
	}
	if keepDB != "" {
		next["database.path"] = true
	}
	return path, next, ""
}

func sameFilePath(a, b string) bool {
	return sameFilePathOS(a, b, runtime.GOOS == "windows")
}

func sameFilePathOS(a, b string, caseInsensitive bool) bool {
	ca := filepath.Clean(filepath.FromSlash(a))
	cb := filepath.Clean(filepath.FromSlash(b))
	if ca == cb || (caseInsensitive && strings.EqualFold(ca, cb)) {
		return true
	}
	absA, errA := filepath.Abs(ca)
	absB, errB := filepath.Abs(cb)
	if errA != nil || errB != nil {
		return false
	}
	if caseInsensitive {
		return strings.EqualFold(absA, absB)
	}
	return absA == absB
}

func archiveMigratedFile(path string, raw []byte) error {
	if err := config.BackupMigration(path, raw); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func readOptionalFile(path string) ([]byte, bool, error) {
	if path == "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return raw, err == nil, err
}
