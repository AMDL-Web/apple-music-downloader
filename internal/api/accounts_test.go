package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"

	"amdl/internal/accounts"
	"amdl/internal/cloudupload"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/testwait"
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

type blockingCloudProvider struct {
	cloudupload.CloudClient
	onUpload func(ctx context.Context, accountID string, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error)
}

type accountScopedCloudClient struct {
	cloudupload.CloudClient
	accountID string
	provider  *blockingCloudProvider
}

func (p *blockingCloudProvider) CloudLibrary(accountID, _ string) (cloudupload.CloudClient, error) {
	return &accountScopedCloudClient{accountID: accountID, provider: p}, nil
}

func (c *accountScopedCloudClient) ListTracks(context.Context) ([]cloudlibrary.TrackItem, uint32, error) {
	return nil, 1, nil
}
func (c *accountScopedCloudClient) ListTracksDelta(context.Context, uint32) (cloudlibrary.TrackDelta, error) {
	return cloudlibrary.TrackDelta{Revision: 1}, nil
}
func (c *accountScopedCloudClient) Upload(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
	if c.provider.onUpload != nil {
		return c.provider.onUpload(ctx, c.accountID, req)
	}
	return &cloudlibrary.UploadResult{CloudID: 88, UniversalID: "i.88", UploadedBytes: len(req.Audio)}, nil
}

