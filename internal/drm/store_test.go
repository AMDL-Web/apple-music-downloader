package drm

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/widevine"
)

func TestTransientProbePreservesLastDecision(t *testing.T) {
	t.Parallel()
	for _, status := range []Status{StatusVerified, StatusRejected} {
		s, c := newProbeTestStore(t, nil, widevine.SecurityLevelL3)
		previous, err := s.applyOutcome(c.ID, verifyOutcome{status: status, maxQ: Quality1080p})
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.applyOutcome(c.ID, verifyOutcome{status: StatusError, errMsg: "timeout"})
		if err != nil || got.Status != previous.Status || got.MaxQuality != previous.MaxQuality || !got.VerifyIncomplete || got.VerifiedAt != previous.VerifiedAt {
			t.Fatalf("lost %s decision after timeout: %v %v", status, got.Status, err)
		}
	}
}

func pbVarint(v uint64) []byte {
	var buf [10]byte
	n := binary.PutUvarint(buf[:], v)
	return buf[:n]
}

func pbFieldVarint(num uint64, v uint64) []byte {
	out := pbVarint(num << 3)
	return append(out, pbVarint(v)...)
}

func pbFieldBytes(num uint64, b []byte) []byte {
	out := pbVarint((num << 3) | 2)
	out = append(out, pbVarint(uint64(len(b)))...)
	return append(out, b...)
}

func buildTestWVD(t *testing.T, secLevel uint8, systemID uint32, company, model string) []byte {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	privDER := x509.MarshalPKCS1PrivateKey(priv)
	pubDER := x509.MarshalPKCS1PublicKey(&priv.PublicKey)

	var drmCert []byte
	drmCert = append(drmCert, pbFieldVarint(1, 2)...)
	drmCert = append(drmCert, pbFieldBytes(4, pubDER)...)
	drmCert = append(drmCert, pbFieldVarint(5, uint64(systemID))...)

	var signedCert []byte
	signedCert = append(signedCert, pbFieldBytes(1, drmCert)...)
	signedCert = append(signedCert, pbFieldBytes(2, bytes.Repeat([]byte{0xaa}, 32))...)

	var cid []byte
	cid = append(cid, pbFieldVarint(1, 1)...)
	cid = append(cid, pbFieldBytes(2, signedCert)...)
	if company != "" {
		pair := append(pbFieldBytes(1, []byte("company_name")), pbFieldBytes(2, []byte(company))...)
		cid = append(cid, pbFieldBytes(3, pair)...)
	}
	if model != "" {
		pair := append(pbFieldBytes(1, []byte("model_name")), pbFieldBytes(2, []byte(model))...)
		cid = append(cid, pbFieldBytes(3, pair)...)
	}

	out := make([]byte, 0, 11+len(privDER)+len(cid))
	out = append(out, 'W', 'V', 'D', 2, widevine.DeviceTypeAndroid, secLevel, 0)
	out = binary.BigEndian.AppendUint16(out, uint16(len(privDER)))
	out = append(out, privDER...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(cid)))
	out = append(out, cid...)
	return out
}

