package app

import (
	"errors"
	"net/url"
	"runtime"
	"strings"
	"unicode"

	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
)

const customURLScheme = "amdl"

// parseBrowserHashDeepLink converts a browser URL fragment of the form
// "#wrapper-connect?<query>" (or "#wrapper/connect?<query>") into the
// canonical "amdl://wrapper/connect?<query>" deep link handled by
// parseDeepLink. Unrelated fragments return ("", false).
func parseBrowserHashDeepLink(rawHash string) (string, bool) {
	h := strings.TrimPrefix(strings.TrimSpace(rawHash), "#")
	if h == "" {
		return "", false
	}
	for _, prefix := range []string{"wrapper-connect?", "wrapper/connect?"} {
		if len(h) >= len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
			return customURLScheme + "://wrapper/connect?" + h[len(prefix):], true
		}
	}
	return "", false
}

// shouldUseSingleInstance reports whether this launch should acquire MyGo's
// single-instance lock so later launches (including OS custom-scheme deep links
// on Windows and Linux) hand off to the running GUI instance.
// Headless, screenshot, preview, demo, browser, and isolated -data launches
// stay out of the lock so they never interfere with a running desktop app.
func shouldUseSingleInstance(opts Options) bool {
	if runtime.GOOS == "js" {
		return false
	}
	if opts.Preview != "" || opts.Headless || opts.Shots != "" || opts.Demo || opts.DataDir != "" {
		return false
	}
	return true
}

// shouldRegisterURLScheme reports whether the running desktop process should
// ensure the custom "amdl" URL scheme is registered at runtime (for portable
// Windows and Linux builds; macOS registers urlSchemes via Info.plist).
func shouldRegisterURLScheme(opts Options) bool {
	if !shouldUseSingleInstance(opts) {
		return false
	}
	return runtime.GOOS == "windows" || runtime.GOOS == "linux"
}

// parseDeepLink parses and strictly validates an incoming amdl:// URL without
// making any network requests.
//
// Supported route:
//   - amdl://wrapper/connect?server=<https-url>&ticket=<opaque-ticket>[&name=<label>]
//   - amdl://wrapper/connect?server=<https-url>&token=<bearer-token>[&name=<label>]
//
// Non-matching schemes or routes return (nil, nil). Malformed connect links
// return a non-nil error.
func parseDeepLink(raw string) (*appui.WrapperConnectRequest, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(u.Scheme, customURLScheme) {
		return nil, nil
	}
	if !strings.EqualFold(u.Host, "wrapper") || strings.TrimRight(u.Path, "/") != "/connect" {
		return nil, nil
	}

	q := u.Query()
	serverRaw := strings.TrimSpace(q.Get("server"))
	serverURL, err := amwrapper.ValidateConnectServer(serverRaw)
	if err != nil {
		return nil, err
	}
	ticket := strings.TrimSpace(q.Get("ticket"))
	token := strings.TrimSpace(q.Get("token"))
	if ticket == "" && token == "" {
		return nil, errors.New("connect link requires ticket or token")
	}
	if ticket != "" {
		// Ticket mode takes precedence when both are supplied.
		token = ""
	}
	return &appui.WrapperConnectRequest{
		Server: serverURL.String(),
		Host:   serverURL.Host,
		Ticket: ticket,
		Token:  token,
		Name:   sanitizeDeepLinkName(q.Get("name")),
	}, nil
}

func sanitizeDeepLinkName(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(cleaned)
	if len(runes) > 80 {
		return string(runes[:80])
	}
	return cleaned
}

func (a *App) handleOpenURL(rawURL string) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return
	}
	a.deepLinkMu.Lock()
	if !a.readyDone {
		a.pendingDeepLink = rawURL
		a.deepLinkMu.Unlock()
		return
	}
	a.deepLinkMu.Unlock()
	a.post(func() {
		a.ShowWindow()
		a.presentDeepLink(rawURL)
	})
}

func (a *App) drainPendingDeepLink() {
	a.deepLinkMu.Lock()
	a.readyDone = true
	rawURL := a.pendingDeepLink
	a.pendingDeepLink = ""
	a.deepLinkMu.Unlock()
	if rawURL != "" {
		a.ShowWindow()
		a.presentDeepLink(rawURL)
	}
}

func (a *App) presentDeepLink(rawURL string) {
	req, err := parseDeepLink(rawURL)
	if err != nil {
		// Never log raw query parameters (ticket/token may be present).
		a.log.Warn("ignored invalid deep link", "error", err)
		if a.store != nil {
			a.store.AccountNotice(locales.WrapperConnectInvalidLink(), true)
			if a.view != nil {
				a.view.SyncStore()
			}
		}
		return
	}
	if req == nil || a.view == nil {
		return
	}
	a.view.OpenWrapperConnect(*req)
}
