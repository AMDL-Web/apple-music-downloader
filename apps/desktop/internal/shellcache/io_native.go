//go:build !js

package shellcache

import (
	"os"
	"path/filepath"
)

const stateFile = "shell_state.json"

// Load reads shell_state.json from dataDir, degrading cleanly to an empty
// State if the file is missing or unreadable.
func Load(dataDir string) State {
	if dataDir == "" {
		return State{Version: SchemaVersion}
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, stateFile))
	if err != nil {
		return State{Version: SchemaVersion}
	}
	return Unmarshal(raw)
}

// Save atomically persists st to shell_state.json inside dataDir with 0600
// permissions.
func Save(dataDir string, st State) error {
	if dataDir == "" {
		return nil
	}
	raw, err := Marshal(st, 0)
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, stateFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+stateFile+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
