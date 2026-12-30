package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
)

// TestToastA11yRoleStatusAnnounceAndHoverPause verifies custom toast
// accessibility and pause semantics:
//   - the toast container exposes RoleStatus with the active message label;
//   - new/changed visible notices announce once (never spamming on re-sync,
//     re-frame, or dock toggles, and never double-announcing under a screen
//     reader);
//   - hovering the toast or focusing its action button pauses the 4s
//     auto-dismiss countdown until pointer leave / blur.
func TestToastA11yRoleStatusAnnounceAndHoverPause(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.UseScreenReader()
	tt.Frame()
	_ = tt.Announcements()

	now := func() time.Time { return a.uiCtx().Now() }
	a.Store.SetClock(now)
	defer a.Store.SetClock(time.Now)

	// 1. Notice mounts with RoleStatus and announces exactly once.
	a.Store.ShowNotice("Copied link", false)
	a.SyncStore()
	tt.Frame()

	status, ok := tt.AccessByRole(ui.RoleStatus, "Copied link")
	if !ok {
		t.Fatalf("expected RoleStatus toast labeled %q; access=%+v", "Copied link", tt.AccessAll())
	}
	if got := tt.Announcements(); !slices.Equal(got, []string{"Copied link"}) {
		t.Fatalf("initial toast announcements = %q, want [\"Copied link\"]", got)
	}

	// Repeated Sync/Frame calls and dock layout changes must NOT re-announce.
	for range 3 {
		a.Sync()
		tt.Frame()
	}
	if got := tt.Announcements(); len(got) != 0 {
		t.Fatalf("unexpected duplicate announcements on re-sync/frame: %q", got)
	}

	// 2. Hovering after 2s pauses the 4s auto-dismiss timer indefinitely.
	tt.Advance(2 * time.Second)
	if !tt.HasText("Copied link") {
		t.Fatal("toast disappeared before 4s")
	}
	tt.MoveTo(status.Bounds.Center())
	tt.Frame()
	tt.Advance(10 * time.Second)
	if !tt.HasText("Copied link") {
		t.Fatal("hovered toast dismissed while pointer remained on it")
	}
	if got := tt.Announcements(); len(got) != 0 {
		t.Fatalf("unexpected announcements while hovered: %q", got)
	}

	// Moving pointer off resumes the remaining ~2s countdown.
	tt.MoveTo(ui.Point{X: 5, Y: 5})
	tt.Frame()
	tt.Advance(1500 * time.Millisecond)
	if !tt.HasText("Copied link") {
		t.Fatal("toast dismissed before remaining hover-paused TTL elapsed")
	}
	tt.Advance(600 * time.Millisecond)
	if tt.HasText("Copied link") {
		t.Fatal("toast stayed visible after remaining TTL elapsed post-hover")
	}

	// 3. Re-showing the same notice text after dismissal announces once again,
	// and replacing it with a distinct notice announces the replacement once
	// (no double announcement from RoleStatus live-region + c.Announce).
	a.Store.ShowNotice("Copied link", false)
	a.SyncStore()
	tt.Frame()
	if got := tt.Announcements(); !slices.Equal(got, []string{"Copied link"}) {
		t.Fatalf("re-shown toast announcements = %q, want [\"Copied link\"]", got)
	}

	a.Store.ShowNotice("Saved rule", false)
	a.SyncStore()
	tt.Frame()
	if _, ok := tt.AccessByRole(ui.RoleStatus, "Saved rule"); !ok {
		t.Fatal("replacement toast missing updated RoleStatus label")
	}
	if got := tt.Announcements(); !slices.Equal(got, []string{"Saved rule"}) {
		t.Fatalf("replacement toast announcements = %q, want [\"Saved rule\"]", got)
	}

	// 4. Focusing the Log in action button on an account-error toast pauses
	// auto-dismiss until focus leaves the toast.
	a.Store.Notice = store.Notice{
		Text:    "Sign in required",
		Error:   true,
		Kind:    store.NoticeError,
		ErrKind: store.ErrKindAccount,
		At:      now(),
	}
	a.Sync()
	tt.Frame()
	if got := tt.Announcements(); !slices.Equal(got, []string{"Sign in required"}) {
		t.Fatalf("account-error toast announcements = %q, want [\"Sign in required\"]", got)
	}
	if err := tt.Focus(locales.ActionLogIn()); err != nil {
		t.Fatalf("focus toast action button: %v", err)
	}
	tt.Frame()
	tt.Advance(10 * time.Second)
	if !tt.HasText("Sign in required") {
		t.Fatal("account-error toast dismissed while Log in button held focus")
	}
	// Move focus back to the main UI so the toast resumes and dismisses.
	if err := tt.Focus(locales.NavQueue()); err != nil {
		t.Fatalf("move focus off toast: %v", err)
	}
	tt.Frame()
	tt.Advance(4100 * time.Millisecond)
	if tt.HasText("Sign in required") {
		t.Fatal("account-error toast stayed visible after focus left")
	}

	assertZeroDiagnostics(t, tt, "toast-a11y")
}

