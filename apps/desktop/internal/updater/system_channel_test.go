//go:build !js

package updater

import (
	"context"
	"testing"

	"github.com/egoist/mygo"
)

func TestLateSystemCheckDoesNotReselectItsOldChannel(t *testing.T) {
	// This test owns MyGo's process-wide source, so it cannot run in parallel.
	prev := mygo.Updater.Prereleases()
	t.Cleanup(func() {
		mygo.Updater.SetSource(nil)
		mygo.Updater.SetPrereleases(prev)
	})
	deps := SystemDeps()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	deps.SetChannel(ChannelRC)
	// A Stable check was scheduled before the switch but only starts now.
	// The development binary can also report disabled updates.
	if _, err := deps.Check(ctx, ChannelStable); err == nil {
		t.Fatal("cancelled check unexpectedly succeeded")
	}
	if !mygo.Updater.Prereleases() {
		t.Fatal("a late Stable check disabled RC updates")
	}
}
