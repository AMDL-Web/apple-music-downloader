//go:build js

package app

import (
	"syscall/js"

	"github.com/egoist/mygo"
)

func setBrowserMediaArtwork(title, artist, album, cover string) {
	items := browserMediaArtwork(cover)
	if len(items) == 0 {
		return
	}
	// mygo.NowPlaying.Set schedules backend().NowPlaying().Set on mygo's FIFO
	// main loop via App.WhenReady. Scheduling right after guarantees our HTTPS
	// artwork metadata runs strictly after mygo's artwork-less MediaMetadata.
	mygo.App.WhenReady(func() {
		cur, ok := mygo.NowPlaying.Info()
		if !ok || cur.Title != title || cur.Artist != artist || cur.Album != album {
			return
		}
		applyBrowserMediaMetadata(title, artist, album, items)
	})
}

func applyBrowserMediaMetadata(title, artist, album string, items []mediaArtworkItem) {
	defer func() { _ = recover() }()
	nav := js.Global().Get("navigator")
	if !nav.Truthy() {
		return
	}
	session := nav.Get("mediaSession")
	ctor := js.Global().Get("MediaMetadata")
	if !session.Truthy() || !ctor.Truthy() {
		return
	}
	art := make([]any, len(items))
	for i, it := range items {
		m := map[string]any{"src": it.Src}
		if it.Sizes != "" {
			m["sizes"] = it.Sizes
		}
		if it.Type != "" {
			m["type"] = it.Type
		}
		art[i] = m
	}
	session.Set("metadata", ctor.New(map[string]any{
		"title":   title,
		"artist":  artist,
		"album":   album,
		"artwork": art,
	}))
}
