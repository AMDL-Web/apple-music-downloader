package accounts

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

type fakeWrapper struct {
	status    wrapper.Status
	err       error
	loggedOut []string
	logoutErr error
	orders    [][]string
	excluded  [][]string
}

func (f *fakeWrapper) Status(context.Context) (wrapper.Status, error) { return f.status, f.err }

func (f *fakeWrapper) LogoutAccount(_ context.Context, id string) error {
	f.loggedOut = append(f.loggedOut, id)
	return f.logoutErr
}

func (f *fakeWrapper) SetAccountOrder(ids []string) {
	f.orders = append(f.orders, append([]string(nil), ids...))
}

func (f *fakeWrapper) SetSchedulingExcluded(ids []string) {
	f.excluded = append(f.excluded, append([]string(nil), ids...))
}

func newService(t *testing.T, w *fakeWrapper, cfg config.Config) (*Service, *db.Store, *usertoken.Provider) {
	t.Helper()
	store := dbtest.Open(t)
	tokens := usertoken.NewReading(func(id string) (string, error) { return strings.Repeat("T", 100), nil })
	return New(store, w, tokens, func() config.Config { return cfg }, slog.Default()), store, tokens
}

func manager(instances ...wrapper.Instance) wrapper.Status {
	regions := []string{}
	for _, in := range instances {
		regions = append(regions, in.Region)
	}
	return wrapper.Status{Ready: true, LoggedIn: len(regions) > 0, Regions: regions, LoginSupported: true, Listed: true, Instances: instances}
}

// A wrapper-manager's instances become accounts; the first adopts the old
// library state with library_sync as configured, later ones start off; one
// that goes away is missing, and the token provider follows.
func TestDiscoveryOfAManager(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.LibrarySync.Enabled = true
	w := &fakeWrapper{status: manager(wrapper.Instance{ID: "us-id", Region: "us", Name: "u@icloud.com", Ready: true})}
	s, store, tokens := newService(t, w, cfg)
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	w.status = manager(wrapper.Instance{ID: "us-id", Region: "us"}, wrapper.Instance{ID: "jp-id", Region: "jp", Name: "j@icloud.com"})
	changed := 0
	s.OnChange(func() { changed++ })
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	list, _ := store.ListAccounts(ctx)
	if len(list) != 2 || !list[0].LibrarySync || !list[0].AppleLibrary || list[0].Name != "u@icloud.com" ||
		list[1].ID != "jp-id" || list[1].LibrarySync || !list[1].AppleLibrary {
		t.Fatalf("accounts = %+v", list)
	}
	if changed != 1 || !tokens.Serves("jp") || tokens.DefaultAccount() != "us-id" {
		t.Fatalf("changed %d, serves jp %v, default %q", changed, tokens.Serves("jp"), tokens.DefaultAccount())
	}
	w.status = manager(wrapper.Instance{ID: "us-id", Region: "us"})
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if a, _ := store.GetAccount(ctx, "jp-id"); a.State != domain.AccountMissing || tokens.Serves("jp") {
		t.Fatalf("jp after it went = %+v, serves %v", a, tokens.Serves("jp"))
	}
	// A wrapper that does not answer, or is still restoring, changes nothing.
	for _, st := range []struct {
		status wrapper.Status
		err    error
	}{{err: errors.New("offline")}, {status: wrapper.Status{Ready: false, Listed: true, Instances: []wrapper.Instance{}}}} {
		w.status, w.err = st.status, st.err
		if err := s.Discover(ctx); err == nil {
			t.Fatal("a discovery that could not read the accounts succeeded")
		}
		if a, _ := store.GetAccount(ctx, "us-id"); a.State != domain.AccountActive {
			t.Fatalf("us went %s", a.State)
		}
	}
}

