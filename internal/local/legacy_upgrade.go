package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"amdl/internal/config"
	"amdl/internal/db"
)

// LegacyAccount is one pre-2.4 wrapper account row found in server/db/amdl.db.
type LegacyAccount struct {
	ID     string
	Name   string
	Region string
}

// LegacyWrapperState summarizes pre-2.4 local wrapper artifacts detected in a
// standalone data directory so the desktop upgrade screen can offer a one-click
// cleanup before starting the native v2.4 backend.
type LegacyWrapperState struct {
	// WrapperAddress is the dead local wrapper.address in server/config.yaml
	// (only set when it points to a local loopback wrapper or matches the
	// retired wrapper/installed.json port).
	WrapperAddress string
	// HasWrapperToken reports whether wrapper.token is also set alongside the
	// dead local WrapperAddress.
	HasWrapperToken bool
	// HasWrapperDir reports whether the retired <Data>/wrapper directory exists.
	HasWrapperDir bool
	// Accounts are legacy account rows found in server/db/amdl.db when no native
	// Hiro account has been signed in yet.
	Accounts []LegacyAccount
	// PrefillEmail is the default legacy account's Apple ID email (if present),
	// used to prefill the native sign-in form right after cleanup.
	PrefillEmail string
}

// HasAnything reports whether at least one legacy local wrapper artifact was
// detected and warrants showing the v2.3 -> v2.4 upgrade screen.
func (s *LegacyWrapperState) HasAnything() bool {
	if s == nil {
		return false
	}
	return s.WrapperAddress != "" || s.HasWrapperDir || len(s.Accounts) > 0
}

// HasNativeAccounts reports whether at least one native Hiro account exists
// under <Data>/accounts/accounts/.
func HasNativeAccounts(dirs Dirs) bool {
	root := filepath.Join(dirs.AccountsDir(), "accounts")
	entries, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if fileExists(filepath.Join(dir, "session.json")) || fileExists(filepath.Join(dir, "device.json")) {
			return true
		}
	}
	return false
}

// DetectLegacyWrapperUpgrade inspects dirs without mutating any files and
// returns non-nil when standalone v2.3 local wrapper leftovers should be
// presented for one-click cleanup.
//
// Installs that already have native Hiro accounts, fresh installs, or installs
// configured exclusively with a non-loopback remote wrapper return (nil, nil).
func DetectLegacyWrapperUpgrade(dirs Dirs) (*LegacyWrapperState, error) {
	if dirs.Data == "" || HasNativeAccounts(dirs) {
		return nil, nil
	}

	wrapperDir := filepath.Join(dirs.Data, "wrapper")
	installedPort := readInstalledWrapperPort(filepath.Join(wrapperDir, "installed.json"))
	hasWrapperDir := dirNonEmpty(wrapperDir)

	cfgPath := Backend{Dirs: dirs}.ConfigPath()
	var (
		rawAddr         string
		hasToken        bool
		dbPath          = filepath.Join(dirs.ServerDir(), "db", "amdl.db")
		hasRemoteCustom bool
	)
	if fileExists(cfgPath) {
		cfg, explicit, _, _, err := config.LoadPartialGenerated(cfgPath)
		if err == nil {
			if explicit["wrapper.address"] {
				rawAddr = strings.TrimSpace(cfg.Wrapper.Address)
			}
			if explicit["wrapper.token"] {
				hasToken = strings.TrimSpace(cfg.Wrapper.Token) != ""
			}
			if explicit["database.path"] && strings.TrimSpace(cfg.Database.Path) != "" {
				dbPath = cfg.Database.Path
			}
		}
	}
	if rawAddr == "" && fileExists(dbPath) {
		if _, entries, err := db.InspectRuntimeConfig(context.Background(), dbPath); err == nil {
			if raw, ok := entries["wrapper.address"]; ok {
				var s string
				if json.Unmarshal(raw, &s) == nil {
					rawAddr = strings.TrimSpace(s)
				}
			}
			if raw, ok := entries["wrapper.token"]; ok {
				var s string
				if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
					hasToken = true
				}
			}
		}
	}

	var deadLocalAddr string
	if rawAddr != "" {
		if isLegacyLocalWrapperAddress(rawAddr, installedPort) {
			deadLocalAddr = rawAddr
		} else {
			hasRemoteCustom = true
		}
	}

	// If the user explicitly points wrapper.address at a non-loopback remote
	// wrapper and has no retired local wrapper directory, do not treat their
	// remote setup as a broken v2.3 local wrapper.
	if hasRemoteCustom && !hasWrapperDir {
		return nil, nil
	}

	accounts := readLegacyAccountsReadOnly(dbPath)
	state := &LegacyWrapperState{
		WrapperAddress:  deadLocalAddr,
		HasWrapperToken: deadLocalAddr != "" && hasToken,
		HasWrapperDir:   hasWrapperDir,
		Accounts:        accounts,
	}
	if !state.HasAnything() {
		return nil, nil
	}
	for _, a := range accounts {
		name := strings.TrimSpace(a.Name)
		if name != "" && !strings.EqualFold(name, "implicit") && !strings.EqualFold(name, "default") {
			state.PrefillEmail = name
			break
		}
	}
	return state, nil
}

