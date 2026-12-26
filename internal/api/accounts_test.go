package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"amdl/internal/wrapper"
)

func TestAccountRoutes(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{statusResult: wrapper.Status{Ready: true, Listed: true, LoginSupported: true,
		Instances: []wrapper.Instance{{ID: "us-id", Region: "us", Name: "u@icloud.com"}, {ID: "jp-id", Region: "jp", Name: "j@icloud.com"}}}}
	calls := 0
	tokens := usertoken.New()
	tokens.UseNative(usertoken.NativeSource{Fetch: func(_ context.Context, id string, _ bool) (wrapper.TokenReply, error) {
		calls++
		return wrapper.TokenReply{MusicToken: strings.Repeat("A", 96) + id[:2] + "zz"}, nil
	}})
	sync := &fakeLibrarySync{}
	server := newServer(t, Deps{Wrapper: fake, Tokens: tokens, LibrarySync: sync})
	if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
		Seen: []db.SeenAccount{{ID: "us-id", Name: "u@icloud.com", Region: "us"}, {ID: "jp-id", Name: "j@icloud.com", Region: "jp"}}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()

	got := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.Bytes())
	list := got["accounts"].([]any)
	first, second := list[0].(map[string]any), list[1].(map[string]any)
	if len(list) != 2 || first["id"] != "us-id" || first["default"] != true || first["name"] != "u@icloud.com" ||
		first["media_user_token"] != nil || second["media_user_token"] != nil || calls != 0 || second["default"] != false || second["state"] != "active" {
		t.Fatalf("accounts = %v", got)
	}
	if strings.Contains(requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.String(), strings.Repeat("A", 16)) {
		t.Fatal("the account list carries a token")
	}

	source := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/us-id/media-user-token", "").Body.Bytes())
	if source["source"] != "wrapper" || calls != 1 {
		t.Fatalf("detail = %v, calls %d", source, calls)
	}
	warm := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.Bytes())["accounts"].([]any)
	if warm[0].(map[string]any)["media_user_token"].(map[string]any)["source"] != "wrapper" || warm[1].(map[string]any)["media_user_token"] != nil || calls != 1 {
		t.Fatalf("warm snapshot %v, calls %d", warm, calls)
	}

	recorder := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/jp-id", `{"library_sync":true,"apple_library":true,"position":0}`)
	got = decodeBody(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["default"] != true || got["library_sync"] != true || got["apple_library"] != true {
		t.Fatalf("patch = %d %v", recorder.Code, got)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/jp-id", `{}`), http.StatusBadRequest, CodeInvalidRequest)
	assertErrorCode(t, requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/jp-id", `{"position":-1}`), http.StatusBadRequest, CodeInvalidRequest)
	assertErrorCode(t, requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/nope", `{"library_sync":true}`), http.StatusNotFound, CodeAccountNotFound)

	recorder = requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/us-id", "")
	got = decodeBody(t, recorder.Body.Bytes())
	if recorder.Code != http.StatusOK || got["deleted"] != "us-id" || got["logged_out"] != true {
		t.Fatalf("delete = %d %v", recorder.Code, got)
	}
	if len(fake.loggedOutIDs) != 1 || fake.loggedOutIDs[0] != "us-id" || len(sync.forgotten) != 1 {
		t.Fatalf("logged out %v, forgotten %v", fake.loggedOutIDs, sync.forgotten)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/us-id", ""), http.StatusNotFound, CodeAccountNotFound)

	// Logout by account id.
	recorder = requestJSON(t, handler, http.MethodPost, "/api/v1/wrapper/logout", `{"account_id":"jp-id"}`)
	if got := decodeBody(t, recorder.Body.Bytes()); recorder.Code != http.StatusOK || got["account_id"] != "jp-id" {
		t.Fatalf("logout = %d %v", recorder.Code, got)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodPost, "/api/v1/wrapper/logout", `{"account_id":"a","username":"b"}`), http.StatusBadRequest, CodeInvalidRequest)

	fake.startErr = wrapper.ErrAccountLimit
	assertErrorCode(t, requestJSON(t, handler, http.MethodPost, "/api/v1/wrapper/login", `{"username":"x","password":"y"}`), http.StatusConflict, CodeAccountLimit)
}

func TestAccountTokenRoutes(t *testing.T) {
	t.Parallel()
	wrapperTok, given := strings.Repeat("W", 100), strings.Repeat("G", 100)
	// The wrapper has a token for us-id and none for jp-id.
	tokens := usertoken.NewReading(func(id string) (string, error) {
		if id == "us-id" {
			return wrapperTok, nil
		}
		return "", nil
	})
	dir := t.TempDir()
	if err := tokens.LoadManual(dir); err != nil {
		t.Fatal(err)
	}
	server := newServer(t, Deps{Wrapper: &fakeWrapperService{}, Tokens: tokens, LibrarySync: &fakeLibrarySync{}})
	if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
		Seen: []db.SeenAccount{{ID: "us-id", Region: "us"}, {ID: "jp-id", Region: "jp"}}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()
	source := func(rec map[string]any) string { return rec["media_user_token"].(map[string]any)["source"].(string) }

	// Fallback fills in for the wrapper and loses to it.
	for _, id := range []string{"us-id", "jp-id"} {
		rec := requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/"+id+"/media-user-token", `{"token":" `+given+` "}`)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), given) {
			t.Fatalf("put %s = %d %s", id, rec.Code, rec.Body)
		}
	}
	cfg := server.currentConfig()
	if got := tokens.Account(cfg, "us-id"); got.Value != wrapperTok || got.Source != usertoken.SourceWrapper {
		t.Fatalf("us-id fallback = %q", got.Source)
	}
	if got := tokens.Account(cfg, "jp-id"); got.Value != given || got.Source != usertoken.SourceManual {
		t.Fatalf("jp-id fallback = %q", got.Source)
	}

	// Override wins over the wrapper.
	got := decodeBody(t, requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/us-id/media-user-token", `{"token":"`+given+`","mode":"override"}`).Body.Bytes())
	if source(got) != "manual" || got["media_user_token"].(map[string]any)["manual"].(map[string]any)["mode"] != "override" {
		t.Fatalf("override = %v", got)
	}
	tokens.NoteRejected(given)
	if m, _ := tokens.ManualFor("us-id"); !m.Rejected {
		t.Fatal("a refused given token is not marked")
	}

	// A restart loads what was given.
	reloaded := usertoken.New()
	if err := reloaded.LoadManual(dir); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Account(cfg, "us-id"); got.Value != given || got.Source != usertoken.SourceManual {
		t.Fatalf("reloaded = %q", got.Source)
	}

	got = decodeBody(t, requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/us-id/media-user-token", "").Body.Bytes())
	if source(got) != "wrapper" || got["media_user_token"].(map[string]any)["manual"] != nil {
		t.Fatalf("delete = %v", got)
	}
	got = decodeBody(t, requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/jp-id/media-user-token", "").Body.Bytes())
	if source(got) != "none" {
		t.Fatalf("delete jp = %v", got)
	}

	assertErrorCode(t, requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/jp-id/media-user-token", `{"token":"short"}`), http.StatusBadRequest, CodeInvalidRequest)
	assertErrorCode(t, requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/jp-id/media-user-token", `{"token":"`+given+`","mode":"x"}`), http.StatusBadRequest, CodeInvalidRequest)
	assertErrorCode(t, requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/nope/media-user-token", `{"token":"`+given+`"}`), http.StatusNotFound, CodeAccountNotFound)
	// The implicit account takes a token before the wrapper lists it.
	if rec := requestJSON(t, handler, http.MethodPut, "/api/v1/accounts/wrapper/media-user-token", `{"token":"`+given+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("put wrapper = %d %s", rec.Code, rec.Body)
	}
	got = decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/wrapper/media-user-token", "").Body.Bytes())
	if got["source"] != "manual" || got["manual"].(map[string]any)["mode"] != "fallback" {
		t.Fatalf("get wrapper = %v", got)
	}
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/nope/media-user-token", ""), http.StatusNotFound, CodeAccountNotFound)
	// jp-id has none of its own, so it uses wrapper's and says so.
	got = decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/jp-id/media-user-token", "").Body.Bytes())
	if got["source"] != "manual" || got["manual"].(map[string]any)["account"] != "wrapper" {
		t.Fatalf("jp-id inheriting = %v", got)
	}
}

type fakeNativeWrapper struct {
	*fakeWrapperService
	sub       amcore.SubscriptionStatus
	subErr    error
	slots     *amcore.DeviceSlotList
	slotsErr  error
	removeErr error
	removed   []string
}

func (f *fakeNativeWrapper) SubscriptionStatus(_ context.Context, _ string) (amcore.SubscriptionStatus, error) {
	return f.sub, f.subErr
}

func (f *fakeNativeWrapper) ListDeviceSlots(_ context.Context, _ string) (*amcore.DeviceSlotList, error) {
	return f.slots, f.slotsErr
}

func (f *fakeNativeWrapper) RemoveDeviceSlot(_ context.Context, _, guid string) error {
	if f.removeErr != nil {
		return f.removeErr
	}
	f.removed = append(f.removed, guid)
	return nil
}

func TestAccountSubscriptionAndDeviceSlots(t *testing.T) {
	t.Parallel()
	active := true
	exp := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	fw := &fakeNativeWrapper{
		fakeWrapperService: &fakeWrapperService{
			statusResult: wrapper.Status{
				Ready:          true,
				Listed:         true,
				LoginSupported: true,
				Instances:      []wrapper.Instance{{ID: "us-id", Region: "us", Name: "u@icloud.com", Ready: true}},
			},
		},
		sub: amcore.SubscriptionStatus{
			Active:    &active,
			State:     "active",
			ExpiresAt: &exp,
		},
		slots: &amcore.DeviceSlotList{
			Endpoint:       "https://buy.itunes.apple.com/account/v1/devices/manageDevicesSlotInfo",
			Total:          2,
			Limit:          10,
			RemovableCount: 1,
			LockedCount:    1,
			Slots: []amcore.DeviceSlot{
				{GUID: "guid-1", DeviceName: "My Mac", Removable: true, IsCurrentDevice: true},
				{GUID: "guid-2", DeviceName: "Old Phone", UnlinkDisabled: true, Removable: false, DaysRemaining: "42"},
			},
		},
	}
	server := newServer(t, Deps{Wrapper: fw})
	if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
		Seen: []db.SeenAccount{{ID: "us-id", Name: "u@icloud.com", Region: "us"}}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()

	sub := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/us-id/subscription", "").Body.Bytes())
	if sub["state"] != "active" || sub["active"] != true {
		t.Fatalf("subscription = %v", sub)
	}

	devs := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/us-id/devices", "").Body.Bytes())
	if int(devs["total"].(float64)) != 2 || int(devs["limit"].(float64)) != 10 {
		t.Fatalf("devices = %v", devs)
	}

	rem := decodeBody(t, requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/us-id/devices/guid-1", "").Body.Bytes())
	if rem["removed"] != "guid-1" || len(fw.removed) != 1 || fw.removed[0] != "guid-1" {
		t.Fatalf("remove = %v, removed=%v", rem, fw.removed)
	}

	fw.subErr = wrapper.ErrSessionExpired
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/us-id/subscription", ""), http.StatusUnauthorized, CodeSessionExpired)

	fw.slotsErr = wrapper.ErrDeviceLimitReached
	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/us-id/devices", ""), http.StatusConflict, CodeDeviceLimitReached)

	assertErrorCode(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/missing/devices", ""), http.StatusNotFound, CodeAccountNotFound)
}

func TestUpdateAccountEnabled(t *testing.T) {
	t.Parallel()
	server := newServer(t, Deps{})
	if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
		Seen: []db.SeenAccount{{ID: "cn-id", Name: "c@icloud.com", Region: "cn"}}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	handler := server.Routes()

	listed := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.Bytes())
	first := listed["accounts"].([]any)[0].(map[string]any)
	if first["enabled"] != true {
		t.Fatalf("initial enabled = %v, want true", first["enabled"])
	}

	rec := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/cn-id", `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH enabled=false: %d %s", rec.Code, rec.Body)
	}
	if got := decodeBody(t, rec.Body.Bytes())["enabled"]; got != false {
		t.Fatalf("patched enabled = %v, want false", got)
	}

	rec = requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/cn-id", `{"enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PATCH enabled=true: %d %s", rec.Code, rec.Body)
	}
	if got := decodeBody(t, rec.Body.Bytes())["enabled"]; got != true {
		t.Fatalf("re-enabled enabled = %v, want true", got)
	}
}

func TestUpdateAccountDisableAndReenableRestoresMediaUserToken(t *testing.T) {
	t.Parallel()
	fake := &fakeWrapperService{statusResult: wrapper.Status{
		Ready: true, Listed: true, LoginSupported: true,
		Instances: []wrapper.Instance{{ID: "us-id", Region: "us", Name: "u@icloud.com", Ready: true}},
	}}
	tokens := usertoken.New()
	t.Cleanup(tokens.Close)
	tokens.UseNative(usertoken.NativeSource{Fetch: func(_ context.Context, id string, _ bool) (wrapper.TokenReply, error) {
		return wrapper.TokenReply{MusicToken: strings.Repeat("W", 96) + id[:2] + "zz"}, nil
	}})
	server := newServer(t, Deps{Wrapper: fake, Tokens: tokens})
	if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
		Seen: []db.SeenAccount{{ID: "us-id", Name: "u@icloud.com", Region: "us"}}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Push active account into tokens provider as accounts.Service does on sync.
	tokens.SetAccounts([]usertoken.Account{{ID: "us-id", Region: "us", Active: true}})
	handler := server.Routes()

	// Warm initial token via GET /media-user-token.
	src := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts/us-id/media-user-token", "").Body.Bytes())
	if src["source"] != "wrapper" {
		t.Fatalf("initial source = %v, want wrapper", src)
	}

	// Disable account -> media_user_token.source becomes "none".
	dis := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":false}`)
	if dis.Code != http.StatusOK {
		t.Fatalf("disable = %d %s", dis.Code, dis.Body)
	}
	disTok, _ := decodeBody(t, dis.Body.Bytes())["media_user_token"].(map[string]any)
	if disTok == nil || disTok["source"] != "none" {
		t.Fatalf("disabled media_user_token = %v, want source=none", disTok)
	}

	// Re-enable account -> PATCH response immediately carries media_user_token.source == "wrapper",
	// and subsequent GET /accounts retains it (no disappearance until manual sync).
	en := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":true}`)
	if en.Code != http.StatusOK {
		t.Fatalf("re-enable = %d %s", en.Code, en.Body)
	}
	enTok, _ := decodeBody(t, en.Body.Bytes())["media_user_token"].(map[string]any)
	if enTok == nil || enTok["source"] != "wrapper" {
		t.Fatalf("re-enabled PATCH media_user_token = %v, want source=wrapper", enTok)
	}

	list := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.Bytes())["accounts"].([]any)
	first := list[0].(map[string]any)
	listTok, _ := first["media_user_token"].(map[string]any)
	if listTok == nil || listTok["source"] != "wrapper" {
		t.Fatalf("GET /accounts after re-enable media_user_token = %v, want source=wrapper", listTok)
	}
}

// R7 regression: cold cache fast warm, slow warm completion SSE broadcast, and
// disable-during-slow-warm suppression.
func TestUpdateAccountReenableWarmScenarios(t *testing.T) {
	t.Parallel()

	t.Run("cold cache fast warm returns token immediately without premature cancel", func(t *testing.T) {
		t.Parallel()
		fake := &fakeWrapperService{statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{{ID: "us-id", Region: "us", Name: "u@icloud.com", Ready: true}},
		}}
		var fetchCalls atomic.Int32
		tokens := usertoken.New()
		t.Cleanup(tokens.Close)
		tokens.UseNative(usertoken.NativeSource{Fetch: func(_ context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			fetchCalls.Add(1)
			return wrapper.TokenReply{MusicToken: strings.Repeat("C", 96) + "fast"}, nil
		}})
		server := newServer(t, Deps{Wrapper: fake, Tokens: tokens})
		if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
			Seen: []db.SeenAccount{{ID: "us-id", Name: "u@icloud.com", Region: "us"}}, Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Routes()

		// Disable while token cache is completely cold (never warmed before).
		if rec := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":false}`); rec.Code != http.StatusOK {
			t.Fatalf("disable = %d %s", rec.Code, rec.Body)
		}
		revBefore := server.hub.StateRev(domain.StateAccounts)
		// Re-enable from cold cache: PATCH must return media_user_token.source == "wrapper" immediately.
		en := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":true}`)
		if en.Code != http.StatusOK {
			t.Fatalf("enable = %d %s", en.Code, en.Body)
		}
		tok, _ := decodeBody(t, en.Body.Bytes())["media_user_token"].(map[string]any)
		if tok == nil || tok["source"] != "wrapper" {
			t.Fatalf("cold re-enable media_user_token = %v, want source=wrapper", tok)
		}
		if fetchCalls.Load() != 1 || server.hub.StateRev(domain.StateAccounts) <= revBefore {
			t.Fatalf("fetchCalls=%d rev=%d->%d", fetchCalls.Load(), revBefore, server.hub.StateRev(domain.StateAccounts))
		}
	})

	t.Run("slow warm broadcasts StateAccounts invalidation once ready", func(t *testing.T) {
		t.Parallel()
		entered := make(chan struct{})
		release := make(chan struct{})
		fake := &fakeWrapperService{statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{{ID: "us-id", Region: "us", Name: "u@icloud.com", Ready: true}},
		}}
		tokens := usertoken.New()
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
			tokens.Close()
		})
		tokens.UseNative(usertoken.NativeSource{Fetch: func(ctx context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			select {
			case <-entered:
			default:
				close(entered)
			}
			select {
			case <-release:
				return wrapper.TokenReply{MusicToken: strings.Repeat("S", 96) + "slow"}, nil
			case <-ctx.Done():
				return wrapper.TokenReply{}, ctx.Err()
			}
		}})
		server := newServer(t, Deps{Wrapper: fake, Tokens: tokens})
		server.accountEnableWait = 25 * time.Millisecond
		if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
			Seen: []db.SeenAccount{{ID: "us-id", Name: "u@icloud.com", Region: "us"}}, Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Routes()

		if rec := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":false}`); rec.Code != http.StatusOK {
			t.Fatalf("disable = %d", rec.Code)
		}
		en := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":true}`)
		if en.Code != http.StatusOK {
			t.Fatalf("slow enable = %d %s", en.Code, en.Body)
		}
		<-entered
		revAfterPatch := server.hub.StateRev(domain.StateAccounts)
		sub, unsub := server.hub.SubscribeAll()
		defer unsub()

		close(release)
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		for server.hub.StateRev(domain.StateAccounts) <= revAfterPatch {
			select {
			case <-sub:
			case <-timer.C:
				t.Fatal("timed out waiting for StateAccounts invalidation after slow token warm")
			}
		}
		list := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.Bytes())["accounts"].([]any)
		tok, _ := list[0].(map[string]any)["media_user_token"].(map[string]any)
		if tok == nil || tok["source"] != "wrapper" {
			t.Fatalf("GET /accounts after slow warm = %v, want source=wrapper", tok)
		}
	})

	t.Run("disable during slow warm suppresses stale token and notification", func(t *testing.T) {
		t.Parallel()
		entered := make(chan struct{})
		release := make(chan struct{})
		fake := &fakeWrapperService{statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{{ID: "us-id", Region: "us", Name: "u@icloud.com", Ready: true}},
		}}
		tokens := usertoken.New()
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
			tokens.Close()
		})
		tokens.UseNative(usertoken.NativeSource{Fetch: func(_ context.Context, _ string, _ bool) (wrapper.TokenReply, error) {
			select {
			case <-entered:
			default:
				close(entered)
			}
			<-release
			return wrapper.TokenReply{MusicToken: strings.Repeat("D", 96) + "late"}, nil
		}})
		server := newServer(t, Deps{Wrapper: fake, Tokens: tokens})
		server.accountEnableWait = 25 * time.Millisecond
		if _, err := server.store.SyncAccounts(context.Background(), db.AccountDiscovery{
			Seen: []db.SeenAccount{{ID: "us-id", Name: "u@icloud.com", Region: "us"}}, Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Routes()

		if rec := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":false}`); rec.Code != http.StatusOK {
			t.Fatalf("disable = %d", rec.Code)
		}
		if rec := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":true}`); rec.Code != http.StatusOK {
			t.Fatalf("enable = %d", rec.Code)
		}
		<-entered
		// Disable again while the slow fetch is still blocked.
		if rec := requestJSON(t, handler, http.MethodPatch, "/api/v1/accounts/us-id", `{"enabled":false}`); rec.Code != http.StatusOK {
			t.Fatalf("re-disable = %d", rec.Code)
		}
		close(release)
		// Wait briefly for detached fetch goroutine to finish cleanly, then check GET /accounts.
		tokens.Close()
		list := decodeBody(t, requestJSON(t, handler, http.MethodGet, "/api/v1/accounts", "").Body.Bytes())["accounts"].([]any)
		tok, _ := list[0].(map[string]any)["media_user_token"].(map[string]any)
		if tok == nil || tok["source"] != "none" {
			t.Fatalf("disabled account leaked warmed token: %v", tok)
		}
	})
}
