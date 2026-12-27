//go:build !js

package app

import (
	"math"
	"testing"
)

func TestParseShotSize(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in      string
		w, h    int
		wantErr bool
	}{
		{"", defaultShotWidth, defaultShotHeight, false},
		{"  ", defaultShotWidth, defaultShotHeight, false},
		{"1280x800", 1280, 800, false},
		{"1346X844", 1346, 844, false},
		{" 820×560 ", 820, 560, false},
		{"320x240", 320, 240, false},
		{"1280", 0, 0, true},
		{"1280x", 0, 0, true},
		{"0x800", 0, 0, true},
		{"319x240", 0, 0, true},
		{"1280x239", 0, 0, true},
		{"9000x800", 0, 0, true},
		{"abcxdef", 0, 0, true},
	} {
		w, h, err := parseShotSize(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseShotSize(%q) err = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && (w != tc.w || h != tc.h) {
			t.Errorf("parseShotSize(%q) = (%d, %d), want (%d, %d)", tc.in, w, h, tc.w, tc.h)
		}
	}
}

func TestParseShotScale(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in       float64
		explicit bool
		want     float32
		wantErr  bool
	}{
		{0, false, defaultShotScale, false},
		{0, true, 0, true},
		{1e-50, true, 0, true},
		{0.1, true, 0, true},
		{0.25, true, 0.25, false},
		{1, true, 1, false},
		{1.5, true, 1.5, false},
		{2, true, 2, false},
		{4, true, 4, false},
		{-1, true, 0, true},
		{4.5, true, 0, true},
		{math.NaN(), true, 0, true},
		{math.Inf(1), true, 0, true},
	} {
		got, err := parseShotScale(tc.in, tc.explicit)
		if (err != nil) != tc.wantErr {
			t.Errorf("parseShotScale(%v, %v) err = %v, wantErr %v", tc.in, tc.explicit, err, tc.wantErr)
			continue
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("parseShotScale(%v, %v) = %v, want %v", tc.in, tc.explicit, got, tc.want)
		}
	}
}

func TestRunValidatesHeadlessFlags(t *testing.T) {
	t.Parallel()
	if err := Run(Options{Headless: true}); err == nil {
		t.Fatal("expected error when -headless is set without -shots")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Size: "bad"}); err == nil {
		t.Fatal("expected error for invalid -size")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Scale: -2, ScaleSet: true}); err == nil {
		t.Fatal("expected error for invalid -scale")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Scale: 0, ScaleSet: true}); err == nil {
		t.Fatal("expected error for explicit -scale 0")
	}
	if err := Run(Options{Shots: t.TempDir(), Size: "640x480"}); err == nil {
		t.Fatal("expected error for headed -size below window minimum 820x560")
	}
	if err := Run(Options{Only: "queue"}); err == nil {
		t.Fatal("expected error when -only is set without -shots")
	}
	if err := Run(Options{Headless: true, Shots: t.TempDir(), Only: " , "}); err == nil {
		t.Fatal("expected error for blank -only filter")
	}
}

func TestDesktopMainWindowMinSize(t *testing.T) {
	t.Parallel()
	a := &App{}
	opts := a.mainWindowOptions(defaultShotWidth, defaultShotHeight)
	if opts.MinWidth != 820 || opts.MinHeight != 560 {
		t.Fatalf("mainWindowOptions min size = %dx%d, want 820x560", opts.MinWidth, opts.MinHeight)
	}
	for _, size := range []string{"390x844", "640x480", "819x560", "820x559"} {
		if err := Run(Options{Shots: t.TempDir(), Size: size}); err == nil {
			t.Errorf("Run(headed -size %s) succeeded validation, want error below 820x560", size)
		}
	}
	// Headless captures must still allow mobile/narrow dimensions.
	if w, h, err := parseShotSize("390x844"); err != nil || w != 390 || h != 844 {
		t.Fatalf("parseShotSize(390x844) = (%d, %d, %v), want (390, 844, nil)", w, h, err)
	}
}

func TestParseShotOnlyAndMatch(t *testing.T) {
	t.Parallel()
	empty, err := parseShotOnly("")
	if err != nil || empty.active() || !empty.match("01-queue") {
		t.Fatalf("empty parseShotOnly: filter=%v err=%v", empty, err)
	}
	if _, err := parseShotOnly(" , , "); err == nil {
		t.Fatal("expected error for comma-only -only")
	}
	f, err := parseShotOnly(" Queue , 14-settings-account ")
	if err != nil {
		t.Fatalf("parseShotOnly: %v", err)
	}
	if !f.match("01-queue") || !f.match("14-settings-account") || f.match("02-detail") {
		t.Fatalf("unexpected match results for %v", f)
	}
	if f.matchAny("setup-01-choose-dark-1280", "connection-remote-dark") {
		t.Fatalf("expected setup shots not to match %v", f)
	}
}
