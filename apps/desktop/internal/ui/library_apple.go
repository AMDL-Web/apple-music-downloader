package ui

import (
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// appleSyncBar is the Apple library's lists and its last sync, with Sync
// now.
func (a *App) appleSyncBar(c *ui.Context, k *Tokens, compact bool) {
	s := a.Store
	st := s.Library.AppleEntry()
	syncing := st != nil && st.Current != nil
	if !compact {
		if st != nil && st.LastSync != nil && st.LastSync.FinishedAt != nil {
			ui.Text(c, locales.LibrarySyncedAgo(ago(*st.LastSync.FinishedAt))).FontSize(12).TextColor(k.Muted).SingleLine()
		}
	}
	if buttonOff(c, k, buttonPlain, locales.LibrarySyncNow(), icSync, syncing).Label(locales.LibrarySyncNowLabel()).Clicked() && !syncing {
		s.SyncApple()
	}
}

// libraryPadX is the room either side of the Library's lists.
const libraryPadX = 18

// libraryCrossfade is how long a Library tab or account switch dissolves
// between live lists without dropping through blank ground.
const libraryCrossfade = 160 * time.Millisecond

// beginAppleCrossfade snapshots the currently displayed list as a live
// underlay before switching to another kind or account.
func (a *App) beginAppleCrossfade(c *ui.Context) {
	f := &a.lib
	if !a.PageMotion || c.Preferences().ReduceMotion || f.lastState != "list" || len(f.shownItems) == 0 {
		f.leaveItems = nil
		return
	}
	f.leaveAccount = f.shownAccount
	f.leaveKind = f.shownKind
	f.leaveItems = f.shownItems
	f.leaveAt = c.Now()
}

// appleList is the Apple library's list of the chosen kind: albums and
// playlists as a grid of their covers, songs as rows.
func (a *App) appleList(c *ui.Context, k *Tokens) {
	s := a.Store
	l := &s.Library
	f := &a.lib
	ui.Row(c).Padding(0, libraryPadX, 10, libraryPadX).Gap(8).AlignItems(ui.Center).Children(func() {
		if idx := slices.Index(store.AppleKinds, l.AppleKind); idx >= 0 {
			f.apple = idx
		}
		prev := f.apple
		segmented(c, k, "apple", &f.apple, []string{locales.SearchGroupAlbums(), locales.SearchGroupSongs(), locales.SearchGroupPlaylists()}, nil)
		if f.apple != prev {
			a.beginAppleCrossfade(c)
			f.filter = ""
			s.SetAppleKind(store.AppleKinds[f.apple])
		}
		if l.AppleStatus == store.SearchReady && len(l.Apple.Items) > 0 {
			total := max(l.Apple.Total, len(l.Apple.Items))
			count := appleKindCount(l.AppleKind, total)
			if strings.TrimSpace(f.filter) != "" {
				count = locales.LibraryCountFiltered(len(filterAppleItems(l.Apple.Items, f.filter)), count)
			}
			metaText(c, count, 11.5).TextColor(k.Muted).SingleLine()
		}
		ui.Spacer(c)
		a.appleFilterField(c, k, l.AppleKind)
		a.appleAccounts(c, k)
	})
	// Filter after the header controls run so a kind, account, or filter
	// change on this frame never feeds the previous tab's items into the
	// newly selected list or scroll state.
	items := filterAppleItems(l.Apple.Items, f.filter)
	state := "list"
	switch {
	case l.AppleStatus == store.SearchFailed:
		state = "failed"
	case l.AppleStatus != store.SearchReady:
		state = "reading"
	case len(l.Apple.Items) == 0:
		state = "empty"
	case len(items) == 0:
		state = "nomatch"
	}
	if f.lastState == "reading" && state == "list" {
		f.fadeInAt = c.Now()
	}
	f.lastState = state
	if state == "list" {
		f.shownAccount = l.AppleAccount
		f.shownKind = l.AppleKind
		f.shownItems = items
	} else {
		f.shownItems = nil
		f.leaveItems = nil
	}

	// Keep the previous tab mounted as a live PassThrough underlay during
	// cached tab/account switches instead of using Transition.Exit: MyGo's
	// exit ghost strips ui.List's virtual layout and snaps scrolled lists
	// back to Y=0, while overlapping ease curves keep combined coverage
	// near 100% so dense cover grids dissolve without a blank-ground flash.
	var leaving bool
	var inAlpha, outAlpha float32
	if state == "list" && a.PageMotion && !c.Preferences().ReduceMotion &&
		len(f.leaveItems) > 0 && (f.leaveAccount != l.AppleAccount || f.leaveKind != l.AppleKind) {
		since := c.Now().Sub(f.leaveAt)
		if since >= 0 && since < libraryCrossfade {
			leaving = true
			p := float32(since) / float32(libraryCrossfade)
			inAlpha = 1 - (1-p)*(1-p)*(1-p)
			outAlpha = 1 - p*p
			c.After(time.Second / 60)
		} else {
			f.leaveItems = nil
		}
	} else if !a.PageMotion || c.Preferences().ReduceMotion {
		f.leaveItems = nil
	}

	ui.Box(c.Key("apple-stage")).Grow(1).MinHeight(0).Children(func() {
		if leaving {
			ui.Column(c.Key("leave/" + f.leaveKind + "/" + f.leaveAccount)).
				Absolute().Top(0).Left(0).Right(0).Bottom(0).PassThrough().Opacity(outAlpha).Children(func() {
				if f.leaveKind == "songs" {
					a.appleSongsFor(c, k, f.leaveAccount, f.leaveItems, true)
					return
				}
				a.appleGridFor(c, k, f.leaveAccount, f.leaveKind, f.leaveItems, true)
			})
		}

		shown := ui.Column(c.Key(l.AppleKind + "/" + l.AppleAccount + "/" + state)).
			Absolute().Top(0).Left(0).Right(0).Bottom(0)
		switch {
		case leaving:
			shown.Opacity(inAlpha)
		case a.PageMotion:
			// Only an initial async load ("reading" -> "list") fades in.
			t := ui.ElementTransition{Animation: &groupFade, Colors: true}
			if !f.fadeInAt.IsZero() && c.Now().Equal(f.fadeInAt) {
				t.Enter = &fadeOut
			}
			shown.Transition(t)
		}
		shown.Children(func() {
			switch state {
			case "failed":
				searchMessage(c, k, icWarn, locales.LibraryUnavailable(), l.AppleErr)
			case "empty":
				searchMessage(c, k, icLibrary, locales.LibraryNothingHere(), "")
			case "nomatch":
				searchMessage(c, k, icSearch, locales.LibraryNoMatches(strings.TrimSpace(f.filter)), "")
			case "list":
				if l.AppleKind == "songs" {
					a.appleSongsFor(c, k, l.AppleAccount, items, false)
					return
				}
				a.appleGridFor(c, k, l.AppleAccount, l.AppleKind, items, false)
			}
		})
	})
}

func appleKindCount(kind string, n int) string {
	switch kind {
	case "songs":
		return locales.CountSongs(n)
	case "playlists":
		return locales.CountPlaylists(n)
	default:
		return locales.CountAlbums(n)
	}
}

func filterAppleItems(items []domain.AppleLibraryItem, q string) []domain.AppleLibraryItem {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return items
	}
	out := make([]domain.AppleLibraryItem, 0, len(items))
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Name), q) ||
			strings.Contains(strings.ToLower(it.ArtistName), q) ||
			strings.Contains(strings.ToLower(it.AlbumName), q) {
			out = append(out, it)
		}
	}
	return out
}

