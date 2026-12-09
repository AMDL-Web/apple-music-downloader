// Package region names Apple Music storefronts, the lower-case ISO 3166
// codes the backend reports an account's region in, in the app's active UI
// language using golang.org/x/text/language/display.
package region

import (
	"strings"
	"sync"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"amdl/apps/desktop/locales"
)

var (
	namerMu sync.RWMutex
	namers  = map[string]display.Namer{}
	enNamer = display.Regions(language.English)
)

// Name returns the localized CLDR region name for a two-letter ISO 3166-1
// storefront code (e.g. "jp" -> "Japan" / "日本"), or the code in capitals
// when unrecognized; "" for "".
func Name(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	upper := strings.ToUpper(code)
	if len(upper) != 2 {
		return upper
	}
	reg, err := language.ParseRegion(upper)
	if err != nil || !reg.IsCountry() {
		return upper
	}
	if n := regionNamer(locales.Current()).Name(reg); n != "" && !strings.EqualFold(n, code) {
		return n
	}
	if n := enNamer.Name(reg); n != "" && !strings.EqualFold(n, code) {
		return n
	}
	return upper
}

func regionNamer(loc string) display.Namer {
	if loc == "" {
		return enNamer
	}
	namerMu.RLock()
	n := namers[loc]
	namerMu.RUnlock()
	if n != nil {
		return n
	}
	n = enNamer
	if tag, err := language.Parse(loc); err == nil {
		if dn := display.Regions(tag); dn != nil {
			n = dn
		}
	}
	namerMu.Lock()
	namers[loc] = n
	namerMu.Unlock()
	return n
}

// Label names an account by its Apple ID and region: "a@icloud.com ·
// Japan", either alone when the other is "", or fallback when both are.
func Label(name, code, fallback string) string {
	r := Name(code)
	switch {
	case name != "" && r != "":
		return name + " · " + r
	case name != "":
		return name
	case r != "":
		return r
	}
	return fallback
}