func TestStoreImportOrderDedupLimitAndReload(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "drm")
	st, err := NewStore(dir, nil)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	// Reject invalid/unsupported/oversized blobs without creating files.
	if _, err := st.Import(context.Background(), "empty.wvd", nil, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty import err = %v, want ErrInvalid", err)
	}
	if _, err := st.Import(context.Background(), "bad.txt", []byte("not-a-drm-blob"), false); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("bad magic err = %v, want ErrUnsupported", err)
	}
	if _, err := st.Import(context.Background(), "big.wvd", make([]byte, MaxFileBytes+1), false); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized err = %v, want ErrTooLarge", err)
	}

	wvdL3 := buildTestWVD(t, widevine.SecurityLevelL3, 4464, "Google", "ChromeCDM")
	wvdL1 := buildTestWVD(t, widevine.SecurityLevelL1, 22584, "Pixel", "Pixel 9")

	c1, err := st.Import(context.Background(), "chrome.wvd", wvdL3, false)
	if err != nil {
		t.Fatalf("Import L3: %v", err)
	}
	if c1.Kind != KindWidevine || c1.SecurityLevel != "L3" || c1.MaxQuality != Quality1080p || !c1.Enabled {
		t.Fatalf("unexpected L3 meta: %+v", c1)
	}
	if c1.Name != "Google ChromeCDM" {
		t.Fatalf("L3 name = %q, want Google ChromeCDM", c1.Name)
	}

	// Duplicate fingerprint rejected.
	if _, err := st.Import(context.Background(), "chrome-copy.wvd", wvdL3, false); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate err = %v, want ErrDuplicate", err)
	}

	c2, err := st.Import(context.Background(), "pixel.wvd", wvdL1, false)
	if err != nil {
		t.Fatalf("Import L1: %v", err)
	}
	if c2.SecurityLevel != "L1" || c2.MaxQuality != Quality2160p {
		t.Fatalf("unexpected L1 meta: %+v", c2)
	}

	// Check 0600 permissions on private blob on POSIX platforms.
	info, err := os.Stat(filepath.Join(dir, c1.ID+".wvd"))
	if err != nil {
		t.Fatalf("stat blob: %v", err)
	}
	if runtime.GOOS != "windows" {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("blob perm = %o, want 0600", perm)
		}
	}

	// Reorder and disable c2 -> Can4K must become false while HasEnabled stays true.
	snap, err := st.SetOrder([]string{c1.ID})
	if err != nil {
		t.Fatalf("SetOrder: %v", err)
	}
	if len(snap.Credentials) != 2 || !snap.Credentials[0].Enabled || snap.Credentials[0].ID != c1.ID || snap.Credentials[1].Enabled {
		t.Fatalf("unexpected order after SetOrder: %+v", snap.Credentials)
	}
	if !snap.Capabilities.HasEnabled || snap.Capabilities.Can4K {
		t.Fatalf("unexpected capabilities with L3-only enabled: %+v", snap.Capabilities)
	}

	// Disable all -> HasEnabled false (falls back to Classic 1080p).
	snap, err = st.SetOrder([]string{})
	if err != nil {
		t.Fatalf("SetOrder empty: %v", err)
	}
	if snap.Capabilities.HasEnabled || snap.Capabilities.Can4K || snap.Capabilities.EnabledCount != 0 {
		t.Fatalf("expected all disabled capabilities, got %+v", snap.Capabilities)
	}

	// Re-enable in reversed priority [c2, c1] and reload from disk.
	if _, err := st.SetOrder([]string{c2.ID, c1.ID}); err != nil {
		t.Fatalf("SetOrder [c2,c1]: %v", err)
	}
	reloaded, err := NewStore(dir, nil)
	if err != nil {
		t.Fatalf("reload NewStore: %v", err)
	}
	rs := reloaded.Snapshot()
	if len(rs.Credentials) != 2 || rs.Credentials[0].ID != c2.ID || rs.Credentials[1].ID != c1.ID {
		t.Fatalf("reloaded order mismatch: %+v", rs.Credentials)
	}
	if !rs.Capabilities.Can4K || !rs.Capabilities.CanWidevine4K {
		t.Fatalf("expected Can4K + CanWidevine4K after reload: %+v", rs.Capabilities)
	}

	// Delete removes blob and metadata.
	if err := reloaded.Delete(c2.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, c2.ID+".wvd")); !os.IsNotExist(err) {
		t.Fatalf("expected blob removed, stat err = %v", err)
	}
	if err := reloaded.Delete("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing err = %v, want ErrNotFound", err)
	}
}

func TestStoreMaxCredentialsLimit(t *testing.T) {
	t.Parallel()
	st := NewMemoryStore(nil)
	for i := range MaxCredentials {
		raw := buildTestWVD(t, widevine.SecurityLevelL3, uint32(1000+i), "Test", "Dev")
		if _, err := st.Import(context.Background(), "dev.wvd", raw, false); err != nil {
			t.Fatalf("import %d: %v", i, err)
		}
	}
	extra := buildTestWVD(t, widevine.SecurityLevelL3, 9999, "Extra", "Dev")
	if _, err := st.Import(context.Background(), "extra.wvd", extra, false); !errors.Is(err, ErrLimitReached) {
		t.Fatalf("11th import err = %v, want ErrLimitReached", err)
	}
}