func (a *App) appleFilterField(c *ui.Context, k *Tokens, kind string) {
	f := &a.lib
	var ph string
	switch kind {
	case "albums":
		ph = locales.LibraryFilterAlbums()
	case "songs":
		ph = locales.LibraryFilterSongs()
	case "playlists":
		ph = locales.LibraryFilterPlaylists()
	default:
		ph = locales.LibraryFilterDefault()
	}
	box := ui.Row(c.Key("apple-filter-box")).Width(210).Height(30).PaddingX(10).Gap(6).Radius(radiusControl).
		Background(k.Raise).Border(1, k.Line).AlignItems(ui.Center)
	box.Children(func() {
		ui.Icon(c, icSearch).FontSize(13).TextColor(k.Faint)
		in := ui.TextInputBase(c.Key("apple-filter"), &f.filter).Grow(1).Shrink(1).MinWidth(0).
			Placeholder(ph).Label(ph).FontSize(12.5).FocusRing(false)
		if in.Focused() {
			focusRing(box, radiusControl)
		}
		if f.filter != "" {
			clr := ui.ButtonBase(c.Key("apple-filter-clear")).Size(18, 18).Radius(radiusFull).Center().Label(locales.LibraryClearFilter()).Cursor(ui.CursorPointer)
			if clr.Hovered() {
				clr.Background(k.Track)
			}
			if clr.Clicked() {
				f.filter = ""
			}
			clr.Children(func() { ui.Icon(c, icCross).FontSize(10).TextColor(k.Muted) })
		}
	})
}