// ClearLegacyWrapperUpgrade removes pre-2.4 local wrapper leftovers in dirs:
//   - Clears a dead local wrapper.address (and wrapper.token) from server/config.yaml
//     while keeping all other user settings and any non-loopback remote wrapper.
//   - Deletes legacy account rows in server/db/amdl.db while handing the default
//     account's library sync anchor and Apple library cache back to unowned so the
//     first native Apple ID signed in adopts them automatically.
//   - Removes the retired <Data>/wrapper directory to reclaim disk space.
func ClearLegacyWrapperUpgrade(ctx context.Context, dirs Dirs) error {
	if dirs.Data == "" {
		return errors.New("data directory is empty")
	}

	wrapperDir := filepath.Join(dirs.Data, "wrapper")
	installedPort := readInstalledWrapperPort(filepath.Join(wrapperDir, "installed.json"))

	cfgPath := Backend{Dirs: dirs}.ConfigPath()
	dbPath := filepath.Join(dirs.ServerDir(), "db", "amdl.db")
	if fileExists(cfgPath) {
		cfg, explicit, _, rawBytes, err := config.LoadPartialGenerated(cfgPath)
		if err != nil {
			return fmt.Errorf("read %s: %w", cfgPath, err)
		}
		hadGenHeader := config.IsGeneratedFile(rawBytes)
		if explicit["database.path"] && strings.TrimSpace(cfg.Database.Path) != "" {
			dbPath = cfg.Database.Path
		}
		if explicit["wrapper.address"] && isLegacyLocalWrapperAddress(strings.TrimSpace(cfg.Wrapper.Address), installedPort) {
			if hadGenHeader {
				cfg.Wrapper.Address = ""
				cfg.Wrapper.Token = ""
				config.ClampLimits(&cfg)
				if err := cfg.Validate(); err != nil {
					return fmt.Errorf("validate %s: %w", cfgPath, err)
				}
				out, err := yaml.Marshal(cfg)
				if err != nil {
					return fmt.Errorf("marshal %s: %w", cfgPath, err)
				}
				out = append([]byte(config.LegacyLocalConfigHeader), out...)
				if err := writeAtomic(cfgPath, out, 0o600); err != nil {
					return fmt.Errorf("write %s: %w", cfgPath, err)
				}
			} else {
				// Preserve hand-written partial override files as partial YAML
				// (strip only wrapper.address / wrapper.token) rather than
				// expanding all 40+ default keys and locking them in Settings.
				stripped, empty, err := stripWrapperKeysYAML(rawBytes)
				if err != nil {
					return fmt.Errorf("update %s: %w", cfgPath, err)
				}
				if empty {
					if err := os.Remove(cfgPath); err != nil && !errors.Is(err, os.ErrNotExist) {
						return fmt.Errorf("remove %s: %w", cfgPath, err)
					}
				} else if err := writeAtomic(cfgPath, stripped, 0o600); err != nil {
					return fmt.Errorf("write %s: %w", cfgPath, err)
				}
			}
		}
	}

	if fileExists(dbPath) {
		store, err := db.Open(dbPath)
		if err != nil {
			return fmt.Errorf("open %s: %w", dbPath, err)
		}
		var clearErr error
		if entries, err := store.LoadRuntimeConfig(ctx); err != nil {
			clearErr = fmt.Errorf("load runtime config: %w", err)
		} else if raw, ok := entries["wrapper.address"]; ok {
			var addr string
			if json.Unmarshal(raw, &addr) == nil && isLegacyLocalWrapperAddress(strings.TrimSpace(addr), installedPort) {
				if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
					"wrapper.address": json.RawMessage(`""`),
					"wrapper.token":   json.RawMessage(`""`),
				}); err != nil {
					clearErr = fmt.Errorf("clear legacy wrapper config: %w", err)
				}
			}
		}
		resetErr := store.ResetLegacyAccountsForMigration(ctx)
		closeErr := store.Close()
		if clearErr != nil {
			return clearErr
		}
		if resetErr != nil {
			return fmt.Errorf("reset legacy accounts: %w", resetErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close %s: %w", dbPath, closeErr)
		}
	}

	if err := os.RemoveAll(wrapperDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", wrapperDir, err)
	}
	return nil
}

