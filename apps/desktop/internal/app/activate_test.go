package app

import "testing"

func TestHandleActivateRestoresHiddenMainWindow(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name              string
		mainHidden        bool
		quitting          bool
		hasVisibleWindows bool
		wantShow          bool
	}{
		{
			name:              "dock click after closing main window to tray",
			mainHidden:        true,
			hasVisibleWindows: false,
			wantShow:          true,
		},
		{
			name:              "dock click while tray flyout is visible and main window is hidden",
			mainHidden:        true,
			hasVisibleWindows: true,
			wantShow:          true,
		},
		{
			name:              "dock click when OS reports no visible windows",
			mainHidden:        false,
			hasVisibleWindows: false,
			wantShow:          true,
		},
		{
			name:              "dock click when main window is already visible",
			mainHidden:        false,
			hasVisibleWindows: true,
			wantShow:          false,
		},
		{
			name:              "dock click while quitting does not reopen window",
			mainHidden:        true,
			quitting:          true,
			hasVisibleWindows: false,
			wantShow:          false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := &App{
				mainHidden: tc.mainHidden,
				quitting:   tc.quitting,
			}
			shown := 0
			a.handleActivate(tc.hasVisibleWindows, func() { shown++ })
			if got := shown > 0; got != tc.wantShow {
				t.Fatalf("handleActivate(hasVisibleWindows=%v) called show %d times, wantShow=%v", tc.hasVisibleWindows, shown, tc.wantShow)
			}
		})
	}
}
