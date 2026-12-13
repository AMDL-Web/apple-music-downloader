package wrapper

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/logging"

	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/account"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/fairplay"
)

type noopDecrypter struct{}

func (noopDecrypter) DecryptSample([]byte) {}

func TestOpenEmptyStatus(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	c, err := Open(dir, OpenOptions{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	st, err := c.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Ready || st.LoggedIn || !st.LoginSupported || !st.Listed {
		t.Fatalf("unexpected status: %+v", st)
	}
	if st.Regions == nil || len(st.Regions) != 0 {
		t.Fatalf("Regions = %#v, want non-nil empty slice", st.Regions)
	}

	if _, err := c.MusicToken(context.Background(), ""); !errors.Is(err, ErrNoToken) {
		t.Fatalf("MusicToken on empty engine = %v, want ErrNoToken", err)
	}
	if err := c.LogoutAccount(context.Background(), "missing"); !errors.Is(err, ErrAccountNotFound) {
		t.Fatalf("LogoutAccount(missing) = %v, want ErrAccountNotFound", err)
	}
}

func TestRegionSelectorHonorsAccountOrderAndFailsOverSameRegion(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 9, 17, 30, 0, 0, time.UTC)
	var mu sync.Mutex
	var m3u8Tried []string

	c := &Client{
		nowFn: func() time.Time { return now },
		// Simulate manager order where yuriik was added before lyjw131.
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "acct-yuriik", Name: "yuriik@example.com", Region: "cn", Ready: true, Default: true},
				{ID: "acct-jp", Name: "jp@example.com", Region: "jp", Ready: true},
				{ID: "acct-lyjw", Name: "lyjw@example.com", Region: "cn", Ready: true},
			}
		},
		nativeM3U8Fn: func(ctx context.Context, _ string) (string, error) {
			id := amcore.AccountFromContext(ctx)
			mu.Lock()
			m3u8Tried = append(m3u8Tried, id)
			mu.Unlock()
			if id == "acct-yuriik" {
				return "", amcore.ErrDeviceLimitReached
			}
			return "https://cdn.example/" + id + ".m3u8", nil
		},
	}

	cnCtx := amcore.WithAccount(context.Background(), "cn")

	// 1. Before switching default: yuriik is tried first, hits 3058, and M3U8
	// automatically fails over to same-region sibling lyjw.
	u, err := c.M3U8(cnCtx, "song-1")
	if err != nil || u != "https://cdn.example/acct-lyjw.m3u8" {
		t.Fatalf("M3U8(cn) = (%q, %v), want lyjw failover URL", u, err)
	}
	if !slices.Equal(m3u8Tried, []string{"acct-yuriik", "acct-lyjw"}) {
		t.Fatalf("first call tried %v, want [acct-yuriik acct-lyjw]", m3u8Tried)
	}

	// 2. While yuriik is in device-limit cooldown, subsequent calls skip yuriik
	// and hit lyjw directly without wasting another 3058 round-trip.
	m3u8Tried = nil
	if u, err := c.M3U8(cnCtx, "song-2"); err != nil || u != "https://cdn.example/acct-lyjw.m3u8" {
		t.Fatalf("second M3U8(cn) = (%q, %v)", u, err)
	}
	if !slices.Equal(m3u8Tried, []string{"acct-lyjw"}) {
		t.Fatalf("cooldown call tried %v, want [acct-lyjw]", m3u8Tried)
	}

	// 3. Even after cooldown expires, promoting lyjw via SetAccountOrder routes
	// region "cn" directly to lyjw first (ignoring manager slice order).
	now = now.Add(deviceLimitCooldown + time.Second)
	c.SetAccountOrder([]string{"acct-lyjw", "acct-jp", "acct-yuriik"})
	m3u8Tried = nil
	if u, err := c.M3U8(cnCtx, "song-3"); err != nil || u != "https://cdn.example/acct-lyjw.m3u8" {
		t.Fatalf("after SetAccountOrder M3U8(cn) = (%q, %v)", u, err)
	}
	if !slices.Equal(m3u8Tried, []string{"acct-lyjw"}) {
		t.Fatalf("post-switch call tried %v, want [acct-lyjw]", m3u8Tried)
	}

	// 4. An explicit account ID selector must never silently fail over to a sibling.
	m3u8Tried = nil
	if _, err := c.M3U8(amcore.WithAccount(context.Background(), "acct-yuriik"), "song-4"); !errors.Is(err, ErrDeviceLimitReached) {
		t.Fatalf("explicit account M3U8 err = %v, want ErrDeviceLimitReached", err)
	} else if !strings.Contains(err.Error(), "yuriik@example.com") {
		t.Fatalf("explicit account M3U8 err = %q, want failing Apple ID included", err.Error())
	}
	if !slices.Equal(m3u8Tried, []string{"acct-yuriik"}) {
		t.Fatalf("explicit account tried %v, want [acct-yuriik]", m3u8Tried)
	}
}

