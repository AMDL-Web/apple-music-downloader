package wrapperhost

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/ext4"
	"amdl/internal/wrapper"
)

// fakeNativeLite stands in for native-lite-server speaking CLI protocol v2:
//   - --runtime-dir <dir> --base-dir <dir> --authenticate: reads JSON
//     {"username","password"} from stdin, emits twoFactorRequired JSON on
//     stdout, polls 2fa.txt, writes session files + authResult JSON, exits 0.
//   - --runtime-dir <dir> --base-dir <dir> --host 127.0.0.1 --port <p>:
//     serves /status, /token, /key, and /m3u8.
func fakeNativeLite(args []string) {
	var runtimeDir, baseDir, port string
	var authenticate bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--runtime-dir":
			if i+1 < len(args) {
				runtimeDir = args[i+1]
				i++
			}
		case "--base-dir":
			if i+1 < len(args) {
				baseDir = args[i+1]
				i++
			}
		case "--port":
			if i+1 < len(args) {
				port = args[i+1]
				i++
			}
		case "--authenticate":
			authenticate = true
		case "--login", "--code-from-file":
			// Protocol v1 flags must never be passed by a v2 host.
			os.Exit(2)
		}
	}
	if runtimeDir == "" || baseDir == "" {
		os.Exit(2)
	}
	if authenticate {
		sc := bufio.NewScanner(os.Stdin)
		if !sc.Scan() {
			os.Exit(2)
		}
		var creds struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.Unmarshal(sc.Bytes(), &creds); err != nil || creds.Username == "" || creds.Password == "" {
			os.Exit(2)
		}
		user := creds.Username
		region := "cn"
		if strings.Contains(user, "us") {
			region = "us"
		}
		fmt.Println(`{"event":"twoFactorRequired","challenge":"trusted_device","timeoutSeconds":180}`)
		codePath := filepath.Join(baseDir, "2fa.txt")
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if raw, err := os.ReadFile(codePath); err == nil {
				_ = os.Remove(codePath)
				if strings.TrimSpace(string(raw)) == "123456" {
					_ = os.WriteFile(filepath.Join(baseDir, "MUSIC_TOKEN"), []byte("tok-"+user+"\n"), 0o600)
					_ = os.WriteFile(filepath.Join(baseDir, "STOREFRONT_ID"), []byte(region+"\n"), 0o600)
					_ = os.WriteFile(filepath.Join(baseDir, "ANDROID_ID"), []byte("deadbeef\n"), 0o600)
					ev, _ := json.Marshal(map[string]any{
						"event":   "authResult",
						"ok":      true,
						"account": user,
						"region":  region,
					})
					fmt.Println(string(ev))
					os.Exit(0)
				}
				fmt.Println(`{"event":"authResult","ok":false,"reason":"bad 2fa code"}`)
				os.Exit(1)
			}
			time.Sleep(20 * time.Millisecond)
		}
		fmt.Println(`{"event":"authResult","ok":false,"reason":"login timeout"}`)
		os.Exit(124)
	}

	region := strings.TrimSpace(readTrimmedFile(filepath.Join(baseDir, "STOREFRONT_ID")))
	if region == "" {
		region = "cn"
	}
	tok := strings.TrimSpace(readTrimmedFile(filepath.Join(baseDir, "MUSIC_TOKEN")))
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		os.Exit(3)
	}
	var epoch atomic.Uint64
	epoch.Store(1)
	mux := http.NewServeMux()
	mux.HandleFunc("/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"regions":  []string{region},
				"keyEpoch": epoch.Load(),
			},
		})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{
				"music_token": tok,
				"region":      region,
			},
		})
	})
	mux.HandleFunc("/key", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("adamId") == "failkey" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 500,
				"msg":  "key retrieval failed",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"xor": 1},
		})
	})
	mux.HandleFunc("/m3u8", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"m3u8": "#EXTM3U\n# region=" + region},
		})
	})
	_ = http.Serve(ln, mux)
}

