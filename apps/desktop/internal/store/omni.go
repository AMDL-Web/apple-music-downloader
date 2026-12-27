package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
)

type artistMultiIncludeCap int

const (
	artistMultiIncludeUnknown artistMultiIncludeCap = iota
	artistMultiIncludeSupported
	artistMultiIncludeLegacy
)

// Omnibox is home's one field: pasted Apple Music links become
// downloads to preview and start, anything else searches the list.
type Omnibox struct {
	// Text is what the field holds.
	Text string
	// Links are the Apple Music links in Text, in order, without repeats.
	Links []*Link
	// Submitting is set while a submit is under way, and SubmitSince is
	// when it left.
	Submitting  bool
	SubmitSince time.Time
	// Result is the outcome of the last submit, or nil.
	Result *domain.BatchSubmitResponse

	cache        map[string]*Link
	gen          int
	submitCancel context.CancelFunc
}

func (o *Omnibox) cancelSubmit() {
	if o.submitCancel != nil {
		o.submitCancel()
		o.submitCancel = nil
	}
}

func (o *Omnibox) reset() {
	o.cancelSubmit()
	for _, l := range o.Links {
		if l != nil {
			l.cancelReads()
		}
	}
	for _, l := range o.cache {
		if l != nil {
			l.cancelReads()
		}
	}
	*o = Omnibox{cache: map[string]*Link{}}
}

// Query is the search text: Text when it holds no link.
func (o *Omnibox) Query() string {
	if len(o.Links) > 0 {
		return ""
	}
	return strings.TrimSpace(o.Text)
}

// LinkState is how far a link's preview has come.
type LinkState int

// Link states.
const (
	LinkPending LinkState = iota
	LinkReady
	// LinkUnsupported: the backend parsed the link but does not download its type.
	LinkUnsupported
	LinkFailed
)

// Link is one pasted link and its preview.
type Link struct {
	URL    string
	State  LinkState
	Lookup client.Lookup
	// Err says why the preview failed.
	Err string
	// ErrCode is the backend API error code when the preview failed (e.g.
	// "catalog_not_found", "upstream_timeout"), or "" for transport errors.
	ErrCode string
	// ArtistSections, ArtistReleaseGroups, ArtistPrimaryTotal,
	// ArtistPrimaryTracks, ArtistStorefront, and SelectedShelves hold per-shelf
	// counts, exact cross-shelf overlap buckets, effective preview storefront,
	// and checkbox selections for a resolved artist link.
	ArtistSections      []client.ArtistSection
	ArtistReleaseGroups []client.ArtistReleaseGroup
	ArtistPrimaryTotal  int
	ArtistPrimaryTracks int
	ArtistStorefront    string
	SelectedShelves     map[string]bool

	lookingUp              bool
	cancel                 context.CancelFunc
	shelvesLoaded          bool
	shelvesLoading         bool
	shelvesFailed          bool
	artistLegacyNoSections bool
	shelvesGen             uint64
	shelvesCancel          context.CancelFunc
}

// ArtistShelvesLoading reports whether an artist link's native shelves are
// currently being fetched after lookup succeeded.
func (l *Link) ArtistShelvesLoading() bool {
	return l != nil && l.State == LinkReady && l.Lookup.Type == "artist" && l.shelvesLoading
}

// ArtistShelvesLoaded reports whether an artist link's native shelves have
// finished loading successfully.
func (l *Link) ArtistShelvesLoaded() bool {
	return l != nil && l.State == LinkReady && l.Lookup.Type == "artist" && l.shelvesLoaded
}

// ArtistShelvesFailed reports whether fetching an artist link's native shelves
// failed (e.g. HTTP 504) and awaits retry.
func (l *Link) ArtistShelvesFailed() bool {
	return l != nil && l.State == LinkReady && l.Lookup.Type == "artist" && l.shelvesFailed
}

func (l *Link) isCacheable() bool {
	if l == nil || l.State != LinkReady {
		return false
	}
	if l.Lookup.Type == "artist" {
		return l.shelvesLoaded && !l.shelvesFailed
	}
	return true
}

func (l *Link) cancelReads() {
	if l.cancel != nil {
		l.cancel()
		l.cancel = nil
	}
	l.lookingUp = false
	if l.shelvesCancel != nil {
		l.shelvesCancel()
		l.shelvesCancel = nil
	}
	l.shelvesLoading = false
	l.shelvesGen++
}

func isPrimaryArtistShelf(id string) bool {
	switch id {
	case domain.ArtistIncludeAlbums, domain.ArtistIncludeSingles, domain.ArtistIncludeLive, domain.ArtistIncludeCompilations:
		return true
	}
	return false
}

// InitArtistShelves stores the artist's non-empty native shelves and seeds
// default selections (all available primary shelves checked; appears_on and
// music_videos unchecked unless the artist has no primary shelves).
func (l *Link) InitArtistShelves(sections []client.ArtistSection, primaryTotal, primaryTracks int) {
	l.InitArtistShelvesWithGroups(sections, primaryTotal, primaryTracks, nil)
}

// InitArtistShelvesWithGroups stores the artist's shelves alongside the
// disjoint cross-shelf album partition used for exact deduplicated counts.
func (l *Link) InitArtistShelvesWithGroups(sections []client.ArtistSection, primaryTotal, primaryTracks int, groups []client.ArtistReleaseGroup) {
	l.ArtistSections = sections
	l.ArtistReleaseGroups = groups
	l.ArtistPrimaryTotal = primaryTotal
	l.ArtistPrimaryTracks = primaryTracks
	l.shelvesLoaded = true
	l.shelvesLoading = false
	l.shelvesFailed = false
	l.artistLegacyNoSections = false
	l.Err = ""
	l.ErrCode = ""
	if len(sections) == 0 {
		return
	}
	sel := make(map[string]bool, len(sections))
	hasPrimary := false
	for _, sec := range sections {
		if isPrimaryArtistShelf(sec.ID) {
			hasPrimary = true
			break
		}
	}
	for _, sec := range sections {
		if l.SelectedShelves != nil {
			// Keep only selections still available after an account change.
			sel[sec.ID] = l.SelectedShelves[sec.ID]
		} else {
			sel[sec.ID] = !hasPrimary || isPrimaryArtistShelf(sec.ID)
		}
	}
	l.SelectedShelves = sel
}

