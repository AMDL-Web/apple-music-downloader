//go:build !js

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"amdl/apps/desktop/internal/listening"
)

const (
	playerStateFile      = "player_state.json"
	playerStatesSubdir   = "player_states"
)

type playerLifecycleHooks struct{}

func playerStateMaxBytes() int { return 0 }

func scopedPlayerStatePath(dataDir, scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return filepath.Join(dataDir, playerStatesSubdir, hex.EncodeToString(sum[:16])+".json")
}

func loadPlayerStateRaw(dataDir string) []byte {
	if dataDir == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, playerStateFile))
	if err != nil {
		return nil
	}
	return raw
}

func loadScopedPlayerStateRaw(dataDir, scope string, allowLegacyFallback bool) []byte {
	if dataDir == "" {
		return nil
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return loadPlayerStateRaw(dataDir)
	}
	if raw, err := os.ReadFile(scopedPlayerStatePath(dataDir, scope)); err == nil && len(raw) > 0 {
		return raw
	}
	if !allowLegacyFallback {
		return nil
	}
	raw := loadPlayerStateRaw(dataDir)
	if len(raw) == 0 {
		return nil
	}
	snap, ok := listening.UnmarshalSnapshot(raw)
	if !ok {
		return nil
	}
	// Adopt an unscoped legacy file only on cold launch for the already
	// configured mode; never adopt a snapshot stamped for a different scope.
	if snap.Scope != "" && snap.Scope != scope {
		return nil
	}
	return raw
}

func writePlayerStateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func savePlayerStateRaw(dataDir string, data []byte) error {
	if dataDir == "" {
		return nil
	}
	return writePlayerStateFile(filepath.Join(dataDir, playerStateFile), data)
}

func saveScopedPlayerStateRaw(dataDir, scope string, data []byte) error {
	if dataDir == "" {
		return nil
	}
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return savePlayerStateRaw(dataDir, data)
	}
	if err := writePlayerStateFile(scopedPlayerStatePath(dataDir, scope), data); err != nil {
		return err
	}
	if scope == "standalone" {
		_ = savePlayerStateRaw(dataDir, data)
	}
	return nil
}

func (*playerLifecycleHooks) install(func()) {}
func (*playerLifecycleHooks) remove()        {}