// appleListKey scopes scroll and list state to both account and kind so
// switching accounts keeps each library's scroll position independent.
func appleListKey(account, kind string) string { return account + "\x00" + kind }

// appleListState is the place of the Apple list for account and kind, which
// each keeps of its own.
func (a *App) appleListState(account, kind string) *ui.ListState {
	if a.lib.appleLists == nil {
		a.lib.appleLists = map[string]*ui.ListState{}
	}
	key := appleListKey(account, kind)
	st := a.lib.appleLists[key]
	if st == nil {
		st = &ui.ListState{}
		a.lib.appleLists[key] = st
	}
	return st
}

// appleSongsFor is the Apple library's songs for acct, a row each, built as
// they show. When leaving is true, the list renders as a non-interactive
// crossfade underlay without registering flight viewport bounds.
func (a *App) appleSongsFor(c *ui.Context, k *Tokens, acct string, items []domain.AppleLibraryItem, leaving bool) {
	key := appleListKey(acct, "songs")
	ui.Box(c.Key("apple-area-" + key)).Grow(1).MinHeight(0).Children(func() {
		st := a.scrollState(c, "apple-"+key)
		ls := a.appleListState(acct, "songs")
		ls.Key = func(i int) any {
			if i >= 0 && i < len(items) {
				return items[i].ID
			}
			return i
		}
		list := ui.List(c.Key("apple-"+key), ls, len(items), func(i int) {
			a.appleRow(c, k, items[i])
		}).Absolute().Top(0).Left(0).Right(0).Bottom(0).TrackScroll(st)
		a.fadeEdges(list, st)
		if !leaving {
			a.noteView(list)
		}
	})
}

// appleGridGapY is the room between two rows of the Apple grid, as between
// home's rows of tiles.
const appleGridGapY = 24

// appleGridFor lays the Apple library's albums or playlists for acct and kind
// out as home's tiles, rows filling the page. The list builds only the rows in
// view. When leaving is true, it renders as a PassThrough crossfade underlay
// without registering hero flight sources or viewport bounds.
func (a *App) appleGridFor(c *ui.Context, k *Tokens, acct, kind string, items []domain.AppleLibraryItem, leaving bool) {
	key := appleListKey(acct, kind)
	width := a.pageWidth(c) - 2*libraryPadX
	cols, size := tileColumns(width), tileSize(width, 0)
	rows := (len(items) + cols - 1) / cols
	ui.Box(c.Key("apple-area-" + key)).Grow(1).MinHeight(0).Children(func() {
		st := a.scrollState(c, "apple-"+key)
		ls := a.appleListState(acct, kind)
		ls.Key = func(r int) any {
			if idx := r * cols; idx >= 0 && idx < len(items) {
				return items[idx].ID
			}
			return r
		}
		list := ui.List(c.Key("apple-"+key), ls, rows, func(r int) {
			ui.Row(c).Padding(0, libraryPadX, appleGridGapY, libraryPadX).Gap(tileGap).AlignItems(ui.Start).Children(func() {
				for _, it := range items[r*cols : min(len(items), (r+1)*cols)] {
					a.appleTile(c, k, kind, it, size, leaving)
				}
			})
		}).Absolute().Top(0).Left(0).Right(0).Bottom(0).TrackScroll(st)
		a.fadeEdges(list, st)
		if !leaving {
			a.noteView(list)
		}
	})
}

// appleLibraryOnly reports whether it is a playlist with no catalog link,
// whose tracks are added one by one.
func appleLibraryOnly(kind string, it domain.AppleLibraryItem) bool {
	return kind == "playlists" && it.CatalogID == ""
}