func fakeNativeRuntimeZip(t *testing.T, goos string, serverScript []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	entries := map[string][]byte{
		"native-runtime/" + nativeServerBinary(goos): serverScript,
		"native-runtime/" + nativeSentinelFile(goos): []byte("sentinel"),
	}
	for name, body := range entries {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if isNativeExecutable(goos, strings.TrimPrefix(name, "native-runtime/")) {
			hdr.SetMode(0o755)
		} else {
			hdr.SetMode(0o644)
		}
		w, err := z.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func nativePinFor(zipBytes []byte, goos, goarch, commit string) NativePin {
	sum := sha256.Sum256(zipBytes)
	key := NativePlatformKey(goos, goarch)
	return NativePin{
		ProtocolVersion: NativeProtocolVersion,
		Repo:            NativeLiteRepo,
		Tag:             "runtime-" + commit[:12],
		Commit:          commit,
		Platforms: map[string]NativePlatformPin{
			key: {
				Asset:  "native-runtime-" + key + ".zip",
				URL:    "https://github.com/AMDL-Web/native-lite/releases/download/runtime-" + commit[:12] + "/native-runtime-" + key + ".zip",
				SHA256: hex.EncodeToString(sum[:]),
				Size:   int64(len(zipBytes)),
			},
		},
	}
}

func TestInstallAndImportNativeLite(t *testing.T) {
	t.Parallel()
	h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
	raw := fakeNativeRuntimeZip(t, "linux", []byte("#!/bin/sh\n"))
	pin := nativePinFor(raw, "linux", "amd64", "11223344556677889900aabbccddeeff00112233")

	in, err := h.InstallNativeLite(context.Background(), &fakeFetcher{body: raw}, pin, "linux", "amd64", time.Now(), nil)
	if err != nil {
		t.Fatalf("InstallNativeLite: %v", err)
	}
	if !in.NativeLite() || !in.Native() || in.Port == 0 || in.QEMU != "" {
		t.Fatalf("unexpected installed record: %+v", in)
	}
	if h.NativeAvailable("linux", "amd64") {
		t.Fatal("NativeAvailable should be false when native-lite is already installed")
	}
	srvPath := filepath.Join(h.nativeLiteRuntimeDir(in), "native-lite-server")
	if st, err := os.Stat(srvPath); err != nil || (runtime.GOOS != "windows" && st.Mode()&0o111 == 0) {
		t.Fatalf("native-lite-server stat = (%v, %v), want executable", st, err)
	}

	// Reinstall preserves the loopback port.
	raw2 := fakeNativeRuntimeZip(t, "linux", []byte("#!/bin/sh\n# v2\n"))
	pin2 := nativePinFor(raw2, "linux", "amd64", "aabbccddeeff00112233445566778899aabbccdd")
	in2, err := h.InstallNativeLite(context.Background(), &fakeFetcher{body: raw2}, pin2, "linux", "amd64", time.Now(), nil)
	if err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if in2.Port != in.Port {
		t.Fatalf("reinstall port = %d, want preserved %d", in2.Port, in.Port)
	}

	// Archive with path traversal is rejected.
	var bad bytes.Buffer
	zw := zip.NewWriter(&bad)
	w, _ := zw.Create("../escape")
	_, _ = w.Write([]byte("nope"))
	_ = zw.Close()
	badPath := filepath.Join(t.TempDir(), "bad.zip")
	_ = os.WriteFile(badPath, bad.Bytes(), 0o600)
	if _, err := h.ImportNativeLite(badPath, "linux", "amd64", time.Now()); err == nil {
		t.Fatal("ImportNativeLite accepted zip with path traversal")
	}
}

func TestNativeLiteHubMultiAccountLifecycle(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell wrapper script test runs on Unix")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nAMDL_FAKE_NATIVE_LITE=1 exec '" + exe + "' \"$@\"\n")
	raw := fakeNativeRuntimeZip(t, "linux", script)
	pin := nativePinFor(raw, "linux", "amd64", "11223344556677889900aabbccddeeff00112233")

	h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
	in, err := h.InstallNativeLite(context.Background(), &fakeFetcher{body: raw}, pin, "linux", "amd64", time.Now(), nil)
	if err != nil {
		t.Fatalf("InstallNativeLite: %v", err)
	}

	sup := newWatchedSupervisor(t, h, "", "", io.Discard)
	sup.goos = "linux"
	var staleCount atomic.Int32
	sup.SetOnTemplatesStale(func() { staleCount.Add(1) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	defer func() {
		cancel()
		<-done
	}()

	waitMode(t, sup, "serving")
	if m := sup.Managed(); m.Accel != NativeAccel || m.QEMU != "" || m.NativeAvailable {
		t.Fatalf("Managed() = %+v, want accel=native qemu=\"\" native_available=false", m)
	}

	client, err := wrapper.NewClient(config.WrapperConfig{Address: in.URL(), TimeoutSeconds: 10, LoginTimeoutSeconds: 30})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Log in two accounts (cn + us) through the 2FA flow.
	for _, user := range []string{"alice-cn@example.com", "bob-us@example.com"} {
		res, err := sup.StartLogin(context.Background(), user, "secret")
		if err != nil {
			t.Fatalf("StartLogin(%s): %v", user, err)
		}
		if res.Status != wrapper.LoginStatusNeedsTwoStep || res.LoginID == "" {
			t.Fatalf("StartLogin(%s) = %+v, want needs_2fa", user, res)
		}
		res2, err := sup.SubmitTwoStepCode(context.Background(), res.LoginID, "123456")
		if err != nil {
			t.Fatalf("SubmitTwoStepCode(%s): %v", user, err)
		}
		if res2.Status != wrapper.LoginStatusLoggedIn {
			t.Fatalf("SubmitTwoStepCode(%s) = %+v, want logged_in", user, res2)
		}
	}

	// Verify /status lists both accounts and their regions.
	st, err := client.Status(context.Background())
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Ready || !st.LoggedIn || !st.LoginSupported || len(st.Instances) != 2 {
		t.Fatalf("Status = %+v, want 2 ready instances", st)
	}

	// Verify /token returns account metadata for a specific instance.
	aliceID := InstanceID("alice-cn@example.com")
	tok, err := h.InstanceToken(context.Background(), aliceID)
	if err != nil {
		t.Fatalf("InstanceToken: %v", err)
	}
	if tok.MusicToken != "tok-alice-cn@example.com" || tok.Region != "cn" {
		t.Fatalf("InstanceToken = %+v", tok)
	}

	// Verify /m3u8 proxies cleanly.
	m3u8, err := client.M3U8(context.Background(), "0")
	if err != nil || !strings.Contains(m3u8, "#EXTM3U") {
		t.Fatalf("M3U8 = (%q, %v)", m3u8, err)
	}

	// Log out alice and confirm bob stays intact and onTemplatesStale fired.
	if err := sup.Logout(context.Background(), aliceID); err != nil {
		t.Fatalf("Logout(alice): %v", err)
	}
	if staleCount.Load() == 0 {
		t.Fatal("expected onTemplatesStale callback after account logout")
	}
	st2, err := client.Status(context.Background())
	if err != nil {
		t.Fatalf("Status after logout: %v", err)
	}
	if len(st2.Instances) != 1 || st2.Instances[0].Name != "bob-us@example.com" {
		t.Fatalf("Instances after logout = %+v, want only bob", st2.Instances)
	}
}

func TestMigrateAccountsFromLegacyNativeAndExt4Helper(t *testing.T) {
	t.Parallel()
	// 1. Legacy Linux native/ directory migration.
	h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
	acctID := InstanceID("user@example.com")
	legacyAcct := h.path(nativeDir, "data", "wrapper", "rootfs", "data", "instances", acctID)
	if err := os.MkdirAll(filepath.Join(legacyAcct, "mpl_db"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(legacyAcct, "MUSIC_TOKEN"), []byte("tok-legacy\n"), 0o600)
	_ = os.WriteFile(filepath.Join(legacyAcct, "STOREFRONT_ID"), []byte("jp\n"), 0o600)
	_ = os.WriteFile(filepath.Join(legacyAcct, "ANDROID_ID"), []byte("abc123\n"), 0o600)
	_ = os.WriteFile(filepath.Join(legacyAcct, "mpl_db", "account.sqlitedb"), []byte("db"), 0o600)
	_ = writeNativeRegistry(h.path(nativeDir, "data", "instances.json"), []registryEntry{
		{ID: acctID, Name: "user@example.com", Region: "jp"},
	})

	res, err := h.MigrateAccountsToNativeLite("darwin")
	if err != nil {
		t.Fatalf("MigrateAccountsToNativeLite: %v", err)
	}
	if res.FromRunner != NativeRunner || res.Accounts != 1 {
		t.Fatalf("MigrationResult = %+v, want from=native accounts=1", res)
	}
	dst := h.path(nativeLiteDir, "instances", acctID)
	if got := readTrimmedFile(filepath.Join(dst, "device-id")); got != "abc123" {
		t.Fatalf("device-id = %q, want abc123", got)
	}
	if !isRegularFile(filepath.Join(dst, "account.sqlitedb")) {
		t.Fatal("darwin migration did not flatten mpl_db/account.sqlitedb")
	}
	if _, err := os.Stat(filepath.Join(dst, "mpl_db")); !os.IsNotExist(err) {
		t.Fatalf("darwin migration left stale mpl_db/ behind: err=%v", err)
	}
	// Editing the flattened database and re-running prepareNativeAccountDir must not roll it back.
	if err := os.WriteFile(filepath.Join(dst, "account.sqlitedb"), []byte("live-updated"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prepareNativeAccountDir(dst, "darwin"); err != nil {
		t.Fatal(err)
	}
	if got := readTrimmedFile(filepath.Join(dst, "account.sqlitedb")); got != "live-updated" {
		t.Fatalf("account.sqlitedb rolled back to %q, want live-updated", got)
	}

	// 2. Verify extractExt4Dir against the repository's std4k ext4 fixture.
	gz, err := os.Open(filepath.Join("..", "ext4", "testdata", "std4k.img.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	zr, err := gzip.NewReader(gz)
	if err != nil {
		t.Fatal(err)
	}
	imgBytes, err := io.ReadAll(zr)
	_ = zr.Close()
	if err != nil {
		t.Fatal(err)
	}
	imgFile := filepath.Join(t.TempDir(), "std4k.img")
	if err := os.WriteFile(imgFile, imgBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(imgFile)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	efs, err := ext4.Open(f, int64(len(imgBytes)))
	if err != nil {
		t.Fatalf("ext4.Open: %v", err)
	}
	extractDst := filepath.Join(t.TempDir(), "out")
	var total int64
	if err := extractExt4Dir(efs, "/mpl_db", extractDst, &total); err != nil {
		t.Fatalf("extractExt4Dir: %v", err)
	}
	if !isRegularFile(filepath.Join(extractDst, "a.db")) || !isRegularFile(filepath.Join(extractDst, "b.db")) {
		t.Fatal("extractExt4Dir did not extract expected files from std4k.img")
	}
}

func TestNativeLiteReviewRegressions(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake server requires unix")
	}
	t.Run("atomic switch preserves old install on migration failure and download failure", func(t *testing.T) {
		h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
		if err := os.MkdirAll(h.path("assets", "oldqemu"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(h.path("installed.json"), Installed{Kind: ManagerGuest, ID: "oldqemu", Port: 41234}); err != nil {
			t.Fatal(err)
		}
		// Corrupt data.img so ext4 migration fails cleanly.
		if err := os.WriteFile(h.ImagePath(), []byte("not-an-ext4-image"), 0o600); err != nil {
			t.Fatal(err)
		}
		archive := fakeNativeRuntimeZip(t, "linux", []byte("#!/bin/sh\nexit 0\n"))
		sum := sha256.Sum256(archive)
		pin := NativePin{
			ProtocolVersion: NativeProtocolVersion,
			Repo:            NativeLiteRepo,
			Tag:             "runtime-deadbeef1234",
			Commit:          "deadbeef1234567890abcdef1234567890abcdef",
			Platforms: map[string]NativePlatformPin{
				"linux-amd64": {
					Asset:  "native-runtime-linux-amd64.zip",
					URL:    "https://example.invalid/native-runtime-linux-amd64.zip",
					SHA256: hex.EncodeToString(sum[:]),
					Size:   int64(len(archive)),
				},
			},
		}
		if _, _, err := h.SwitchToNativeLite(context.Background(), &fakeFetcher{body: archive}, pin, "linux", "amd64", time.Now(), nil, nil); err == nil {
			t.Fatal("expected SwitchToNativeLite to fail on corrupt data.img")
		}
		cur, err := h.Current()
		if err != nil || cur.ID != "oldqemu" || cur.NativeLite() {
			t.Fatalf("failed switch altered active install: %+v err=%v", cur, err)
		}
		if !isRegularFile(h.ImagePath()) {
			t.Fatal("failed switch moved data.img away")
		}
		if !isDirPath(h.path("assets", "oldqemu")) {
			t.Fatal("failed switch pruned old runtime assets")
		}
		// Download failure must also leave data.img intact.
		badPin := pin
		badPin.Platforms = map[string]NativePlatformPin{
			"linux-amd64": {
				Asset:  "native-runtime-linux-amd64.zip",
				URL:    "https://example.invalid/bad.zip",
				SHA256: strings.Repeat("0", 64),
				Size:   int64(len(archive)),
			},
		}
		if _, _, err := h.SwitchToNativeLite(context.Background(), &fakeFetcher{body: archive}, badPin, "linux", "amd64", time.Now(), nil, nil); err == nil {
			t.Fatal("expected SwitchToNativeLite to fail on checksum mismatch")
		}
		if !isRegularFile(h.ImagePath()) {
			t.Fatal("failed download moved data.img away")
		}
	})

	t.Run("legacy Linux native keeps NativeLiteNext false", func(t *testing.T) {
		h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
		if err := os.MkdirAll(h.path(nativeDir, "data"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(h.path("installed.json"), Installed{Kind: ManagerGuest, ID: "legacynat", Runner: NativeRunner, Port: 41235}); err != nil {
			t.Fatal(err)
		}
		if h.NativeLiteNext(true) {
			t.Fatal("NativeLiteNext must return false for an installed legacy Linux native wrapper")
		}
	})

	t.Run("per-key 500 retries do not degrade account, parked 2FA login can start over, and stop clears templates", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		script := []byte("#!/bin/sh\nAMDL_FAKE_NATIVE_LITE=1 exec '" + exe + "' \"$@\"\n")
		archive := fakeNativeRuntimeZip(t, "linux", script)
		zipPath := filepath.Join(t.TempDir(), "native-runtime-linux-amd64.zip")
		if err := os.WriteFile(zipPath, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
		in, err := h.ImportNativeLite(zipPath, "linux", "amd64", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		sup := newWatchedSupervisor(t, h, "", "", io.Discard)
		sup.goos = "linux"
		var staleCount atomic.Int32
		sup.SetOnTemplatesStale(func() { staleCount.Add(1) })
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { sup.Run(ctx); close(done) }()
		defer func() {
			cancel()
			<-done
		}()
		waitMode(t, sup, "serving")

		// 1. Start a login -> parked at 2FA prompt.
		first, err := sup.StartLogin(context.Background(), "retry@example.com", "pw1")
		if err != nil || first.Status != wrapper.LoginStatusNeedsTwoStep {
			t.Fatalf("first login = %+v err=%v, want needs_2fa", first, err)
		}
		// 2. Start over with fresh credentials for the SAME Apple ID without submitting code.
		second, err := sup.StartLogin(context.Background(), "retry@example.com", "pw2")
		if err != nil || second.Status != wrapper.LoginStatusNeedsTwoStep {
			t.Fatalf("start-over login = %+v err=%v, want needs_2fa (not 409)", second, err)
		}
		res2, err := sup.SubmitTwoStepCode(context.Background(), second.LoginID, "123456")
		if err != nil || res2.Status != wrapper.LoginStatusLoggedIn {
			t.Fatalf("SubmitTwoStepCode after start-over: %+v err=%v", res2, err)
		}

		// 3. Hammer 5 failing /key calls (adamId=failkey -> code 500); account must remain healthy.
		// Disable keep-alives so idle client sockets do not stall hub shutdown.
		keyClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		base := in.URL()
		for i := 0; i < 5; i++ {
			resp, err := keyClient.Get(base + "/key?adamId=failkey&uri=skd://fail")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
		// Healthy /key must still succeed immediately on the same account.
		resp, err := keyClient.Get(base + "/key?adamId=12345&uri=skd://ok")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var env struct {
			Code *int `json:"code"`
		}
		if err := json.Unmarshal(raw, &env); err != nil || env.Code == nil || *env.Code != 0 {
			t.Fatalf("healthy /key after 5 failing keys got %s, want code=0", string(raw))
		}

		// 4. Stopping and restarting the supervisor must invalidate cached templates.
		beforeStop := staleCount.Load()
		if err := h.SetEnabled(false); err != nil {
			t.Fatal(err)
		}
		waitMode(t, sup, "stopped")
		if staleCount.Load() <= beforeStop {
			t.Fatalf("expected onTemplatesStale on hub stop (before=%d after=%d)", beforeStop, staleCount.Load())
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNativePinProtocolV2ValidationAndFallback(t *testing.T) {
	t.Parallel()
	// 1. BuiltinNative must be a valid protocol-v2 pin on all three platforms.
	if BuiltinNative.ProtocolVersion != NativeProtocolVersion {
		t.Fatalf("BuiltinNative.ProtocolVersion = %d, want %d", BuiltinNative.ProtocolVersion, NativeProtocolVersion)
	}
	if BuiltinNative.Tag != "runtime-0ac3c62cb78f" {
		t.Fatalf("BuiltinNative.Tag = %q, want runtime-0ac3c62cb78f", BuiltinNative.Tag)
	}
	for _, plat := range [][2]string{{"darwin", "arm64"}, {"linux", "amd64"}, {"windows", "amd64"}} {
		if err := BuiltinNative.valid(plat[0], plat[1]); err != nil {
			t.Fatalf("BuiltinNative.valid(%s, %s): %v", plat[0], plat[1], err)
		}
	}

	// 2. Non-v2 pins (missing, v1, v3) are rejected by valid() and InstallNativeLite().
	raw := fakeNativeRuntimeZip(t, "linux", []byte("#!/bin/sh\n"))
	for _, badVer := range []int{0, 1, 3} {
		p := nativePinFor(raw, "linux", "amd64", "11223344556677889900aabbccddeeff00112233")
		p.ProtocolVersion = badVer
		if err := p.valid("linux", "amd64"); err == nil {
			t.Fatalf("NativePin with protocol_version=%d unexpectedly validated", badVer)
		}
		h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
		if _, err := h.InstallNativeLite(context.Background(), &fakeFetcher{body: raw}, p, "linux", "amd64", time.Now(), nil); err == nil {
			t.Fatalf("InstallNativeLite unexpectedly accepted protocol_version=%d", badVer)
		}
	}

	// 3. Remote 404 on native-lite-runtime-v2.json falls back cleanly to BuiltinNative v2.
	var seenURL string
	client404 := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenURL = r.URL.String()
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Body:       io.NopCloser(strings.NewReader("not found")),
				Header:     make(http.Header),
			}, nil
		}),
	}
	pin, source, err := CurrentNativePin(context.Background(), client404, "linux", "amd64")
	if err != nil {
		t.Fatalf("CurrentNativePin(404): %v", err)
	}
	if seenURL != NativeManifestURL {
		t.Fatalf("requested URL = %q, want %q", seenURL, NativeManifestURL)
	}
	if source != "builtin" || pin.ProtocolVersion != NativeProtocolVersion || pin.Tag != BuiltinNative.Tag {
		t.Fatalf("CurrentNativePin(404) = (%+v, %q), want builtin v2 %q", pin, source, BuiltinNative.Tag)
	}

	// 4. Remote v1 pin is rejected and falls back to BuiltinNative v2.
	v1Pin := nativePinFor(raw, "linux", "amd64", "9999999999999999999999999999999999999999")
	v1Pin.ProtocolVersion = 1
	v1JSON, _ := json.Marshal(v1Pin)
	clientV1 := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(bytes.NewReader(v1JSON)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	pin, source, err = CurrentNativePin(context.Background(), clientV1, "linux", "amd64")
	if err != nil {
		t.Fatalf("CurrentNativePin(v1): %v", err)
	}
	if source != "builtin" || pin.Commit != BuiltinNative.Commit {
		t.Fatalf("CurrentNativePin(v1) = (%+v, %q), want fallback to builtin v2", pin, source)
	}

	// 5. Valid remote v2 pin is accepted with source == "manifest".
	v2Pin := nativePinFor(raw, "linux", "amd64", "abcdef1234567890abcdef1234567890abcdef12")
	v2JSON, _ := json.Marshal(v2Pin)
	clientV2 := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Status:     "200 OK",
				Body:       io.NopCloser(bytes.NewReader(v2JSON)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	pin, source, err = CurrentNativePin(context.Background(), clientV2, "linux", "amd64")
	if err != nil {
		t.Fatalf("CurrentNativePin(v2): %v", err)
	}
	if source != "manifest" || pin.Commit != v2Pin.Commit || pin.ProtocolVersion != NativeProtocolVersion {
		t.Fatalf("CurrentNativePin(v2) = (%+v, %q), want manifest v2", pin, source)
	}
}

func TestNativeLiteV1UpgradePreservesAccountsAndBootsV2(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake server requires unix")
	}
	h := Home{Dir: filepath.Join(t.TempDir(), "wrapper")}
	if err := h.prepare(); err != nil {
		t.Fatal(err)
	}
	// Seed a legacy v1 native-lite installation (missing protocol_version) with an active signed-in account.
	oldPort, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	oldID := "ea6afb51cae5"
	if err := os.MkdirAll(h.path("assets", oldID), 0o700); err != nil {
		t.Fatal(err)
	}
	v1Installed := Installed{
		Kind:   ManagerGuest,
		Runner: NativeLiteRunner,
		ID:     oldID,
		Commit: "ea6afb51cae507f7b78815af4d8d3951402abcac",
		SHA256: strings.Repeat("a", 64),
		Source: "release runtime-ea6afb51cae5",
		Port:   oldPort,
	}
	if err := writeJSON(h.path("installed.json"), v1Installed); err != nil {
		t.Fatal(err)
	}
	acctID := InstanceID("alice-cn@example.com")
	acctDir := h.path(nativeLiteDir, "instances", acctID)
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(acctDir, "MUSIC_TOKEN"), []byte("tok-preserved\n"), 0o600)
	_ = os.WriteFile(filepath.Join(acctDir, "STOREFRONT_ID"), []byte("cn\n"), 0o600)
	_ = os.WriteFile(filepath.Join(acctDir, "APPLE_ID"), []byte("alice-cn@example.com\n"), 0o600)
	_ = os.WriteFile(filepath.Join(acctDir, "ANDROID_ID"), []byte("deadbeef\n"), 0o600)
	if err := writeNativeRegistry(h.path(nativeLiteDir, "instances.json"), []registryEntry{
		{ID: acctID, Name: "alice-cn@example.com", Region: "cn"},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Inspecting v1 installed.json must report incompatible / NeedsUpdate, and NewSupervisor must refuse to run it.
	cur, err := h.Current()
	if err != nil {
		t.Fatalf("Current(): %v", err)
	}
	if !cur.NativeLiteIncompatible() || !cur.NeedsUpdate() {
		t.Fatalf("v1 installed record not detected as incompatible: %+v", cur)
	}
	if _, err := NewSupervisor(h, "", "", io.Discard); err == nil || !strings.Contains(err.Error(), "protocol v1") {
		t.Fatalf("NewSupervisor(v1) err = %v, want protocol v1 upgrade error", err)
	}

	// 2. Upgrading via InstallNativeLite with a v2 pin replaces the runtime, preserves the port and signed-in accounts.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := []byte("#!/bin/sh\nAMDL_FAKE_NATIVE_LITE=1 exec '" + exe + "' \"$@\"\n")
	raw := fakeNativeRuntimeZip(t, "linux", script)
	v2Pin := nativePinFor(raw, "linux", "amd64", "3320bd6aa8a748d08c73da7a46241e5b1dad818d")
	in2, err := h.InstallNativeLite(context.Background(), &fakeFetcher{body: raw}, v2Pin, "linux", "amd64", time.Now(), nil)
	if err != nil {
		t.Fatalf("InstallNativeLite(v2): %v", err)
	}
	if in2.ProtocolVersion != NativeProtocolVersion || in2.NativeLiteIncompatible() || in2.NeedsUpdate() {
		t.Fatalf("upgraded record still incompatible: %+v", in2)
	}
	if in2.Port != oldPort {
		t.Fatalf("upgraded port = %d, want preserved %d", in2.Port, oldPort)
	}
	if isDirPath(h.path("assets", oldID)) {
		t.Fatalf("old v1 runtime dir %s was not pruned", oldID)
	}
	if got := readTrimmedFile(filepath.Join(acctDir, "MUSIC_TOKEN")); got != "tok-preserved" {
		t.Fatalf("preserved account token = %q, want tok-preserved", got)
	}

	// 3. Supervisor boots the upgraded v2 runtime and immediately serves the preserved account without re-login.
	sup := newWatchedSupervisor(t, h, "", "", io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { sup.Run(ctx); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	waitMode(t, sup, "serving")

	deadline := time.Now().Add(10 * time.Second)
	for {
		tok, err := h.InstanceToken(context.Background(), acctID)
		if err == nil && tok.MusicToken == "tok-preserved" && tok.Region == "cn" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("preserved account did not come ready after v2 upgrade: tok=%+v err=%v", tok, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestEnsureNativeLiteBundleIdempotentAndUpgrade(t *testing.T) {
	t.Parallel()
	h := Home{Dir: t.TempDir()}
	zip1Path := filepath.Join(t.TempDir(), "native-runtime-v1.zip")
	if err := os.WriteFile(zip1Path, fakeNativeRuntimeZip(t, "linux", []byte("#!/bin/sh\necho v1\n")), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. First call imports the bundle.
	in1, updated, err := h.EnsureNativeLiteBundle(zip1Path, "linux", "amd64", time.Now())
	if err != nil {
		t.Fatalf("EnsureNativeLiteBundle(first): %v", err)
	}
	if !updated || !in1.NativeLite() || in1.Port == 0 {
		t.Fatalf("first import = (%+v, updated=%v), want updated native-lite with port", in1, updated)
	}

	// Seed a signed-in account that must survive bundle upgrades.
	acctDir := h.path(nativeLiteDir, "instances", "11111111-1111-1111-1111-111111111111")
	if err := os.MkdirAll(acctDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(acctDir, "MUSIC_TOKEN"), []byte("tok-keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Second call with the same bundle is a no-op.
	in2, updated, err := h.EnsureNativeLiteBundle(zip1Path, "linux", "amd64", time.Now())
	if err != nil {
		t.Fatalf("EnsureNativeLiteBundle(same): %v", err)
	}
	if updated || in2.ID != in1.ID || in2.Port != in1.Port {
		t.Fatalf("same bundle = (%+v, updated=%v), want no-op matching %+v", in2, updated, in1)
	}

	// 3. Newer bundle replaces runtime assets, prunes old dir, and preserves account + port.
	zip2Path := filepath.Join(t.TempDir(), "native-runtime-v2.zip")
	if err := os.WriteFile(zip2Path, fakeNativeRuntimeZip(t, "linux", []byte("#!/bin/sh\necho v2\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	in3, updated, err := h.EnsureNativeLiteBundle(zip2Path, "linux", "amd64", time.Now())
	if err != nil {
		t.Fatalf("EnsureNativeLiteBundle(upgrade): %v", err)
	}
	if !updated || in3.ID == in1.ID || in3.Port != in1.Port {
		t.Fatalf("upgrade = (%+v, updated=%v), want new ID and preserved port %d", in3, updated, in1.Port)
	}
	if isDirPath(h.path("assets", in1.ID)) {
		t.Fatalf("old runtime dir %s was not pruned", in1.ID)
	}
	if got := readTrimmedFile(filepath.Join(acctDir, "MUSIC_TOKEN")); got != "tok-keep" {
		t.Fatalf("preserved account token = %q, want tok-keep", got)
	}
}

func TestDockerfileAllinoneNativePinMatchesBuiltin(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "deploy", "server", "Dockerfile.allinone")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var gotTag, gotSHA string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "ARG NATIVE_LITE_TAG="); ok {
			gotTag = strings.TrimSpace(v)
		}
		if v, ok := strings.CutPrefix(line, "ARG NATIVE_LITE_SHA256="); ok {
			gotSHA = strings.TrimSpace(v)
		}
	}
	plat, err := BuiltinNative.Platform("linux", "amd64")
	if err != nil {
		t.Fatalf("BuiltinNative linux/amd64: %v", err)
	}
	if gotTag != BuiltinNative.Tag {
		t.Fatalf("Dockerfile.allinone NATIVE_LITE_TAG = %q, want %q (update Dockerfile.allinone alongside native_pin.go)", gotTag, BuiltinNative.Tag)
	}
	if gotSHA != plat.SHA256 {
		t.Fatalf("Dockerfile.allinone NATIVE_LITE_SHA256 = %q, want %q (update Dockerfile.allinone alongside native_pin.go)", gotSHA, plat.SHA256)
	}
}
