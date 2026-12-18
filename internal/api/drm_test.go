package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/binary"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/widevine"

	"amdl/internal/client"
	"amdl/internal/drm"
)

func testWVDBlob(t *testing.T, secLevel uint8, systemID uint32) []byte {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	privDER := x509.MarshalPKCS1PrivateKey(priv)
	pubDER := x509.MarshalPKCS1PublicKey(&priv.PublicKey)

	varint := func(v uint64) []byte {
		var b [10]byte
		return b[:binary.PutUvarint(b[:], v)]
	}
	fVar := func(num, v uint64) []byte { return append(varint((num<<3)|0), varint(v)...) }
	fBytes := func(num uint64, b []byte) []byte {
		out := append(varint((num<<3)|2), varint(uint64(len(b)))...)
		return append(out, b...)
	}

	var cert []byte
	cert = append(cert, fVar(1, 2)...)
	cert = append(cert, fBytes(4, pubDER)...)
	cert = append(cert, fVar(5, uint64(systemID))...)
	signed := append(fBytes(1, cert), fBytes(2, bytes.Repeat([]byte{0xbb}, 32))...)
	cid := append(fVar(1, 1), fBytes(2, signed)...)

	out := make([]byte, 0, 11+len(privDER)+len(cid))
	out = append(out, 'W', 'V', 'D', 2, widevine.DeviceTypeAndroid, secLevel, 0)
	out = binary.BigEndian.AppendUint16(out, uint16(len(privDER)))
	out = append(out, privDER...)
	out = binary.BigEndian.AppendUint16(out, uint16(len(cid)))
	out = append(out, cid...)
	return out
}

func TestDRMCredentialsClientRoundTrip(t *testing.T) {
	t.Parallel()
	drmStore := drm.NewMemoryStore(nil)
	ts := httptest.NewServer(newServer(t, Deps{DRM: drmStore}).Routes())
	t.Cleanup(ts.Close)

	c, err := client.New(ts.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	ctx := context.Background()

	snap, err := c.DRMCredentials(ctx)
	if err != nil {
		t.Fatalf("DRMCredentials: %v", err)
	}
	if snap.MaxCredentials != drm.MaxCredentials || len(snap.Credentials) != 0 || snap.Capabilities.HasEnabled {
		t.Fatalf("unexpected initial snapshot: %+v", snap)
	}

	blobL3 := testWVDBlob(t, widevine.SecurityLevelL3, 4464)
	c1, err := c.ImportDRMCredential(ctx, "l3.wvd", blobL3, false)
	if err != nil {
		t.Fatalf("ImportDRMCredential L3: %v", err)
	}
	c2, err := c.ImportDRMCredential(ctx, "l1.wvd", testWVDBlob(t, widevine.SecurityLevelL1, 22584), false)
	if err != nil {
		t.Fatalf("ImportDRMCredential L1: %v", err)
	}

	// Duplicate returns 409 drm_credential_duplicate.
	var apiErr *client.APIError
	if _, err := c.ImportDRMCredential(ctx, "l3-dup.wvd", blobL3, false); !errors.As(err, &apiErr) || apiErr.Status != 409 {
		t.Fatalf("expected 409 for duplicate credential, got %v", err)
	}

	// Reorder: enable only c2, moving c1 to Not used.
	snap, err = c.ReorderDRMCredentials(ctx, []string{c2.ID})
	if err != nil {
		t.Fatalf("ReorderDRMCredentials: %v", err)
	}
	if !snap.Capabilities.HasEnabled || !snap.Capabilities.Can4K || snap.Capabilities.EnabledCount != 1 {
		t.Fatalf("unexpected capabilities after reorder: %+v", snap.Capabilities)
	}
	if snap.Credentials[0].ID != c2.ID || !snap.Credentials[0].Enabled {
		t.Fatalf("expected c2 first and enabled: %+v", snap.Credentials)
	}

	// Verify single & verify all without logged-in account stay local_ok.
	v, err := c.VerifyDRMCredential(ctx, c2.ID)
	if err != nil {
		t.Fatalf("VerifyDRMCredential: %v", err)
	}
	if v.Status != drm.StatusLocalOK {
		t.Fatalf("expected local_ok without account, got %s", v.Status)
	}
	if _, err := c.VerifyAllDRMCredentials(ctx); err != nil {
		t.Fatalf("VerifyAllDRMCredentials: %v", err)
	}

	// Invalid payload returns 400 invalid_request.
	if _, err := c.ImportDRMCredential(ctx, "bad.prd", []byte("garbage"), false); !errors.As(err, &apiErr) || apiErr.Status != 400 {
		t.Fatalf("expected 400 for invalid blob, got %v", err)
	}

	if err := c.DeleteDRMCredential(ctx, c1.ID); err != nil {
		t.Fatalf("DeleteDRMCredential: %v", err)
	}
	if err := c.DeleteDRMCredential(ctx, c1.ID); !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Fatalf("expected 404 deleting removed id, got %v", err)
	}
}
