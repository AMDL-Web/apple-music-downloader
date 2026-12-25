package usertoken

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A token given for the implicit account before the wrapper listed any
// serves the accounts discovered later, until one has its own.
func TestImplicitGivenTokenServesDiscoveredAccounts(t *testing.T) {
	t.Parallel()
	given, own := strings.Repeat("G", 100), strings.Repeat("O", 100)
	p := reading("")
	if err := p.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.SetManual(implicitID, given, ManualFallback); err != nil {
		t.Fatal(err)
	}
	p.SetAccounts([]Account{{ID: "us-id", Region: "us", Active: true}, {ID: "jp-id", Region: "jp", Position: 1, Active: true}})
	if got := p.TokenFor(cfg0(), "us"); got.Value != given || got.Source != SourceManual || got.Account != "us-id" {
		t.Fatalf("us = {%d bytes, %q, %q}", len(got.Value), got.Source, got.Account)
	}
	if _, err := p.SetManual("jp-id", own, ManualFallback); err != nil {
		t.Fatal(err)
	}
	if got := p.TokenFor(cfg0(), "jp"); got.Value != own {
		t.Fatal("an account's own given token does not win over the implicit one's")
	}
	// The wrapper's token still wins over a fallback.
	q := reading(wrapperTok)
	if err := q.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := q.SetManual(implicitID, given, ManualFallback); err != nil {
		t.Fatal(err)
	}
	if got := q.Account(cfg0(), "us-id"); got.Value != wrapperTok {
		t.Fatal("a fallback given token beat the wrapper's")
	}
}

func TestTokenStoreSaveJSONAppliesACLBeforeWritingToken(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "usertoken")
	ts := tokenStore{dir: dir}

	var aclCalls int
	var sizeAtACL int64 = -1
	if err := ts.saveJSONWithACL(map[string]string{"token": "secret-mut"}, func(tmpPath string) error {
		aclCalls++
		info, err := os.Stat(tmpPath)
		if err != nil {
			return err
		}
		sizeAtACL = info.Size()
		return nil
	}); err != nil {
		t.Fatalf("saveJSONWithACL: %v", err)
	}
	if aclCalls != 1 || sizeAtACL != 0 {
		t.Fatalf("aclCalls=%d sizeAtACL=%d, want 1 and 0 (must restrict ACL before writing bytes)", aclCalls, sizeAtACL)
	}

	aclErr := errors.New("acl failed")
	if err := ts.saveJSONWithACL(map[string]string{"token": "new-secret"}, func(string) error { return aclErr }); !errors.Is(err, aclErr) {
		t.Fatalf("saveJSONWithACL err = %v, want %v", err, aclErr)
	}
	raw, err := os.ReadFile(ts.path())
	if err != nil || !strings.Contains(string(raw), "secret-mut") {
		t.Fatalf("token file modified on ACL failure: %q, %v", raw, err)
	}
}