// A bare wrapper-lite holds the implicit account while it reports a region.
func TestDiscoveryOfTheImplicitAccount(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	w := &fakeWrapper{status: wrapper.Status{Ready: true, LoggedIn: true, Regions: []string{"cn"}, Name: "me@icloud.com"}}
	s, store, _ := newService(t, w, cfg)
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	a, err := store.GetAccount(ctx, domain.ImplicitAccountID)
	if err != nil || a.Region != "cn" || a.Name != "me@icloud.com" || a.LibrarySync || !a.AppleLibrary {
		t.Fatalf("implicit = %+v, %v", a, err)
	}
	// It cannot be logged out from amdl while the wrapper holds it.
	if _, err := s.Delete(ctx, domain.ImplicitAccountID); !errors.Is(err, ErrLogoutUnsupported) {
		t.Fatalf("delete = %v", err)
	}
	w.status = wrapper.Status{Ready: true, Regions: []string{}}
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if a, _ := store.GetAccount(ctx, domain.ImplicitAccountID); a.State != domain.AccountMissing {
		t.Fatalf("logged-out lite: %+v", a)
	}
	if out, err := s.Delete(ctx, domain.ImplicitAccountID); err != nil || out {
		t.Fatalf("delete a missing account = %v, %v", out, err)
	}
}

// A wrapper that lists no instances and reports no region holds no account.
func TestDiscoveryWithoutInstancesOrRegionsFindsNoAccount(t *testing.T) {
	t.Parallel()
	w := &fakeWrapper{status: wrapper.Status{Ready: true}}
	s, store, _ := newService(t, w, config.Default())
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if list, err := store.ListAccounts(ctx); err != nil || len(list) != 0 {
		t.Fatalf("accounts = %+v, %v; want none", list, err)
	}
}

// Deleting logs the account out by id and removes its row; a wrapper that no
// longer knows it does not stop the delete.
func TestDelete(t *testing.T) {
	t.Parallel()
	w := &fakeWrapper{status: manager(wrapper.Instance{ID: "a", Region: "us"}, wrapper.Instance{ID: "b", Region: "jp"})}
	s, store, tokens := newService(t, w, config.Default())
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := s.Delete(ctx, "a"); err != nil || !out {
		t.Fatalf("delete a = %v, %v", out, err)
	}
	w.logoutErr = wrapper.ErrAccountNotFound
	if out, err := s.Delete(ctx, "b"); err != nil || out {
		t.Fatalf("delete b = %v, %v", out, err)
	}
	if list, _ := store.ListAccounts(ctx); len(list) != 0 || len(w.loggedOut) != 2 || w.loggedOut[0] != "a" {
		t.Fatalf("after deletes: %v, logged out %v", list, w.loggedOut)
	}
	if tokens.Serves("jp") {
		t.Fatal("a deleted account still serves its storefront")
	}
	w.logoutErr = errors.New("boom")
	if _, err := s.Delete(ctx, "a"); !errors.Is(err, db.ErrAccountNotFound) {
		t.Fatalf("delete gone = %v", err)
	}
}

// An instance the manager stopped routing to, ready false and its region
// dropped, keeps its account and region and says it needs to log in, and
// the change is heard; logged in again, it no longer does.
func TestAnAccountWhoseSessionWentNeedsLogin(t *testing.T) {
	t.Parallel()
	cn := wrapper.Instance{ID: "cn-id", Region: "cn", Name: "c@icloud.com", Ready: true}
	jp := wrapper.Instance{ID: "jp-id", Region: "jp", Name: "j@icloud.com", Ready: true}
	w := &fakeWrapper{status: manager(cn, jp)}
	s, _, _ := newService(t, w, config.Default())
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	changed := 0
	s.OnChange(func() { changed++ })
	gone := cn
	gone.Ready, gone.Region = false, ""
	w.status = manager(gone, jp)
	w.status.Regions = []string{"jp"}
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[0].NeedsLogin || list[0].Region != "cn" || list[0].State != domain.AccountActive || list[1].NeedsLogin {
		t.Fatalf("accounts = %+v", list)
	}
	if changed != 1 {
		t.Errorf("the session going was heard %d times, want 1", changed)
	}
	w.status = manager(cn, jp)
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.List(ctx); list[0].NeedsLogin || changed != 2 {
		t.Errorf("logged in again: %+v, heard %d", list[0], changed)
	}
}

