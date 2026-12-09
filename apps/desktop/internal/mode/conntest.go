package mode

import (
	"context"
	"fmt"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// Check is one line of a connection test.
type Check struct {
	OK    bool
	Text  string
	Note  string
	Taken time.Duration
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
		return append(checks, Check{Text: locales.ConnNoAnswerFrom(c.Base()), Note: shortErr(err)})
	}
	checks = append(checks, Check{OK: h.Status == "ok", Text: locales.ConnReachedServer(), Note: h.Status, Taken: time.Since(start)})
	start = time.Now()
	sys, err := c.System(ctx)
	if err != nil {
		return append(checks, Check{Text: locales.ConnCouldNotReadVersion(), Note: shortErr(err)})
	}
	note := "amdl " + sys.Version
	if sys.Simulate {
		note = locales.ConnSimulateMode(sys.Version)
	}
	checks = append(checks, Check{OK: true, Text: locales.ConnIsAMDLServer(), Note: note, Taken: time.Since(start)})
	start = time.Now()
	ws, err := c.WrapperStatus(ctx)
	if err != nil {
		return append(checks, Check{Text: locales.ConnServerCannotReachWrapper(), Note: shortErr(err)})
	}
	return append(checks, accountCheck(ws.Ready, ws.LoggedIn, ws.Regions, time.Since(start)))
}

func accountCheck(ready, signedIn bool, regions []string, taken time.Duration) Check {
	switch {
	case !ready:
		return Check{Text: locales.ConnWrapperStarting(), Taken: taken}
	case !signedIn:
		return Check{Text: locales.ConnNoAccountWrapper(), Taken: taken}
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
