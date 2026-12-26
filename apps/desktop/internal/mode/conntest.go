package mode

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// ValidateServerURL reports whether raw is a syntactically valid http(s) server
// URL with a non-empty host and no embedded whitespace.
func ValidateServerURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return strings.TrimSpace(u.Hostname()) != ""
}

// NormalizeServerURL returns a canonical key for comparing server addresses
// (trimmed, lowercased scheme and host, without trailing slashes).
func NormalizeServerURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return strings.TrimRight(trimmed, "/")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String()
}

// Check is one line of a connection test.
type Check struct {
	OK bool
	// Advisory marks a non-OK check on a verified AMDL server (such as wrapper
	// starting or Apple ID not yet signed in) that should inform the user
	// without blocking Apply.
	Advisory bool
	Text     string
	Note     string
	Taken    time.Duration
}

// testTimeout bounds a whole connection test.
const testTimeout = 15 * time.Second

// TestServer checks the amdl c reaches: that it answers, its version, and
// whether its wrapper has an account signed in. It stops at the first check
// that fails.
func TestServer(ctx context.Context, c *client.Client) []Check {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	var checks []Check
	start := time.Now()
	h, err := c.Health(ctx)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Code == "invalid_health_response" {
			return append(checks, Check{Text: locales.ConnNotAMDLServer(), Taken: time.Since(start)})
		}
		return append(checks, Check{Text: locales.ConnNoAnswerFrom(c.Base()), Note: friendlyConnErr(err)})
	}
	if h.Status != "ok" {
		return append(checks, Check{OK: false, Text: locales.ConnServerUnhealthy(), Note: h.Status, Taken: time.Since(start)})
	}
	checks = append(checks, Check{OK: true, Text: locales.ConnReachedServer(), Note: h.Status, Taken: time.Since(start)})
	start = time.Now()
	sys, err := c.System(ctx)
	if err != nil {
		return append(checks, Check{Text: locales.ConnCouldNotReadVersion(), Note: friendlyConnErr(err)})
	}
	if strings.TrimSpace(sys.Version) == "" {
		return append(checks, Check{OK: false, Text: locales.ConnNotAMDLServer(), Taken: time.Since(start)})
	}
	note := "amdl " + sys.Version
	if sys.Simulate {
		note = locales.ConnSimulateMode(sys.Version)
	}
	checks = append(checks, Check{OK: true, Text: locales.ConnIsAMDLServer(), Note: note, Taken: time.Since(start)})
	start = time.Now()
	ws, err := c.WrapperStatus(ctx)
	if err != nil {
		return append(checks, Check{Text: locales.ConnServerCannotReachWrapper(), Note: friendlyConnErr(err)})
	}
	return append(checks, accountCheck(ws.Ready, ws.LoggedIn, ws.Regions, time.Since(start)))
}

// FriendlyConnErr translates low-level network/transport errors into localized
// concise descriptions instead of raw Go syscall strings.
func FriendlyConnErr(err error) string { return friendlyConnErr(err) }

func friendlyConnErr(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		if apiErr.Code == "invalid_health_response" {
			return locales.ConnNotAMDLServer()
		}
		if apiErr.Message != "" {
			return shortErr(errors.New(apiErr.Message))
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return locales.ConnErrTimeout()
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return locales.ConnErrTimeout()
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "connectex"):
		return locales.ConnErrRefused()
	case strings.Contains(lower, "no such host"), strings.Contains(lower, "lookup "):
		return locales.ConnErrHostNotFound()
	case strings.Contains(lower, "timeout"), strings.Contains(lower, "deadline exceeded"):
		return locales.ConnErrTimeout()
	}
	return shortErr(err)
}

func accountCheck(ready, signedIn bool, regions []string, taken time.Duration) Check {
	switch {
	case !ready:
		return Check{Advisory: true, Text: locales.ConnWrapperStarting(), Taken: taken}
	case !signedIn:
		return Check{Advisory: true, Text: locales.ConnNoAccountWrapper(), Taken: taken}
	}
	return Check{OK: true, Text: locales.ConnAccountSignedInStorefronts(strings.Join(regions, ", ")), Taken: taken}
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && len(s) > 80 {
		s = s[i+2:]
	}
	if len(s) > 80 {
		s = s[:77] + "…"
	}
	return s
}

// String writes a check for logs.
func (c Check) String() string {
	mark := "✗"
	if c.OK {
		mark = "✓"
	}
	return fmt.Sprintf("%s %s (%s, %s)", mark, c.Text, c.Note, c.Taken.Round(time.Millisecond))
}