func TestKeyFailoverMarksExactExpiredAccountAndPrepareKeysRace(t *testing.T) {
	t.Parallel()
	var expiredMu sync.Mutex
	var expiredIDs []string
	var yuriikHits atomic.Int32
	var lyjwHits atomic.Int32

	c := &Client{
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "acct-yuriik", Name: "yuriik@example.com", Region: "cn", Ready: true},
				{ID: "acct-lyjw", Name: "lyjw@example.com", Region: "cn", Ready: true},
			}
		},
		nativeKeyFn: func(ctx context.Context, _, _ string) (SampleDecrypter, error) {
			switch amcore.AccountFromContext(ctx) {
			case "acct-yuriik":
				yuriikHits.Add(1)
				return nil, amcore.ErrSessionExpired
			case "acct-lyjw":
				lyjwHits.Add(1)
				return noopDecrypter{}, nil
			default:
				return nil, amcore.ErrAccountNotFound
			}
		},
	}
	c.SetSessionExpiredHandler(func(accountID string) {
		expiredMu.Lock()
		expiredIDs = append(expiredIDs, accountID)
		expiredMu.Unlock()
	})

	cnCtx := amcore.WithAccount(context.Background(), "cn")
	if err := c.PrepareKeys(cnCtx, "song-1", []string{"skd://k1", "skd://k2", "skd://k3"}); err != nil {
		t.Fatalf("PrepareKeys(cn) = %v, want nil after failover", err)
	}
	if lyjwHits.Load() != 3 {
		t.Fatalf("lyjwHits = %d, want 3", lyjwHits.Load())
	}
	if yuriikHits.Load() == 0 {
		t.Fatal("expected yuriik to be attempted before being marked expired")
	}
	expiredMu.Lock()
	gotExpired := append([]string(nil), expiredIDs...)
	expiredMu.Unlock()
	if !slices.Equal(gotExpired, []string{"acct-yuriik"}) {
		t.Fatalf("onSessionExpired = %v, want [acct-yuriik]", gotExpired)
	}
	if !c.health.State("acct-yuriik").SessionExpired || c.health.State("acct-lyjw").SessionExpired {
		t.Fatalf("unexpected health: yuriik=%v lyjw=%v", c.health.State("acct-yuriik"), c.health.State("acct-lyjw"))
	}
}

