package credstore

import amcore "github.com/SyngUp/amcore-hiro-go"

const (
	MaxBundleZipBytes  = 2 << 20
	MaxBundleFileBytes = 1 << 20
	MaxBundleEntries   = 16
)

// PackAccountBundle encodes validated plaintext device.json, session.json,
// optional identity.json, and optional IC-Info.sids payloads into a
// deterministic ZIP archive via amcore.MarshalAccountBundle.
func PackAccountBundle(files amcore.AccountFiles) ([]byte, error) {
	return amcore.MarshalAccountBundle(files)
}

// UnpackAccountBundleZip extracts plaintext device.json, session.json (or
// store.json alias), optional identity.json, and optional IC-Info.sids from a
// ZIP archive via amcore.UnmarshalAccountBundle.
func UnpackAccountBundleZip(raw []byte) (amcore.AccountFiles, error) {
	return amcore.UnmarshalAccountBundle(raw)
}

// UnpackAccountBundlePaths reads either a single .zip archive or 2-4 loose
// credential files (device.json, session.json/store.json, optional
// identity.json, optional IC-Info.sids) via amcore.ReadAccountBundleFiles.
func UnpackAccountBundlePaths(paths []string) (amcore.AccountFiles, error) {
	return amcore.ReadAccountBundleFiles(paths)
}
