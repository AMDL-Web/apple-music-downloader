package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
	"amdl/internal/credstore"
)

func TestAccountCredentialProtectionReadOnlyAndLocalActions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// 1. Remote / shared backend (CanManageLocalCredentials == false) shows the
	// read-only protection status row (with no toggle) and hides local-only
	// Export/Import/Reset actions.
	aRemote, actRemote := newTestApp(remoteSettings())
	actRemote.localCreds = false
	aRemote.GoSettings("account")
	svR := &aRemote.Store.Server
	svR.Read = time.Now()
	svR.Wrapper = &client.WrapperStatus{
		Ready:          true,
		LoggedIn:       true,
		LoginSupported: true,
		Regions:        []string{"us"},
		CredentialProtection: &client.CredentialProtection{
			Mode:      string(credstore.ModeKeychainDataProtection),
			Encrypted: true,
		},
	}
	svR.Accounts = []client.Account{
		{ID: "a1", Name: "alice@example.com", Region: "us", Enabled: true, State: client.AccountActive},
	}
	ttR := ui.NewTester(aRemote.View, 1280, 800)
	defer ttR.Close()
	ttR.Frame()

	if !ttR.HasText("Credentials encrypted with macOS Keychain") {
		t.Fatalf("missing read-only credential protection status: %q", ttR.Texts())
	}
	if ttR.HasText("Import credentials…") {
		t.Fatalf("remote mode should not expose Import credentials…: %q", ttR.Texts())
	}
	if err := ttR.Click("More actions for alice@example.com · United States"); err != nil {
		t.Fatal(err)
	}
	if ttR.HasText("Export credentials…") {
		t.Fatalf("remote mode should not expose Export credentials…: %q", ttR.Texts())
	}
	ttR.Key(0, ui.KeyEscape)

	// 2. Embedded local backend (CanManageLocalCredentials == true):
	//    - Account card header exposes Import credentials… with overwrite confirmation
	//    - Account menu exposes Export credentials… with security warning confirmation
	//    - Locked account row shows Credentials locked + Reset & sign in -> confirm -> prefills login
	a, act := newTestApp(remoteSettings())
	act.localCreds = true
	a.GoSettings("account")
	sv := &a.Store.Server
	sv.Read = time.Now()
	sv.Wrapper = &client.WrapperStatus{
		Ready:          true,
		LoggedIn:       true,
		LoginSupported: true,
		Regions:        []string{"us"},
		CredentialProtection: &client.CredentialProtection{
			Mode:           string(credstore.ModeFile0600),
			Encrypted:      false,
			DegradedReason: "vault_unsupported",
		},
	}
	sv.Accounts = []client.Account{
		{ID: "a1", Name: "alice@example.com", Region: "us", Position: 0, Default: true, Enabled: true, State: client.AccountActive},
		{ID: "a2", Name: "locked@example.com", Region: "", Position: 1, Enabled: true, State: client.AccountActive, Locked: true},
	}

	var exportedSelector string
	act.exportCredsFn = func(selector, _ string, done func(string, string)) {
		exportedSelector = selector
		done("amdl-account-alice.zip", "")
	}
	overwriteRetried := false
	act.importCredsFn = func(done func(AccountImportResult)) {
		done(AccountImportResult{
			Exists: true,
			RetryOverwrite: func(next func(AccountImportResult)) {
				overwriteRetried = true
				next(AccountImportResult{AccountID: "a3", AccountName: "carol@example.com", Region: "jp"})
			},
		})
	}
	var resetSelector string
	act.resetLockedFn = func(selector string, done func(string)) {
		resetSelector = selector
		done("")
	}

	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetReduceMotion(true)
	tt.Frame()

	if !tt.HasText("Local files (0600) · system vault unavailable") {
		t.Fatalf("missing degraded protection status: %q", tt.Texts())
	}
	if !tt.HasText("Credentials locked") || !tt.HasText("Reset & sign in") {
		t.Fatalf("missing locked row status or Reset & sign in button: %q", tt.Texts())
	}

	// Export credentials flow (with security warning confirmation).
	if err := tt.Click("More actions for alice@example.com · United States"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Export credentials…"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("The ZIP contains unencrypted login credentials. Keep it private.") {
		t.Fatalf("export confirmation missing security warning: %q", tt.Texts())
	}
	if a.set.edit.confirm == nil || a.set.edit.confirm.apply == nil {
		t.Fatal("export confirmation dialog not armed")
	}
	a.set.edit.confirm.apply()
	a.set.edit.confirm = nil
	a.Sync()
	tt.Frame()
	if exportedSelector != "a1" {
		t.Fatalf("ExportAccountBundle selector = %q, want a1", exportedSelector)
	}

	// Locked account menu must hide Make default, Manage devices, Export credentials, and Remove….
	if err := tt.Click("More actions for locked@example.com"); err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"Export credentials…", "Make default", "Manage devices…", "Remove…"} {
		if tt.HasText(forbidden) {
			t.Fatalf("locked account menu unexpectedly offered %q: %q", forbidden, tt.Texts())
		}
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	// Import credentials flow (with ErrAccountExists overwrite confirmation).
	if err := tt.Click("Import credentials…"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Overwrite existing account?") {
		t.Fatalf("missing overwrite confirmation on ErrAccountExists: %q", tt.Texts())
	}
	a.set.edit.confirm.apply()
	a.set.edit.confirm = nil
	a.Sync()
	tt.Frame()
	if !overwriteRetried {
		t.Fatal("overwrite confirmation did not trigger RetryOverwrite")
	}

	// Reset & sign in flow on locked row -> confirm -> resets and opens sign-in prefilled with Apple ID.
	if err := tt.Click("Reset locked credentials for locked@example.com"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Reset credentials for locked@example.com?") {
		t.Fatalf("missing reset confirmation dialog: %q", tt.Texts())
	}
	a.set.edit.confirm.apply()
	a.set.edit.confirm = nil
	a.Sync()
	tt.Frame()
	if resetSelector != "a2" {
		t.Fatalf("ResetLockedAccount selector = %q, want a2", resetSelector)
	}
	if !a.set.login.adding || a.set.login.user != "locked@example.com" {
		t.Fatalf("after reset login form = %+v, want adding=true user=locked@example.com", a.set.login)
	}
}

func TestAccountEmptySignInShowsImportCredentialsOnlyForEmbeddedBackend(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, act := newTestApp(remoteSettings())
	act.localCreds = true
	a.GoSettings("account")
	sv := &a.Store.Server
	sv.Read = time.Now()
	sv.Wrapper = &client.WrapperStatus{Ready: true, LoggedIn: false, LoginSupported: true}
	sv.Accounts = nil

	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Import credentials…") {
		t.Fatalf("empty sign-in card missing Import credentials… for embedded backend: %q", tt.Texts())
	}
}
