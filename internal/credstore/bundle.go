package credstore

import (
	amcore "github.com/SyngUp/amcore-hiro-go"
)

const (
	MaxBundleZipBytes  = 2 << 20
	MaxBundleFileBytes = 1 << 20
	MaxBundleEntries   = 16
)

// PackAccountBundle encodes validated plaintext device.json, session.json, and
// optional identity.json payloads into a standard ZIP archive.
func PackAccountBundle(files amcore.AccountFiles) ([]byte, error) {
	return nil, errNotImplemented
}

// UnpackAccountBundleZip extracts plaintext device.json, session.json (or
// store.json alias), and optional identity.json from a ZIP archive with strict
// Zip Slip, symlink, entry-count, and size limits.
func UnpackAccountBundleZip(raw []byte) (amcore.AccountFiles, error) {
	return amcore.AccountFiles{}, errNotImplemented
}

// UnpackAccountBundlePaths reads either a single .zip archive or 2-3 raw JSON
// files (device.json, session.json/store.json, optional identity.json).
func UnpackAccountBundlePaths(paths []string) (amcore.AccountFiles, error) {
	return amcore.AccountFiles{}, errNotImplemented
}
