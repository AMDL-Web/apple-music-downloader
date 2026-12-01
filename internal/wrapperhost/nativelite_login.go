package wrapperhost

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"amdl/internal/sysproc"
)

const (
	nativeLoginTimeout = 90 * time.Second
	nativeCancelWait   = 10 * time.Second
	nativePollEvery    = 150 * time.Millisecond
)

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// nativeInstanceID matches wrapper-manager's canonical UUIDv5 over the nil
// namespace so migrated accounts preserve their stable instance IDs.
func nativeInstanceID(username string) string {
	h := sha1.New()
	h.Write(make([]byte, 16))
	h.Write([]byte(username))
	b := h.Sum(nil)[:16]
	b[6] = b[6]&0x0f | 0x50
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func writeFileDurably(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = syncDir(filepath.Dir(path))
	return nil
}

func readNativeRegistry(path string) ([]registryEntry, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []registryEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func writeNativeRegistry(path string, entries []registryEntry) error {
	if entries == nil {
		entries = []registryEntry{}
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return err
	}
	return writeFileDurably(path, append(raw, '\n'), 0o600)
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

func hasNativeSessionFiles(dir string) bool {
	return isRegularFile(filepath.Join(dir, "MUSIC_TOKEN")) &&
		isRegularFile(filepath.Join(dir, "STOREFRONT_ID"))
}

func readTrimmedFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func nativeRuntimeLibDir(runtimeDir string) string {
	sub := filepath.Join(runtimeDir, "runtime")
	if isDirPath(sub) {
		return sub
	}
	return runtimeDir
}

// prepareNativeAccountDir normalizes session metadata across x86_64 wrapper-lite
// and arm64 macOS native-lite layouts (ANDROID_ID <-> device-id, flat sqlitedb on darwin).
func prepareNativeAccountDir(dir, goos string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	androidIDPath := filepath.Join(dir, "ANDROID_ID")
	deviceIDPath := filepath.Join(dir, "device-id")
	hasAndroid := isRegularFile(androidIDPath)
	hasDevice := isRegularFile(deviceIDPath)
	switch {
	case hasAndroid && !hasDevice:
		if id := readTrimmedFile(androidIDPath); id != "" {
			_ = writeFileDurably(deviceIDPath, []byte(id), 0o600)
		}
	case hasDevice && !hasAndroid:
		if id := readTrimmedFile(deviceIDPath); id != "" {
			_ = writeFileDurably(androidIDPath, []byte(id+"\n"), 0o600)
		}
	}
	if goos == "darwin" {
		mplDir := filepath.Join(dir, "mpl_db")
		if entries, err := os.ReadDir(mplDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || !strings.Contains(ent.Name(), ".sqlitedb") {
					continue
				}
				src := filepath.Join(mplDir, ent.Name())
				dst := filepath.Join(dir, ent.Name())
				srcInfo, serr := os.Stat(src)
				if serr != nil || !srcInfo.Mode().IsRegular() {
					continue
				}
				dstInfo, derr := os.Stat(dst)
				if derr == nil && !srcInfo.ModTime().After(dstInfo.ModTime()) {
					continue
				}
				if err := copyFile(src, dst, 0o600); err != nil {
					return fmt.Errorf("flatten macOS session database %s: %w", ent.Name(), err)
				}
			}
			// Remove mpl_db after flattening: the macOS core loader copies
			// files out of mpl_db into the account root on every start, which
			// would otherwise overwrite live updates with the original copies.
			if err := os.RemoveAll(mplDir); err != nil {
				return fmt.Errorf("remove migrated mpl_db: %w", err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func nativeServeArgs(runtimeDir, accountDir, goos string, port int) (args []string, env []string) {
	if goos == "darwin" {
		libDir := nativeRuntimeLibDir(runtimeDir)
		args = []string{
			"--runtime-dir", libDir,
			"--base-dir", accountDir,
			"--serve",
			"--host", "127.0.0.1",
			"--port", strconv.Itoa(port),
		}
		env = []string{"NATIVE_RUNTIME_DIR=" + libDir, "NATIVE_LITE_RUNTIME_DIR=" + libDir}
		return args, env
	}
	args = []string{
		"--runtime-dir", runtimeDir,
		"--base-dir", accountDir,
		"--host", "127.0.0.1",
		"--port", strconv.Itoa(port),
		"--log-level", "info",
	}
	return args, nil
}

func nativeLoginArgs(runtimeDir, accountDir, goos, username, password string) (args []string, env []string, jsonStdin bool) {
	if goos == "darwin" {
		libDir := nativeRuntimeLibDir(runtimeDir)
		args = []string{
			"--runtime-dir", libDir,
			"--base-dir", accountDir,
			"--authenticate",
			"--code-from-file", filepath.Join(accountDir, "2fa.txt"),
		}
		env = []string{"NATIVE_RUNTIME_DIR=" + libDir, "NATIVE_LITE_RUNTIME_DIR=" + libDir}
		return args, env, true
	}
	args = []string{
		"--runtime-dir", runtimeDir,
		"--login", username + ":" + password,
		"--code-from-file",
		"--base-dir", accountDir,
	}
	return args, nil, false
}

func checkNativeCredentials(username, password string) string {
	if username == "" || password == "" {
		return "missing username or password"
	}
	if strings.ContainsAny(username, ":\x00\r\n") {
		return "the username must not contain a colon or a control line break"
	}
	if strings.ContainsAny(password, "\x00\r\n") {
		return "the password must not contain a NUL or a line break"
	}
	return ""
}

// nativeChild is one running native-lite-server child process.
type nativeChild struct {
	cmd           *exec.Cmd
	stdin         io.WriteCloser
	done          chan struct{}
	output        chan struct{}
	err           error
	budgetRecycle atomic.Bool
}

func startNativeChild(bin, dir string, args, env []string, wantStdin bool, onLine func(string)) (*nativeChild, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	sysproc.NoConsole(cmd)
	tieNative(cmd)
	setNativeProcGroup(cmd)
	var stdin io.WriteCloser
	if wantStdin {
		var err error
		stdin, err = cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Start(); err != nil {
		if stdin != nil {
			_ = stdin.Close()
		}
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	_ = w.Close()
	if err := adopt(cmd.Process); err != nil {
		signalNativeGroup(cmd, true)
		_ = cmd.Wait()
		if stdin != nil {
			_ = stdin.Close()
		}
		_ = r.Close()
		return nil, err
	}
	p := &nativeChild{
		cmd:    cmd,
		stdin:  stdin,
		done:   make(chan struct{}),
		output: make(chan struct{}),
	}
	go func() {
		defer close(p.output)
		defer r.Close()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			if onLine != nil {
				onLine(strings.TrimRight(sc.Text(), "\r"))
			}
		}
	}()
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

func (p *nativeChild) exitCode() int {
	if p == nil || p.err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(p.err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

func (p *nativeChild) kill() {
	if p == nil {
		return
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	signalNativeGroup(p.cmd, true)
	<-p.done
	signalNativeGroup(p.cmd, true)
}

func (p *nativeChild) terminate(grace time.Duration) {
	if p == nil {
		return
	}
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	signalNativeGroup(p.cmd, false)
	select {
	case <-p.done:
	case <-time.After(grace):
		p.kill()
	}
}

type nativeLogin struct {
	id         string
	username   string
	stagingDir string
	finalDir   string

	proc     *nativeChild
	prompted chan struct{}
	done     chan struct{}
	aborted  chan struct{}
	settled  chan struct{}

	promptOnce sync.Once
	abortOnce  sync.Once

	mu        sync.Mutex
	answered  bool
	verifying bool
	lastErr   string
	reply     hubReply
}

func (l *nativeLogin) markPrompted() { l.promptOnce.Do(func() { close(l.prompted) }) }

// isParkedForCode reports whether l is waiting at the two-step prompt with no
// verification attempt in flight (so starting over with fresh credentials can
// safely abort and replace it).
func (l *nativeLogin) isParkedForCode() bool {
	if !isClosed(l.prompted) || isClosed(l.done) || isClosed(l.aborted) || isClosed(l.settled) {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.answered && !l.verifying
}

func (l *nativeLogin) setLastErr(msg string) {
	l.mu.Lock()
	l.lastErr = msg
	l.mu.Unlock()
}

func (l *nativeLogin) getLastErr() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastErr
}

func (l *nativeLogin) abort() {
	l.abortOnce.Do(func() {
		close(l.aborted)
		if l.proc != nil {
			go l.proc.kill()
		}
	})
}

func (l *nativeLogin) waitSettled(d time.Duration) {
	select {
	case <-l.settled:
	case <-time.After(d):
	}
}

func parseDarwinAuthTwoFactor(line string) bool {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return false
	}
	var ev struct {
		Event string `json:"event"`
	}
	return json.Unmarshal([]byte(line), &ev) == nil && ev.Event == "twoFactorRequired"
}

func parseDarwinAuthError(line string) string {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "{") {
		return ""
	}
	var ev struct {
		Event   string `json:"event"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal([]byte(line), &ev) != nil {
		return ""
	}
	if ev.Event == "error" || ev.Event == "failed" {
		if ev.Message != "" {
			return ev.Message
		}
		return ev.Error
	}
	return ""
}

func (h *nativeHub) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		hubFailure(http.StatusMethodNotAllowed, "method not allowed").write(w)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		hubFailure(http.StatusBadRequest, "invalid login request").write(w)
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.Code = strings.TrimSpace(req.Code)
	if msg := checkNativeCredentials(req.Username, req.Password); msg != "" {
		hubFailure(http.StatusBadRequest, msg).write(w)
		return
	}

	id := nativeInstanceID(req.Username)
	if req.Code != "" {
		if !twoStepCode.MatchString(req.Code) {
			hubFailure(http.StatusBadRequest, "invalid 2fa code: expected 6 digits").write(w)
			return
		}
		h.submitLoginCode(r.Context(), id, req.Code).write(w)
		return
	}

	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		hubFailure(http.StatusServiceUnavailable, "wrapper hub is stopping").write(w)
		return
	}
	if prev, pending := h.logins[id]; pending {
		if !prev.isParkedForCode() {
			h.mu.Unlock()
			hubFailure(http.StatusConflict, "login already pending for this account").write(w)
			return
		}
		delete(h.logins, id)
		h.mu.Unlock()
		prev.abort()
		prev.waitSettled(nativeCancelWait)
		h.mu.Lock()
		if h.stopping {
			h.mu.Unlock()
			hubFailure(http.StatusServiceUnavailable, "wrapper hub is stopping").write(w)
			return
		}
		if _, pending := h.logins[id]; pending {
			h.mu.Unlock()
			hubFailure(http.StatusConflict, "login already pending for this account").write(w)
			return
		}
	}
	existing := false
	for _, a := range h.accounts {
		if a.id == id {
			existing = true
			break
		}
	}
	if !existing && len(h.accounts)+len(h.logins) >= MaxAccounts {
		h.mu.Unlock()
		hubFailure(http.StatusConflict, "max accounts reached (10)").write(w)
		return
	}

	stagingDir := filepath.Join(h.instancesDir, id+".login")
	finalDir := filepath.Join(h.instancesDir, id)
	_ = os.RemoveAll(stagingDir)
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		h.mu.Unlock()
		hubFailure(http.StatusInternalServerError, fmt.Sprintf("prepare login dir: %v", err)).write(w)
		return
	}

	l := &nativeLogin{
		id:         id,
		username:   req.Username,
		stagingDir: stagingDir,
		finalDir:   finalDir,
		prompted:   make(chan struct{}),
		done:       make(chan struct{}),
		aborted:    make(chan struct{}),
		settled:    make(chan struct{}),
	}
	h.logins[id] = l
	h.mu.Unlock()

	args, env, jsonStdin := nativeLoginArgs(h.runtimeDir, stagingDir, h.goos, req.Username, req.Password)
	p, err := startNativeChild(h.serverBin, h.runtimeDir, args, env, jsonStdin, func(line string) {
		h.logLine(fmt.Sprintf("[native-lite login %s] %s", id[:8], line))
		if h.goos == "darwin" {
			if parseDarwinAuthTwoFactor(line) {
				l.markPrompted()
				return
			}
			if msg := parseDarwinAuthError(line); msg != "" {
				l.setLastErr(msg)
			}
			return
		}
		low := strings.ToLower(line)
		if strings.Contains(low, "2fa") || strings.Contains(low, "verification code") || strings.Contains(low, "waiting for") {
			l.markPrompted()
		}
		if strings.Contains(low, "authentication failed") || strings.Contains(low, "invalid credentials") || strings.Contains(low, "bad credentials") {
			l.setLastErr(line)
		}
	})
	if err != nil {
		_ = os.RemoveAll(stagingDir)
		close(l.settled)
		h.finishLogin(l, hubFailure(http.StatusInternalServerError, fmt.Sprintf("start login process: %v", err)))
		l.reply.write(w)
		return
	}
	l.proc = p
	if jsonStdin && p.stdin != nil {
		creds, _ := json.Marshal(struct {
			Username string `json:"username"`
			Password string `json:"password"`
		}{Username: req.Username, Password: req.Password})
		_, _ = p.stdin.Write(append(creds, '\n'))
		_ = p.stdin.Close()
	}

	go h.watchLogin(l)
	h.waitLogin(r.Context(), l, true).write(w)
}

func (h *nativeHub) watchLogin(l *nativeLogin) {
	<-l.proc.done
	<-l.proc.output
	code := l.proc.exitCode()
	if !isClosed(l.aborted) && code == 0 && hasNativeSessionFiles(l.stagingDir) {
		h.finalizeLogin(l)
		return
	}
	_ = os.RemoveAll(l.stagingDir)
	close(l.settled)
	var msg string
	switch {
	case isClosed(l.aborted):
		msg = "login canceled"
	case l.getLastErr() != "":
		msg = l.getLastErr()
	case code != 0:
		msg = fmt.Sprintf("login failed (exit code %d)", code)
	default:
		msg = "login failed: login process exited without caching tokens"
	}
	h.finishLogin(l, hubFailure(http.StatusUnauthorized, msg))
}

func (h *nativeHub) finalizeLogin(l *nativeLogin) {
	// Stop any running process for this account before replacing its directory.
	h.stopAccountByID(l.id, false)

	_ = os.Remove(filepath.Join(l.stagingDir, "2fa.txt"))
	_ = writeFileDurably(filepath.Join(l.stagingDir, "APPLE_ID"), []byte(l.username+"\n"), 0o600)
	_ = prepareNativeAccountDir(l.stagingDir, h.goos)
	_ = os.RemoveAll(l.finalDir)
	if err := os.Rename(l.stagingDir, l.finalDir); err != nil {
		_ = os.RemoveAll(l.stagingDir)
		close(l.settled)
		h.finishLogin(l, hubFailure(http.StatusInternalServerError, fmt.Sprintf("save session failed: %v", err)))
		return
	}
	region := strings.ToLower(readTrimmedFile(filepath.Join(l.finalDir, "STOREFRONT_ID")))
	h.upsertAccount(l.id, l.username, region)
	close(l.settled)

	// Wait briefly for the newly spawned serving process to answer /status.
	if err := h.waitAccountReady(l.id, 45*time.Second); err != nil {
		h.finishLogin(l, hubFailure(http.StatusInternalServerError, fmt.Sprintf("logged in, but native-lite did not become ready: %v", err)))
		return
	}
	h.finishLogin(l, hubSuccess(map[string]any{"loginId": l.id}))
}

func (h *nativeHub) finishLogin(l *nativeLogin, rep hubReply) {
	h.mu.Lock()
	l.reply = rep
	if h.logins[l.id] == l {
		delete(h.logins, l.id)
	}
	h.mu.Unlock()
	close(l.done)
}

func (h *nativeHub) waitLogin(ctx context.Context, l *nativeLogin, mayPrompt bool) hubReply {
	timer := time.NewTimer(nativeLoginTimeout)
	defer timer.Stop()
	var prompted <-chan struct{}
	if mayPrompt {
		prompted = l.prompted
	}
	for {
		select {
		case <-l.done:
			return l.reply
		case <-prompted:
			prompted = nil
			if isClosed(l.done) {
				return l.reply
			}
			l.mu.Lock()
			first := !l.answered
			l.answered = true
			l.mu.Unlock()
			if first {
				return hubReply{
					Code: 2,
					Msg:  "2fa code require",
					Data: map[string]any{"loginId": l.id},
				}
			}
		case <-ctx.Done():
			l.abort()
			l.waitSettled(nativeCancelWait)
			return hubFailure(http.StatusRequestTimeout, "login canceled")
		case <-timer.C:
			l.abort()
			return hubFailure(http.StatusGatewayTimeout, "login timeout")
		}
	}
}

func (h *nativeHub) submitLoginCode(ctx context.Context, id, code string) hubReply {
	h.mu.Lock()
	l := h.logins[id]
	h.mu.Unlock()
	if l == nil || !isClosed(l.prompted) || isClosed(l.aborted) || isClosed(l.settled) {
		return hubFailure(http.StatusNotFound, "no pending login for this account, restart login without code")
	}
	l.mu.Lock()
	if l.verifying {
		l.mu.Unlock()
		return hubFailure(http.StatusConflict, "two-step verification already in progress")
	}
	l.verifying = true
	l.mu.Unlock()
	if err := writeFileDurably(filepath.Join(l.stagingDir, "2fa.txt"), []byte(code+"\n"), 0o600); err != nil {
		l.mu.Lock()
		l.verifying = false
		l.mu.Unlock()
		return hubFailure(http.StatusInternalServerError, fmt.Sprintf("write 2fa code: %v", err))
	}
	return h.waitLogin(ctx, l, false)
}

func isClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