func TestAccountOrderSyncedToWrapperOnLoadDiscoverUpdateAndDelete(t *testing.T) {
	t.Parallel()
	w := &fakeWrapper{status: manager(
		wrapper.Instance{ID: "cn-first", Region: "cn", Name: "first@example.com", Ready: true},
		wrapper.Instance{ID: "jp-mid", Region: "jp", Name: "jp@example.com", Ready: true},
		wrapper.Instance{ID: "cn-second", Region: "cn", Name: "second@example.com", Ready: true},
	)}
	s, _, _ := newService(t, w, config.Default())
	ctx := context.Background()

	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.orders) == 0 || !slices.Equal(w.orders[len(w.orders)-1], []string{"cn-first", "jp-mid", "cn-second"}) {
		t.Fatalf("after Discover orders = %v, want [cn-first jp-mid cn-second]", w.orders)
	}

	// Promoting cn-second to position 0 (default) must immediately push the new
	// priority order to the wrapper client.
	zero := 0
	if _, err := s.Update(ctx, "cn-second", db.AccountPatch{Position: &zero}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.orders[len(w.orders)-1], []string{"cn-second", "cn-first", "jp-mid"}) {
		t.Fatalf("after Update(position=0) orders = %v, want [cn-second cn-first jp-mid]", w.orders)
	}

	// Load on startup must also push the stored order before discovery runs.
	beforeLoad := len(w.orders)
	if err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.orders) != beforeLoad+1 || !slices.Equal(w.orders[len(w.orders)-1], []string{"cn-second", "cn-first", "jp-mid"}) {
		t.Fatalf("after Load orders = %v, want [cn-second cn-first jp-mid]", w.orders)
	}

	// Deleting an account must push the remaining active accounts in position order.
	if _, err := s.Delete(ctx, "cn-first"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.orders[len(w.orders)-1], []string{"cn-second", "jp-mid"}) {
		t.Fatalf("after Delete orders = %v, want [cn-second jp-mid]", w.orders)
	}
}

func TestDeviceLimitReachedPropagatesToAccountList(t *testing.T) {
	t.Parallel()
	w := &fakeWrapper{status: manager(
		wrapper.Instance{ID: "cn-1", Region: "cn", Name: "yuriik@example.com", Ready: false, DeviceLimitReached: true},
		wrapper.Instance{ID: "cn-2", Region: "cn", Name: "lyjw@example.com", Ready: true},
	)}
	s, _, _ := newService(t, w, config.Default())
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[0].DeviceLimitReached || list[0].NeedsLogin || list[1].DeviceLimitReached {
		t.Fatalf("accounts = %+v, want cn-1 DeviceLimitReached=true NeedsLogin=false", list)
	}
}