// appleTile is an Apple album or playlist as home's tiles show one: its
// cover large, which opens an album's page or a library-only playlist's
// tracks, its title on up to two lines, its artist or curator, and its one
// control in the cover's corner (appleControl).
func (a *App) appleTile(c *ui.Context, k *Tokens, kind string, it domain.AppleLibraryItem, size float32, leaving bool) {
	name, sub := it.Name, it.ArtistName
	if kind == "albums" {
		var ak string
		ak, name = store.AlbumKind(it.Name)
		if ak != "Album" {
			disp := locales.MediaKind(ak)
			if sub != "" {
				sub += " · " + disp
			} else {
				sub = disp
			}
		}
	}
	ui.Column(c.Key(it.ID)).Width(size).Gap(10).Children(func() {
		art := ui.Box(c.Key("art")).Size(size, size)
		hover := !leaving && art.Hovered()
		art.Children(func() {
			open := tileOpen(c, size, radiusCover, name)
			from := a.appleFrom(kind, it)
			if !leaving {
				if act := a.appleOpen(kind, it); act != nil {
					if open.Clicked() {
						// The page grows out of this cover (flight_grow.go); a
						// playlist's tracks open in place and fly nothing.
						a.openingFrom(from)
						act()
					}
					open.Cursor(ui.CursorPointer)
				}
			}
			open.Children(func() {
				cover := widgets.Cover{Image: a.Art.Get(it.ArtworkURL, int(2*size)), Placeholder: k.Track, Size: size, Radius: radiusCover, Color: 1}.Show(c)
				if !k.Dark {
					cover.Border(1, k.Line)
				}
				if !leaving {
					a.flySource(cover, from, partCover, "", radiusCover)
				}
				if it.ArtworkURL == "" {
					ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Center().PassThrough().Children(func() {
						ui.Icon(c, icNote).FontSize(size / 4).TextColor(k.Faint)
					})
				}
			})
			a.appleControl(c, k, kind, it, hover)
		})
		ui.Column(c).Gap(3).Children(func() {
			tileTitle(c, name, 2).MaxWidth(size)
			tileSub(c, k, sub, size)
		})
	})
}

// appleOpen is what a click on an Apple tile's cover does: an album's opens
// its page, and a playlist's opens its page with its songs as the library
// copy has them; nil for a cover that opens nothing.
func (a *App) appleOpen(kind string, it domain.AppleLibraryItem) func() {
	switch {
	case kind == "albums" && it.CatalogID != "":
		return func() { a.openAppleAlbum(it) }
	case kind == "playlists":
		return func() { a.openApplePlaylist(it) }
	}
	return nil
}

// openApplePlaylist opens a playlist of the Apple library on its page, its
// songs read from the library copy: a playlist the catalog has downloads
// whole through its catalog link as its hit's, one only the library has
// (appleLibraryOnly) song by song.
func (a *App) openApplePlaylist(it domain.AppleLibraryItem) {
	h, ok := a.appleHit("playlists", it)
	if !ok {
		h = client.SearchHit{Type: "playlist", ID: it.ID, Name: it.Name, ArtistName: it.ArtistName, ArtworkURL: it.ArtworkURL, TrackCount: it.TrackCount}
	}
	a.openAlbumFrom(h, store.PageSource{Playlist: it.ID, Account: a.Store.Library.AppleAccount})
}

// appleHit is the search hit an Apple album or playlist with a catalog page
// stands for, carrying its record's mark as the last read had it; false for
// an item amdl cannot download as a hit.
func (a *App) appleHit(kind string, it domain.AppleLibraryItem) (client.SearchHit, bool) {
	if it.CatalogID == "" || it.URL == "" {
		return client.SearchHit{}, false
	}
	typ, rk := "album", domain.ResourceAlbum
	if kind == "playlists" {
		typ, rk = "playlist", domain.ResourcePlaylist
	}
	m := a.Store.Library.Mark(rk, it.CatalogID)
	if m == nil {
		m = it.Resource
	}
	return client.SearchHit{Type: typ, ID: it.CatalogID, Name: it.Name, ArtistName: it.ArtistName, ArtworkURL: it.ArtworkURL, URL: it.URL,
		TrackCount: it.TrackCount, Resource: m}, true
}

// appleFrom is the name a flight from an Apple tile's cover goes by: its
// hit's, as a search tile's, so that its mark's clicks (tileControl) open
// from it too, else its own.
func (a *App) appleFrom(kind string, it domain.AppleLibraryItem) string {
	if h, ok := a.appleHit(kind, it); ok {
		return a.hitFrom(h)
	}
	return "lib:" + it.ID
}

