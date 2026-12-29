package credstore

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/account"
)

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
// identity.json, optional IC-Info.sids).
func UnpackAccountBundlePaths(paths []string) (amcore.AccountFiles, error) {
	if len(paths) == 0 {
		return amcore.AccountFiles{}, errors.New("credstore: no credential files selected")
	}
	if len(paths) == 1 {
		p := paths[0]
		if !strings.EqualFold(filepath.Ext(p), ".zip") {
			return amcore.AccountFiles{}, errors.New("credstore: select a .zip credential bundle or both device.json and session.json")
		}
		raw, err := readFileBounded(p, MaxBundleZipBytes)
		if err != nil {
			return amcore.AccountFiles{}, err
		}
		return UnpackAccountBundleZip(raw)
	}
	if len(paths) > 4 {
		return amcore.AccountFiles{}, fmt.Errorf("credstore: select 1 .zip bundle or 2-4 credential files (got %d)", len(paths))
	}

	var (
		out          amcore.AccountFiles
		seenDevice   bool
		seenSession  bool
		seenStore    bool
		seenIdentity bool
		seenSIDS     bool
	)
	for _, p := range paths {
		base := filepath.Base(p)
		switch base {
		case "device.json", "session.json", "store.json", "identity.json", "IC-Info.sids":
		default:
			return amcore.AccountFiles{}, fmt.Errorf("credstore: unexpected credential file %q (expected device.json, session.json or store.json, optional identity.json, optional IC-Info.sids)", base)
		}
		data, err := readFileBounded(p, MaxBundleFileBytes)
		if err != nil {
			return amcore.AccountFiles{}, err
		}
		switch base {
		case "device.json":
			if seenDevice {
				return amcore.AccountFiles{}, errors.New("credstore: duplicate device.json selected")
			}
			seenDevice = true
			out.DeviceJSON = data
		case "session.json":
			if seenSession {
				return amcore.AccountFiles{}, errors.New("credstore: duplicate session.json selected")
			}
			if seenStore {
				return amcore.AccountFiles{}, errors.New("credstore: cannot select both session.json and store.json")
			}
			seenSession = true
			out.SessionJSON = data
		case "store.json":
			if seenStore {
				return amcore.AccountFiles{}, errors.New("credstore: duplicate store.json selected")
			}
			if seenSession {
				return amcore.AccountFiles{}, errors.New("credstore: cannot select both session.json and store.json")
			}
			seenStore = true
			out.SessionJSON = data
		case "identity.json":
			if seenIdentity {
				return amcore.AccountFiles{}, errors.New("credstore: duplicate identity.json selected")
			}
			seenIdentity = true
			out.IdentityJSON = data
		case "IC-Info.sids":
			if seenSIDS {
				return amcore.AccountFiles{}, errors.New("credstore: duplicate IC-Info.sids selected")
			}
			seenSIDS = true
			out.SIDS = data
		}
	}
	if err := validatePlaintextBundleFiles(out); err != nil {
		return amcore.AccountFiles{}, err
	}
	return out, nil
}

func readFileBounded(path string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("credstore: open %s: %w", filepath.Base(path), err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("credstore: read %s: %w", filepath.Base(path), err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("credstore: %s exceeds %d byte limit", filepath.Base(path), maxBytes)
	}
	return data, nil
}

func validatePlaintextBundleFiles(files amcore.AccountFiles) error {
	if len(bytes.TrimSpace(files.DeviceJSON)) == 0 {
		return errors.New("credstore: credential bundle is missing device.json")
	}
	if len(bytes.TrimSpace(files.SessionJSON)) == 0 {
		return errors.New("credstore: credential bundle is missing session.json")
	}
	if len(files.DeviceJSON) > MaxBundleFileBytes || len(files.SessionJSON) > MaxBundleFileBytes ||
		len(files.IdentityJSON) > MaxBundleFileBytes || len(files.SIDS) > MaxBundleFileBytes {
		return fmt.Errorf("credstore: credential file exceeds %d byte limit", MaxBundleFileBytes)
	}
	totalUncompressed := int64(len(files.DeviceJSON)) + int64(len(files.SessionJSON)) + int64(len(files.IdentityJSON)) + int64(len(files.SIDS))
	if totalUncompressed > MaxBundleZipBytes {
		return fmt.Errorf("credstore: credential bundle uncompressed size exceeds %d byte limit", MaxBundleZipBytes)
	}
	if account.IsEncryptedEnvelope(files.DeviceJSON) || account.IsEncryptedEnvelope(files.SessionJSON) ||
		(len(files.IdentityJSON) > 0 && account.IsEncryptedEnvelope(files.IdentityJSON)) {
		return errors.New("credstore: credential bundle must contain plaintext JSON, not encrypted envelopes")
	}
	return nil
}
