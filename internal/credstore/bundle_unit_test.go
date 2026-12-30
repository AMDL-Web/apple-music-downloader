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

func TestBundleSIDSExportRingoZipAndLooseFourFiles(t *testing.T) {
	t.Parallel()
	dev := []byte(`{"guid":"AABBCCDDEEFF"}`)
	sess := []byte(`{"dsid":"1001","passwordToken":"PT"}`)
	ident := []byte(`{"username":"alice@example.com"}`)
	sids := []byte{0x00, 0x0a, 0x00, 0x02, 0x01, 0xde, 0xad, 0xbe, 0xef}

	// (a) Export/import roundtrip preserves IC-Info.sids inside the ZIP.
	orig := amcore.AccountFiles{
		DeviceJSON:   dev,
		SessionJSON:  sess,
		IdentityJSON: ident,
		SIDS:         sids,
	}
	zipBytes, err := PackAccountBundle(orig)
	if err != nil {
		t.Fatalf("PackAccountBundle(with SIDS): %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var sawSIDS bool
	for _, f := range zr.File {
		if f.Name == "IC-Info.sids" {
			sawSIDS = true
		}
	}
	if !sawSIDS {
		t.Fatal("PackAccountBundle ZIP missing IC-Info.sids entry")
	}
	roundtrip, err := UnpackAccountBundleZip(zipBytes)
	if err != nil {
		t.Fatalf("UnpackAccountBundleZip(roundtrip): %v", err)
	}
	if !bytes.Equal(roundtrip.DeviceJSON, dev) ||
		!bytes.Equal(roundtrip.SessionJSON, sess) ||
		!bytes.Equal(roundtrip.IdentityJSON, ident) ||
		!bytes.Equal(roundtrip.SIDS, sids) {
		t.Fatalf("roundtrip mismatch: got=%+v", roundtrip)
	}

	// (b) Importing a Ringo-style ZIP containing IC-Info.sids succeeds (flat and nested).
	ringoFlat := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"device.json", dev, 0o600},
		{"session.json", sess, 0o600},
		{"identity.json", ident, 0o600},
		{"IC-Info.sids", sids, 0o600},
	})
	gotFlat, err := UnpackAccountBundleZip(ringoFlat)
	if err != nil {
		t.Fatalf("UnpackAccountBundleZip(ringo flat): %v", err)
	}
	if !bytes.Equal(gotFlat.SIDS, sids) || !bytes.Equal(gotFlat.SessionJSON, sess) {
		t.Fatalf("ringo flat mismatch: %+v", gotFlat)
	}

	ringoNested := makeZip(t, []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"ringo-export/", nil, os.ModeDir | 0o700},
		{"ringo-export/device.json", dev, 0o600},
		{"ringo-export/store.json", sess, 0o600},
		{"ringo-export/IC-Info.sids", sids, 0o600},
	})
	gotNested, err := UnpackAccountBundleZip(ringoNested)
	if err != nil {
		t.Fatalf("UnpackAccountBundleZip(ringo nested): %v", err)
	}
	if !bytes.Equal(gotNested.SIDS, sids) || !bytes.Equal(gotNested.SessionJSON, sess) {
		t.Fatalf("ringo nested mismatch: %+v", gotNested)
	}

	// (c) Loose-file import with all 4 files including IC-Info.sids succeeds.
	dir := t.TempDir()
	devP := filepath.Join(dir, "device.json")
	sessP := filepath.Join(dir, "session.json")
	identP := filepath.Join(dir, "identity.json")
	sidsP := filepath.Join(dir, "IC-Info.sids")
	for p, body := range map[string][]byte{
		devP:   dev,
		sessP:  sess,
		identP: ident,
		sidsP:  sids,
	} {
		if err := os.WriteFile(p, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gotLoose, err := UnpackAccountBundlePaths([]string{devP, sessP, identP, sidsP})
	if err != nil {
		t.Fatalf("UnpackAccountBundlePaths(4 files with SIDS): %v", err)
	}
	if !bytes.Equal(gotLoose.DeviceJSON, dev) ||
		!bytes.Equal(gotLoose.SessionJSON, sess) ||
		!bytes.Equal(gotLoose.IdentityJSON, ident) ||
		!bytes.Equal(gotLoose.SIDS, sids) {
		t.Fatalf("loose 4-file mismatch: %+v", gotLoose)
	}

	// Reject duplicate IC-Info.sids and >4 loose files.
	if _, err := UnpackAccountBundlePaths([]string{devP, sessP, sidsP, sidsP}); err == nil {
		t.Error("UnpackAccountBundlePaths accepted duplicate IC-Info.sids")
	}
	if _, err := UnpackAccountBundlePaths([]string{devP, sessP, identP, sidsP, sidsP}); err == nil {
		t.Error("UnpackAccountBundlePaths accepted >4 loose files")
	}
}
