package cli

import (
	"context"
	"errors"
	"flag"
	"testing"

	"amdl/internal/config"
	"amdl/internal/server"
)

// A restart request starts the backend again; a signal that lands during the
// restart's shutdown ends serve with no error, and any other error is kept.
func TestRunRestartingStartsAgainAndStopsCleanlyOnSignal(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	err := runRestartingWith(ctx, server.Options{}, func(context.Context, server.Options) error {
		runs++
		if runs == 3 {
			cancel() // SIGTERM while the third run shuts down for a restart
		}
		return server.ErrRestart
	})
	if err != nil || runs != 3 {
		t.Fatalf("runRestartingWith = %v after %d runs; want nil after 3", err, runs)
	}

	boom := errors.New("listen: address in use")
	runs = 0
	err = runRestartingWith(context.Background(), server.Options{}, func(context.Context, server.Options) error {
		runs++
		if runs == 1 {
			return server.ErrRestart
		}
		return boom
	})
	if !errors.Is(err, boom) || runs != 2 {
		t.Fatalf("runRestartingWith = %v after %d runs; want the failure after 2", err, runs)
	}
}

func TestServeManagedWrapperFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{name: "bundle without dir", args: []string{"--wrapper-bundle", "/opt/rt.zip"}},
		{name: "local with wrapper-dir", args: []string{"--local", "--wrapper-dir", "/tmp/w"}},
		{name: "local with wrapper-bundle", args: []string{"--local", "--wrapper-bundle", "/opt/rt.zip"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("serve", flag.ContinueOnError)
			run := serveCmd(fs)
			if err := fs.Parse(tc.args); err != nil {
				t.Fatalf("parse %v: %v", tc.args, err)
			}
			err := run(&env{ctx: context.Background()}, fs.Args())
			if err == nil {
				t.Fatalf("expected usage error for %v, got nil", tc.args)
			}
		})
	}
}

func TestWithSeedReplacesMatchingKey(t *testing.T) {
	got := withSeed([]config.Seed{
		{Key: "server.listen", Value: ":18080"},
		{Key: "wrapper.address", Value: "http://host.docker.internal:12340"},
	}, config.Seed{Key: "wrapper.address", Value: "http://127.0.0.1:41234"})
	if len(got) != 2 || got[1].Value != "http://127.0.0.1:41234" {
		t.Fatalf("withSeed = %+v", got)
	}
	got = withSeed(got, config.Seed{Key: "logging.level", Value: "debug"})
	if len(got) != 3 || got[2].Key != "logging.level" {
		t.Fatalf("withSeed append = %+v", got)
	}
}
