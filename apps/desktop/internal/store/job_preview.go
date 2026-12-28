package store

import (
	"slices"
	"strings"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

const (
	jobPreviewTTL = 5 * time.Minute
	jobPreviewCap = 128
)

// jobPreviewHint carries authoritative Apple Music display metadata already
// known to the client (from Search, Album/Library views, or Link Lookup) so a
// newly submitted job renders its artwork and palette on its very first frame
// before the backend finishes resolving catalog metadata. Backend fields
// always take precedence once present.
type jobPreviewHint struct {
	title        string
	artistName   string
	curatorName  string
	artworkURL   string
	artworkBg    string
	artworkText1 string
	artworkText2 string
	artworkText3 string
	artworkText4 string
	at           time.Time
}

func (h jobPreviewHint) useful() bool {
	return h.artworkURL != "" || h.title != ""
}

type jobPreviewHints struct {
	items map[string]jobPreviewHint
	order []string
}

func (p *jobPreviewHints) reset() {
	p.items = nil
	p.order = nil
}

func (p *jobPreviewHints) put(key string, h jobPreviewHint, now time.Time) {
	if key == "" || !h.useful() {
		return
	}
	if p.items == nil {
		p.items = make(map[string]jobPreviewHint)
	}
	h.at = now
	if _, exists := p.items[key]; exists {
		p.order = slices.DeleteFunc(p.order, func(k string) bool { return k == key })
	}
	p.items[key] = h
	p.order = append(p.order, key)
	for len(p.order) > jobPreviewCap {
		oldest := p.order[0]
		p.order = p.order[1:]
		delete(p.items, oldest)
	}
}

func (p *jobPreviewHints) get(key string, now time.Time) (jobPreviewHint, bool) {
	if key == "" || len(p.items) == 0 {
		return jobPreviewHint{}, false
	}
	h, ok := p.items[key]
	if !ok {
		return jobPreviewHint{}, false
	}
	if !h.at.IsZero() && now.Sub(h.at) > jobPreviewTTL {
		p.delete(key)
		return jobPreviewHint{}, false
	}
	return h, true
}

func (p *jobPreviewHints) delete(key string) {
	if key == "" || len(p.items) == 0 {
		return
	}
	if _, ok := p.items[key]; !ok {
		return
	}
	delete(p.items, key)
	p.order = slices.DeleteFunc(p.order, func(k string) bool { return k == key })
}

func jobPreviewKeyJob(id string) string {
	if id == "" {
		return ""
	}
	return "job:" + id
}

func jobPreviewKeyResource(kind domain.ResourceKind, id string) string {
	if kind == "" || id == "" {
		return ""
	}
	return "res:" + string(kind) + ":" + id
}

func jobPreviewKeyLink(typ, id string) string {
	if typ == "" || id == "" {
		return ""
	}
	return "link:" + typ + ":" + id
}

func previewHintFromHit(h client.SearchHit) (jobPreviewHint, []string) {
	if h.Type == "artist" {
		return jobPreviewHint{}, nil
	}
	hint := jobPreviewHint{
		artworkURL:   strings.TrimSpace(h.ArtworkURL),
		artworkBg:    strings.TrimSpace(h.ArtworkBgColor),
		artworkText1: strings.TrimSpace(h.ArtworkTextColor1),
		artworkText2: strings.TrimSpace(h.ArtworkTextColor2),
		artworkText3: strings.TrimSpace(h.ArtworkTextColor3),
		artworkText4: strings.TrimSpace(h.ArtworkTextColor4),
	}
	var keys []string
	addKey := func(k string) {
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	switch h.Type {
	case "song":
		// A song download creates an album record run, so only the album's
		// authoritative title (never the song title) may prefill the job title.
		hint.title = strings.TrimSpace(h.AlbumName)
		hint.artistName = strings.TrimSpace(h.ArtistName)
		if h.AlbumID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, h.AlbumID))
			addKey(jobPreviewKeyLink("album", h.AlbumID))
		}
	case "album":
		hint.title = strings.TrimSpace(h.Name)
		hint.artistName = strings.TrimSpace(h.ArtistName)
		if h.ID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, h.ID))
			addKey(jobPreviewKeyLink("album", h.ID))
		}
	case "playlist":
		hint.title = strings.TrimSpace(h.Name)
		hint.curatorName = strings.TrimSpace(h.ArtistName)
		if h.ID != "" {
			addKey(jobPreviewKeyResource(domain.ResourcePlaylist, h.ID))
			addKey(jobPreviewKeyLink("playlist", h.ID))
		}
	case "music-video":
		hint.title = strings.TrimSpace(h.Name)
		hint.artistName = strings.TrimSpace(h.ArtistName)
		if h.ID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceMusicVideo, h.ID))
			addKey(jobPreviewKeyLink("music-video", h.ID))
		}
	case "station":
		hint.title = strings.TrimSpace(h.Name)
		hint.curatorName = strings.TrimSpace(h.ArtistName)
		if h.ID != "" {
			addKey(jobPreviewKeyLink("station", h.ID))
		}
	default:
		hint.title = strings.TrimSpace(h.Name)
		hint.artistName = strings.TrimSpace(h.ArtistName)
	}
	if h.Resource != nil && h.Resource.Kind != "" && h.Resource.ID != "" {
		addKey(jobPreviewKeyResource(h.Resource.Kind, h.Resource.ID))
	}
	if typ, id, ok := parseLink(h.URL); ok {
		addKey(jobPreviewKeyLink(typ, id))
		if typ == "album" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, id))
		}
	}
	if !hint.useful() {
		return jobPreviewHint{}, nil
	}
	return hint, keys
}

