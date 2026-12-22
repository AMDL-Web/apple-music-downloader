package store

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/domain"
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

	cache map[string]*Link
	gen   int
}

func (o *Omnibox) reset() {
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
}

// linkPattern finds Apple Music links and isrc: tokens in pasted text.
var linkPattern = regexp.MustCompile(`(?i)https?://(?:[a-z0-9-]+\.)*music\.apple\.com/[^\s"'<>]+|\bisrc:(?:[a-z]{2}:)?[a-z]{2}-?[a-z0-9]{3}-?\d{2}-?\d{5}\b`)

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

// FindLinks returns the Apple Music links and isrc: inputs in text, in order,
// without repeats.
func FindLinks(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range linkPattern.FindAllString(text, -1) {
		m = strings.TrimRight(m, ".,;)")
		if parsed, ok := parseISRC(m); ok {
			m = parsed.Canonical()
		}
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
	// A new array: a view ranging over the links when one of its rows'
	// remove buttons changes the text goes on over the links it began with.
	o.Links = nil
	s.markDirty(DirtyOmni)
	var fresh []*Link
	if _, singleISRC := StandaloneISRC(text); !singleISRC {
		for _, u := range FindLinks(text) {
			l := o.cache[u]
			if l == nil {
				l = &Link{URL: u}
				o.cache[u] = l
				fresh = append(fresh, l)
			}
			o.Links = append(o.Links, l)
		}
	}
	if len(fresh) == 0 || s.client == nil {
		return
	}
	o.gen++
	gen, c, ctx := o.gen, s.client, s.ctx
	time.AfterFunc(lookupDelay, func() {
		s.postIf(ctx, func() {
			if s.Omni.gen != gen {
				return // the text changed again; that change looks them up
			}
			for _, l := range fresh {
				s.lookup(ctx, c, l)
			}
		})
	})
}

func (s *Store) lookup(ctx context.Context, c *client.Client, l *Link) {
	if l.State != LinkPending {
		return
	}
	go func() {
		res, err := c.Lookup(ctx, l.URL)
		s.postIf(ctx, func() {
			switch {
			case err == nil:
				l.State, l.Lookup = LinkReady, res
			case client.ErrorCode(err) == "invalid_request":
				l.State, l.Err = LinkUnsupported, Reason(err)
			default:
				l.State, l.Err = LinkFailed, Reason(err)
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

// LookupOne previews url apart from the field, as a link dropped on the
// window, and hands the outcome to then on the UI thread. It reports whether
// a lookup was started (false when disconnected). A failure also sets the
// store notice before calling then.
func (s *Store) LookupOne(url string, then func(client.Lookup, error)) bool {
	c, ctx := s.client, s.ctx
	if c == nil {
		return false
	}
	go func() {
		res, err := c.Lookup(ctx, url)
		s.postIf(ctx, func() {
			if err != nil {
				s.setNotice(err.Error(), true)
			}
			if then != nil {
				then(res, err)
			}
		})
	}()
	return true
}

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
// not already running and not already downloaded.
func (s *Store) Startable() []*Link {
	var out []*Link
	for _, l := range s.Omni.Links {
		if l.State == LinkReady && s.RunningID(l) == "" && !s.Held(l) {
			out = append(out, l)
		}
	}
	return out
}

// Submit starts the startable links with the backend's own settings. When every link
// is accepted the field clears; otherwise it keeps the text and Result says
// why each link was refused.
func (s *Store) Submit() {
	links := s.Startable()
	if len(links) == 0 || s.client == nil || s.Omni.Submitting {
		return
	}
	urls := make([]string, len(links))
	for i, l := range links {
		urls[i] = l.URL
	}
	o := &s.Omni
	o.Submitting, o.SubmitSince = true, s.now()
	s.markDirty(DirtyOmni)
	s.submit(urls, nil, client.SubmitOptions{}, func(res domain.BatchSubmitResponse, err error) {
		o.Submitting = false
		o.Result = &res
		switch {
		case err != nil && res.Rejected == 0:
			s.setNotice(err.Error(), true)
		case res.Rejected == 0:
			s.setNotice(batchNotice(res), false)
			o.Text, o.Links, o.Result = "", nil, nil
		default:
			s.setNotice(locales.StoreBatchRefused(batchNotice(res), locales.CountLinks(res.Rejected)), res.Accepted == 0)
		}
		s.markDirty(DirtyOmni)
	})
}

// submit starts urls under overrides (nil: the backend's settings) and opts,
// adds the jobs it created and hands the outcome to then on the UI thread.
func (s *Store) submit(urls []string, overrides *config.DownloadOverrides, opts client.SubmitOptions, then func(domain.BatchSubmitResponse, error)) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	go func() {
		res, err := c.SubmitWith(ctx, urls, overrides, opts)
		s.postIf(ctx, func() {
			s.beginNotifyBatch()
			for _, r := range res.Results {
				if r.Job != nil {
					s.upsert(*r.Job)
				}
			}
			s.endNotifyBatch()
			s.noteSubmitted(res)
			then(res, err)
		})
	}()
}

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
