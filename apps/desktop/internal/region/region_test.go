package region

import (
	"testing"

	"github.com/egoist/mygo/i18n"
)

func TestNameUsesCLDRAcrossLocales(t *testing.T) {
	t.Cleanup(func() { i18n.SetLocaleFunc(nil) })

	for _, tc := range []struct {
		loc  string
		code string
		want string
	}{
		{loc: "en", code: "us", want: "United States"},
		{loc: "en", code: "hk", want: "Hong Kong SAR China"},
		{loc: "en", code: "tr", want: "Turkey"},
		{loc: "zh-Hans", code: "cn", want: "中国"},
		{loc: "zh-Hans", code: "hk", want: "中国香港特别行政区"},
		{loc: "zh-Hans", code: "tw", want: "台湾"},
		{loc: "zh-Hant", code: "hk", want: "中國香港特別行政區"},
		{loc: "ja", code: "us", want: "アメリカ合衆国"},
		{loc: "en", code: "", want: ""},
		{loc: "en", code: "zz", want: "ZZ"},
		{loc: "en", code: "840", want: "840"},
		{loc: "en", code: "invalid", want: "INVALID"},
	} {
		loc := tc.loc
		i18n.SetLocaleFunc(func() string { return loc })
		if got := Name(tc.code); got != tc.want {
			t.Errorf("loc=%q Name(%q) = %q, want %q", tc.loc, tc.code, got, tc.want)
		}
	}
}