func previewHintFromLookup(rawURL string, l client.Lookup) (jobPreviewHint, []string) {
	if l.Type == "artist" {
		return jobPreviewHint{}, nil
	}
	hint := jobPreviewHint{
		artworkURL:   strings.TrimSpace(l.ArtworkURL),
		artworkBg:    strings.TrimSpace(l.ArtworkBgColor),
		artworkText1: strings.TrimSpace(l.ArtworkTextColor1),
		artworkText2: strings.TrimSpace(l.ArtworkTextColor2),
		artworkText3: strings.TrimSpace(l.ArtworkTextColor3),
		artworkText4: strings.TrimSpace(l.ArtworkTextColor4),
	}
	var keys []string
	addKey := func(k string) {
		if k != "" && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	switch l.Type {
	case "song":
		hint.title = strings.TrimSpace(l.AlbumName)
		hint.artistName = strings.TrimSpace(l.ArtistName)
		if l.AlbumID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, l.AlbumID))
			addKey(jobPreviewKeyLink("album", l.AlbumID))
		}
	case "album":
		hint.title = strings.TrimSpace(l.Title)
		hint.artistName = strings.TrimSpace(l.ArtistName)
		if l.ID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, l.ID))
			addKey(jobPreviewKeyLink("album", l.ID))
		}
	case "playlist":
		hint.title = strings.TrimSpace(l.Title)
		hint.curatorName = strings.TrimSpace(l.CuratorName)
		if l.ID != "" {
			addKey(jobPreviewKeyResource(domain.ResourcePlaylist, l.ID))
			addKey(jobPreviewKeyLink("playlist", l.ID))
		}
	case "music-video":
		hint.title = strings.TrimSpace(l.Title)
		hint.artistName = strings.TrimSpace(l.ArtistName)
		if l.ID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceMusicVideo, l.ID))
			addKey(jobPreviewKeyLink("music-video", l.ID))
		}
	case "station":
		hint.title = strings.TrimSpace(l.Title)
		hint.curatorName = strings.TrimSpace(l.CuratorName)
		if l.ID != "" {
			addKey(jobPreviewKeyLink("station", l.ID))
		}
	default:
		hint.title = strings.TrimSpace(l.Title)
		hint.artistName = strings.TrimSpace(l.ArtistName)
		hint.curatorName = strings.TrimSpace(l.CuratorName)
	}
	if l.Resource != nil && l.Resource.Kind != "" && l.Resource.ID != "" {
		addKey(jobPreviewKeyResource(l.Resource.Kind, l.Resource.ID))
	}
	if typ, id, ok := parseLink(rawURL); ok {
		addKey(jobPreviewKeyLink(typ, id))
		if typ == "album" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, id))
		}
	}
	if !hint.useful() {
		return jobPreviewHint{}, nil
	}
	return hint, keys
}

