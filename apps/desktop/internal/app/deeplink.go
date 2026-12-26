package app

import (
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"unicode"

	amwrapper "github.com/SyngUp/amcore-hiro-go/wrapper"

	"amdl/apps/desktop/internal/store"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/domain"
)

const (
	customURLScheme        = "amdl"
	maxPendingDeepLinks    = 32
	maxDirectDownloadLinks = 50
)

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

// parseDownloadDeepLink parses an amdl://download?... deep link (used by the
// macOS Share Extension, Shortcuts, and external launchers).
//
// Supported route:
//   - amdl://download?url=<music-apple-url>[&url=<music-apple-url>...]
//   - amdl://download?text=<text-containing-music-apple-links>
//
// Returns matched=true when raw targets amdl://download, even when no valid
// Apple Music links were present so the caller can surface a clear notice.
func parseDownloadDeepLink(raw string) (urls []string, matched bool, err error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false, nil
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, false, sanitizeDeepLinkError(err)
	}
	if !strings.EqualFold(u.Scheme, customURLScheme) {
		return nil, false, nil
	}
	if !strings.EqualFold(u.Host, "download") || strings.TrimRight(u.Path, "/") != "" {
		return nil, false, nil
	}
	q := u.Query()
	seen := make(map[string]bool)
	addFrom := func(values []string) {
		for _, v := range values {
			for _, link := range store.FindLinks(v) {
				if seen[link] {
					continue
				}
				seen[link] = true
				urls = append(urls, link)
				if len(urls) >= maxDirectDownloadLinks {
					return
				}
			}
		}
	}
	addFrom(q["url"])
	if len(urls) < maxDirectDownloadLinks {
		addFrom(q["text"])
	}
	return urls, true, nil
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
		return nil, sanitizeDeepLinkError(err)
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
		return nil, sanitizeDeepLinkError(err)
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

// sanitizeDeepLinkError strips raw URLs (which may carry connect tickets,
// bearer tokens, or other query parameters) from *url.Error values before they
// are returned or written to logs.
func sanitizeDeepLinkError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Err != nil {
			return fmt.Errorf("invalid deep link URL: %w", ue.Err)
		}
		return errors.New("invalid deep link URL")
	}
	return err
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
		if len(a.pendingDeepLinks) >= maxPendingDeepLinks {
			copy(a.pendingDeepLinks, a.pendingDeepLinks[1:])
			a.pendingDeepLinks[len(a.pendingDeepLinks)-1] = rawURL
		} else {
			a.pendingDeepLinks = append(a.pendingDeepLinks, rawURL)
		}
		a.deepLinkMu.Unlock()
		return
	}
	a.deepLinkMu.Unlock()
	a.post(func() {
		a.presentDeepLink(rawURL)
	})
}

func (a *App) drainPendingDeepLink() {
	a.deepLinkMu.Lock()
	a.readyDone = true
	pending := a.pendingDeepLinks
	a.pendingDeepLinks = nil
	a.deepLinkMu.Unlock()
	for _, rawURL := range pending {
		a.presentDeepLink(rawURL)
	}
}

func (a *App) presentDeepLink(rawURL string) {
	if urls, matched, err := parseDownloadDeepLink(rawURL); err == nil && matched {
		a.presentDownloadDeepLink(urls)
		return
	}
	req, err := parseDeepLink(rawURL)
	if err != nil {
		// Never log raw query parameters (ticket/token may be present).
		a.log.Warn("ignored invalid deep link", "error", sanitizeDeepLinkError(err))
		a.ShowWindow()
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
	a.ShowWindow()
	a.view.OpenWrapperConnect(*req)
}

func (a *App) presentDownloadDeepLink(urls []string) {
	if a.pendingUpgrade || (a.view != nil && a.view.Screen == appui.ScreenSetup) {
		a.ShowWindow()
	}
	if len(urls) == 0 {
		if a.store != nil {
			a.store.ShareNotice(locales.NotifyShareNoLinkBody(), true)
			if a.view != nil {
				a.view.SyncStore()
			}
		}
		a.notifyShare(locales.NotifyShareFailedTitle(), locales.NotifyShareNoLinkBody(), "")
		return
	}
	if a.store == nil {
		return
	}
	a.store.SubmitDirect(urls, a.handleShareSubmitResult)
}

func (a *App) handleShareSubmitResult(res domain.BatchSubmitResponse, err error) {
	title, body, jobID := formatShareSubmitNotification(res, err)
	a.notifyShare(title, body, jobID)
}

func (a *App) notifyShare(title, body, jobID string) {
	if a.shell != nil {
		a.shell.NotifyShare(title, body, jobID)
	}
}

func formatShareSubmitNotification(res domain.BatchSubmitResponse, err error) (title, body, jobID string) {
	if err != nil && res.Accepted == 0 && res.Rejected == 0 {
		return locales.NotifyShareFailedTitle(), err.Error(), ""
	}
	if res.AllDuplicates() {
		if len(res.Results) == 1 {
			r := res.Results[0]
			msg := r.URL
			if r.Error != nil && strings.TrimSpace(r.Error.Message) != "" {
				msg = strings.TrimSpace(r.Error.Message)
			}
			return locales.NotifyShareAlreadyQueuedTitle(), msg, r.ExistingJobID
		}
		return locales.NotifyShareAlreadyQueuedTitle(), locales.CountLinks(len(res.Results)), ""
	}
	if res.Accepted == 0 && res.Rejected > 0 {
		msg := locales.NotifyShareNoLinkBody()
		for _, r := range res.Results {
			if r.Error != nil && strings.TrimSpace(r.Error.Message) != "" {
				msg = strings.TrimSpace(r.Error.Message)
				break
			}
		}
		return locales.NotifyShareFailedTitle(), msg, ""
	}
	if len(res.Results) == 1 {
		r := res.Results[0]
		switch r.Status {
		case domain.SubmitAccepted:
			if r.Job != nil {
				job := &store.Job{Job: *r.Job}
				body = job.Name()
				if by := strings.TrimSpace(job.By()); by != "" {
					body += " — " + by
				}
				return locales.NotifyShareStartedTitle(), body, r.Job.ID
			}
			return locales.NotifyShareStartedTitle(), store.BatchNotice(res), ""
		case domain.SubmitPending:
			return locales.NotifyShareStartedTitle(), locales.StoreBatchAdding(locales.CountLinks(1)), ""
		case domain.SubmitAlreadyDownloaded:
			return locales.NotifyShareAlreadyDownloadedTitle(), locales.StoreBatchAlreadyDownloaded(locales.CountLinks(1)), ""
		}
	}
	if res.Rejected == 0 && allResultsStatus(res.Results, domain.SubmitAlreadyDownloaded) {
		return locales.NotifyShareAlreadyDownloadedTitle(), locales.StoreBatchAlreadyDownloaded(locales.CountLinks(len(res.Results))), ""
	}
	summary := store.BatchNotice(res)
	if res.Rejected > 0 {
		summary = locales.StoreBatchRefused(summary, locales.CountLinks(res.Rejected))
	}
	return locales.NotifyShareStartedTitle(), summary, ""
}

func allResultsStatus(results []domain.SubmitResult, want domain.SubmitStatus) bool {
	if len(results) == 0 {
		return false
	}
	for _, r := range results {
		if r.Status != want {
			return false
		}
	}
	return true
}