func TestExhaustedLocalAccountsFallBackToRemoteOrRecoverWhenRetried(t *testing.T) {
	t.Parallel()
	aesKey := base64.RawStdEncoding.EncodeToString([]byte("0123456789abcdef"))
	aesIV := base64.RawStdEncoding.EncodeToString([]byte("fedcba9876543210"))
	var remoteM3U8Calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"ready": true, "regions": []string{"cn"}},
			})
		case "/m3u8":
			remoteM3U8Calls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"m3u8": "https://cdn.example/remote-cn.m3u8"},
			})
		case "/key":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0, "msg": "SUCCESS",
				"data": map[string]any{"arch": "aes128cbc", "key": aesKey, "iv": aesIV},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := Open(t.TempDir(), OpenOptions{
		KeyCacheDir: t.TempDir(),
		Wrapper:     config.WrapperConfig{Address: srv.URL},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	var localBlocked atomic.Bool
	localBlocked.Store(true)
	c.localAccountsFn = func() []amcore.AccountInfo {
		return []amcore.AccountInfo{
			{ID: "acct-cn-1", Name: "cn1@example.com", Region: "cn", Ready: true},
			{ID: "acct-cn-2", Name: "cn2@example.com", Region: "cn", Ready: true},
		}
	}
	c.nativeM3U8Fn = func(ctx context.Context, _ string) (string, error) {
		if localBlocked.Load() {
			return "", amcore.ErrDeviceLimitReached
		}
		return "https://cdn.example/local-" + amcore.AccountFromContext(ctx) + ".m3u8", nil
	}

	cnCtx := amcore.WithAccount(context.Background(), "cn")
	// Both local CN accounts fail with 3058 -> seamlessly falls back to remote wrapper.
	u, err := c.M3U8(cnCtx, "song-1")
	if err != nil || u != "https://cdn.example/remote-cn.m3u8" {
		t.Fatalf("M3U8(cn) with all local 3058 = (%q, %v), want remote fallback", u, err)
	}
	if remoteM3U8Calls.Load() != 1 {
		t.Fatalf("remoteM3U8Calls = %d, want 1", remoteM3U8Calls.Load())
	}
	if !c.UsesRemoteFor(cnCtx) {
		t.Fatal("expected UsesRemoteFor(cn) == true while all local CN accounts are device-limited")
	}

	// Without remote wrapper: returns ErrDeviceLimitReached while blocked, then
	// recovers immediately once the account is unblocked (probing degraded list).
	if err := c.ConfigureRemote(config.WrapperConfig{}); err != nil {
		t.Fatalf("ConfigureRemote(empty): %v", err)
	}
	if _, err := c.M3U8(cnCtx, "song-2"); !errors.Is(err, ErrDeviceLimitReached) {
		t.Fatalf("M3U8(cn) without remote = %v, want ErrDeviceLimitReached", err)
	}
	localBlocked.Store(false)
	if u, err := c.M3U8(cnCtx, "song-3"); err != nil || u != "https://cdn.example/local-acct-cn-1.m3u8" {
		t.Fatalf("recovered M3U8(cn) = (%q, %v), want local acct-cn-1", u, err)
	}
}

type testRoundTripFunc func(*http.Request) (*http.Response, error)

func (f testRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func seedWrapperTestAccount(t *testing.T, stateDir, user, storefront, dsid string) {
	t.Helper()
	id := amcore.AccountID(user)
	ad := filepath.Join(stateDir, "accounts", id)
	devID, err := fairplay.IdentityFromUsername(user)
	if err != nil {
		t.Fatal(err)
	}
	prof := &account.DeviceProfile{
		AndroidID:  devID.AndroidID,
		GUID:       devID.GUID,
		DeviceID:   devID.DeviceID,
		Storefront: storefront,
		State: account.StateBody{
			Profile:       account.ProfileStore,
			ProfileData:   make([]byte, 60),
			Secondary:     make([]byte, 272),
			EncryptedSeed: make([]byte, 32),
			ExtraData:     make([]byte, 8),
		},
	}
	sess := &account.StoreSession{
		DSID:          dsid,
		PasswordToken: "tok-" + dsid,
		Storefront:    storefront,
		GUID:          devID.GUID,
		Cookies:       &account.CookieJar{},
	}
	if err := account.SaveProfile(filepath.Join(ad, "device.json"), prof); err != nil {
		t.Fatal(err)
	}
	if err := account.SaveRunSession(filepath.Join(ad, "session.json"), sess); err != nil {
		t.Fatal(err)
	}
}

func TestOpenNativePoolCrossRegionEAFPAndObservers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seedWrapperTestAccount(t, dir, "jp@example.com", "143462-1,31", "20001")
	seedWrapperTestAccount(t, dir, "cn@example.com", "143465-2,31", "30001")

	var mode atomic.Int32 // 0 = JP returns 401 (session expired); 1 = CN returns 3076 (regional refusal)
	storeRT := testRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		dsid := r.Header.Get("X-Dsid")
		if mode.Load() == 0 && dsid == "20001" {
			return &http.Response{
				StatusCode: http.StatusUnauthorized,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("unauthorized")),
			}, nil
		}
		if mode.Load() == 1 && dsid == "30001" {
			refusal := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>failureType</key><string>3076</string><key>m-allowed</key><false/></dict></plist>`
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
				Body:       io.NopCloser(strings.NewReader(refusal)),
			}, nil
		}
		plist := `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>songList</key><array><dict><key>hls-playlist-url</key><string>https://cdn.example/` + dsid + `.m3u8</string></dict></array></dict></plist>`
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"application/x-apple-plist"}},
			Body:       io.NopCloser(strings.NewReader(plist)),
		}, nil
	})

	c, err := Open(dir, OpenOptions{
		KeyCacheDir: t.TempDir(),
		HTTPClient:  &http.Client{Transport: storeRT},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	var expiredMu sync.Mutex
	var expiredIDs []string
	c.SetSessionExpiredHandler(func(id string) {
		expiredMu.Lock()
		expiredIDs = append(expiredIDs, id)
		expiredMu.Unlock()
	})

	// Attest target catalog playability (zero peer AMP calls).
	baseHLS := "https://aod.itunes.apple.com/itunes-assets/HLSMusic221/v4/aa/bb/cc/uuid/P700_default.m3u8"
	c.NoteTargetCatalog("jp", []ampapi.Song{
		{ID: "7001", ISRC: "ISRC7001", DurationInMillis: 200000, AudioTraits: []string{"lossless"}, EnhancedHLS: baseHLS},
		{ID: "7002", ISRC: "ISRC7002", DurationInMillis: 200000, AudioTraits: []string{"lossless"}, EnhancedHLS: baseHLS},
		{ID: "7003", ISRC: "ISRC7003", DurationInMillis: 200000, AudioTraits: []string{"lossless"}, EnhancedHLS: baseHLS},
		{ID: "7004", ISRC: "ISRC7004", DurationInMillis: 200000, AudioTraits: []string{"lossless"}, EnhancedHLS: baseHLS},
	})

	// Without any upfront peer WarmCrossRegionEligibility call, EAFP distributes
	// across JP and CN immediately; across 2 uncached tracks JP is guaranteed
	// to be tried once, return 401 -> fail over to CN -> fire onSessionExpired.
	jpCtx := amcore.WithCrossRegionScope(amcore.WithAccount(context.Background(), "jp"))
	for _, id := range []string{"7001", "7002"} {
		u, err := c.M3U8(jpCtx, id)
		if err != nil || u != "https://cdn.example/30001.m3u8" {
			t.Fatalf("M3U8(jp, %s) = (%q, %v), want CN EAFP URL", id, u, err)
		}
	}

	expiredMu.Lock()
	gotExpired := append([]string(nil), expiredIDs...)
	expiredMu.Unlock()
	wantJPID := amcore.AccountID("jp@example.com")
	if !slices.Equal(gotExpired, []string{wantJPID}) {
		t.Fatalf("onSessionExpired = %v, want [%s]", gotExpired, wantJPID)
	}

	// Verify WithCrossRegionRefusalObserver forwards peer 3076 refusals and
	// suspends blind trials to CN within the job scope after the first refusal.
	c.clearAccountFailures(wantJPID)
	mode.Store(1)
	var refMu sync.Mutex
	var refusals []amcore.CrossRegionRefusalEvent
	obsCtx := WithCrossRegionRefusalObserver(amcore.WithCrossRegionScope(amcore.WithAccount(context.Background(), "jp")), func(ev amcore.CrossRegionRefusalEvent) {
		refMu.Lock()
		refusals = append(refusals, ev)
		refMu.Unlock()
	})
	for _, id := range []string{"7003", "7004"} {
		u, err := c.M3U8(obsCtx, id)
		if err != nil || u != "https://cdn.example/20001.m3u8" {
			t.Fatalf("M3U8(jp, %s) = (%q, %v), want JP fallback URL", id, u, err)
		}
	}
	refMu.Lock()
	gotRefusals := append([]amcore.CrossRegionRefusalEvent(nil), refusals...)
	refMu.Unlock()
	if len(gotRefusals) != 1 || gotRefusals[0].AccountRegion != "cn" || gotRefusals[0].TargetRegion != "jp" {
		t.Fatalf("refusals = %+v, want exactly 1 CN regional refusal event", gotRefusals)
	}
}

func TestLoginAndTwoStepFailuresLogSanitizedDiagnostics(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	failRT := testRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("bag down")),
		}, nil
	})
	c, err := Open(dir, OpenOptions{
		KeyCacheDir: t.TempDir(),
		HTTPClient:  &http.Client{Transport: failRT},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer c.Close()

	var logBuf strings.Builder
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	ctx := logging.NewContext(context.Background(), logger)

	const email = "jamshbk@icloud.com"
	const secretPass = "SuperSecretPassword!99"
	const secretCode = "987654"

	if _, err := c.StartLogin(ctx, email, secretPass); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("StartLogin err = %v, want ErrAuthenticationFailed", err)
	}
	if _, err := c.SubmitTwoStepCode(ctx, email, secretCode); !errors.Is(err, ErrLoginSessionNotFound) {
		t.Fatalf("SubmitTwoStepCode err = %v, want ErrLoginSessionNotFound", err)
	}

	var nilClient *Client
	if _, err := nilClient.StartLogin(ctx, email, secretPass); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nilClient.StartLogin err = %v, want ErrUnavailable", err)
	}

	logged := logBuf.String()
	for _, want := range []string{
		"native wrapper login failed",
		"account=j***@icloud.com",
		"account_id=" + amcore.AccountID(email),
		"HTTP 503",
		"native wrapper 2fa failed",
		"login_id=j***@icloud.com",
		"native wrapper login unavailable",
	} {
		if !strings.Contains(logged, want) {
			t.Errorf("log output missing %q:\n%s", want, logged)
		}
	}
	for _, forbidden := range []string{email, secretPass, secretCode} {
		if strings.Contains(logged, forbidden) {
			t.Errorf("log output leaked sensitive value %q:\n%s", forbidden, logged)
		}
	}
}