// RememberHitPreview stores the known Apple Music display metadata of h so a
// newly queued or restarted job can show its artwork on frame 1 before the
// backend resolves metadata asynchronously.
func (s *Store) RememberHitPreview(h client.SearchHit) {
	s.rememberHitPreview(h)
}

// RememberAppleItemPreview stores the known Apple Music display metadata of a
// library tile or track so jobs created from Library controls show their
// artwork on frame 1 before the backend resolves catalog metadata.
func (s *Store) RememberAppleItemPreview(kind string, it domain.AppleLibraryItem) {
	s.rememberAppleItemPreview(kind, it)
}

func previewHintFromAppleItem(kind string, it domain.AppleLibraryItem) (jobPreviewHint, []string) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = strings.ToLower(strings.TrimSpace(it.Kind))
	}
	if k == "" {
		if typ, _, ok := parseLink(it.URL); ok {
			k = typ
		}
	}
	if k == "artists" || k == "artist" {
		return jobPreviewHint{}, nil
	}
	hint := jobPreviewHint{
		artworkURL: strings.TrimSpace(it.ArtworkURL),
	}
	var keys []string
	addKey := func(key string) {
		if key != "" && !slices.Contains(keys, key) {
			keys = append(keys, key)
		}
	}
	switch k {
	case "songs", "song":
		// A song download creates an album record run, so only the album's
		// authoritative title (never the song title) may prefill the job title.
		hint.title = strings.TrimSpace(it.AlbumName)
		hint.artistName = strings.TrimSpace(it.ArtistName)
	case "albums", "album":
		hint.title = strings.TrimSpace(it.Name)
		hint.artistName = strings.TrimSpace(it.ArtistName)
		if it.CatalogID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, it.CatalogID))
			addKey(jobPreviewKeyLink("album", it.CatalogID))
		} else if strings.HasPrefix(it.ID, "l.") {
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, it.ID))
			addKey(jobPreviewKeyLink("album", it.ID))
		}
	case "playlists", "playlist":
		hint.title = strings.TrimSpace(it.Name)
		hint.curatorName = strings.TrimSpace(it.ArtistName)
		if it.CatalogID != "" {
			addKey(jobPreviewKeyResource(domain.ResourcePlaylist, it.CatalogID))
			addKey(jobPreviewKeyLink("playlist", it.CatalogID))
		} else if strings.HasPrefix(it.ID, "p.") {
			addKey(jobPreviewKeyResource(domain.ResourcePlaylist, it.ID))
			addKey(jobPreviewKeyLink("playlist", it.ID))
		}
	case "music-videos", "music-video":
		hint.title = strings.TrimSpace(it.Name)
		hint.artistName = strings.TrimSpace(it.ArtistName)
		if it.CatalogID != "" {
			addKey(jobPreviewKeyResource(domain.ResourceMusicVideo, it.CatalogID))
			addKey(jobPreviewKeyLink("music-video", it.CatalogID))
		}
	default:
		hint.title = strings.TrimSpace(it.Name)
		hint.artistName = strings.TrimSpace(it.ArtistName)
	}
	if it.Resource != nil && it.Resource.Kind != "" && it.Resource.ID != "" {
		addKey(jobPreviewKeyResource(it.Resource.Kind, it.Resource.ID))
	}
	if typ, id, ok := parseLink(it.URL); ok {
		addKey(jobPreviewKeyLink(typ, id))
		switch typ {
		case "album":
			addKey(jobPreviewKeyResource(domain.ResourceAlbum, id))
		case "playlist":
			addKey(jobPreviewKeyResource(domain.ResourcePlaylist, id))
		case "music-video":
			addKey(jobPreviewKeyResource(domain.ResourceMusicVideo, id))
		}
	}
	if !hint.useful() {
		return jobPreviewHint{}, nil
	}
	return hint, keys
}

func (s *Store) rememberAppleItemPreview(kind string, it domain.AppleLibraryItem) (jobPreviewHint, bool) {
	hint, keys := previewHintFromAppleItem(kind, it)
	if !hint.useful() {
		return jobPreviewHint{}, false
	}
	now := s.now()
	for _, k := range keys {
		s.previewHints.put(k, hint, now)
	}
	return hint, true
}