// ToggleArtistShelf flips selection for shelfID on an artist preview card.
func (l *Link) ToggleArtistShelf(shelfID string) bool {
	if l.Lookup.Type != "artist" || len(l.ArtistSections) == 0 {
		return false
	}
	found := false
	for _, sec := range l.ArtistSections {
		if sec.ID == shelfID {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	if l.SelectedShelves == nil {
		l.InitArtistShelves(l.ArtistSections, l.ArtistPrimaryTotal, l.ArtistPrimaryTracks)
	}
	l.SelectedShelves[shelfID] = !l.SelectedShelves[shelfID]
	return true
}

// ArtistInclude returns the canonical backend include parameter for an artist
// link's currently selected shelves ("" when shelves have not loaded, failed,
// are empty, or all shelves are unchecked).
func (l *Link) ArtistInclude() string {
	if !l.ArtistShelvesLoaded() {
		return ""
	}
	if len(l.ArtistSections) == 0 {
		if l.artistLegacyNoSections {
			return domain.ArtistIncludeAll
		}
		return ""
	}
	if l.SelectedShelves == nil {
		l.InitArtistShelves(l.ArtistSections, l.ArtistPrimaryTotal, l.ArtistPrimaryTracks)
	}
	availPrimary := 0
	selectedPrimary := 0
	selectedExtra := false
	for _, sec := range l.ArtistSections {
		if isPrimaryArtistShelf(sec.ID) {
			availPrimary++
			if l.SelectedShelves[sec.ID] {
				selectedPrimary++
			}
		} else if l.SelectedShelves[sec.ID] {
			selectedExtra = true
		}
	}
	if availPrimary > 0 && selectedPrimary == availPrimary && !selectedExtra {
		return domain.ArtistIncludeAll
	}
	return domain.FormatArtistInclude(l.SelectedShelves)
}

// ArtistSelectedCounts computes the deduplicated release count, audio track
// count, and music video count for an artist link's currently checked shelves.
func (l *Link) ArtistSelectedCounts() (releases, tracks, videos int) {
	if l.Lookup.Type != "artist" || len(l.ArtistSections) == 0 {
		return 0, l.Lookup.TrackCount, 0
	}
	inc := l.ArtistInclude()
	if inc == "" {
		return 0, 0, 0
	}
	for _, sec := range l.ArtistSections {
		if sec.ID == domain.ArtistIncludeMusicVideos && l.SelectedShelves[sec.ID] {
			videos += sec.Count
		}
	}
	if len(l.ArtistReleaseGroups) > 0 {
		for _, g := range l.ArtistReleaseGroups {
			matched := false
			for _, sh := range g.Shelves {
				if l.SelectedShelves[sh] {
					matched = true
					break
				}
			}
			if matched {
				releases += g.Count
				tracks += g.TrackCount
			}
		}
		return releases, tracks, videos
	}
	availPrimary, selectedPrimary := 0, 0
	selectedAppearsOn := false
	for _, sec := range l.ArtistSections {
		if isPrimaryArtistShelf(sec.ID) {
			availPrimary++
			if l.SelectedShelves[sec.ID] {
				selectedPrimary++
			}
		} else if sec.ID == domain.ArtistIncludeAppearsOn && l.SelectedShelves[sec.ID] {
			selectedAppearsOn = true
		}
	}
	if availPrimary > 0 && selectedPrimary == availPrimary && !selectedAppearsOn && l.ArtistPrimaryTotal > 0 {
		releases = l.ArtistPrimaryTotal
		tracks = l.ArtistPrimaryTracks
		if tracks == 0 {
			for _, sec := range l.ArtistSections {
				if isPrimaryArtistShelf(sec.ID) {
					tracks += sec.TrackCount
				}
			}
		}
		return releases, tracks, videos
	}
	primaryRel, primaryTrk := 0, 0
	extraRel, extraTrk := 0, 0
	for _, sec := range l.ArtistSections {
		if sec.ID == domain.ArtistIncludeMusicVideos || !l.SelectedShelves[sec.ID] {
			continue
		}
		if isPrimaryArtistShelf(sec.ID) {
			primaryRel += sec.Count
			primaryTrk += sec.TrackCount
		} else {
			extraRel += sec.Count
			extraTrk += sec.TrackCount
		}
	}
	// Conservative cap when full album IDs / release_groups are unavailable
	// (e.g. truncated legacy shelf): selected primary subsets can never exceed
	// the backend-reported deduplicated primary totals.
	if l.ArtistPrimaryTotal > 0 && primaryRel > l.ArtistPrimaryTotal {
		primaryRel = l.ArtistPrimaryTotal
	}
	if l.ArtistPrimaryTracks > 0 && primaryTrk > l.ArtistPrimaryTracks {
		primaryTrk = l.ArtistPrimaryTracks
	}
	return primaryRel + extraRel, primaryTrk + extraTrk, videos
}

// maxArtistShelfPages bounds per-shelf pagination when falling back to client-
// side cross-shelf deduplication against legacy backends lacking release_groups.
const maxArtistShelfPages = 10

// BuildArtistReleaseGroups partitions catalog albums across native artist
// shelves into disjoint shelf-membership buckets so any checked subset of
// shelves yields exact deduplicated release and track counts.
func BuildArtistReleaseGroups(byShelf map[string][]client.SearchHit) (groups []client.ArtistReleaseGroup, primaryTotal, primaryTracks int, sectionTracks map[string]int) {
	shelfBit := make(map[string]uint8, len(domain.ArtistSectionIncludes))
	for i, id := range domain.ArtistSectionIncludes {
		shelfBit[id] = 1 << i
	}
	type albumMembership struct {
		mask   uint8
		tracks int
	}
	byAlbum := make(map[string]*albumMembership)
	sectionTracks = make(map[string]int, len(byShelf))
	anonSeq := 0
	for _, secID := range domain.ArtistSectionIncludes {
		items := byShelf[secID]
		if len(items) == 0 {
			continue
		}
		bit := shelfBit[secID]
		seen := make(map[string]bool, len(items))
		tracks := 0
		for _, it := range items {
			key := it.ID
			if key != "" {
				if seen[key] {
					continue
				}
				seen[key] = true
			} else {
				anonSeq++
				key = fmt.Sprintf("__anon:%s:%d", secID, anonSeq)
			}
			if it.TrackCount > 0 {
				tracks += it.TrackCount
			}
			m := byAlbum[key]
			if m == nil {
				m = &albumMembership{}
				byAlbum[key] = m
			}
			m.mask |= bit
			if it.TrackCount > m.tracks {
				m.tracks = it.TrackCount
			}
		}
		sectionTracks[secID] = tracks
	}
	var buckets [1 << 5]client.ArtistReleaseGroup
	var primaryMask uint8
	for _, id := range domain.ArtistPrimaryIncludes {
		primaryMask |= shelfBit[id]
	}
	for _, m := range byAlbum {
		if m.mask == 0 || int(m.mask) >= len(buckets) {
			continue
		}
		b := &buckets[m.mask]
		b.Count++
		b.TrackCount += m.tracks
		if m.mask&primaryMask != 0 {
			primaryTotal++
			primaryTracks += m.tracks
		}
	}
	for mask := 1; mask < len(buckets); mask++ {
		if buckets[mask].Count == 0 {
			continue
		}
		var shelves []string
		for i, id := range domain.ArtistSectionIncludes {
			if mask&(1<<i) != 0 {
				shelves = append(shelves, id)
			}
		}
		g := buckets[mask]
		g.Shelves = shelves
		groups = append(groups, g)
	}
	return groups, primaryTotal, primaryTracks, sectionTracks
}

// linkPattern finds Apple Music links and isrc: tokens in pasted text.
// Valid Unicode path slugs (such as CJK album or artist titles) are preserved
// while stopping before whitespace, disallowed ASCII URL delimiters, and
// fullwidth/CJK share punctuation or brackets (e.g. "，。！？（）【】「」").
var linkPattern = regexp.MustCompile(`(?i)https?://(?:[a-z0-9-]+\.)*music\.apple\.com/[^\s<>"'{}|\\^` + "`" + `，。！？、；：（）【】「」『』《》〈〉〔〕〖〗“”‘’＂＇～—…]+|\bisrc:(?:[a-z]{2}:)?[a-z]{2}-?[a-z0-9]{3}-?\d{2}-?\d{5}\b`)

// trailingGluedNonASCII strips unpunctuated trailing CJK/non-ASCII commentary
// glued directly after an ASCII Apple Music terminal ID or query value
// (e.g. ".../1384136156推荐" or "...?i=1384136681太好听了"), while keeping valid
// Unicode album/artist slugs earlier in the URL path intact.
func trimTrailingGluedCommentary(u string) string {
	if q := strings.IndexByte(u, '?'); q >= 0 {
		query := u[q+1:]
		for i, r := range query {
			if r >= 0x80 {
				return u[:q+1+i]
			}
		}
		return u
	}
	slash := strings.LastIndexByte(u, '/')
	if slash < 0 || slash+1 >= len(u) {
		return u
	}
	seg := u[slash+1:]
	// Terminal Apple IDs are numeric, pl.*, or ra.*. If non-ASCII commentary is
	// appended directly after such an ID without punctuation or '/', trim it.
	isTerminalID := (seg[0] >= '0' && seg[0] <= '9') ||
		strings.HasPrefix(seg, "pl.") || strings.HasPrefix(seg, "ra.")
	if !isTerminalID {
		return u
	}
	for i, r := range seg {
		if r >= 0x80 {
			return u[:slash+1+i]
		}
	}
	return u
}

// ParsedISRC is one normalized isrc: input ("isrc:USUG11901472" or
// "isrc:jp:JPP302300157"), parsed via amcore-hiro-go/ampapi without pulling the
// backend catalog/wrapper packages into desktop and js/wasm builds.
type ParsedISRC struct {
	Raw        string
	Storefront string
	ISRC       string
}

// Canonical returns the normalized isrc: string (uppercase 12-character ISRC,
// lowercase storefront when present, no hyphens).
func (p ParsedISRC) Canonical() string {
	if p.Storefront != "" {
		return "isrc:" + p.Storefront + ":" + p.ISRC
	}
	return "isrc:" + p.ISRC
}

func parseISRC(raw string) (ParsedISRC, bool) {
	trimmed := strings.TrimSpace(raw)
	if sf, code, ok := ampapi.ParseISRC(trimmed); ok {
		return ParsedISRC{Raw: trimmed, Storefront: sf, ISRC: code}, true
	}
	return ParsedISRC{}, false
}

// StandaloneISRC reports whether text is a single standalone isrc: input
// (surrounding whitespace allowed, nothing else) and returns its parsed value.
// Standalone ISRCs search the catalog so every matching edition is shown;
// multiple ISRCs or mixed links stay in batch link mode.
func StandaloneISRC(text string) (ParsedISRC, bool) {
	return parseISRC(text)
}

func canonicalLinkMatch(m string) string {
	m = trimTrailingGluedCommentary(m)
	for len(m) > 0 {
		last := m[len(m)-1]
		switch last {
		case '.', ',', ';', '!', '?', '\'', '"':
			m = m[:len(m)-1]
		case ')':
			if strings.Count(m, ")") > strings.Count(m, "(") {
				m = m[:len(m)-1]
				continue
			}
			goto done
		case ']':
			if strings.Count(m, "]") > strings.Count(m, "[") {
				m = m[:len(m)-1]
				continue
			}
			goto done
		default:
			goto done
		}
	}
done:
	if parsed, ok := parseISRC(m); ok {
		return parsed.Canonical()
	}
	return m
}

// FindLinks returns the Apple Music links and isrc: inputs in text, in order,
// without repeats.
func FindLinks(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range linkPattern.FindAllString(text, -1) {
		m = canonicalLinkMatch(m)
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

// lookupDelay waits for typing to pause before links are looked up.
const lookupDelay = 300 * time.Millisecond

// SetOmniText changes the field's text, finds its links and looks up the new
// ones once typing pauses.
func (s *Store) SetOmniText(text string) {
	o := &s.Omni
	if text == o.Text {
		return
	}
	o.Text = text
	o.Result = nil
	// Keep failures on screen only while their URL remains in the field.
	// Removing and re-pasting a URL must still start a fresh lookup.
	visible := make(map[string]*Link, len(o.Links))
	for _, l := range o.Links {
		visible[l.URL] = l
	}
	o.Links = nil
	s.markDirty(DirtyOmni)
	kept := make(map[string]bool)
	pending := false
	if _, singleISRC := StandaloneISRC(text); !singleISRC {
		for _, u := range FindLinks(text) {
			kept[u] = true
			l := visible[u]
			if l == nil {
				l = o.cache[u]
			}
			if l == nil {
				l = &Link{URL: u}
			}
			if l.State == LinkPending && !l.lookingUp {
				pending = true
			} else if l.State == LinkReady && l.Lookup.Type == "artist" && l.Lookup.ID != "" && !l.shelvesLoaded && !l.shelvesLoading && !l.shelvesFailed && s.client != nil && s.ctx != nil {
				s.loadLinkArtistShelves(s.ctx, s.client, l)
			}
			o.Links = append(o.Links, l)
		}
	}
	// Cancel any in-flight lookup for links removed or cleared from the input
	// and evict pending/failed entries so clearing the field leaves no ghost work.
	for u, old := range visible {
		if kept[u] {
			continue
		}
		old.cancelReads()
		if o.cache[u] == old && !old.isCacheable() {
			delete(o.cache, u)
		}
	}
	if len(o.Links) == 0 {
		o.gen++
		for u, cached := range o.cache {
			if !cached.isCacheable() {
				cached.cancelReads()
				delete(o.cache, u)
			}
		}
	}
	if !pending || s.client == nil {
		return
	}
	o.gen++
	gen, c, ctx, epoch := o.gen, s.client, s.ctx, s.dbEpoch
	s.after(lookupDelay, func() {
		s.postEpoch(ctx, epoch, func() {
			if s.Omni.gen != gen {
				return // the text changed again; that change looks them up
			}
			for _, l := range s.Omni.Links {
				if l.State == LinkPending {
					s.lookup(ctx, c, l)
				}
			}
		})
	})
}

// RetryLink repeats lookup as well as shelves: account routing may have
// changed while the failed preview was on screen.
func (s *Store) RetryLink(url string) {
	for _, l := range s.Omni.Links {
		if l.URL == url && (l.State == LinkFailed || l.ArtistShelvesFailed()) {
			s.restartLink(l)
			return
		}
	}
}

func (s *Store) restartLink(l *Link) {
	if s.client == nil || s.ctx == nil {
		return
	}
	l.cancelReads()
	*l = Link{URL: l.URL, SelectedShelves: l.SelectedShelves, shelvesGen: l.shelvesGen}
	s.lookup(s.ctx, s.client, l)
	s.markDirty(DirtyOmni)
}

// refreshArtistLinks evicts hidden previews and revalidates visible ones
// after a change of accounts, including reads started before the change.
func (s *Store) refreshArtistLinks() {
	if len(s.Omni.Links) != 0 {
		s.markDirty(DirtyOmni) // Startable also depends on an outstanding PATCH.
	}
	if s.AccountChanging() {
		return // wait for the optimistic PATCH to settle
	}
	regions := s.SearchRegions()
	// A late account snapshot that agrees with the read must not cancel a
	// shelf request, hide a failure or interrupt an existing selection.
	moved := func(l *Link) bool {
		return len(regions) == 0 || l.ArtistStorefront != artistRegionForLink(l, regions)
	}
	for u, l := range s.Omni.cache {
		if l.Lookup.Type == "artist" && moved(l) {
			delete(s.Omni.cache, u)
		}
	}
	for _, l := range s.Omni.Links {
		if l.Lookup.Type == "artist" {
			if !moved(l) {
				continue
			}
		} else {
			if !l.lookingUp {
				continue
			}
			if parsed, err := ampapi.ParseURL(l.URL, ""); err != nil || parsed.Type != ampapi.TypeArtist {
				continue
			}
		}
		s.restartLink(l)
	}
}

// ArtistLinkStorefront follows the server's actual catalog read. Only
// older lookups need a best effort fallback using the account list, whose
// first served region is the default regardless of the search selection.
func (s *Store) ArtistLinkStorefront(l *Link) string {
	if l == nil {
		return ""
	}
	if sf := cmp.Or(l.ArtistStorefront, l.Lookup.StorefrontRead); sf != "" {
		return strings.ToLower(strings.TrimSpace(sf))
	}
	return artistRegionForLink(l, s.SearchRegions())
}

func artistRegionForLink(l *Link, regions []string) string {
	sf := strings.ToLower(strings.TrimSpace(l.Lookup.Storefront))
	if sf == "" {
		sf = LinkStorefront(l.URL)
	}
	if len(regions) > 0 && !slices.Contains(regions, sf) {
		return regions[0]
	}
	return sf
}

// ToggleLinkShelf toggles shelfID on the pasted artist link matching url.
func (s *Store) ToggleLinkShelf(url, shelfID string) {
	for _, l := range s.Omni.Links {
		if l.URL != url {
			continue
		}
		if l.ToggleArtistShelf(shelfID) {
			s.markDirty(DirtyOmni)
		}
		return
	}
}

func (s *Store) requeuePendingLinks() {
	if s.client == nil || s.ctx == nil {
		return
	}
	for _, l := range s.Omni.Links {
		if l.State == LinkPending {
			s.lookup(s.ctx, s.client, l)
		} else if l.State == LinkReady && l.Lookup.Type == "artist" && l.Lookup.ID != "" && !l.shelvesLoaded && !l.shelvesLoading && !l.shelvesFailed {
			s.loadLinkArtistShelves(s.ctx, s.client, l)
		}
	}
}

func (s *Store) loadLinkArtistShelves(ctx context.Context, c *client.Client, l *Link) {
	if c == nil || ctx == nil || l.State != LinkReady || l.Lookup.Type != "artist" || l.Lookup.ID == "" || l.shelvesLoaded || l.shelvesLoading {
		return
	}
	shelvesCtx, cancel := context.WithCancel(ctx)
	epoch := s.dbEpoch
	id := l.Lookup.ID
	sf := s.ArtistLinkStorefront(l)
	l.ArtistStorefront = sf
	l.shelvesFailed = false
	l.artistLegacyNoSections = false
	l.Err = ""
	l.ErrCode = ""
	l.shelvesGen++
	gen := l.shelvesGen
	l.shelvesLoading = true
	l.shelvesCancel = cancel
	go func() {
		defer cancel()
		res, err := c.ArtistAlbums(shelvesCtx, id, client.PageQuery{
			Storefront: sf,
			Include:    domain.ArtistIncludeAll,
			Limit:      1,
		})
		if shelvesCtx.Err() != nil || s.dbEpochAtomic.Load() != epoch {
			return
		}
		detectedCap := artistMultiIncludeUnknown
		if err == nil && len(res.Sections) > 0 {
			var albumSecs []client.ArtistSection
			hasNewTrackMeta := res.PrimaryTrackCount > 0
			for _, sec := range res.Sections {
				if sec.ID == domain.ArtistIncludeMusicVideos {
					continue
				}
				albumSecs = append(albumSecs, sec)
				if sec.TrackCount > 0 {
					hasNewTrackMeta = true
				}
			}
			if len(res.ReleaseGroups) > 0 || hasNewTrackMeta {
				detectedCap = artistMultiIncludeSupported
			} else if len(albumSecs) > 0 {
				detectedCap = artistMultiIncludeLegacy
			}
			// When a legacy backend omits release_groups, page each non-empty
			// album shelf from the server's discography cache so we can compute
			// exact cross-shelf album-ID deduplication client-side when complete.
			if len(res.ReleaseGroups) == 0 && len(albumSecs) > 0 {
				byShelf := make(map[string][]client.SearchHit, len(albumSecs))
				allComplete := true
				for _, sec := range albumSecs {
					var items []client.SearchHit
					seen := make(map[string]bool, sec.Count)
					offset := 0
					complete := false
					for range maxArtistShelfPages {
						if shelvesCtx.Err() != nil || s.dbEpochAtomic.Load() != epoch {
							return
						}
						p, perr := c.ArtistAlbums(shelvesCtx, id, client.PageQuery{
							Storefront: sf,
							Include:    sec.ID,
							Limit:      100,
							Offset:     offset,
						})
						if perr != nil {
							break
						}
						for _, it := range p.Albums.Items {
							if it.ID != "" {
								if seen[it.ID] {
									continue
								}
								seen[it.ID] = true
							}
							items = append(items, it)
						}
						if p.Albums.NextOffset <= offset {
							complete = true
							break
						}
						offset = p.Albums.NextOffset
					}
					if !complete || len(items) != sec.Count {
						allComplete = false
						break
					}
					if sec.TrackCount > 0 {
						itemTracks := 0
						for _, it := range items {
							if it.TrackCount > 0 {
								itemTracks += it.TrackCount
							}
						}
						if itemTracks == 0 {
							allComplete = false
							break
						}
					}
					byShelf[sec.ID] = items
				}
				if allComplete {
					groups, primTotal, primTracks, secTracks := BuildArtistReleaseGroups(byShelf)
					if len(groups) > 0 {
						res.ReleaseGroups = groups
						if res.PrimaryTotal == 0 {
							res.PrimaryTotal = primTotal
						}
						if res.PrimaryTrackCount == 0 {
							res.PrimaryTrackCount = primTracks
						}
						for i := range res.Sections {
							if res.Sections[i].TrackCount == 0 && secTracks[res.Sections[i].ID] > 0 {
								res.Sections[i].TrackCount = secTracks[res.Sections[i].ID]
							}
						}
					}
				}
			}
		}
		if shelvesCtx.Err() != nil || s.dbEpochAtomic.Load() != epoch {
			return
		}
		s.postEpoch(ctx, epoch, func() {
			if l.shelvesGen != gen || l.shelvesCancel == nil {
				return
			}
			l.shelvesLoading = false
			l.shelvesCancel = nil
			if detectedCap != artistMultiIncludeUnknown && s.artistMultiInclude == artistMultiIncludeUnknown {
				s.artistMultiInclude = detectedCap
			}
			switch {
			case err != nil:
				l.shelvesLoaded = false
				l.shelvesFailed = true
				l.artistLegacyNoSections = false
				l.Err = Reason(err)
				if l.Err == "" {
					l.Err = err.Error()
				}
				if l.Err == "" {
					l.Err = locales.LinkCouldNotLookUp()
				}
				l.ErrCode = client.ErrorCode(err)
				if s.Omni.cache[l.URL] == l {
					delete(s.Omni.cache, l.URL)
				}
			case len(res.Sections) > 0:
				l.InitArtistShelvesWithGroups(res.Sections, res.PrimaryTotal, res.PrimaryTrackCount, res.ReleaseGroups)
				if resSF := strings.ToLower(strings.TrimSpace(res.Storefront)); resSF != "" {
					l.ArtistStorefront = resSF
				}
				if slices.Contains(s.Omni.Links, l) {
					s.Omni.cache[l.URL] = l
				}
			default:
				l.ArtistSections = nil
				l.ArtistReleaseGroups = nil
				l.ArtistPrimaryTotal = 0
				l.ArtistPrimaryTracks = 0
				l.shelvesLoaded = true
				l.shelvesFailed = false
				l.artistLegacyNoSections = len(res.Albums.Items) > 0
				l.Err = ""
				l.ErrCode = ""
				if resSF := strings.ToLower(strings.TrimSpace(res.Storefront)); resSF != "" {
					l.ArtistStorefront = resSF
				}
				if slices.Contains(s.Omni.Links, l) {
					s.Omni.cache[l.URL] = l
				}
			}
			s.markDirty(DirtyOmni)
		})
	}()
}

func (s *Store) lookup(ctx context.Context, c *client.Client, l *Link) {
	if l.State != LinkPending || l.lookingUp {
		return
	}
	// Manual retries and delayed lookups share the same in-flight entry.
	lookupCtx, cancel := context.WithCancel(ctx)
	epoch := s.dbEpoch
	url := l.URL
	s.Omni.cache[url] = l
	l.lookingUp = true
	l.cancel = cancel
	go func() {
		res, err := c.Lookup(lookupCtx, url)
		if lookupCtx.Err() != nil {
			return
		}
		s.postEpoch(ctx, epoch, func() {
			if l.cancel == nil || lookupCtx.Err() != nil {
				cancel()
				return
			}
			cancel()
			l.lookingUp = false
			l.cancel = nil
			switch {
			case err == nil:
				l.State, l.Lookup, l.Err, l.ErrCode = LinkReady, res, "", ""
				l.shelvesFailed = false
				l.artistLegacyNoSections = false
				if res.Type == "artist" && res.ID != "" {
					if !l.shelvesLoaded {
						s.loadLinkArtistShelves(ctx, c, l)
					}
				}
			case client.ErrorCode(err) == "invalid_request":
				l.State, l.Err, l.ErrCode = LinkUnsupported, Reason(err), "invalid_request"
			default:
				l.State, l.Err, l.ErrCode = LinkFailed, Reason(err), client.ErrorCode(err)
				if s.Omni.cache[l.URL] == l {
					delete(s.Omni.cache, l.URL)
				}
			}
			s.markDirty(DirtyOmni)
		})
	}()
}

// Running returns the queued or running job that downloads the same thing as
// the link, or nil. An album's run that takes only songs added one by one
// is not the album (WantsMore), and neither is the run of one song, whose
// link names the album it is on.
func (s *Store) Running(l *Link) *Job {
	if l.State != LinkReady {
		return nil
	}
	if l.Lookup.Type == "album" && l.Lookup.Resource != nil && WantsMore(s.Latest(l.Lookup.Resource), l.Lookup.TrackCount) {
		return nil
	}
	for _, j := range s.Jobs {
		if j.Status != domain.JobQueued && j.Status != domain.JobRunning {
			continue
		}
		if j.Type == "song" && l.Lookup.Type == "album" {
			continue
		}
		if t, id, ok := j.link(); ok && t == l.Lookup.Type && id == l.Lookup.ID {
			return j
		}
	}
	return nil
}

// jobLinkPattern takes the type and id from a music.apple.com path:
// /cn/album/name/1858184006, /cn/album/1858184006?i=…, /us/playlist/x/pl.….
var jobLinkPattern = regexp.MustCompile(`music\.apple\.com/[a-z]{2}/(album|song|playlist|artist|station|music-video)/(?:[^/?#]+/)?([^/?#]+)(?:\?i=(\d+))?`)

func parseLink(u string) (typ, id string, ok bool) {
	m := jobLinkPattern.FindStringSubmatch(u)
	if m == nil {
		return "", "", false
	}
	if m[1] == "album" && m[3] != "" {
		// The backend decides by catalog.album_track_url_mode whether this is
		// the album or the song; compare the album, which both previews show.
		return "album", m[2], true
	}
	return m[1], m[2], true
}

// LookupOne previews a dropped link and reports whether the lookup started.
// The caller checks that the drop is still current before showing errors.
func (s *Store) LookupOne(url string, then func(client.Lookup, error)) bool {
	c, ctx, epoch := s.client, s.ctx, s.dbEpoch
	if c == nil {
		return false
	}
	go func() {
		res, err := c.Lookup(ctx, url)
		s.postIf(ctx, func() {
			if s.dbEpoch != epoch {
				res.Resource = nil
			}
			if then != nil {
				then(res, err)
			}
		})
	}()
	return true
}

// LookupError shows the failure of the current dropped link.
func (s *Store) LookupError(err error) { s.setNoticeErr(Reason(err), ClassifyError(err)) }

// ResourceFor is the record mark of what a preview names, with the
// newest news; nil for none.
func (s *Store) ResourceFor(l client.Lookup) *domain.ResourceMark {
	if l.Type == "music-video" && l.Resource == nil {
		return s.Latest(s.RecordMark(domain.ResourceMusicVideo, l.ID))
	}
	return s.Latest(l.Resource)
}

// RunningID also recognizes an MV run whose resource update arrived
// before the job snapshot, or which was started without a catalog URL.
func (s *Store) RunningID(l *Link) string {
	if l.State == LinkReady && l.Lookup.Type == "music-video" {
		if m := s.ResourceFor(l.Lookup); m != nil && m.ActiveJobID != "" {
			return m.ActiveJobID
		}
	}
	if j := s.Running(l); j != nil {
		return j.ID
	}
	return ""
}

// Held reports whether amdl's record already holds what the preview names:
// the song downloaded, or the album or playlist whole. A submit of it
// starts nothing.
func (s *Store) Held(l *Link) bool {
	if l.State != LinkReady {
		return false
	}
	mark, _ := MarkOf(s.ResourceFor(l.Lookup), l.Lookup.Type == "song", l.Lookup.TrackCount)
	return mark == MarkDone
}

// Startable returns the links a submit would start: previewed, supported,
// not already running, not already downloaded, and (for artist links) with
// shelves loaded and at least one shelf selected.
func (s *Store) Startable() []*Link {
	var out []*Link
	for _, l := range s.Omni.Links {
		if l.State != LinkReady || s.RunningID(l) != "" || s.Held(l) {
			continue
		}
		if l.Lookup.Type == "artist" && (s.AccountChanging() || l.ArtistInclude() == "") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// CanSubmit reports whether Submit would start a batch of links right now.
func (s *Store) CanSubmit() bool {
	return s.client != nil && !s.Omni.Submitting && len(s.Startable()) > 0
}

type omniSubmitGroup struct {
	urls    []string
	include string
	// aliases maps canonical(repURL) -> all pasted URLs merged into repURL
	// when multiple pasted links name the same artist (e.g. differing only by
	// ?l=en-US). Always contains repURL itself when set.
	aliases map[string][]string
}

func (g omniSubmitGroup) expandURL(u string) []string {
	if len(g.aliases) > 0 {
		if all := g.aliases[canonicalLinkMatch(strings.TrimSpace(u))]; len(all) > 0 {
			return all
		}
	}
	return []string{u}
}

type artistIdentity struct {
	storefront string
	id         string
}

const errCodeUnsupportedMultiShelf = "unsupported_multi_shelf"

func legacyMultiShelfRefusal(u string) domain.SubmitResult {
	return domain.SubmitResult{
		URL:    u,
		Status: domain.SubmitInvalid,
		Error: &domain.SubmitError{
			Code:    errCodeUnsupportedMultiShelf,
			Message: locales.LinkArtistMultiShelfNeedsUpgrade(),
		},
	}
}

func (s *Store) groupStartableLinks(links []*Link) (groups []omniSubmitGroup, refused []domain.SubmitResult) {
	type mergedArtist struct {
		identity artistIdentity
		repURL   string
		urls     []string
		include  string
	}
	var nonArtists []string
	var artistList []*mergedArtist
	artistByKey := map[artistIdentity]*mergedArtist{}
	// Some servers support comma includes but still merge pending artists
	// by ID alone. Never deduplicate across link regions on a client guess.
	type artistRegions struct {
		first, other string
		unconfirmed  bool
	}
	regions := map[string]artistRegions{}
	for _, l := range links {
		if l.Lookup.Type != "artist" {
			nonArtists = append(nonArtists, l.URL)
			continue
		}
		inc := l.ArtistInclude()
		id := l.Lookup.ID
		sf := strings.ToLower(cmp.Or(l.Lookup.StorefrontRead, l.Lookup.Storefront, l.ArtistStorefront))
		r := regions[id]
		r.unconfirmed = r.unconfirmed || l.Lookup.StorefrontRead == ""
		if r.first == "" {
			r.first = sf
		} else if r.first != sf {
			r.other = sf
		}
		regions[id] = r
		key := artistIdentity{storefront: sf, id: id}
		if cur, ok := artistByKey[key]; ok {
			cur.urls = append(cur.urls, l.URL)
			cur.include = domain.UnionArtistInclude(cur.include, inc)
			continue
		}
		entry := &mergedArtist{identity: key, repURL: l.URL, urls: []string{l.URL}, include: inc}
		artistByKey[key] = entry
		artistList = append(artistList, entry)
	}
	var artistOrder []string
	byInclude := map[string][]*mergedArtist{}
	for _, a := range artistList {
		if r := regions[a.identity.id]; r.unconfirmed && r.other != "" {
			msg := fmt.Sprintf("%s %s / %s · %s", locales.HomeRegionLabel(), strings.ToUpper(r.first), strings.ToUpper(r.other), locales.LinkNotSupported())
			for _, u := range a.urls {
				refused = append(refused, domain.SubmitResult{
					URL: u, Status: domain.SubmitInvalid,
					Error: &domain.SubmitError{Code: domain.SubmitCodePendingStorefrontConflict, Message: msg},
				})
			}
			continue
		}
		if s.artistMultiInclude == artistMultiIncludeLegacy && strings.Contains(a.include, ",") {
			for _, u := range a.urls {
				refused = append(refused, legacyMultiShelfRefusal(u))
			}
			continue
		}
		if _, ok := byInclude[a.include]; !ok {
			artistOrder = append(artistOrder, a.include)
		}
		byInclude[a.include] = append(byInclude[a.include], a)
	}
	if len(artistOrder) == 0 {
		if len(nonArtists) == 0 {
			return nil, refused
		}
		return []omniSubmitGroup{{urls: nonArtists}}, refused
	}
	buildGroup := func(prefix []string, entries []*mergedArtist, inc string) omniSubmitGroup {
		urls := make([]string, 0, len(prefix)+len(entries))
		urls = append(urls, prefix...)
		var aliases map[string][]string
		for _, a := range entries {
			urls = append(urls, a.repURL)
			if len(a.urls) > 1 {
				if aliases == nil {
					aliases = make(map[string][]string)
				}
				aliases[canonicalLinkMatch(strings.TrimSpace(a.repURL))] = slices.Clone(a.urls)
			}
		}
		reqInc := inc
		if reqInc == domain.ArtistIncludeAll {
			reqInc = ""
		}
		return omniSubmitGroup{urls: urls, include: reqInc, aliases: aliases}
	}
	// Never bundle non-artist URLs into a comma-separated include request so
	// legacy servers that reject comma includes cannot reject regular links
	// alongside the artist.
	if len(artistOrder) == 1 && !strings.Contains(artistOrder[0], ",") {
		return []omniSubmitGroup{buildGroup(nonArtists, byInclude[artistOrder[0]], artistOrder[0])}, refused
	}
	groups = make([]omniSubmitGroup, 0, len(artistOrder)+1)
	nonArtistsAttached := false
	for _, inc := range artistOrder {
		var prefix []string
		if !nonArtistsAttached && len(nonArtists) > 0 && !strings.Contains(inc, ",") {
			prefix = nonArtists
			nonArtistsAttached = true
		}
		groups = append(groups, buildGroup(prefix, byInclude[inc], inc))
	}
	if !nonArtistsAttached && len(nonArtists) > 0 {
		groups = append([]omniSubmitGroup{{urls: nonArtists}}, groups...)
	}
	return groups, refused
}

func hasStructuredSubmitResults(res domain.BatchSubmitResponse) bool {
	for _, r := range res.Results {
		if r.URL != "" || r.Status != "" {
			return true
		}
	}
	return false
}

func commonRefusalError(res domain.BatchSubmitResponse) *domain.SubmitError {
	var common *domain.SubmitError
	for _, r := range res.Results {
		if r.Error == nil || r.Error.Message == "" {
			return nil
		}
		if common == nil {
			common = r.Error
		} else if common.Message != r.Error.Message || common.Code != r.Error.Code {
			return nil
		}
	}
	return common
}

// Submit starts the startable links with the backend's own settings and each
// artist link's selected shelves. Only links explicitly accepted by the backend
// are removed from the field; new input typed while submitting, unsubmitted
// links, failed requests, and refused links stay intact.
func (s *Store) Submit() {
	links := s.Startable()
	if len(links) == 0 || s.client == nil || s.ctx == nil || s.Omni.Submitting {
		return
	}
	groups, refused := s.groupStartableLinks(links)
	o := &s.Omni
	submittedText := o.Text
	finish := func(res domain.BatchSubmitResponse, taken map[string]bool, err error, detectedLegacy bool) {
		o.submitCancel = nil
		o.Submitting = false
		if detectedLegacy {
			s.artistMultiInclude = artistMultiIncludeLegacy
		}
		s.pruneSubmittedLinks(submittedText, taken)
		if res.Rejected > 0 && hasRefusedLink(o.Links, res) {
			o.Result = &res
		} else {
			o.Result = nil
		}
		switch {
		case err != nil && res.Accepted == 0 && res.Rejected == 0:
			s.setNoticeErr(Reason(err), ClassifyError(err))
		case res.Rejected == 0:
			s.setNotice(batchNotice(res), false)
		case res.Accepted == 0 && commonRefusalError(res) != nil:
			se := commonRefusalError(res)
			itemErr := &client.APIError{Code: se.Code, Message: se.Message}
			s.setNoticeErr(FriendlyDownloadError(se.Message), ClassifyError(itemErr))
		default:
			s.setNotice(locales.StoreBatchRefused(batchNotice(res), locales.CountLinks(res.Rejected)), res.Accepted == 0)
		}
		s.markDirty(DirtyOmni)
	}
	if len(groups) == 0 {
		// All startable links were proactively refused (e.g. legacy backend +
		// custom multi-shelf artist selection): surface error immediately.
		res := domain.BatchSubmitResponse{Rejected: len(refused), Results: refused}
		finish(res, nil, nil, false)
		return
	}
	o.cancelSubmit()
	submitHints := make(map[string]jobPreviewHint)
	for _, l := range links {
		if l.State != LinkReady {
			continue
		}
		if hint, ok := s.rememberLookupPreview(l.URL, l.Lookup); ok {
			submitHints[canonicalLinkMatch(strings.TrimSpace(l.URL))] = hint
		}
	}
	submitCtx, submitCancel := context.WithCancel(s.ctx)
	o.submitCancel = submitCancel
	o.Submitting, o.SubmitSince = true, s.now()
	s.markDirty(DirtyOmni)
	c, ctx, epoch, delSeq, initialCap := s.client, s.ctx, s.dbEpoch, s.deleteSeq, s.artistMultiInclude
	go func() {
		defer submitCancel()
		var merged domain.BatchSubmitResponse
		var firstErr error
		detectedLegacy := false
		takenURLs := map[string]bool{}
		failedURLs := map[string]bool{}
		if len(refused) > 0 {
			merged.Rejected += len(refused)
			merged.Results = append(merged.Results, refused...)
			for _, r := range refused {
				if r.URL != "" {
					failedURLs[canonicalLinkMatch(strings.TrimSpace(r.URL))] = true
				}
			}
		}
		for _, g := range groups {
			if submitCtx.Err() != nil || s.dbEpochAtomic.Load() != epoch {
				return
			}
			if detectedLegacy && strings.Contains(g.include, ",") {
				for _, u := range g.urls {
					for _, au := range g.expandURL(u) {
						failedURLs[canonicalLinkMatch(strings.TrimSpace(au))] = true
						merged.Rejected++
						merged.Results = append(merged.Results, legacyMultiShelfRefusal(au))
					}
				}
				continue
			}
			res, err := c.SubmitWith(submitCtx, g.urls, nil, client.SubmitOptions{Include: g.include})
			if submitCtx.Err() != nil || s.dbEpochAtomic.Load() != epoch {
				return
			}
			// Legacy backend rejected comma-separated include: never split into
			// colliding single-shelf POSTs. Preserve the artist links with an
			// explicit upgrade/single-shelf hint while other groups proceed.
			if initialCap != artistMultiIncludeSupported && err != nil && res.Accepted == 0 && !hasStructuredSubmitResults(res) && strings.Contains(g.include, ",") && client.ErrorCode(err) == "invalid_request" {
				detectedLegacy = true
				for _, u := range g.urls {
					for _, au := range g.expandURL(u) {
						failedURLs[canonicalLinkMatch(strings.TrimSpace(au))] = true
						merged.Rejected++
						merged.Results = append(merged.Results, legacyMultiShelfRefusal(au))
					}
				}
				continue
			}
			groupTaken := takenSubmitURLs(g.urls, res, err)
			resByCanon := make(map[string]domain.SubmitResult, len(res.Results))
			for _, r := range res.Results {
				if r.URL != "" {
					resByCanon[canonicalLinkMatch(strings.TrimSpace(r.URL))] = r
				}
			}
			merged.Accepted += res.Accepted
			merged.Rejected += res.Rejected
			merged.Results = append(merged.Results, res.Results...)
			covered := make(map[string]bool, len(res.Results))
			for canon := range resByCanon {
				covered[canon] = true
			}
			for _, u := range g.urls {
				canon := canonicalLinkMatch(strings.TrimSpace(u))
				ok := groupTaken[canon]
				for _, au := range g.expandURL(u) {
					auCanon := canonicalLinkMatch(strings.TrimSpace(au))
					if ok {
						takenURLs[auCanon] = true
						continue
					}
					failedURLs[auCanon] = true
					// Mirror structured failures from the representative URL
					// onto duplicate alias URLs so every kept card shows the reason.
					if auCanon != canon && !covered[auCanon] {
						if repRes, hasRep := resByCanon[canon]; hasRep && !repRes.Taken() {
							mirror := repRes
							mirror.URL = au
							merged.Rejected++
							merged.Results = append(merged.Results, mirror)
							covered[auCanon] = true
						}
					}
				}
			}
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				// Synthesize per-URL errors for bodyless non-2xx responses
				// (e.g. HTTP 503) or omitted URLs so cards show why they were
				// kept for retry.
				errCode := client.ErrorCode(err)
				errMsg := Reason(err)
				for _, u := range g.urls {
					canon := canonicalLinkMatch(strings.TrimSpace(u))
					if groupTaken[canon] {
						continue
					}
					for _, au := range g.expandURL(u) {
						auCanon := canonicalLinkMatch(strings.TrimSpace(au))
						if covered[auCanon] {
							continue
						}
						merged.Rejected++
						merged.Results = append(merged.Results, domain.SubmitResult{
							URL:    au,
							Status: domain.SubmitServerError,
							Error:  &domain.SubmitError{Code: errCode, Message: errMsg},
						})
						covered[auCanon] = true
					}
				}
			}
		}
		for u := range failedURLs {
			delete(takenURLs, u)
		}
		if submitCtx.Err() != nil || s.dbEpochAtomic.Load() != epoch {
			return
		}
		s.postEpoch(ctx, epoch, func() {
			s.beginNotifyBatch()
			for _, r := range merged.Results {
				if r.Job != nil {
					s.bindSubmittedJobPreview(r, submitHints)
					s.acceptJobSince(*r.Job, delSeq)
				}
			}
			s.endNotifyBatch()
			s.noteSubmitted(merged)
			finish(merged, takenURLs, firstErr, detectedLegacy)
		})
	}()
}

func takenSubmitURLs(urls []string, res domain.BatchSubmitResponse, err error) map[string]bool {
	if err != nil && res.Accepted == 0 {
		return nil
	}
	taken := make(map[string]bool, len(urls))
	failed := map[string]bool{}
	hasStructured := false
	for _, r := range res.Results {
		if r.URL == "" && r.Status == "" {
			continue
		}
		hasStructured = true
		if r.URL != "" {
			canon := canonicalLinkMatch(strings.TrimSpace(r.URL))
			if r.Taken() {
				taken[canon] = true
			} else {
				failed[canon] = true
			}
		}
	}
	for u := range failed {
		delete(taken, u)
	}
	if !hasStructured && err == nil && res.Rejected == 0 && res.Accepted >= len(urls) && len(urls) > 0 {
		for _, u := range urls {
			taken[canonicalLinkMatch(strings.TrimSpace(u))] = true
		}
	}
	return taken
}

func (s *Store) pruneSubmittedLinks(submittedText string, taken map[string]bool) {
	o := &s.Omni
	if len(taken) == 0 || len(o.Links) == 0 {
		return
	}
	rest := make([]*Link, 0, len(o.Links))
	for _, l := range o.Links {
		if !taken[canonicalLinkMatch(strings.TrimSpace(l.URL))] {
			rest = append(rest, l)
		}
	}
	if len(rest) == len(o.Links) {
		return
	}
	if len(rest) > 0 {
		o.Links = rest
		if o.Text != submittedText {
			o.Text = stripTakenLinks(o.Text, taken)
			return
		}
		urls := make([]string, len(rest))
		for i, l := range rest {
			urls[i] = l.URL
		}
		o.Text = strings.Join(urls, "\n")
		return
	}
	o.Links = nil
	if o.Text != submittedText {
		if left := stripTakenLinks(o.Text, taken); left != stripTakenLinks(submittedText, taken) {
			o.Text = left
			return
		}
	}
	o.Text = ""
}

func stripTakenLinks(text string, taken map[string]bool) string {
	stripped := linkPattern.ReplaceAllStringFunc(text, func(m string) string {
		if taken[canonicalLinkMatch(m)] {
			return ""
		}
		return m
	})
	var lines []string
	for _, line := range strings.Split(stripped, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			lines = append(lines, t)
		}
	}
	return strings.Join(lines, "\n")
}

func hasRefusedLink(links []*Link, res domain.BatchSubmitResponse) bool {
	return slices.ContainsFunc(res.Results, func(r domain.SubmitResult) bool {
		if r.Error == nil {
			return false
		}
		u := canonicalLinkMatch(strings.TrimSpace(r.URL))
		return slices.ContainsFunc(links, func(l *Link) bool { return canonicalLinkMatch(strings.TrimSpace(l.URL)) == u })
	})
}

// submit starts urls under overrides (nil: the backend's settings) and opts,
// adds the jobs it created and hands the outcome to then on the UI thread.
func (s *Store) submit(urls []string, overrides *config.DownloadOverrides, opts client.SubmitOptions, then func(domain.BatchSubmitResponse, error)) {
	s.submitWithHints(urls, overrides, opts, nil, then)
}

func (s *Store) submitWithHints(urls []string, overrides *config.DownloadOverrides, opts client.SubmitOptions, hints map[string]jobPreviewHint, then func(domain.BatchSubmitResponse, error)) {
	c, ctx, epoch, delSeq := s.client, s.ctx, s.dbEpoch, s.deleteSeq
	if c == nil {
		return
	}
	go func() {
		res, err := c.SubmitWith(ctx, urls, overrides, opts)
		s.postEpoch(ctx, epoch, func() {
			s.beginNotifyBatch()
			for _, r := range res.Results {
				if r.Job != nil {
					s.bindSubmittedJobPreview(r, hints)
					s.acceptJobSince(*r.Job, delSeq)
				}
			}
			s.endNotifyBatch()
			s.noteSubmitted(res)
			then(res, err)
		})
	}()
}

// maxPendingDirectSubmits caps background deep-link submits buffered while a
// cold-started app is still connecting to its backend.
const maxPendingDirectSubmits = 16

var errPendingDirectSubmitEvicted = errors.New("pending direct download queue is full")

type directSubmitRequest struct {
	urls []string
	then func(domain.BatchSubmitResponse, error)
}

// ShareNotice sets an in-app toast notice for an external share / deep-link
// action.
func (s *Store) ShareNotice(text string, failed bool) { s.setNotice(text, failed) }

// SubmitDirect submits urls directly under the backend's default settings
// without disturbing the home omnibox text. When called during cold start
// before Connect attaches a backend client, the request is buffered and
// flushed automatically as soon as Connect runs.
func (s *Store) SubmitDirect(urls []string, then func(domain.BatchSubmitResponse, error)) {
	cleaned := make([]string, 0, len(urls))
	for _, u := range urls {
		if trimmed := strings.TrimSpace(u); trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	if len(cleaned) == 0 {
		return
	}
	if s.client == nil {
		if len(s.pendingDirectSubmits) >= maxPendingDirectSubmits {
			evicted := s.pendingDirectSubmits[0]
			copy(s.pendingDirectSubmits, s.pendingDirectSubmits[1:])
			s.pendingDirectSubmits[len(s.pendingDirectSubmits)-1] = directSubmitRequest{urls: cleaned, then: then}
			if evicted.then != nil {
				evicted.then(domain.BatchSubmitResponse{}, errPendingDirectSubmitEvicted)
			}
			return
		}
		s.pendingDirectSubmits = append(s.pendingDirectSubmits, directSubmitRequest{urls: cleaned, then: then})
		return
	}
	s.submitDirect(cleaned, then)
}

// FailPendingDirectSubmits drains any buffered SubmitDirect requests with err
// when the backend failed to start during cold launch.
func (s *Store) FailPendingDirectSubmits(err error) {
	if len(s.pendingDirectSubmits) == 0 {
		return
	}
	pending := s.pendingDirectSubmits
	s.pendingDirectSubmits = nil
	if err != nil {
		s.setNotice(Reason(err), true)
	}
	for _, req := range pending {
		if req.then != nil {
			req.then(domain.BatchSubmitResponse{}, err)
		}
	}
}

func (s *Store) submitDirect(urls []string, then func(domain.BatchSubmitResponse, error)) {
	s.submit(urls, nil, client.SubmitOptions{}, func(res domain.BatchSubmitResponse, err error) {
		switch {
		case err != nil && res.Accepted == 0 && res.Rejected == 0:
			s.setNoticeErr(Reason(err), ClassifyError(err))
		case res.Rejected == 0:
			s.setNotice(batchNotice(res), false)
		case res.AllDuplicates():
			s.setNotice(locales.NotifyShareAlreadyQueuedTitle(), false)
		case res.Accepted == 0 && len(res.Results) == 1 && res.Results[0].Error != nil:
			itemErr := &client.APIError{Code: res.Results[0].Error.Code, Message: res.Results[0].Error.Message}
			s.setNoticeErr(FriendlyDownloadError(res.Results[0].Error.Message), ClassifyError(itemErr))
		default:
			s.setNotice(locales.StoreBatchRefused(batchNotice(res), locales.CountLinks(res.Rejected)), res.Accepted == 0)
		}
		if then != nil {
			then(res, err)
		}
	})
}

// BatchNotice formats a human-readable summary of a batch submit's accepted,
// pending, and already-downloaded outcomes.
func BatchNotice(res domain.BatchSubmitResponse) string { return batchNotice(res) }

// batchNotice counts what a submit's taken links became: downloads
// started, adds waiting for a catalog read, and links already downloaded.
func batchNotice(res domain.BatchSubmitResponse) string {
	var started, adding, have int
	for _, r := range res.Results {
		switch r.Status {
		case domain.SubmitAccepted:
			started++
		case domain.SubmitPending:
			adding++
		case domain.SubmitAlreadyDownloaded:
			have++
		}
	}
	var parts []string
	if started > 0 || adding+have == 0 {
		parts = append(parts, locales.StoreBatchStarted(locales.CountDownloads(started)))
	}
	if adding > 0 {
		parts = append(parts, locales.StoreBatchAdding(locales.CountLinks(adding)))
	}
	if have > 0 {
		parts = append(parts, locales.StoreBatchAlreadyDownloaded(locales.CountLinks(have)))
	}
	return strings.Join(parts, ", ")
}
