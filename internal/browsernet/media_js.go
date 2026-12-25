package browsernet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"syscall/js"
)

// ErrUnsafeBrowserRedirect reports that a browser Fetch media request targeted
// an unsafe URL or received an opaque/disallowed redirect.
var ErrUnsafeBrowserRedirect = errors.New("browsernet: unsafe media redirect")

func browserPageOrigin() *url.URL {
	loc := js.Global().Get("location")
	if !loc.Truthy() {
		return nil
	}
	raw := strings.TrimSpace(loc.Get("origin").String())
	if raw == "" || raw == "null" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Hostname() == "" {
		return nil
	}
	return u
}

func canonicalBrowserHost(host string) string {
	return strings.TrimRight(strings.ToLower(strings.TrimSpace(host)), ".")
}

func effectiveBrowserPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func sameBrowserOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) &&
		canonicalBrowserHost(a.Hostname()) == canonicalBrowserHost(b.Hostname()) &&
		effectiveBrowserPort(a) == effectiveBrowserPort(b)
}

func sameBrowserOriginOrUpgrade(prev, next *url.URL) bool {
	if canonicalBrowserHost(prev.Hostname()) != canonicalBrowserHost(next.Hostname()) {
		return false
	}
	if effectiveBrowserPort(prev) == effectiveBrowserPort(next) {
		return true
	}
	return strings.EqualFold(prev.Scheme, "http") && effectiveBrowserPort(prev) == "80" &&
		strings.EqualFold(next.Scheme, "https") && effectiveBrowserPort(next) == "443"
}

func isPublicBrowserIP(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return false
	}
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 0 || b[0] >= 240 {
			return false
		}
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return false
		}
		if b[0] == 192 && b[1] == 0 && b[2] == 2 {
			return false
		}
		if b[0] == 198 && (b[1] == 18 || b[1] == 19 || (b[1] == 51 && b[2] == 100)) {
			return false
		}
		if b[0] == 203 && b[1] == 0 && b[2] == 113 {
			return false
		}
	} else if addr.Is6() {
		b := addr.As16()
		if b[0] == 0x00 && b[1] == 0x64 && b[2] == 0xff && b[3] == 0x9b &&
			((b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 && b[8] == 0 && b[9] == 0 && b[10] == 0 && b[11] == 0) ||
				(b[4] == 0 && b[5] == 1)) {
			return false
		}
		if b[0] == 0 && b[1] == 0 && b[2] == 0 && b[3] == 0 &&
			b[4] == 0 && b[5] == 0 && b[6] == 0 && b[7] == 0 &&
			b[8] == 0xff && b[9] == 0xff && b[10] == 0 && b[11] == 0 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x00 && b[3] == 0x00 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x02 {
			return false
		}
		if b[0] == 0x20 && b[1] == 0x01 && b[2] == 0x0d && b[3] == 0xb8 {
			return false
		}
	}
	return true
}

func isValidPublicBrowserHostname(host string) bool {
	if host == "" || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	if host == "localhost" ||
		host == "metadata.goog" ||
		strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") ||
		strings.HasSuffix(host, ".localdomain") ||
		strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".home.arpa") ||
		strings.HasSuffix(host, ".metadata.goog") {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	tld := labels[len(labels)-1]
	if strings.HasPrefix(tld, "0x") {
		return false
	}
	allDigits := true
	for i := 0; i < len(tld); i++ {
		if tld[i] < '0' || tld[i] > '9' {
			allDigits = false
			break
		}
	}
	return !allDigits
}

func isAppleBrowserCDNHost(host string) bool {
	h := canonicalBrowserHost(host)
	if !isValidPublicBrowserHostname(h) {
		return false
	}
	for _, suffix := range []string{
		".apple.com",
		".cdn-apple.com",
		".mzstatic.com",
		".aaplimg.com",
		".akamaized.net",
		".akadns.net",
	} {
		if len(h) > len(suffix) && strings.HasSuffix(h, suffix) {
			return true
		}
	}
	return false
}

func isStandardBrowserPort(u *url.URL) bool {
	p := u.Port()
	return p == "" || p == "80" || p == "443"
}