func TestDeleteAccountCleansUpManagedCloudUploadsAndProtectsExternalAndConcurrent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	makeMP3 := func(title string) []byte {
		frameLen := len(title) + 1
		id3Len := 10 + frameLen
		hdr := []byte{'I', 'D', '3', 3, 0, 0, 0, 0, 0, byte(id3Len), 'T', 'I', 'T', '2', 0, 0, 0, byte(frameLen), 0, 0, 3}
		buf := append(hdr, []byte(title)...)
		payload := make([]byte, 834)
		copy(payload[0:], "\xff\xfb\x90\x00")
		copy(payload[417:], "\xff\xfb\x90\x00")
		return append(buf, payload...)
	}
	makePNG := func() []byte {
		var buf bytes.Buffer
		if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	postForm := func(handler http.Handler, accountID, filename string, audio, cover []byte) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		fw, err := w.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(audio); err != nil {
			t.Fatal(err)
		}
		if err := w.WriteField("account_id", accountID); err != nil {
			t.Fatal(err)
		}
		if len(cover) > 0 {
			cw, err := w.CreateFormFile("artwork", "cover.png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cw.Write(cover); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/cloud-library/uploads/file", &buf)
		req.Header.Set("Content-Type", w.FormDataContentType())
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	t.Run("cancelled form upload cleans staged audio and cover on delete while preserving external files and rollback safety", func(t *testing.T) {
		t.Parallel()
		tempDir := t.TempDir()
		cfg := config.Default()
		cfg.Download.TempDir = tempDir
		cfgStore := config.NewStore(cfg)
		store := openStore(t)
		fakeWrap := &fakeWrapperService{statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{
				{ID: "acc-del", Region: "us", Name: "del@icloud.com", Ready: true},
				{ID: "acc-fail", Region: "jp", Name: "fail@icloud.com", Ready: true},
			},
		}}
		tokens := usertoken.New()
		t.Cleanup(tokens.Close)
		acctSvc := accounts.New(store, fakeWrap, tokens, cfgStore.Get, quietLogger)
		cloudSvc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Accounts:     acctSvc,
			CloudClients: &blockingCloudProvider{},
			TempDir:      func() string { return tempDir },
		})
		t.Cleanup(func() { _ = cloudSvc.Close() })
		server := newServer(t, Deps{
			Config:       cfgStore,
			Store:        store,
			Wrapper:      fakeWrap,
			Tokens:       tokens,
			Accounts:     acctSvc,
			CloudLibrary: cloudSvc,
		})
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen: []db.SeenAccount{
				{ID: "acc-del", Name: "del@icloud.com", Region: "us"},
				{ID: "acc-fail", Name: "fail@icloud.com", Region: "jp"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Routes()

		// 1. Multipart form upload (audio + cover) for acc-del -> cancel -> files stay for retry.
		rec := postForm(handler, "acc-del", "form.mp3", makeMP3("Form Track"), makePNG())
		if rec.Code != http.StatusAccepted {
			t.Fatalf("form upload = %d %s", rec.Code, rec.Body.String())
		}
		var formJob cloudupload.JobDetail
		if err := json.Unmarshal(rec.Body.Bytes(), &formJob); err != nil {
			t.Fatal(err)
		}
		if rec := requestJSON(t, handler, http.MethodPost, "/api/v1/cloud-library/jobs/"+formJob.ID+"/cancel", ""); rec.Code != http.StatusOK {
			t.Fatalf("cancel form job = %d %s", rec.Code, rec.Body.String())
		}
		entriesBefore, err := os.ReadDir(tempDir)
		if err != nil || len(entriesBefore) != 2 {
			t.Fatalf("staged files after cancel = %v (err=%v), want 2 (audio + cover)", entriesBefore, err)
		}

		// 2. External file upload (CleanupPathsAfterDone=false) for acc-del -> cancel.
		extDir := t.TempDir()
		extAudio := filepath.Join(extDir, "user-track.mp3")
		extCover := filepath.Join(extDir, "user-cover.png")
		if err := os.WriteFile(extAudio, makeMP3("External Track"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(extCover, makePNG(), 0o600); err != nil {
			t.Fatal(err)
		}
		extBody, _ := json.Marshal(domain.CloudUploadRequest{
			AccountID:   "acc-del",
			Paths:       []string{extAudio},
			ArtworkPath: extCover,
		})
		extRec := requestJSON(t, handler, http.MethodPost, "/api/v1/cloud-library/uploads", string(extBody))
		if extRec.Code != http.StatusAccepted {
			t.Fatalf("external upload = %d %s", extRec.Code, extRec.Body.String())
		}
		var extJob cloudupload.JobDetail
		if err := json.Unmarshal(extRec.Body.Bytes(), &extJob); err != nil {
			t.Fatal(err)
		}
		if rec := requestJSON(t, handler, http.MethodPost, "/api/v1/cloud-library/jobs/"+extJob.ID+"/cancel", ""); rec.Code != http.StatusOK {
			t.Fatalf("cancel ext job = %d %s", rec.Code, rec.Body.String())
		}

		// 3. Delete acc-del -> staged audio + cover MUST be removed; external audio + cover MUST stay.
		delRec := requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/acc-del", "")
		if delRec.Code != http.StatusOK {
			t.Fatalf("DELETE acc-del = %d %s", delRec.Code, delRec.Body.String())
		}
		entriesAfter, err := os.ReadDir(tempDir)
		if err != nil || len(entriesAfter) != 0 {
			t.Fatalf("staged files leaked after DELETE acc-del: %v (err=%v)", entriesAfter, err)
		}
		if _, err := os.Stat(extAudio); err != nil {
			t.Fatalf("external audio erroneously deleted: %v", err)
		}
		if _, err := os.Stat(extCover); err != nil {
			t.Fatalf("external cover erroneously deleted: %v", err)
		}

		// 4. Failed delete (wrapper logout fails) on acc-fail -> staged files MUST remain and job stays retryable.
		failForm := postForm(handler, "acc-fail", "keep-on-fail.mp3", makeMP3("Keep On Fail"), makePNG())
		if failForm.Code != http.StatusAccepted {
			t.Fatalf("acc-fail form upload = %d %s", failForm.Code, failForm.Body.String())
		}
		var failJob cloudupload.JobDetail
		if err := json.Unmarshal(failForm.Body.Bytes(), &failJob); err != nil {
			t.Fatal(err)
		}
		if rec := requestJSON(t, handler, http.MethodPost, "/api/v1/cloud-library/jobs/"+failJob.ID+"/cancel", ""); rec.Code != http.StatusOK {
			t.Fatalf("cancel failJob = %d %s", rec.Code, rec.Body.String())
		}
		fakeWrap.logoutErr = errors.New("wrapper logout refused")
		if rec := requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/acc-fail", ""); rec.Code < 400 {
			t.Fatalf("DELETE acc-fail unexpectedly succeeded: %d %s", rec.Code, rec.Body.String())
		}
		entriesFail, err := os.ReadDir(tempDir)
		if err != nil || len(entriesFail) != 2 {
			t.Fatalf("staged files removed despite failed DELETE acc-fail: %v (err=%v)", entriesFail, err)
		}
		if rec := requestJSON(t, handler, http.MethodPost, "/api/v1/cloud-library/jobs/"+failJob.ID+"/retry", ""); rec.Code != http.StatusAccepted {
			t.Fatalf("RetryJob after failed DELETE acc-fail = %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("deleting one account cancels and cleans its running upload without disrupting concurrent uploads on another account", func(t *testing.T) {
		t.Parallel()
		tempDir := t.TempDir()
		cfg := config.Default()
		cfg.Download.TempDir = tempDir
		cfgStore := config.NewStore(cfg)
		store := openStore(t)
		fakeWrap := &fakeWrapperService{statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{
				{ID: "acc-del", Region: "us", Name: "del@icloud.com", Ready: true},
				{ID: "acc-keep", Region: "jp", Name: "keep@icloud.com", Ready: true},
			},
		}}
		tokens := usertoken.New()
		t.Cleanup(tokens.Close)
		acctSvc := accounts.New(store, fakeWrap, tokens, cfgStore.Get, quietLogger)

		delStarted := make(chan struct{})
		keepStarted := make(chan struct{})
		releaseKeep := make(chan struct{})
		var delOnce, keepOnce sync.Once
		provider := &blockingCloudProvider{
			onUpload: func(uCtx context.Context, accountID string, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
				if accountID == "acc-del" {
					delOnce.Do(func() { close(delStarted) })
					<-uCtx.Done()
					return nil, uCtx.Err()
				}
				keepOnce.Do(func() { close(keepStarted) })
				select {
				case <-releaseKeep:
					return &cloudlibrary.UploadResult{CloudID: 99, UniversalID: "i.99", UploadedBytes: len(req.Audio)}, nil
				case <-uCtx.Done():
					return nil, uCtx.Err()
				}
			},
		}
		cloudSvc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Accounts:     acctSvc,
			CloudClients: provider,
			TempDir:      func() string { return tempDir },
		})
		t.Cleanup(func() {
			select {
			case <-releaseKeep:
			default:
				close(releaseKeep)
			}
			_ = cloudSvc.Close()
		})
		server := newServer(t, Deps{
			Config:       cfgStore,
			Store:        store,
			Wrapper:      fakeWrap,
			Tokens:       tokens,
			Accounts:     acctSvc,
			CloudLibrary: cloudSvc,
		})
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen: []db.SeenAccount{
				{ID: "acc-del", Name: "del@icloud.com", Region: "us"},
				{ID: "acc-keep", Name: "keep@icloud.com", Region: "jp"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Routes()

		// Queue running upload on acc-del and another upload on acc-keep.
		delForm := postForm(handler, "acc-del", "del-running.mp3", makeMP3("Del Running"), makePNG())
		if delForm.Code != http.StatusAccepted {
			t.Fatalf("del form = %d %s", delForm.Code, delForm.Body.String())
		}
		var delJob cloudupload.JobDetail
		if err := json.Unmarshal(delForm.Body.Bytes(), &delJob); err != nil {
			t.Fatal(err)
		}
		keepForm := postForm(handler, "acc-keep", "keep-queued.mp3", makeMP3("Keep Running"), makePNG())
		if keepForm.Code != http.StatusAccepted {
			t.Fatalf("keep form = %d %s", keepForm.Code, keepForm.Body.String())
		}
		var keepJob cloudupload.JobDetail
		if err := json.Unmarshal(keepForm.Body.Bytes(), &keepJob); err != nil {
			t.Fatal(err)
		}

		cloudSvc.Start(ctx)
		select {
		case <-delStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for acc-del upload to start")
		}

		// Delete acc-del while its upload is actively running: must cancel, clean up acc-del's
		// staged files, and leave acc-keep's queued/running upload intact.
		if rec := requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/acc-del", ""); rec.Code != http.StatusOK {
			t.Fatalf("DELETE acc-del = %d %s", rec.Code, rec.Body.String())
		}
		if _, err := os.Stat(delJob.Items[0].LocalPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("acc-del running staged audio leaked: %v", err)
		}

		// acc-keep's job must now run and succeed with its staged files intact until completion.
		select {
		case <-keepStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("acc-keep upload never started after acc-del deletion")
		}
		if _, err := os.Stat(keepJob.Items[0].LocalPath); err != nil {
			t.Fatalf("acc-keep staged audio prematurely deleted: %v", err)
		}
		close(releaseKeep)
		done := testwait.Until(t, 5*time.Second, "acc-keep completion", func() cloudupload.JobDetail {
			j, err := cloudSvc.GetJob(ctx, keepJob.ID)
			if err != nil {
				t.Fatal(err)
			}
			return j
		}, func(j cloudupload.JobDetail) bool {
			return j.Status == cloudupload.JobCompleted || j.Status == cloudupload.JobFailed
		})
		if done.Status != cloudupload.JobCompleted {
			t.Fatalf("acc-keep job = %+v, want completed", done)
		}
		if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
			t.Fatalf("tempDir not empty after both jobs finished: %v (err=%v)", entries, err)
		}
	})

	t.Run("concurrent form upload racing DELETE account leaves zero orphan jobs and zero leaked files", func(t *testing.T) {
		t.Parallel()
		tempDir := t.TempDir()
		cfg := config.Default()
		cfg.Download.TempDir = tempDir
		cfgStore := config.NewStore(cfg)
		store := openStore(t)
		fakeWrap := &fakeWrapperService{statusResult: wrapper.Status{
			Ready: true, Listed: true, LoginSupported: true,
			Instances: []wrapper.Instance{{ID: "acc-race", Region: "us", Name: "race@icloud.com", Ready: true}},
		}}
		tokens := usertoken.New()
		t.Cleanup(tokens.Close)
		acctSvc := accounts.New(store, fakeWrap, tokens, cfgStore.Get, quietLogger)
		cloudSvc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Accounts:     acctSvc,
			CloudClients: &blockingCloudProvider{},
			TempDir:      func() string { return tempDir },
		})
		t.Cleanup(func() { _ = cloudSvc.Close() })
		server := newServer(t, Deps{
			Config:       cfgStore,
			Store:        store,
			Wrapper:      fakeWrap,
			Tokens:       tokens,
			Accounts:     acctSvc,
			CloudLibrary: cloudSvc,
		})
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen:     []db.SeenAccount{{ID: "acc-race", Name: "race@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		handler := server.Routes()

		audio := makeMP3("Race Track")
		cover := makePNG()
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			_ = postForm(handler, "acc-race", "race.mp3", audio, cover)
		}()
		go func() {
			defer wg.Done()
			<-start
			rec := requestJSON(t, handler, http.MethodDelete, "/api/v1/accounts/acc-race", "")
			if rec.Code != http.StatusOK {
				t.Errorf("DELETE acc-race = %d %s", rec.Code, rec.Body.String())
			}
		}()
		close(start)
		wg.Wait()

		jobs, err := store.ListCloudJobs(ctx, domain.CloudJobListFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(jobs.Jobs) != 0 {
			t.Fatalf("orphan cloud jobs left after concurrent form upload + DELETE account: %+v", jobs.Jobs)
		}
		if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
			t.Fatalf("staged files leaked after concurrent form upload + DELETE account: %v (err=%v)", entries, err)
		}
	})
}