func TestEnabledMasterSwitchSyncsWrapperAndTokens(t *testing.T) {
	t.Parallel()
	w := &fakeWrapper{status: manager(
		wrapper.Instance{ID: "cn-main", Region: "cn", Name: "main@example.com", Ready: true},
		wrapper.Instance{ID: "jp-alt", Region: "jp", Name: "jp@example.com", Ready: true},
	)}
	s, _, tokens := newService(t, w, config.Default())
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if len(w.excluded) == 0 || len(w.excluded[len(w.excluded)-1]) != 0 {
		t.Fatalf("initial excluded = %v, want empty", w.excluded)
	}
	if !tokens.Serves("cn") {
		t.Fatal("initial tokens should serve cn")
	}

	off := false
	updated, err := s.Update(ctx, "cn-main", db.AccountPatch{Enabled: &off})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled {
		t.Fatalf("updated.Enabled = true, want false")
	}
	if got := w.excluded[len(w.excluded)-1]; !slices.Equal(got, []string{"cn-main"}) {
		t.Fatalf("after disable excluded = %v, want [cn-main]", got)
	}
	if got := w.orders[len(w.orders)-1]; !slices.Equal(got, []string{"jp-alt"}) {
		t.Fatalf("after disable active order = %v, want [jp-alt]", got)
	}
	if tokens.Serves("cn") {
		t.Fatal("disabled cn-main should no longer serve storefront cn in token provider")
	}

	// Re-loading from SQLite preserves the exclusion list and token state.
	if err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if got := w.excluded[len(w.excluded)-1]; !slices.Equal(got, []string{"cn-main"}) {
		t.Fatalf("after Load excluded = %v, want [cn-main]", got)
	}

	// Turning enabled back on clears the exclusion and restores cn token routing.
	on := true
	if _, err := s.Update(ctx, "cn-main", db.AccountPatch{Enabled: &on}); err != nil {
		t.Fatal(err)
	}
	if got := w.excluded[len(w.excluded)-1]; len(got) != 0 {
		t.Fatalf("after re-enable excluded = %v, want empty", got)
	}
	if !tokens.Serves("cn") {
		t.Fatal("re-enabled cn-main should serve storefront cn again")
	}
}

func TestDisablingAccountStopsManualUseAndPendingPass(t *testing.T) {
	t.Parallel()
	p := usertoken.New()
	if err := p.LoadManual(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	a := domain.Account{ID: "one", Enabled: true, Region: "jp", State: domain.AccountActive}
	update := func() { p.SetAccounts(providerAccounts([]domain.Account{a})) }
	update()
	if _, err := p.SetManual(a.ID, strings.Repeat("T", 64), usertoken.ManualOverride); err != nil {
		t.Fatal(err)
	}
	pass := p.BeginPass(t.Context(), a.ID)
	if pass == nil {
		t.Fatal("no pass")
	}
	a.Enabled = false
	update()
	if pass.Current() || pass.Reject() || p.OptionalPass(t.Context(), a.ID) != nil || p.TokenFor(config.Config{}, "jp").Value != "" {
		t.Fatal("disabled account still usable")
	}
	if tok, known := p.Snapshot(a.ID); !known || tok.Value != "" {
		t.Fatal("disabled override still advertised")
	}
	a.Enabled = true
	update()
	if p.TokenFor(config.Config{}, "jp").Source != usertoken.SourceManual {
		t.Fatal("switching off lost the manual configuration")
	}
}

func TestDiscoverNotifiesOnRemoteWrapperStorefrontChange(t *testing.T) {
	t.Parallel()
	st := manager(wrapper.Instance{ID: "us-1", Region: "us", Name: "us@example.com", Ready: true})
	st.Remote = &wrapper.RemoteStatus{Active: true, Ready: true, Regions: []string{"us"}}
	w := &fakeWrapper{status: st}
	s, _, _ := newService(t, w, config.Default())
	changes := 0
	s.OnChange(func() { changes++ })
	ctx := context.Background()
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if changes != 1 {
		t.Fatalf("initial Discover OnChange count = %d, want 1", changes)
	}
	// Unchanged remote regions emit no duplicate notification.
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if changes != 1 {
		t.Fatalf("repeat unchanged Discover OnChange count = %d, want 1", changes)
	}
	// Remote wrapper gains a storefront without local account changes -> must notify.
	w.status.Remote = &wrapper.RemoteStatus{Active: true, Ready: true, Regions: []string{"us", "jp"}}
	if err := s.Discover(ctx); err != nil {
		t.Fatal(err)
	}
	if changes != 2 {
		t.Fatalf("remote storefront expansion OnChange count = %d, want 2", changes)
	}
}
