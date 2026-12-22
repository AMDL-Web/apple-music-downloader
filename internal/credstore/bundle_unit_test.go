package credstore

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	amcore "github.com/SyngUp/amcore-hiro-go"
)

func makeZip(t *testing.T, entries []struct {
	name string
	body []byte
	mode os.FileMode
}) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		hdr := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.mode != 0 {
			hdr.SetMode(e.mode)
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestBundleSecurityRejections(t *testing.T) {
	t.Parallel()
	dev := []byte(`{"guid":"AA"}`)
	sess := []byte(`{"dsid":"1"}`)
	enc := []byte(`{"$amdl_enc":1,"alg":"aes-256-gcm","kid":"abc","nonce":"AAAAAAAAAAAAAAAA","ct":"AAAAAAAAAAAAAAAAAAAAAA=="}`)

	// Pack rejects empty or encrypted inputs, and rejects combined uncompressed size > MaxBundleZipBytes.
	if _, err := PackAccountBundle(amcore.AccountFiles{DeviceJSON: dev}); err == nil {
		t.Error("PackAccountBundle accepted missing session.json")
	}
	if _, err := PackAccountBundle(amcore.AccountFiles{DeviceJSON: enc, SessionJSON: sess}); err == nil {
		t.Error("PackAccountBundle accepted encrypted device.json")
	}
	chunk800K := bytes.Repeat([]byte("a"), 800<<10)
	if _, err := PackAccountBundle(amcore.AccountFiles{
		DeviceJSON:   chunk800K,
		SessionJSON:  chunk800K,
		IdentityJSON: chunk800K,
	}); err == nil {
		t.Error("PackAccountBundle accepted combined uncompressed payload exceeding MaxBundleZipBytes")
	}

	// Symlink entry rejected.
	symZip := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"device.json", dev, os.ModeSymlink | 0o777},
		{"session.json", sess, 0o600},
	})
	if _, err := UnpackAccountBundleZip(symZip); err == nil {
		t.Error("UnpackAccountBundleZip accepted symlink entry")
	}

	// Absolute path & drive letter rejected.
	for name, path := range map[string]string{
		"abs":   "/etc/passwd",
		"drive": "C:/device.json",
		"bs":    `..\device.json`,
		"deep":  "a/b/device.json",
	} {
		z := makeZip(t, []struct {
			name string
			body []byte
			mode os.FileMode
		}{
			{path, dev, 0o600},
			{"session.json", sess, 0o600},
		})
		if _, err := UnpackAccountBundleZip(z); err == nil {
			t.Errorf("UnpackAccountBundleZip accepted %s (%q)", name, path)
		}
	}

	// Duplicate logical filenames rejected.
	dupZip := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"device.json", dev, 0o600},
		{"device.json", dev, 0o600},
		{"session.json", sess, 0o600},
	})
	if _, err := UnpackAccountBundleZip(dupZip); err == nil {
		t.Error("UnpackAccountBundleZip accepted duplicate device.json")
	}

	// Ambiguous ZIP with BOTH session.json and store.json rejected.
	ambZip := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"device.json", dev, 0o600},
		{"session.json", sess, 0o600},
		{"store.json", sess, 0o600},
	})
	if _, err := UnpackAccountBundleZip(ambZip); err == nil {
		t.Error("UnpackAccountBundleZip accepted both session.json and store.json")
	}

	// Encrypted payload inside ZIP rejected.
	encZip := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"device.json", dev, 0o600},
		{"session.json", enc, 0o600},
	})
	if _, err := UnpackAccountBundleZip(encZip); err == nil {
		t.Error("UnpackAccountBundleZip accepted encrypted session.json")
	}

	// Decompressed size bomb (> MaxBundleFileBytes) rejected.
	bombZip := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"device.json", bytes.Repeat([]byte("a"), MaxBundleFileBytes+1), 0o600},
		{"session.json", sess, 0o600},
	})
	if _, err := UnpackAccountBundleZip(bombZip); err == nil {
		t.Error("UnpackAccountBundleZip accepted oversized file")
	}

	// Too many entries (> MaxBundleEntries) rejected.
	manyEntries := make([]struct {
		name string
		body []byte
		mode os.FileMode
	}, 0, MaxBundleEntries+1)
	for i := range MaxBundleEntries + 1 {
		manyEntries = append(manyEntries, struct {
			name string
			body []byte
			mode os.FileMode
		}{name: filepath.Join("f", string(rune('a'+i))+".json"), body: dev, mode: 0o600})
	}
	if _, err := UnpackAccountBundleZip(makeZip(t, manyEntries)); err == nil {
		t.Error("UnpackAccountBundleZip accepted > MaxBundleEntries")
	}

	// Raw paths: reject ambiguous session.json + store.json and encrypted file.
	dir := t.TempDir()
	devP := filepath.Join(dir, "device.json")
	sessP := filepath.Join(dir, "session.json")
	storeP := filepath.Join(dir, "store.json")
	_ = os.WriteFile(devP, dev, 0o600)
	_ = os.WriteFile(sessP, sess, 0o600)
	_ = os.WriteFile(storeP, sess, 0o600)
	if _, err := UnpackAccountBundlePaths([]string{devP, sessP, storeP}); err == nil {
		t.Error("UnpackAccountBundlePaths accepted both session.json and store.json")
	}
	_ = os.WriteFile(sessP, enc, 0o600)
	if _, err := UnpackAccountBundlePaths([]string{devP, sessP}); err == nil {
		t.Error("UnpackAccountBundlePaths accepted encrypted session.json")
	}
}