func TestSetSchedulingExcludedFiltersPooledLocalCandidates(t *testing.T) {
	t.Parallel()
	c := &Client{
		localAccountsFn: func() []amcore.AccountInfo {
			return []amcore.AccountInfo{
				{ID: "cn-main", Name: "main@example.com", Region: "cn", Ready: true, Default: true},
				{ID: "cn-alt", Name: "alt@example.com", Region: "cn", Ready: true},
			}
		},
	}
	c.SetAccountOrder([]string{"cn-main", "cn-alt"})
	c.SetSchedulingExcluded([]string{"cn-main"})

	// Region selector omits excluded cn-main when cn-alt is enabled.
	got, explicit := c.localCandidates("cn")
	if explicit || len(got) != 1 || got[0] != "cn-alt" {
		t.Fatalf("localCandidates(cn) = %v (explicit=%v), want [cn-alt]", got, explicit)
	}
	// Explicit single-account selector still resolves to excluded cn-main.
	got, explicit = c.localCandidates("cn-main")
	if !explicit || len(got) != 1 || got[0] != "cn-main" {
		t.Fatalf("localCandidates(cn-main) = %v (explicit=%v), want [cn-main] explicit", got, explicit)
	}
	// When every account in the region is excluded, no pooled candidate remains.
	c.SetSchedulingExcluded([]string{"cn-main", "cn-alt"})
	got, explicit = c.localCandidates("cn")
	if explicit || len(got) != 0 {
		t.Fatalf("localCandidates(cn all excluded) = %v (explicit=%v), want empty", got, explicit)
	}
	if c.HasReadyLocalAccount("cn") {
		t.Fatal("HasReadyLocalAccount(cn) = true when all cn accounts are excluded, want false")
	}
}