// openAppleAlbum opens an album of the Apple library on its page, as the hit
// of a search tile would, so that the page offers its download; an album
// without a catalog link opens without one.
func (a *App) openAppleAlbum(it domain.AppleLibraryItem) {
	h, ok := a.appleHit("albums", it)
	if !ok {
		h = client.SearchHit{Type: "album", ID: it.CatalogID, Name: it.Name, ArtistName: it.ArtistName, ArtworkURL: it.ArtworkURL,
			Resource: a.Store.RecordMark(domain.ResourceAlbum, it.CatalogID)}
	}
	a.OpenAlbum(h)
	a.fromLibraryAlbum = true
}

// appleControl is an Apple tile's control, as a search tile's: the check
// of an item amdl keeps, which opens an album; a library-only playlist's
// button that shows its tracks; else Add, shown while the tile is pointed
// at, and what the add became.
func (a *App) appleControl(c *ui.Context, k *Tokens, kind string, it domain.AppleLibraryItem, hover bool) {
	s := a.Store
	l := &s.Library
	done := markLook{bg: k.OK, fg: ui.RGB(255, 255, 255), ic: icCheck}
	if h, ok := a.appleHit(kind, it); ok {
		// The record's own mark, as a search tile's: queued, paused, partly
		// downloaded (its click adds the rest) or downloaded.
		if mark, _ := s.HitMark(h); mark != store.MarkNone {
			a.tileControl(c, k, h, hover)
			return
		}
	}
	switch {
	case it.CatalogID != "" && l.Kept[it.CatalogID]:
		b := tileCorner(c).Tooltip(locales.LibraryInLibraryBadge())
		if kind == "albums" {
			b.Label(locales.LibraryInLibraryOpenLabel()).Cursor(ui.CursorPointer)
			if b.Clicked() {
				a.openingFrom(a.appleFrom(kind, it))
				a.openAppleAlbum(it)
			}
		} else {
			b.Label(locales.LibraryInLibraryBadge())
		}
		done.show(b, true, false)
		done.fill(c, b)
		return
	case appleLibraryOnly(kind, it), it.URL == "":
		// Added song by song, on its page.
		return
	}
	st, sent := l.Added[it.URL]
	b := tileCorner(c)
	look, wait := markLook{glass: true, fg: k.Fg, ic: icPlus}, false
	switch {
	case sent && st == "" && waited(c, true, a.lib.addedAt[it.URL]):
		// The button changes only when the add is slow, as a pill does.
		b.Label(locales.TileAddingItem(it.Name))
		look.ic = nil
	case sent && st == "":
		b.Label(locales.TileAddItem(it.Name)).Cursor(ui.CursorPointer)
		look.interactive = true
	case st == domain.SubmitAccepted:
		b.Label(locales.TileInQueueLabel(it.Name)).Tooltip(locales.TileInQueue())
		look = markLook{bg: k.Accent, fg: k.AccentInk, ic: icDown}
		// As a search tile's mark of a download under way, it opens the page.
		if kind == "albums" && it.CatalogID != "" {
			b.Cursor(ui.CursorPointer)
			if b.Clicked() {
				a.openingFrom(a.appleFrom(kind, it))
				a.openAppleAlbum(it)
			}
		}
	case st == domain.SubmitPending:
		b.Label(locales.TileAddingItem(it.Name)).Tooltip(locales.LibraryAdding())
		look = markLook{bg: k.Raise2, fg: k.Fg, ic: icClock}
	case st == domain.SubmitAlreadyDownloaded:
		b.Label(locales.TileInLibraryItemLabel(it.Name)).Tooltip(locales.LibraryInLibraryBadge())
		look = done
	default:
		b.Label(locales.TileAddItem(it.Name)).Cursor(ui.CursorPointer)
		look.interactive, wait = true, true
		if b.Clicked() {
			if a.lib.addedAt == nil {
				a.lib.addedAt = map[string]time.Time{}
			}
			a.lib.addedAt[it.URL] = c.Now()
			s.AddApple(it.URL, it.Name)
		}
	}
	look.show(b, hover, wait)
	look.fill(c, b)
}

