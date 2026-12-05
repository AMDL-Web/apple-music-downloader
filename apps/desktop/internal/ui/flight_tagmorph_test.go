package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// TestTagSpanMatchesTagTextFont verifies that tagSpan uses MonoFont in Latin
// locales and the system UI font in CJK locales, matching tagText.
func TestTagSpanMatchesTagTextFont(t *testing.T) {
	for _, tc := range []struct {
		locale   string
		wantFont string
	}{
		{locale: "en", wantFont: MonoFont},
		{locale: "zh-Hans", wantFont: ""},
		{locale: "zh-Hant", wantFont: ""},
		{locale: "ja", wantFont: ""},
	} {
		t.Run(tc.locale, func(t *testing.T) {
			setTestLocale(t, tc.locale)
			var got ui.Span
			tt := stillTester(func(c *ui.Context) {
				got = tagSpan(c, "ALAC 24/96")
			}, 120, 40)
			tt.SetLocale(tc.locale)
			tt.Frame()
			if got.Font != tc.wantFont || got.Size != 10 || got.Weight != 600 || got.Features != "tnum" {
				t.Fatalf("locale %q: tagSpan = %+v, want Font=%q Size=10 Weight=600 Features=\"tnum\"", tc.locale, got, tc.wantFont)
			}
		})
	}
}
