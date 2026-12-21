package ui

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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

// Build the flight text and the inline links from the same ordered credits.
// A lone credit that differs from the display name may be only part of a
// collaboration. Keep the full label unlinked rather than guess its bounds.
func (b artistByline) withCredits(credits []client.ArtistCredit) artistByline {
	if len(credits) == 0 {
		return b
	}
	if len(credits) == 1 {
		if b.text == "" || b.text == credits[0].Name {
			b.text, b.credits = credits[0].Name, credits
		}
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

func (a *App) artistText(read func() artistByline, color func() s.Color) ui.Element {
	line := ui.NewMemoFunc(read, func(x, y artistByline) bool {
		return x.text == y.text && x.storefront == y.storefront && slices.Equal(x.credits, y.credits)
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
				el := ui.Text(credit.Name)
				if !ampapi.IsCatalogID(credit.ID) {
					continue
				}
				label := locales.TileOpenItem(credit.Name)
				el.Label(label).Tooltip(label).Style(s.TextColor(color)).OnClick(func() {
					a.openArtistDirect(client.SearchHit{Type: "artist", ID: credit.ID, Name: credit.Name}, b.storefront)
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
		if j == nil || j.ArtistName == "" || (j.Type != "album" && j.Type != "song") {
			return request{}
		}
		return request{a.Store.Client(), j.Input, j.Type, j.ResourceID}
	}, func(req, _ request) {
		loaded.Set(nil)
		if req.c == nil || req.url == "" {
			return
		}
		read := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (*client.Lookup, error) {
			lk, err := req.c.Lookup(ctx, req.url)
			if err != nil || lk.Type != req.kind || req.kind == "album" && req.id != "" && req.id != lk.ID {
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
