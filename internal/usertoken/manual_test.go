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

func TestTokenStoreSaveJSONCreatesPrivateTempAtomically(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "usertoken")
	ts := tokenStore{dir: dir}

	var createCalls int
	if err := ts.saveJSONWithCreate(map[string]string{"token": "secret-mut"}, func(d, pattern string) (*os.File, error) {
		createCalls++
		return os.CreateTemp(d, pattern)
	}); err != nil {
		t.Fatalf("saveJSONWithCreate: %v", err)
	}
	if createCalls != 1 {
		t.Fatalf("createCalls = %d, want 1", createCalls)
	}

	createErr := errors.New("create private temp failed")
	if err := ts.saveJSONWithCreate(map[string]string{"token": "new-secret"}, func(string, string) (*os.File, error) {
		return nil, createErr
	}); !errors.Is(err, createErr) {
		t.Fatalf("saveJSONWithCreate err = %v, want %v", err, createErr)
	}
	raw, err := os.ReadFile(ts.path())
	if err != nil || !strings.Contains(string(raw), "secret-mut") {
		t.Fatalf("token file modified on private temp failure: %q, %v", raw, err)
	}
}