// TestToastA11yLocaleSwitchAnnouncements verifies that static notices clear
// permanently on locale switch without stale announcements, while
// Format-backed notices re-translate their RoleStatus label live without spam.
func TestToastA11yLocaleSwitchAnnouncements(t *testing.T) {
	// Serial: SetLocale overrides process-wide catalog state.
	a, _ := newTestApp(remoteSettings())
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	defer tt.SetLocale("")

	tt.UseScreenReader()
	tt.SetLocale("zh-Hans")
	tt.Frame()
	_ = tt.Announcements()

	// Static notice announces once in zh-Hans, then clears silently on switch.
	a.Store.ShowNotice("仅中文旧提示", false)
	a.SyncStore()
	tt.Frame()
	if got := tt.Announcements(); !slices.Equal(got, []string{"仅中文旧提示"}) {
		t.Fatalf("static zh-Hans toast announcements = %q, want [\"仅中文旧提示\"]", got)
	}
	tt.SetLocale("ja")
	tt.Frame()
	tt.SetLocale("zh-Hans")
	tt.Frame()
	if got := tt.Announcements(); len(got) != 0 {
		t.Fatalf("locale switch emitted stale static toast announcements: %q", got)
	}

	// Format-backed notice updates RoleStatus label live and announces translated
	// text once per locale without repeating on re-sync.
	a.Store.Notice = store.Notice{
		Text:   locales.StoreSyncingLibrary(),
		Format: locales.StoreSyncingLibrary,
		Locale: "zh-Hans",
		Kind:   store.NoticePending,
		At:     a.uiCtx().Now(),
	}
	bumpSignal(a.sig.revNotice)
	tt.Frame()
	zhText := locales.StoreSyncingLibrary()
	if _, ok := tt.AccessByRole(ui.RoleStatus, zhText); !ok {
		t.Fatalf("Format-backed toast missing RoleStatus %q", zhText)
	}
	if got := tt.Announcements(); !slices.Equal(got, []string{zhText}) {
		t.Fatalf("zh-Hans Format toast announcements = %q, want [%q]", got, zhText)
	}

	tt.SetLocale("ja")
	tt.Frame()
	jaText := locales.StoreSyncingLibrary()
	if _, ok := tt.AccessByRole(ui.RoleStatus, jaText); !ok {
		t.Fatalf("re-translated toast missing RoleStatus %q", jaText)
	}
	if got := tt.Announcements(); !slices.Equal(got, []string{jaText}) {
		t.Fatalf("ja Format toast announcements = %q, want [%q]", got, jaText)
	}
	a.Sync()
	tt.Frame()
	if got := tt.Announcements(); len(got) != 0 {
		t.Fatalf("unexpected duplicate announcement after re-sync in ja: %q", got)
	}

	assertZeroDiagnostics(t, tt, "toast-a11y-locale")
}
