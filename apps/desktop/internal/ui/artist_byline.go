package ui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

type artistByline struct {
	text, storefront string
	credits          []client.ArtistCredit
	lastSeparator    string
}

func (b artistByline) separator(i int) string {
	if i == len(b.credits)-1 {
		return b.lastSeparator
	}
	return ", "
}

// creditText returns the visible text for credit i. A single authoritative
// credit preserves Apple Music's display artistName when it differs from the
// canonical artist entity name (such as localized/romanized aliases or
// character-voice credits) while still linking the whole byline to that artist.
func (b artistByline) creditText(i int) string {
	if len(b.credits) == 1 && b.text != "" {
		return b.text
	}
	return b.credits[i].Name
}

// Build the flight text and the inline links from the same ordered credits.
// A lone catalog credit keeps Apple Music's full display artistName intact and
// links the whole byline to that artist entity without guessing substrings.
func (b artistByline) withCredits(credits []client.ArtistCredit) artistByline {
	if len(credits) == 0 {
		return b
	}
	if len(credits) == 1 {
		if b.text == "" {
			b.text = credits[0].Name
		}
		b.credits = credits
		return b
	}
	b.credits = credits
	names := make([]string, len(credits)-1)
	for i := range names {
		names[i] = credits[i].Name
	}
	first, last := strings.Join(names, ", "), credits[len(credits)-1].Name
	// Preserve comma-only labels across the queue/detail transition.
	b.lastSeparator = " & "
	if b.text == first+", "+last {
		b.lastSeparator = ", "
	}
	b.text = first + b.lastSeparator + last
	return b
}

func (b artistByline) equal(o artistByline) bool {
	return b.text == o.text && b.storefront == o.storefront && b.lastSeparator == o.lastSeparator && slices.Equal(b.credits, o.credits)
}

func clientCredits(src []ampapi.ArtistCredit) []client.ArtistCredit {
	if len(src) == 0 {
		return nil
	}
	out := make([]client.ArtistCredit, len(src))
	for i, cr := range src {
		out[i] = client.ArtistCredit{ID: cr.ID, Name: cr.Name}
	}
	return out
}

func ampCredits(src []client.ArtistCredit) []ampapi.ArtistCredit {
	if len(src) == 0 {
		return nil
	}
	out := make([]ampapi.ArtistCredit, len(src))
	for i, cr := range src {
		out[i] = ampapi.ArtistCredit{ID: cr.ID, Name: cr.Name}
	}
	return out
}

// trackArtistByline builds clickable artist segments for a playback track
// using the same conservative credit rules as album and queue heroes.
func trackArtistByline(t listening.Track) artistByline {
	b := artistByline{text: t.Artist, storefront: t.Storefront}
	if len(t.ArtistCredits) > 0 {
		return b.withCredits(clientCredits(t.ArtistCredits))
	}
	if t.Artist != "" && ampapi.IsCatalogID(t.ArtistID) {
		b.credits = []client.ArtistCredit{{ID: t.ArtistID, Name: t.Artist}}
	}
	return b
}