func (s *Store) rememberHitPreview(h client.SearchHit) (jobPreviewHint, bool) {
	hint, keys := previewHintFromHit(h)
	if !hint.useful() {
		return jobPreviewHint{}, false
	}
	now := s.now()
	for _, k := range keys {
		s.previewHints.put(k, hint, now)
	}
	return hint, true
}

func (s *Store) rememberLookupPreview(rawURL string, l client.Lookup) (jobPreviewHint, bool) {
	hint, keys := previewHintFromLookup(rawURL, l)
	if !hint.useful() {
		return jobPreviewHint{}, false
	}
	now := s.now()
	for _, k := range keys {
		s.previewHints.put(k, hint, now)
	}
	return hint, true
}

func (s *Store) bindSubmittedJobPreview(r domain.SubmitResult, hints map[string]jobPreviewHint) {
	if r.Job == nil || len(hints) == 0 {
		return
	}
	hint, ok := hints[canonicalLinkMatch(strings.TrimSpace(r.URL))]
	if !ok || !hint.useful() {
		return
	}
	now := s.now()
	if r.Job.ID != "" {
		s.previewHints.put(jobPreviewKeyJob(r.Job.ID), hint, now)
	}
	if r.Job.ResourceKind != "" && r.Job.ResourceID != "" {
		s.previewHints.put(jobPreviewKeyResource(r.Job.ResourceKind, r.Job.ResourceID), hint, now)
	}
	// If SSE job_started already arrived ahead of the HTTP submit reply with
	// empty metadata, hydrate that live job immediately so acceptJobSince's
	// stale-status guard cannot drop the newly bound preview.
	if prev := s.byID[r.Job.ID]; prev != nil && !prev.Status.IsTerminal() {
		beforeArt, beforeTitle := prev.ArtworkURL, prev.Title
		s.applyJobPreviewHint(&prev.Job)
		if prev.ArtworkURL != beforeArt || prev.Title != beforeTitle {
			s.markJobDirty(prev.ID)
			s.markDirty(DirtyJobStatus)
			s.bumpJobs()
		}
	}
}

func (s *Store) applyJobPreviewHint(dj *domain.Job) {
	if dj == nil || len(s.previewHints.items) == 0 {
		return
	}
	if dj.Status.IsTerminal() {
		s.previewHints.delete(jobPreviewKeyJob(dj.ID))
		return
	}
	if dj.ArtworkURL != "" && dj.Title != "" {
		s.previewHints.delete(jobPreviewKeyJob(dj.ID))
		return
	}
	now := s.now()
	var (
		hint jobPreviewHint
		ok   bool
	)
	if dj.ID != "" {
		hint, ok = s.previewHints.get(jobPreviewKeyJob(dj.ID), now)
	}
	if !ok && dj.ResourceKind != "" && dj.ResourceID != "" {
		hint, ok = s.previewHints.get(jobPreviewKeyResource(dj.ResourceKind, dj.ResourceID), now)
	}
	if !ok {
		if typ, id, parsed := parseLink(dj.Input); parsed {
			hint, ok = s.previewHints.get(jobPreviewKeyLink(typ, id), now)
		}
	}
	if !ok {
		return
	}
	if dj.ArtworkURL == "" && hint.artworkURL != "" {
		dj.ArtworkURL = hint.artworkURL
	}
	if dj.ArtworkBgColor == "" && hint.artworkBg != "" {
		dj.ArtworkBgColor = hint.artworkBg
		dj.ArtworkTextColor1 = hint.artworkText1
		dj.ArtworkTextColor2 = hint.artworkText2
		dj.ArtworkTextColor3 = hint.artworkText3
		dj.ArtworkTextColor4 = hint.artworkText4
	}
	if dj.Title == "" && hint.title != "" {
		dj.Title = hint.title
	}
	if dj.ArtistName == "" && hint.artistName != "" {
		dj.ArtistName = hint.artistName
	}
	if dj.CuratorName == "" && hint.curatorName != "" {
		dj.CuratorName = hint.curatorName
	}
	if dj.ID != "" {
		s.previewHints.put(jobPreviewKeyJob(dj.ID), hint, now)
	}
}
