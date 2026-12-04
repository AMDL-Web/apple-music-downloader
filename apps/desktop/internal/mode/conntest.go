package mode

import (
	"context"
	"fmt"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/wrapper"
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
	return append(checks, accountCheck(ws.Ready, ws.LoggedIn, ws.Regions, ws.LoginSupported, time.Since(start)))
}

// TestWrapper checks a wrapper address the standalone backend would use:
// that it answers and has an account signed in.
func TestWrapper(ctx context.Context, address string) []Check {
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	cfg := config.Default().Wrapper
	cfg.Address = wrapper.NormalizeAddress(address)
	cfg.TimeoutSeconds = 10
	w, err := wrapper.NewClient(cfg)
	if err != nil {
		return []Check{{Text: err.Error()}}
	}
	defer w.Close()
	start := time.Now()
	st, err := w.Status(ctx)
	taken := time.Since(start)
	if err != nil {
		return []Check{{Text: locales.ConnNoAnswerWrapper(), Note: shortErr(err)}}
	}
	return []Check{
		{OK: true, Text: locales.ConnReachedWrapper(), Taken: taken},
		accountCheck(st.Ready, st.LoggedIn, st.Regions, st.LoginSupported, 0),
	}
}

func accountCheck(ready, signedIn bool, regions []string, manager bool, taken time.Duration) Check {
	kind := "wrapper-lite"
	if manager {
		kind = "wrapper-manager"
	}
	switch {
	case !ready:
		return Check{Text: locales.ConnWrapperStarting(), Note: kind, Taken: taken}
	case !signedIn:
		return Check{Text: locales.ConnNoAccountWrapper(), Note: kind, Taken: taken}
	}
	return Check{OK: true, Text: locales.ConnAccountSignedInStorefronts(strings.Join(regions, ", ")), Note: kind, Taken: taken}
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