func TestStoreLiveVerifyRejectionDisablesCapability(t *testing.T) {
	t.Parallel()
	live := rejectingProbe(t, probeMaster4K)
	st := NewMemoryStore(live)
	raw := buildTestWVD(t, widevine.SecurityLevelL1, 22584, "Revoked", "Device")
	cred, err := st.Import(context.Background(), "revoked.wvd", raw, true)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if cred.Status != StatusRejected || cred.VerifyErrorCode != "-42191" {
		t.Fatalf("expected StatusRejected (-42191), got %+v", cred)
	}
	snap := st.Snapshot()
	if snap.Capabilities.HasEnabled || snap.Capabilities.Can4K {
		t.Fatalf("rejected credential must not unlock capabilities: %+v", snap.Capabilities)
	}
}

func TestStoreVerifyPropagatesPersistenceErrorAndPreservesMemory(t *testing.T) {
	t.Parallel()

	live := rejectingProbe(t, probeMaster1080)

	dir := filepath.Join(t.TempDir(), "drm")
	indexPath := filepath.Join(dir, indexFileName)

	st, err := NewStore(dir, live)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	raw := buildTestWVD(t, widevine.SecurityLevelL3, 4464, "Persist", "TestDev")
	cred, err := st.Import(context.Background(), "persist.wvd", raw, false)
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if cred.Status != StatusLocalOK {
		t.Fatalf("initial status = %s, want local_ok", cred.Status)
	}

	// Replace index.json with a directory so atomic rename fails deterministically
	// across POSIX (including root) and Windows NTFS.
	if err := os.Remove(indexPath); err != nil {
		t.Fatalf("remove index.json: %v", err)
	}
	if err := os.Mkdir(indexPath, 0o700); err != nil {
		t.Fatalf("mkdir blocking index.json: %v", err)
	}

	if _, err := st.Verify(context.Background(), cred.ID); err == nil {
		t.Fatal("Verify succeeded despite blocked index path, want persistence error")
	}
	if got := st.Snapshot().Credentials[0].Status; got != StatusLocalOK {
		t.Fatalf("in-memory status mutated to %s on failed Verify write, want local_ok", got)
	}

	if _, err := st.VerifyAll(context.Background()); err == nil {
		t.Fatal("VerifyAll returned nil error despite blocked index path")
	}
	if got := st.Snapshot().Credentials[0].Status; got != StatusLocalOK {
		t.Fatalf("in-memory status mutated to %s on failed VerifyAll write, want local_ok", got)
	}

	// Remove the blocking directory and verify VerifyAll now succeeds and persists.
	if err := os.Remove(indexPath); err != nil {
		t.Fatalf("remove blocking index.json dir: %v", err)
	}
	snap, err := st.VerifyAll(context.Background())
	if err != nil {
		t.Fatalf("VerifyAll after unblocking index path: %v", err)
	}
	if snap.Credentials[0].Status != StatusRejected {
		t.Fatalf("status after writable VerifyAll = %s, want rejected", snap.Credentials[0].Status)
	}
}

func TestWriteFileAtomicAppliesACLBeforeWritingSecrets(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dst := filepath.Join(dir, "cred.wvd")

	var aclCalls int
	var sizeAtACL int64 = -1
	err := writeFileAtomicWithACL(dst, []byte("private-drm-key"), 0o600, func(tmpPath string) error {
		aclCalls++
		info, err := os.Stat(tmpPath)
		if err != nil {
			return err
		}
		sizeAtACL = info.Size()
		return nil
	})
	if err != nil {
		t.Fatalf("writeFileAtomicWithACL: %v", err)
	}
	if aclCalls != 1 || sizeAtACL != 0 {
		t.Fatalf("aclCalls=%d sizeAtACL=%d, want 1 and 0 (must restrict ACL before writing bytes)", aclCalls, sizeAtACL)
	}

	// ACL failure must abort before writing or replacing target and remove temp file.
	aclErr := errors.New("acl failed")
	if err := writeFileAtomicWithACL(dst, []byte("new-secret"), 0o600, func(string) error { return aclErr }); !errors.Is(err, aclErr) {
		t.Fatalf("writeFileAtomicWithACL err = %v, want %v", err, aclErr)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "private-drm-key" {
		t.Fatalf("target changed on ACL failure: %q, %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected only target file in dir after ACL failure, got %v (%v)", entries, err)
	}
}