func readInstalledWrapperPort(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var installed struct {
		Port int `json:"port"`
	}
	if json.Unmarshal(raw, &installed) != nil || installed.Port <= 0 {
		return 0
	}
	return installed.Port
}

func isLegacyLocalWrapperAddress(addr string, installedPort int) bool {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return false
	}
	raw := addr
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	if host == "localhost" || host == "0.0.0.0" || host == "::" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	if installedPort > 0 && u.Port() == strconv.Itoa(installedPort) {
		return true
	}
	return false
}

func readLegacyAccountsReadOnly(dbPath string) []LegacyAccount {
	if !fileExists(dbPath) {
		return nil
	}
	conn, err := sql.Open(db.DriverName, dbPath)
	if err != nil {
		return nil
	}
	defer conn.Close()
	conn.SetMaxOpenConns(1)
	if _, err := conn.Exec(`PRAGMA query_only = ON`); err != nil {
		return nil
	}
	_, _ = conn.Exec(`PRAGMA busy_timeout = 2000`)

	var table string
	if err := conn.QueryRow(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'accounts'`).Scan(&table); err != nil {
		return nil
	}
	rows, err := conn.Query(`SELECT id, name, region FROM accounts ORDER BY position, added_at, id`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []LegacyAccount
	for rows.Next() {
		var a LegacyAccount
		if err := rows.Scan(&a.ID, &a.Name, &a.Region); err != nil {
			return out
		}
		out = append(out, a)
	}
	return out
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func dirNonEmpty(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

// stripWrapperKeysYAML removes wrapper.address and wrapper.token from a
// hand-written partial YAML override file while keeping every other key and
// comment intact. When no keys remain in the document, empty is true.
func stripWrapperKeysYAML(raw []byte) (out []byte, empty bool, err error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, false, err
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return raw, false, nil
	}
	root := doc.Content[0]
	keptRoot := make([]*yaml.Node, 0, len(root.Content))
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		if k.Kind == yaml.ScalarNode && k.Value == "wrapper" && v.Kind == yaml.MappingNode {
			keptWrapper := make([]*yaml.Node, 0, len(v.Content))
			for j := 0; j+1 < len(v.Content); j += 2 {
				wk, wv := v.Content[j], v.Content[j+1]
				if wk.Kind == yaml.ScalarNode && (wk.Value == "address" || wk.Value == "token") {
					continue
				}
				keptWrapper = append(keptWrapper, wk, wv)
			}
			if len(keptWrapper) == 0 {
				continue
			}
			v.Content = keptWrapper
		}
		keptRoot = append(keptRoot, k, v)
	}
	if len(keptRoot) == 0 {
		return nil, true, nil
	}
	root.Content = keptRoot
	b, err := yaml.Marshal(&doc)
	if err != nil {
		return nil, false, err
	}
	return b, false, nil
}