// appleAccounts switches between the accounts whose Apple library amdl
// copies, by region, once there are two of them.
func (a *App) appleAccounts(c *ui.Context, k *Tokens) {
	l := &a.Store.Library
	on := l.AppleAccounts()
	if len(on) < 2 {
		return
	}
	labels, names := appleAccountLabels(on)
	sel := 0
	for i, e := range on {
		if e.AccountID == l.AppleAccount {
			sel = i
		}
	}
	prev := sel
	segmentedTips(c, k, "apple-account", &sel, labels, labels, nil, names)
	if sel != prev {
		a.beginAppleCrossfade(c)
		a.Store.SetAppleAccount(on[sel].AccountID)
	}
}

// appleAccountLabels are the segments' words, the region's name, and each
// one's Apple ID for its tooltip. Accounts of one region are told apart by
// their Apple IDs.
func appleAccountLabels(on []client.AppleLibraryAccountStatus) (labels, names []string) {
	seen := map[string]int{}
	for _, e := range on {
		seen[region.Name(e.Region)]++
	}
	for i, e := range on {
		text := region.Name(e.Region)
		if text == "" || seen[text] > 1 {
			text = region.Label(e.Name, "", locales.LibraryAccountFallback(i+1))
		}
		labels, names = append(labels, text), append(names, e.Name)
	}
	return labels, names
}

// appleRow is an Apple library song: its cover, title, artist and album,
// and its Add or downloaded state.
func (a *App) appleRow(c *ui.Context, k *Tokens, it domain.AppleLibraryItem) {
	ui.Row(c.Key(it.ID)).Padding(8, libraryPadX).Gap(12).AlignItems(ui.Center).BorderWidth(0, 0, 1, 0).BorderColor(k.Line).Children(func() {
		ui.Box(c).Size(40, 40).Shrink(0).Children(func() {
			widgets.Cover{Image: a.Art.Get(it.ArtworkURL, 80), Placeholder: k.Track, Size: 40, Radius: radiusInner, Color: 1}.Show(c)
			if it.ArtworkURL == "" {
				ui.Box(c).Absolute().Top(0).Left(0).Right(0).Bottom(0).Center().PassThrough().Children(func() {
					ui.Icon(c, icNote).FontSize(14).TextColor(k.Faint)
				})
			}
		})
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, it.Name).FontSize(13).FontWeight(600).SingleLine().Ellipsis("…")
			var parts []string
			for _, p := range []string{it.ArtistName, it.AlbumName} {
				if p != "" {
					parts = append(parts, p)
				}
			}
			if sub := joinParts(parts); sub != "" {
				ui.Text(c, sub).FontSize(12).TextColor(k.Muted).SingleLine().Ellipsis("…")
			}
		})
		a.appleAdd(c, k, it)
	})
}

// appleAdd is an Apple song's Add, its record state when amdl already knows it,
// or what its add became.
func (a *App) appleAdd(c *ui.Context, k *Tokens, it domain.AppleLibraryItem) {
	if it.URL == "" {
		ui.Text(c, locales.LibraryNoCatalogLink()).FontSize(12).TextColor(k.Faint).SingleLine()
		return
	}
	s := a.Store
	if mark, _ := store.MarkOf(s.Latest(it.Resource), true, 0); mark != store.MarkNone {
		switch mark {
		case store.MarkDone:
			pill(c, k, pillOK, icCheck, locales.LibraryInLibraryBadge())
			return
		case store.MarkActive:
			pill(c, k, pillRun, icDown, locales.TileInQueue())
			return
		case store.MarkPaused:
			pill(c, k, pillWait, icPause, locales.TilePaused())
			return
		}
	}
	st, sent := s.Library.Added[it.URL]
	switch {
	case sent && st == "":
		pill(c, k, pillWait, nil, locales.LibraryAddingEllipsis())
	case st == domain.SubmitAccepted:
		pill(c, k, pillRun, icDown, locales.TileInQueue())
	case st == domain.SubmitPending:
		pill(c, k, pillWait, icClock, locales.LibraryAdding())
	case st == domain.SubmitAlreadyDownloaded:
		pill(c, k, pillOK, icCheck, locales.LibraryInLibraryBadge())
	default:
		if button(c, k, buttonPlain, locales.ActionAdd(), icPlus).Label(locales.TileAddItem(it.Name)).Clicked() {
			s.AddApple(it.URL, it.Name)
		}
	}
}

// AppleKind shows the Apple library's list of kind, one of
// store.AppleKinds.
func (a *App) AppleKind(kind string) {
	for i, k := range store.AppleKinds {
		if k == kind {
			a.lib.apple = i
		}
	}
	a.Store.SetAppleKind(kind)
}
