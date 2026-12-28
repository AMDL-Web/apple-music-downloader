package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/client"
)

// The first status can report progress. The final reply takes a second,
// long enough to cross the command's deadline during the request.
type statusTransport struct {
	start, progress, finish string
	gets                    int
}

func (s *statusTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := s.start
	if r.Method == http.MethodGet {
		s.gets++
		body = s.finish
		if s.progress != "" {
			if s.gets == 1 {
				body = s.progress
			} else {
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-time.After(time.Second):
				}
			}
		}
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
}

// A late success must not replace the last status seen before --timeout.
func TestStatusWaitDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		command, start, progress, finish, wantProgress string
	}{
		{"library check", `{"check":{"id":7,"checked":0}}`, `{"check":{"id":7,"checked":5}}`,
			`{"check":{"id":7,"checked":6,"finished_at":"2026-11-03T08:00:03Z"}}`, `"checked":5`},
		{"migrate scan tool", `{"id":"tool","state":"scanning"}`, `{"tools":[{"id":"tool","state":"scanning","progress":{"processed":5}}]}`,
			`{"tools":[{"id":"tool","state":"idle"}]}`, `"processed":5`},
		{"migrate run tool", `{"id":"tool","state":"running"}`, `{"tools":[{"id":"tool","state":"running","progress":{"processed":5}}]}`,
			`{"tools":[{"id":"tool","state":"done"}]}`, `"processed":5`},
	} {
		cmd, args, ok := match(commands(), strings.Fields(tc.command))
		if !ok {
			t.Fatal(tc.command)
		}
		for _, timeout := range []time.Duration{250 * time.Millisecond, time.Second, 2250 * time.Millisecond} {
			t.Run(tc.command+"/"+timeout.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					s := &statusTransport{start: tc.start, finish: tc.finish}
					wantGets, want := 0, `"id":`
					if timeout > time.Second {
						s.progress = tc.progress
						wantGets, want = 2, tc.wantProgress
					}
					c, err := client.NewWith("http://backend.test", s)
					if err != nil {
						t.Fatal(err)
					}
					fs := flag.NewFlagSet(tc.command, flag.ContinueOnError)
					run := cmd.setup(fs)
					if err := fs.Parse([]string{"--wait", "--timeout", timeout.String()}); err != nil {
						t.Fatal(err)
					}
					var out strings.Builder
					e := &env{ctx: t.Context(), cmd: cmd.Capability, yes: true, c: c, out: &printer{w: &out}}
					start := time.Now()
					err = run(e, args)
					var ce *cliError
					if !errors.As(err, &ce) || ce.exit != exitWaitTimeout || ce.Code != "wait_timeout" ||
						time.Since(start) != timeout || s.gets != wantGets || !strings.Contains(out.String(), want) {
						t.Fatalf("after %s and %d GETs: %v, stdout %s", time.Since(start), s.gets, err, out.String())
					}
				})
			})
		}
	}
}

func TestStatusPollPreservesInterruptAndEarlierHTTPTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, err := client.NewWith("http://backend.test", &statusTransport{progress: "{}", gets: 1})
		if err != nil {
			t.Fatal(err)
		}
		parent, interrupt := context.WithCancel(t.Context())
		defer interrupt()
		e := &env{ctx: parent, c: c.WithTimeout(time.Millisecond)}
		wait, cancel := context.WithTimeout(parent, time.Minute)
		defer cancel()
		if _, expired, err := e.pollStatus(wait, time.Second, "/status", nil); expired || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("HTTP timeout: wait expired = %t, err = %v", expired, err)
		}
		time.AfterFunc(time.Second+time.Microsecond, interrupt)
		if _, expired, err := e.pollStatus(wait, time.Second, "/status", nil); expired || !errors.Is(err, context.Canceled) {
			t.Fatalf("interrupt: wait expired = %t, err = %v", expired, err)
		}
	})
}
