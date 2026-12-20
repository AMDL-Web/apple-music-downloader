//go:build !js

package app

import (
	"os"
	"path/filepath"
)

const playerStateFile = "player_state.json"

type playerLifecycleHooks struct{}

func playerStateMaxBytes() int { return 0 }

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

func savePlayerStateRaw(dataDir string, data []byte) error {
	if dataDir == "" {
		return nil
	}
	path := filepath.Join(dataDir, playerStateFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+playerStateFile+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (*playerLifecycleHooks) install(func()) {}
func (*playerLifecycleHooks) remove()        {}