// resolveTrackCredits watches current and lazily fills missing catalog IDs and
// structured artist credits without attaching stale responses after skipping.
func (a *App) resolveTrackCredits(current func() listening.Track) func() listening.Track {
	type creditsKey struct {
		entry, id, storefront, artist, artistID, album, albumID string
		isVideo                                                 bool
		creditsLen                                              int
	}
	p := a.Player
	track := ui.NewSignalFunc(ui.Untrack(current), listening.Track.Equal)
	ui.Watch(func() creditsKey {
		t := current()
		return creditsKey{
			entry: t.Entry, id: t.ID, storefront: t.Storefront,
			artist: t.Artist, artistID: t.ArtistID, album: t.Album, albumID: t.AlbumID,
			isVideo: t.IsVideo, creditsLen: len(t.ArtistCredits),
		}
	}, func(_, _ creditsKey) {
		t := ui.Untrack(current)
		track.Set(t)
		if t.Storefront == "" || !ampapi.IsCatalogID(t.ID) {
			return
		}
		if t.IsVideo {
			if len(t.ArtistCredits) > 0 || a.Store == nil {
				return
			}
			c := a.Store.Client()
			if c == nil {
				return
			}
			url := "https://music.apple.com/" + t.Storefront + "/music-video/" + t.ID
			read := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (*client.Lookup, error) {
				lk, err := c.Lookup(ctx, url)
				if err != nil || lk.Type != "music-video" || lk.ID != t.ID {
					return nil, nil
				}
				return &lk, nil
			})
			ui.Watch(read.Get, func(lk, _ *client.Lookup) {
				if lk == nil {
					return
				}
				got := t
				if len(got.ArtistCredits) == 0 && len(lk.ArtistCredits) > 0 {
					got.ArtistCredits = ampCredits(lk.ArtistCredits)
				}
				if !ampapi.IsCatalogID(got.ArtistID) && ampapi.IsCatalogID(lk.ArtistID) {
					got.ArtistID = lk.ArtistID
				}
				if got.Artist == "" {
					got.Artist = lk.ArtistName
				}
				track.Set(got)
			})
			return
		}
		resolve := p.SongCredits
		if resolve == nil || (len(t.ArtistCredits) > 0 && t.Artist != "" && t.Album != "" && ampapi.IsCatalogID(t.ArtistID) && ampapi.IsCatalogID(t.AlbumID)) {
			return
		}
		read := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (*listening.Track, error) {
			got := resolve(ctx, t)
			return &got, nil
		})
		ui.Watch(read.Get, func(got, _ *listening.Track) {
			if got != nil && got.ID == t.ID && got.Storefront == t.Storefront {
				track.Set(*got)
			}
		})
	})
	return track.Get
}

// playerArtistLinks renders a single-line artist credit row whose catalog
// artists are individually clickable and underline only on hover or keyboard
// focus, keeping separators plain and non-interactive.
func (a *App) playerArtistLinks(keyPrefix string, b artistByline, textStyle, containerStyle s.Attr, focusRing bool, passThrough func() bool, onClick func(client.ArtistCredit), register func(ui.Element)) {
	if b.text == "" {
		return
	}
	hasLink := false
	for _, credit := range b.credits {
		if ampapi.IsCatalogID(credit.ID) {
			hasLink = true
			break
		}
	}
	if !hasLink {
		ui.Text(b.text).Style(textStyle, containerStyle, s.TextColor(deckMuted))
		return
	}
	ui.Row().Style(containerStyle, s.Align(s.Center), s.Overflow(s.Clip)).Children(func() {
		for i, credit := range b.credits {
			if i > 0 {
				ui.Text(b.separator(i)).Style(textStyle, s.TextColor(deckMuted), s.NoShrink(true), s.Shrink(0))
			}
			displayText := b.creditText(i)
			if !ampapi.IsCatalogID(credit.ID) {
				ui.Text(displayText).Style(textStyle, s.TextColor(deckMuted), s.Shrink(1), s.MinWidth(0))
				continue
			}
			cr := credit
			cr.Name = cmp.Or(cr.Name, displayText)
			el := ui.ButtonBase().Key(fmt.Sprintf("%s-%d", keyPrefix, i)).Role(ui.RoleLink).Label(cr.Name).
				Style(s.Shrink(1), s.MinWidth(0), s.Cursor(s.CursorPointer), s.TextColor(deckMuted),
					s.Hover(s.TextColor(deckWhite), s.Underline(true)),
					s.FocusVisible(s.Underline(true))).
				OnClick(func() { onClick(cr) })
			if displayText != cr.Name {
				el.Tooltip(locales.TileOpenItem(cr.Name))
			}
			if !focusRing {
				el.FocusRing(false)
			}
			if passThrough != nil {
				el.PassThrough(passThrough)
			}
			if register != nil {
				register(el)
			}
			el.Children(func() {
				ui.Text(displayText).Style(textStyle, s.Shrink(1), s.MinWidth(0))
			})
		}
	})
}