func validateBrowserMediaURL(u *url.URL, pageOrigin *url.URL) error {
	if u == nil {
		return fmt.Errorf("%w: missing URL", ErrUnsafeBrowserRedirect)
	}
	scheme := strings.ToLower(u.Scheme)
	if (scheme != "http" && scheme != "https") || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("%w: scheme must be http or https with a host", ErrUnsafeBrowserRedirect)
	}
	if u.User != nil {
		return fmt.Errorf("%w: embedded credentials are not allowed", ErrUnsafeBrowserRedirect)
	}
	if strings.Contains(u.Host, `\`) || strings.HasSuffix(u.Host, ":") {
		return fmt.Errorf("%w: invalid host or port", ErrUnsafeBrowserRedirect)
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return fmt.Errorf("%w: invalid port", ErrUnsafeBrowserRedirect)
		}
	}
	if sameBrowserOrigin(u, pageOrigin) {
		return nil
	}
	host := canonicalBrowserHost(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		if !isPublicBrowserIP(ip) {
			return fmt.Errorf("%w: non-public IP %s", ErrUnsafeBrowserRedirect, ip.Unmap())
		}
		return nil
	}
	if !isValidPublicBrowserHostname(host) {
		return fmt.Errorf("%w: disallowed host %q", ErrUnsafeBrowserRedirect, host)
	}
	return nil
}

func validateBrowserRedirectTarget(prev, next, pageOrigin *url.URL) error {
	if err := validateBrowserMediaURL(next, pageOrigin); err != nil {
		return err
	}
	if strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(next.Scheme, "https") {
		return fmt.Errorf("%w: HTTPS to HTTP redirect downgrade blocked", ErrUnsafeBrowserRedirect)
	}
	if sameBrowserOriginOrUpgrade(prev, next) {
		return nil
	}
	if isAppleBrowserCDNHost(prev.Hostname()) && isAppleBrowserCDNHost(next.Hostname()) && isStandardBrowserPort(next) {
		return nil
	}
	return fmt.Errorf("%w: cross-host redirect from %s to %s blocked", ErrUnsafeBrowserRedirect, prev.Host, next.Host)
}

func isHTTPRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// net/http's Wasm streamReader copies an entire Fetch chunk to a new Go
// slice before serving even a one-byte read. WebKit can deliver tens of MiB
// at once. Keep the unread tail entirely outside Go's JS handle table.
func directBrowserFetch(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pageOrigin := browserPageOrigin()
	if err := validateBrowserMediaURL(req.URL, pageOrigin); err != nil {
		return nil, err
	}
	g := js.Global()
	headers := g.Get("Headers").New()
	if rng := req.Header.Get("Range"); rng != "" {
		// Headers.set throws synchronously for invalid bytes.
		if strings.IndexFunc(rng, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
			return nil, errors.New("browsernet: invalid media Range")
		}
		headers.Call("set", "Range", rng)
	}
	controller := g.Get("AbortController").New()
	stop := context.AfterFunc(ctx, func() { controller.Call("abort") })
	// Use redirect: "manual" so the browser never silently follows an
	// unvalidated redirect (e.g. to loopback, non-Apple, or HTTP downgrade)
	// before Go's CheckRedirect policy can inspect the hop.
	raw, err := awaitFetch(g.Call("fetch", req.URL.String(), map[string]any{
		"method": req.Method, "credentials": "omit", "mode": "cors",
		"redirect": "manual", "headers": headers, "signal": controller.Get("signal"),
	}))
	stop()
	if ctx.Err() != nil {
		controller.Call("abort")
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}

	abortResponse := func() {
		controller.Call("abort")
		if stream := raw.Get("body"); stream.Truthy() {
			stream.Call("cancel")
		}
	}

	status := raw.Get("status").Int()
	respType := raw.Get("type").String()
	if respType == "opaqueredirect" || status == 0 {
		abortResponse()
		return nil, fmt.Errorf("%w: opaque redirect blocked", ErrUnsafeBrowserRedirect)
	}

	res := &http.Response{
		Request: req, StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: make(http.Header), ContentLength: -1, Body: http.NoBody,
	}
	if raw.Get("redirected").Truthy() {
		finalURL, err := url.Parse(raw.Get("url").String())
		if err != nil {
			abortResponse()
			return nil, fmt.Errorf("%w: malformed redirected URL", ErrUnsafeBrowserRedirect)
		}
		if err := validateBrowserRedirectTarget(req.URL, finalURL, pageOrigin); err != nil {
			abortResponse()
			return nil, err
		}
		res.Request = req.Clone(ctx)
		res.Request.URL = finalURL
	}
	iter := raw.Get("headers").Call("entries")
	for {
		next := iter.Call("next")
		if next.Get("done").Bool() {
			break
		}
		pair := next.Get("value")
		res.Header.Add(pair.Index(0).String(), pair.Index(1).String())
	}
	if isHTTPRedirectStatus(status) {
		loc := strings.TrimSpace(res.Header.Get("Location"))
		if loc == "" {
			abortResponse()
			return nil, fmt.Errorf("%w: redirect missing Location header", ErrUnsafeBrowserRedirect)
		}
		ref, err := url.Parse(loc)
		if err != nil {
			abortResponse()
			return nil, fmt.Errorf("%w: malformed redirect Location", ErrUnsafeBrowserRedirect)
		}
		nextURL := req.URL.ResolveReference(ref)
		if err := validateBrowserRedirectTarget(req.URL, nextURL, pageOrigin); err != nil {
			abortResponse()
			return nil, err
		}
	}
	if strings.EqualFold(res.Header.Get("Content-Encoding"), "gzip") {
		res.Uncompressed = true
		res.Header.Del("Content-Encoding")
		res.Header.Del("Content-Length")
	} else if length := res.Header.Get("Content-Length"); length != "" {
		n, err := strconv.ParseInt(length, 10, 64)
		if err != nil || n < 0 {
			controller.Call("abort")
			return nil, errors.New("browsernet: invalid media Content-Length")
		}
		res.ContentLength = n
	}
	if stream := raw.Get("body"); stream.Truthy() {
		b := &mediaBody{reader: g.Get("AMDLMediaReader").New(stream)}
		b.close = sync.OnceValue(func() error { return b.cancel(ctx.Err()) })
		b.stop = context.AfterFunc(ctx, func() { _ = b.close() })
		res.Body = b
	}
	return res, nil
}

func awaitFetch(p js.Value) (js.Value, error) {
	type result struct {
		value js.Value
		err   error
	}
	done := make(chan result, 1)
	ok := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- result{value: args[0]}
		return nil
	})
	defer ok.Release()
	fail := js.FuncOf(func(_ js.Value, args []js.Value) any {
		done <- result{err: fmt.Errorf("browsernet: fetch: %s", js.Global().Get("String").Invoke(args[0]).String())}
		return nil
	})
	defer fail.Release()
	p.Call("then", ok, fail)
	r := <-done
	return r.value, r.err
}

type mediaBody struct {
	reader js.Value
	stop   func() bool
	close  func() error
	mu     sync.Mutex
	err    error
}

// Share a bounded staging buffer across requests. Never hold this lock
// while waiting for the network, only across the two synchronous copies.
var (
	mediaCopyMu sync.Mutex
	mediaBuffer = js.Global().Get("Uint8Array").New(64 << 10)
)

func (b *mediaBody) Read(dst []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(dst) > 0 && b.err == nil {
		mediaCopyMu.Lock()
		n := b.reader.Call("copy", mediaBuffer, len(dst)).Int()
		if n > 0 {
			js.CopyBytesToGo(dst[:n], mediaBuffer)
		}
		mediaCopyMu.Unlock()
		if n > 0 {
			return n, nil
		}
		b.mu.Unlock() // Close must be able to cancel a pending read.
		more, err := awaitFetch(b.reader.Call("fill"))
		b.mu.Lock()
		if b.err != nil { // Close raced the pending read.
			return 0, b.err
		}
		if err != nil {
			b.err = err
		} else if !more.Bool() {
			b.err = io.EOF
		}
	}
	return 0, b.err
}

func (b *mediaBody) cancel(cause error) error {
	b.mu.Lock()
	if b.err != nil {
		b.mu.Unlock()
		return nil
	}
	if cause == nil {
		cause = io.ErrClosedPipe
	}
	b.err = cause
	b.mu.Unlock()
	_, err := awaitFetch(b.reader.Call("cancel"))
	return err
}

func (b *mediaBody) Close() error {
	b.stop()
	return b.close()
}
