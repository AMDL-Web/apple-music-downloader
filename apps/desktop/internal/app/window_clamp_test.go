//go:build !js

package app

import (
	"testing"

	"github.com/egoist/mygo"
)

func TestClampWindowSizeToWorkAreaFitsShortNarrowDisplays(t *testing.T) {
	t.Parallel()

	// Short display (1280x560 minus 32px top panel = 1280x528 work area):
	// both initial height and minHeight must clamp inside 528.
	w, h, minW, minH := clampWindowSizeToWorkArea(1280, 800, 820, 560, mygo.Rectangle{Width: 1280, Height: 528})
	if w != 1280 || h != 528 || minW != 820 || minH != 528 {
		t.Fatalf("short display got (%d,%d min %d,%d), want (1280,528 min 820,528)", w, h, minW, minH)
	}

	// Narrow display (760x720): width and minWidth clamp cleanly to 760.
	w, h, minW, minH = clampWindowSizeToWorkArea(1280, 800, 820, 560, mygo.Rectangle{Width: 760, Height: 720})
	if w != 760 || h != 720 || minW != 760 || minH != 560 {
		t.Fatalf("narrow display got (%d,%d min %d,%d), want (760,720 min 760,560)", w, h, minW, minH)
	}

	// Spacious display keeps standard 1280x800 and 820x560 minimums untouched.
	w, h, minW, minH = clampWindowSizeToWorkArea(1280, 800, 820, 560, mygo.Rectangle{Width: 1920, Height: 1040})
	if w != 1280 || h != 800 || minW != 820 || minH != 560 {
		t.Fatalf("spacious display got (%d,%d min %d,%d), want (1280,800 min 820,560)", w, h, minW, minH)
	}
}