func (a *App) artistText(read func() artistByline, color func() s.Color) ui.Element {
	line := ui.NewMemoFunc(read, func(x, y artistByline) bool {
		return x.equal(y)
	})
	return ui.RichText(func() {
		ui.Dynamic(func() {
			b := line.Get()
			if len(b.credits) == 0 {
				ui.Text(b.text)
				return
			}
			for i, credit := range b.credits {
				if i > 0 {
					ui.Text(b.separator(i))
				}
				displayText := b.creditText(i)
				el := ui.Text(displayText)
				if !ampapi.IsCatalogID(credit.ID) {
					continue
				}
				targetName := cmp.Or(credit.Name, displayText)
				label := locales.TileOpenItem(targetName)
				el.Label(label).Tooltip(label).Style(s.TextColor(color)).OnClick(func() {
					a.openArtistDirect(client.SearchHit{Type: "artist", ID: credit.ID, Name: targetName}, b.storefront)
				})
			}
		})
	}).Style(s.TextColor(color), s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
}

// Jobs persist a display name and one artist URL, not the full relationship.
// Resolve only the mounted hero via the backend's cached catalog preview.
func (a *App) jobByline(current func() *store.Job) func() artistByline {
	type request struct {
		c             *client.Client
		url, kind, id string
	}
	loaded := ui.NewSignal[*client.Lookup](nil)
	ui.Watch(func() request {
		_ = a.sig.revJobStatus.Get()
		j := current()
		if j == nil || j.ArtistName == "" || (j.Type != "album" && j.Type != "song" && !j.IsMusicVideo()) {
			return request{}
		}
		kind := j.Type
		if j.IsMusicVideo() {
			kind = "music-video"
		}
		return request{a.Store.Client(), j.Input, kind, j.ResourceID}
	}, func(req, _ request) {
		loaded.Set(nil)
		if req.c == nil || req.url == "" {
			return
		}
		read := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (*client.Lookup, error) {
			lk, err := req.c.Lookup(ctx, req.url)
			if err != nil || lk.Type != req.kind || (req.kind == "album" || req.kind == "music-video") && req.id != "" && req.id != lk.ID {
				return nil, nil // optional links; the job's own text stays visible
			}
			return &lk, nil
		})
		ui.Watch(read.Get, func(v, _ *client.Lookup) { loaded.Set(v) })
	})
	return func() artistByline {
		_ = a.sig.revJobStatus.Get()
		j := current()
		if j == nil {
			return artistByline{}
		}
		b := artistByline{text: j.By(), storefront: cmp.Or(j.Storefront, store.LinkStorefront(j.Input), store.LinkStorefront(j.ArtistURL))}
		if lk := loaded.Get(); lk != nil {
			return b.withCredits(lk.ArtistCredits)
		} else if j.Type == "artist" && j.ArtistName != "" {
			b.credits = []client.ArtistCredit{{Name: j.ArtistName, ID: ampapi.ArtistIDFromURL(j.Input)}}
		} else if j.IsMusicVideo() && j.ArtistName != "" {
			id, artistURL := ampapi.ArtistIDFromURL(j.ArtistURL), j.ArtistURL
			if id == "" {
				if r := a.videoRecord(j); r != nil {
					id, artistURL = cmp.Or(r.ArtistID, ampapi.ArtistIDFromURL(r.ArtistURL)), cmp.Or(artistURL, r.ArtistURL)
				}
			}
			if id != "" {
				b.storefront = cmp.Or(b.storefront, store.LinkStorefront(artistURL))
				b.credits = []client.ArtistCredit{{Name: j.ArtistName, ID: id}}
			}
		}
		return b
	}
}
