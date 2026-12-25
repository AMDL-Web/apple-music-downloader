package store

import (
	"cmp"
	"net/url"
	"slices"
	"strings"

	"amdl/internal/client"
)

// SearchRegions are the storefronts the logged-in accounts and any active
// remote wrapper serve, with the default account's region first (or the
// backend's default storefront when only remote regions are present), each
// once. Search can read any of them; with fewer than two there is nothing to
// choose.
func (s *Store) SearchRegions() []string {
	var out []string
	for _, a := range s.Server.Accounts {
		r := strings.ToLower(strings.TrimSpace(a.Region))
		if a.State == client.AccountMissing || !a.Enabled || r == "" || slices.Contains(out, r) {
			continue
		}
		if a.Default {
			out = slices.Insert(out, 0, r)
		} else {
			out = append(out, r)
		}
	}
	hasLocal := len(out) > 0
	if w := s.Server.Wrapper; w != nil && len(w.Regions) > 0 {
		var extra []string
		for _, raw := range w.Regions {
			r := strings.ToLower(strings.TrimSpace(raw))
			if r == "" || slices.Contains(out, r) || slices.Contains(extra, r) {
				continue
			}
			extra = append(extra, r)
		}
		slices.Sort(extra)
		out = append(out, extra...)
	}
	if !hasLocal && len(out) > 1 && s.Server.System != nil {
		def := strings.ToLower(strings.TrimSpace(s.Server.System.DefaultStorefront))
		if idx := slices.Index(out, def); idx > 0 {
			out = slices.Delete(out, idx, idx+1)
			out = slices.Insert(out, 0, def)
		}
	}
	return out
}

// SearchRegion is the storefront the search shows as chosen: the person's
// pick while an account serves it, else the default account's, "" when no
// account says.
func (s *Store) SearchRegion() string {
	regions := s.SearchRegions()
	if r := s.Search.Region; r != "" && slices.Contains(regions, r) {
		return r
	}
	if len(regions) > 0 {
		return regions[0]
	}
	return ""
}

// SearchTermStorefront returns the explicit storefront pinned by a standalone
// isrc:<sf>:<code> search term, or "" when the term uses the chosen region.
func SearchTermStorefront(term string) string {
	if parsed, ok := StandaloneISRC(term); ok {
		return parsed.Storefront
	}
	return ""
}

// searchStorefront is what a catalog read sends: the person's pick while an
// account serves it, else "" and the backend's default.
func (s *Store) searchStorefront() string {
	if r := s.Search.Region; r != "" && slices.Contains(s.SearchRegions(), r) {
		return r
	}
	return ""
}

// searchStorefrontFor returns the storefront to send for term: a standalone
// isrc:<sf>:<code> pins its own storefront so it never conflicts with the
// chosen search region.
func (s *Store) searchStorefrontFor(term string) string {
	if sf := SearchTermStorefront(term); sf != "" {
		return sf
	}
	return s.searchStorefront()
}

// browseOwner distinguishes account-specific library marks and implicit
// storefronts across a change of the active or default account.
func (s *Store) browseOwner(sf string) string {
	var fallback string
	for _, a := range s.Server.Accounts {
		if !a.Enabled || a.State == client.AccountMissing {
			continue
		}
		key := a.ID + ":" + a.Region
		if sf != "" && a.Region == sf {
			return key
		}
		if a.Default {
			fallback = key
		}
	}
	return fallback
}

// A read started before the account list arrived may still finish without
// a second round trip if the region matches and it has no personal marks.
// A non-empty owner prefix always stays bound to its original account.
func publicFirstPage(key, served, want string, groups ...*client.HitGroup) bool {
	if !strings.HasPrefix(key, "\x00") || served == "" || served != want {
		return false
	}
	for _, group := range groups {
		if group == nil {
			continue
		}
		for _, h := range group.Items {
			if h.InAppleLibrary != nil {
				return false
			}
		}
	}
	return true
}

// searchKey scopes results to both the storefront and the library owner.
func (s *Store) searchKey(k string) string {
	sf := cmp.Or(SearchTermStorefront(k), s.SearchRegion())
	return s.browseOwner(sf) + "\x00" + sf + "\x00" + k
}

// SetSearchRegion searches region instead: the artist opened from the hits
// closes, and the current words are searched again at once.
func (s *Store) SetSearchRegion(region string) {
	q := &s.Search
	region = strings.ToLower(strings.TrimSpace(region))
	if !slices.Contains(s.SearchRegions(), region) {
		return
	}
	moved := region != s.SearchRegion()
	q.Region = region
	s.markDirty(DirtySearch)
	if !moved {
		return
	}
	if SearchTermStorefront(q.want) != "" {
		return
	}
	q.gen++
	s.OpenArtist("")
	if q.want != "" && !s.showCachedSearch(q.want) {
		q.Result = nil
		s.startSearch(q.want)
	}
}

// showCachedSearch shows the answer already read for term in the region
// chosen, and reports whether there was one.
func (s *Store) showCachedSearch(term string) bool {
	q := &s.Search
	q.key = s.searchKey(term)
	r, ok := q.cache.get(q.key)
	if ok {
		q.Term, q.Status, q.Result, q.Stale, q.Err, q.More = term, SearchReady, &r, false, "", nil
		s.markDirty(DirtySearch)
		if q.Focus == "music-videos" {
			s.ensureFocusedGroup(q.Focus)
		}
	}
	return ok
}

// albumKey keys an album by the storefront it is read in; "" is the
// backend's default.
func albumKey(storefront, id string) string { return storefront + "\x00" + id }

// albumKeyOf is the album id of an albumKey.
func albumKeyOf(key string) string {
	_, id, _ := strings.Cut(key, "\x00")
	return id
}

// LinkStorefront is the storefront an Apple Music link names, lower case;
// "" for anything else.
func LinkStorefront(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Host != "music.apple.com" {
		return ""
	}
	sf, _, _ := strings.Cut(strings.TrimPrefix(u.Path, "/"), "/")
	sf = strings.ToLower(sf)
	if len(sf) != 2 || sf[0] < 'a' || sf[0] > 'z' || sf[1] < 'a' || sf[1] > 'z' {
		return ""
	}
	return sf
}
