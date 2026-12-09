package ui

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// The album screen's track list, in DIPs. The album's songs and a
// download's own tracks share the rows' metrics (trackInset, trackPadY,
// trackStateWidth), so the list keeps its place when the album is read.
const (
	// trackHeight is a skeleton row while the songs load.
	trackHeight = 48
	// trackControl is the round control at a row's end.
	trackControl = 28
	// trackNumber is the number's column, and trackLead a row's room before
	// its title: its padding, number and gap.
	trackNumber = 28
	trackLead   = 4 + trackNumber + 16
	// trackLength is the length's column.
	trackLength = 44
	// trackNamesHeight is a title over the line under it: 17 for the title,
	// 2 between, 14 for the line, as the type sets them.
	trackNamesHeight = 33
)

// pageTracks lists the page's songs in the lower panel: the album's by
// disc once read, in the state its download gives each, else the
// download's own tracks. Skeleton rows stand for them until either is
// there; a failed read of the album says so only where no download lists
// them. The stage bars show while the download runs.
func (a *App) pageTracks(k *Ink, accent func() style.Color) {
	s := a.Store
	col := ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Padding(14, 24, 0, 32))
	bar := ui.AnimateTo(func() float32 {
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
		j := s.Detail()
		if j != nil && !j.Status.IsTerminal() {
			return stageWidth(a.pageWidth())
		}
		return 0
	}, orderMotion)

	trackStateFn := func() string {
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
		p := &s.Search.Album
		j := s.Detail()
		var items []domain.JobItem
		if j != nil {
			items = s.JobItems(j.ID)
		}
		switch {
		case p.ID != "" && p.Status == store.SearchReady:
			return "ready"
		case len(items) > 0:
			return "items"
		case p.ID != "" && p.Status == store.SearchFailed && j == nil:
			return "failed"
		default:
			return "skeleton"
		}
	}

	col.Children(func() {
		// Both "items" and "ready" render the real tracklist; share one pane key
		// so SearchReady enriches the existing rows in place instead of fading
		// the whole list out and back in.
		ui.DynamicOn(func() string {
			st := trackStateFn()
			if st == "items" || st == "ready" {
				return "tracks"
			}
			return st
		}, func(paneKey string) {
			pane := ui.Column().Key(paneKey).Style(style.Grow(1), style.MinHeight(0))
			a.restFadeTransition(pane)
			pane.Children(func() {
				ui.DynamicOn(trackStateFn, func(state string) {
					switch state {
					case "ready":
						a.albumTracks(k, accent, bar)
					case "items":
						a.trackList(k, accent, bar)
					case "failed":
						searchFailed(k, s.Search.Album.Err, func() {
							s.RetryAlbum()
							a.Sync()
						})
					default:
						ui.DynamicOn(func() int {
							_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
							n := s.Search.Album.Hit.TrackCount
							if j := s.Detail(); j != nil && j.TotalItems > 0 {
								n = j.TotalItems
							}
							return min(max(n, 6), 14)
						}, func(count int) {
							for i := range count {
								ui.Row().Key(i).Style(style.Height(trackHeight), style.Padding(0, 4, 0, 4), style.Gap(16), style.Align(style.Center)).Children(func() {
									ui.Row().Style(style.Width(trackNumber), style.Justify(style.End)).Children(func() { skeleton(k, 18, 10) })
									ui.Column().Style(style.Grow(1)).Children(func() { skeleton(k, float32(140+(i*53)%160), 10) })
									skeleton(k, 32, 10)
								})
							}
						})
					}
				})
			})
		})
	})
}

// listStill reports whether the page's list scrolls, which holds its stage
// bars still; its own scroll counts from this frame on.
func (a *App) listStill() bool {
	a.scrollState("album")
	return a.scrolling()
}

// jobMark is the mark a download gives its album's songs.
func jobMark(j *store.Job) store.MarkState {
	switch j.Status {
	case domain.JobQueued, domain.JobRunning:
		return store.MarkActive
	case domain.JobCompleted:
		return store.MarkDone
	}
	return store.MarkNone
}

// runListed reports whether a run has named every track it holds, so a
// song of the album it does not name is outside it: a song's run holds the
// one song from the start, an album's once its items match its total.
func runListed(j *store.Job, items []domain.JobItem) bool {
	if j == nil {
		return false
	}
	return j.Type == "song" || j.TotalItems > 0 && len(items) >= j.TotalItems
}

// albumListState resets the virtualized album track list's scroll state when
// switching to a different album or job.
func (a *App) albumListState(key string) *ui.ScrollState {
	if a.albumListKey != key || a.albumList == nil {
		a.albumListKey = key
		a.albumList = ui.NewScrollState()
		if a.scrolls == nil {
			a.scrolls, a.scrollSeen = map[string]*ui.ScrollState{}, map[string]float32{}
		}
		a.scrolls["album"] = a.albumList
		a.scrollSeen["album"] = 0
	}
	return a.albumList
}

// albumRow carries only comparable row identity (no slices or mutable State)
// so ui.List preserves mounted rows and their StageBar/hover animations across
// store revisions.
type albumRow struct {
	key      string
	trackID  string
	disc     int
	first    bool
	trackIdx int
}

// albumTracks lists the album's songs by disc using a virtualized ui.List so
// long albums and playlists only build visible rows each frame, with O(1)
// AdamID lookup into the active job's items.
func (a *App) albumTracks(k *Ink, accent func() style.Color, bar *ui.Animated) {
	s := a.Store
	listKey := "album:" + s.Search.Album.ID
	if a.pageKey != "" {
		listKey = "page:" + a.pageKey
	}
	st := a.albumListState(listKey)
	live := &albumLiveCache{}

	rows := ui.NewMemoFunc(func() []albumRow {
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
		al := &s.Search.Album.Album
		if al.DiscCount > 1 {
			rows := make([]albumRow, 0, len(al.Tracks)+al.DiscCount)
			for i, t := range al.Tracks {
				if i == 0 || t.DiscNumber != al.Tracks[i-1].DiscNumber {
					rows = append(rows, albumRow{key: fmt.Sprint("disc", t.DiscNumber), disc: t.DiscNumber, first: i == 0, trackIdx: -1})
				}
				rows = append(rows, albumRow{key: fmt.Sprintf("%s#%d", t.ID, i), trackID: t.ID, trackIdx: i})
			}
			return rows
		}
		rows := make([]albumRow, len(al.Tracks))
		for i, t := range al.Tracks {
			rows[i] = albumRow{key: fmt.Sprintf("%s#%d", t.ID, i), trackID: t.ID, trackIdx: i}
		}
		return rows
	}, slices.Equal)

	ui.Box().Key("album-area").Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		list := ui.List(rows, func(r albumRow) string { return r.key }, func(r albumRow, _ ui.ListRow) {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, scrollGutter, 0, 0)).Children(func() {
				if r.trackIdx < 0 {
					top := float32(18)
					if r.first {
						top = 4
					}
					ui.Row().Key(r.key).Style(style.Height(28), style.PaddingStart(trackLead), style.Margin(top, 0, 2, 0), style.Align(style.Center)).Children(func() {
						label(k, locales.AlbumDiscNumber(r.disc))
					})
					return
				}
				lookupTrack := func() client.AlbumTrack {
					tracks := s.Search.Album.Album.Tracks
					if r.trackIdx >= 0 && r.trackIdx < len(tracks) && tracks[r.trackIdx].ID == r.trackID {
						return tracks[r.trackIdx]
					}
					for _, t := range tracks {
						if t.ID == r.trackID {
							return t
						}
					}
					return client.AlbumTrack{ID: r.trackID}
				}
				initial := ui.Untrack(lookupTrack)
				a.trackLine(k, live, initial, func() client.AlbumTrack {
					t := lookupTrack()
					if t.Name == "" && initial.Name != "" {
						return initial
					}
					return t
				}, r.key, r.trackIdx, accent, bar)
			})
		}).EstimatedRowHeight(56)
		listEl := list.Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0)).Key("album").TrackScroll(st)
		a.bindScrollbar(listEl)
		a.watchScroll("album", st)
		a.fadeEdges(listEl, st)
	})
}

// albumLiveCache caches the active job's items and AdamID index once per
// a.sig.rev revision so every visible trackLine binding resolves its item in
// O(1) instead of rescanning the job item slice on every binding call.
type albumLiveKey struct {
	jobs    uint64
	records uint64
	album   uint64
	search  uint64
}

type albumLiveCache struct {
	key         albumLiveKey
	albumArtist string
	albumMark   store.MarkState
	listed      bool
	items       []domain.JobItem
	byAdamID    map[string]int
}

func (c *albumLiveCache) refresh(a *App, key albumLiveKey) {
	if c.key == key {
		return
	}
	c.key = key
	s := a.Store
	p := &s.Search.Album
	c.albumArtist = p.Album.ArtistName
	c.albumMark = store.MarkNone
	c.items = nil
	j := s.Detail()
	run := j
	if j != nil {
		c.albumMark = jobMark(j)
		c.items = s.JobItems(j.ID)
	} else {
		var job string
		if c.albumMark, job = s.HitMark(a.albumPageHit(p)); c.albumMark != store.MarkNone {
			c.items = s.JobItems(job)
			run = s.Job(job)
		}
	}
	c.listed = runListed(run, c.items)
	if len(c.items) == 0 {
		clear(c.byAdamID)
		return
	}
	if c.byAdamID == nil {
		c.byAdamID = make(map[string]int, len(c.items))
	} else {
		clear(c.byAdamID)
	}
	for i := range c.items {
		if aid := c.items[i].AdamID; aid != "" {
			if _, exists := c.byAdamID[aid]; !exists {
				c.byAdamID[aid] = i
			}
		}
	}
}

func (c *albumLiveCache) item(adamID string) *domain.JobItem {
	if adamID == "" || len(c.items) == 0 {
		return nil
	}
	if i, ok := c.byAdamID[adamID]; ok && i < len(c.items) {
		return &c.items[i]
	}
	return nil
}

func (a *App) albumTrackLive(live *albumLiveCache, t client.AlbumTrack, trackIdx int) (albumArtist string, albumMark store.MarkState, listed bool, m trackMark, nextLit bool) {
	live.refresh(a, albumLiveKey{
		jobs:    a.sig.revJobs.Get(),
		records: a.sig.revRecords.Get(),
		album:   a.sig.revAlbum.Get(),
		search:  a.sig.revSearch.Get(),
	})
	s := a.Store
	al := &s.Search.Album.Album
	albumArtist, albumMark, listed = live.albumArtist, live.albumMark, live.listed
	m.mark, m.item = s.TrackMarkWith(t, albumMark, live.item(t.ID))
	if trackIdx+1 < len(al.Tracks) {
		if nit := live.item(al.Tracks[trackIdx+1].ID); nit != nil && trackLit(nit) {
			nextLit = true
		}
	}
	return albumArtist, albumMark, listed, m, nextLit
}

// albumFacts are what the album screen shows of an album: the album once
// read, else the hit it opened from.
type albumFacts struct {
	title, artist, artwork, genre, year string
	traits                              []string
	explicit                            bool
	tracks                              int
	length                              time.Duration
	// artists counts a playlist's artists once it is read, 0 for an album.
	artists int
	pal     Palette
	// motion is the album's motion cover once it is read, and motionPal
	// that cover's own palette (jobPalette says why).
	motion    string
	motionPal Palette
}

// albumPageHit returns p.Hit enriched with the resolved release track count
// and audio traits once SearchReady, adding back WithheldCount when tracks come
// from len(p.Album.Tracks) (available tracks) so MarkTotal never subtracts
// withheld tracks twice.
func (a *App) albumPageHit(p *store.AlbumPage) client.SearchHit {
	h := p.Hit
	if p.Status == store.SearchReady {
		if len(p.Album.Tracks) > 0 {
			tracks := len(p.Album.Tracks)
			if r := a.Store.HitRecord(h); r != nil && r.WithheldCount > 0 {
				tracks += r.WithheldCount
			}
			if tracks > h.TrackCount {
				h.TrackCount = tracks
			}
		}
		if len(h.AudioTraits) == 0 && len(p.Album.AudioTraits) > 0 {
			h.AudioTraits = p.Album.AudioTraits
		}
	}
	return h
}

func albumOf(p *store.AlbumPage) albumFacts {
	h := p.Hit
	f := albumFacts{title: h.Name, artist: h.ArtistName, artwork: h.ArtworkURL, genre: h.Genre, traits: h.AudioTraits,
		explicit: h.ContentRating == "explicit", tracks: h.TrackCount, pal: hitPalette(h)}
	date := h.ReleaseDate
	if p.Status == store.SearchReady {
		al := p.Album
		f.title = firstNonEmptyStr(al.Title, f.title)
		f.artist = firstNonEmptyStr(al.ArtistName, f.artist)
		f.artwork = firstNonEmptyStr(al.ArtworkURL, f.artwork)
		f.genre = firstNonEmptyStr(al.Genre, f.genre)
		date = firstNonEmptyStr(al.ReleaseDate, date)
		if len(al.AudioTraits) > 0 {
			f.traits = al.AudioTraits
		}
		f.explicit = f.explicit || al.ContentRating == "explicit"
		f.tracks = len(al.Tracks)
		by := map[string]bool{}
		for _, t := range al.Tracks {
			f.length += time.Duration(t.DurationMS) * time.Millisecond
			by[t.ArtistName] = true
		}
		if p.Kind() == domain.ResourcePlaylist {
			f.artists = len(by)
		}
		if pal := ParsePalette(al.ArtworkBgColor, al.ArtworkTextColor1, al.ArtworkTextColor2, al.ArtworkTextColor3, al.ArtworkTextColor4); pal.OK {
			f.pal = pal
		}
		if f.motion = al.MotionArtworkURL; f.motion != "" {
			f.motionPal = ParsePalette(al.MotionArtworkBgColor, al.MotionArtworkTextColor1, al.MotionArtworkTextColor2, al.MotionArtworkTextColor3, al.MotionArtworkTextColor4)
		}
	}
	if len(date) >= 4 {
		f.year = date[:4]
	}
	f.title = firstNonEmptyStr(f.title, locales.KindAlbum())
	return f
}

// trackMark is a song's mark and, while a job of its album holds it, the
// job's track.
type trackMark struct {
	mark store.MarkState
	item *domain.JobItem
}

// lit reports whether the song's row is highlighted, as a download's
// track: its job works on it now.
func (m trackMark) lit() bool { return m.item != nil && trackLit(m.item) }

// trackLine is one song of the album: its number, title, and under it what
// its job is doing with it, else the artists when they are not the album's,
// else what the job made of it; its stage bar while bar is wide, its
// length, and its state: the job's for a song its album's job holds, else
// a check for one on disk, the queue's mark for one on its way, else a
// download of the song alone while the row is pointed at.
func (a *App) trackLine(k *Ink, live *albumLiveCache, initial client.AlbumTrack, curTrack func() client.AlbumTrack, rowKey string, trackIdx int, accent func() style.Color, bar *ui.Animated) {
	s := a.Store

	rowState := func() (t client.AlbumTrack, th client.SearchHit, albumArtist string, albumMark store.MarkState, listed bool, m trackMark, nextLit, queued, wait, lit bool) {
		t = curTrack()
		th = store.TrackHit(t)
		albumArtist, albumMark, listed, m, nextLit = a.albumTrackLive(live, t, trackIdx)
		queued = albumMark == store.MarkActive && !listed && m.item == nil && m.mark == store.MarkNone
		since, starting := s.Search.Starting[a.hitKey(th)]
		wait = a.waited(starting, since)
		lit = m.lit()
		return
	}

	ui.Column().Key(rowKey).Style(
		style.Padding(trackInset, 0, trackInset, 0),
		style.BorderColor(func() style.Color {
			_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
			_, _, _, _, _, _, nextLit, _, _, lit := rowState()
			if lit || nextLit {
				return style.Transparent
			}
			return k.Line
		}),
		style.BorderWidth(0, 0, 1, 0),
	).Children(func() {
		row := ui.Row().Style(
			stTrackRow,
			style.Background(func() style.Color {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				_, _, _, _, _, m, _, _, _, lit := rowState()
				switch {
				case m.item != nil && itemWaitActive(m.item) != nil:
					return k.WarnSoft.Alpha(0.55)
				case lit:
					return k.AccentSoft.Alpha(0.45)
				default:
					return style.Transparent
				}
			}),
			style.When(func() bool {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				_, _, _, _, _, m, _, queued, wait, lit := rowState()
				return !lit && m.mark == store.MarkNone && m.item == nil && !wait && !queued
			}, style.Hover(style.Background(k.Fg.Alpha(0.055)))),
		).Group()
		row.Children(func() {
			mono(strconv.Itoa(initial.TrackNumber), 12).Style(
				style.TextColor(func() style.Color {
					_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
					_, _, _, _, _, m, _, _, _, _ := rowState()
					if m.mark == store.MarkDone {
						return k.Muted
					}
					return k.Faint
				}),
				style.Width(trackNumber), style.TextAlign(style.End),
			)
			trackNamesColoredFn(k, func() string {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				return curTrack().Name
			}, initial.ContentRating == "explicit", func() string {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				_ = a.sig.etaTick.Get()
				t, _, albumArtist, _, _, m, _, _, _, lit := rowState()
				switch it := m.item; {
				case it != nil && itemWaitActive(it) != nil:
					return a.trackSubText(it)
				case it != nil && (lit || it.Status == domain.ItemFailed || it.Attempt > 1) && a.trackSubText(it) != "":
					return a.trackSubText(it)
				case t.ArtistName != "" && t.ArtistName != albumArtist:
					return t.ArtistName
				case it != nil:
					return a.trackSubText(it)
				default:
					return ""
				}
			}, func() style.Color {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				_, _, _, _, _, m, _, _, _, _ := rowState()
				if m.item != nil && itemWaitActive(m.item) != nil {
					return k.Warn
				}
				if m.item != nil && m.item.Status == domain.ItemFailed {
					return k.Bad
				}
				return k.Muted
			})
			stageCellFn(k, func() *domain.JobItem {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				_, _, _, _, _, m, _, _, _, _ := rowState()
				return m.item
			}, accent, bar, a.listStill)
			trackDuration(k, a.songLength(initial.DurationMS))
			state := ui.Row().Style(style.Width(trackStateWidth), style.Height(trackControl), style.Gap(6), style.Justify(style.End), style.Align(style.Center))
			state.Tooltip(func() string {
				_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
				_ = a.sig.etaTick.Get()
				t, _, _, _, _, m, _, _, _, _ := rowState()
				if m.item != nil {
					if n := itemWaitActive(m.item); n != nil {
						return waitNoticeTooltip(n, a.uiCtx().Now())
					}
				}
				if m.mark == store.MarkDone || (m.item != nil && (m.item.Status == domain.ItemCompleted || m.item.Status == domain.ItemSkipped)) {
					dmg, sr := trackALACDamage(&s.Search.Album, t.ID, m.item)
					fb := trackCodecFallback(&s.Search.Album, t.ID, m.item)
					return trackWarningTooltip(dmg, sr, fb)
				}
				return ""
			})
			state.Children(func() {
				type trackStateKey struct {
					kind string
					text string
				}
				ui.DynamicOn(func() trackStateKey {
					_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobs.Get()
		_ = a.sig.revRecords.Get()
		_ = a.sig.revSearch.Get()
		_ = a.sig.revLocal.Get()
					t, th, _, _, _, m, _, queued, wait, _ := rowState()
					switch {
					case m.item != nil:
						if m.item.Status == domain.ItemCompleted || m.item.Status == domain.ItemSkipped {
							if dmg, _ := trackALACDamage(&s.Search.Album, t.ID, m.item); dmg.HasDamage() {
								return trackStateKey{kind: "warn", text: alacStateLabel(dmg)}
							}
							if fb := trackCodecFallback(&s.Search.Album, t.ID, m.item); fb.HasFallback() {
								if fb.IsLossyDowngrade() {
									return trackStateKey{kind: "warn", text: locales.TrackStateDowngraded()}
								}
								return trackStateKey{kind: "fallback", text: locales.TrackStateFallback()}
							}
						}
						if n := itemWaitActive(m.item); n != nil {
							return trackStateKey{kind: "warn", text: locales.WaitStateLabel(n.Code)}
						}
						_, txt, working := stateLabel(m.item)
						if working {
							return trackStateKey{kind: "item-work:" + string(m.item.Status), text: txt}
						}
						return trackStateKey{kind: "item:" + string(m.item.Status), text: txt}
					case m.mark == store.MarkDone:
						if dmg, _ := trackALACDamage(&s.Search.Album, t.ID, nil); dmg.HasDamage() {
							return trackStateKey{kind: "warn", text: alacStateLabel(dmg)}
						}
						if fb := trackCodecFallback(&s.Search.Album, t.ID, nil); fb.HasFallback() {
							if fb.IsLossyDowngrade() {
								return trackStateKey{kind: "warn", text: locales.TrackStateDowngraded()}
							}
							return trackStateKey{kind: "fallback", text: locales.TrackStateFallback()}
						}
						return trackStateKey{kind: "done"}
					case queued || m.mark == store.MarkActive && waiting(m.item):
						return trackStateKey{kind: "waiting"}
					case m.mark == store.MarkActive:
						return trackStateKey{kind: "active"}
					case wait:
						return trackStateKey{kind: "starting"}
					case th.URL != "":
						return trackStateKey{kind: "download"}
					default:
						return trackStateKey{}
					}
				}, func(sk trackStateKey) {
					switch {
					case sk.kind == "warn":
						stateWord(icWarn, sk.text, k.Warn)
					case sk.kind == "fallback":
						stateWord(icCheck, sk.text, k.Muted)
					case sk.kind == "done":
						stateWord(icCheck, locales.TrackStateOnDisk(), k.OK)
					case sk.kind == "waiting":
						stateWord(icClock, locales.TrackStateWaiting(), k.Muted)
					case sk.kind == "active":
						stateWord(icDown, locales.TileInQueue(), k.Accent)
					case sk.kind == "starting":
						ui.Text("…").Style(style.FontSize(13), style.FontWeight(700), style.TextColor(k.Muted))
					case sk.kind == "download":
						// A song of a library playlist that the catalog does not
						// have has no download.
						a.trackDownload(k, store.TrackHit(ui.Untrack(curTrack)))
					case sk.kind != "":
						it := ui.Untrack(func() *domain.JobItem {
							_, _, _, _, _, m, _, _, _, _ := rowState()
							return m.item
						})
						if it != nil {
							trackState(k, it)
						}
					}
				})
			})
		})
	})
}

// trackNamesFn is a row's title and reactive subtitle; a row without one
// centers its title in the same height, which lines it up with its number
// and keeps the rows' rhythm.
func trackNamesColoredFn(k *Ink, title func() string, explicit bool, sub func() string, subCol func() style.Color) {
	ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.MinHeight(trackNamesHeight), style.Gap(2), style.Justify(style.Center)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(title).Style(style.FontWeight(600), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1))
			if explicit {
				explicitBadge(k)
			}
		})
		ui.Show(func() bool { return sub() != "" }, func() {
			metaTextFn(sub, 11).Style(style.TextColor(subCol), style.SingleLine(true), style.Ellipsis("…"))
		})
	})
}

// trackDuration is a song's length in its column, "" where it is not
// known (songLength).
func trackDuration(k *Ink, length string) {
	mono(length, 12).Style(style.TextColor(k.Muted), style.Width(trackLength), style.TextAlign(style.End))
}

// trackDurationFn is trackDuration for a reactive length closure.
func trackDurationFn(k *Ink, length func() string) {
	monoFn(length, 12).Style(style.TextColor(k.Muted), style.Width(trackLength), style.TextAlign(style.End))
}

// stateWord is a state in the track lists' state column: its icon and word
// in col, as trackState draws a job's.
func stateWord(ic *ui.SVG, text string, col style.Color) {
	ui.Icon(ic).Style(style.FontSize(13), style.TextColor(col))
	ui.Text(text).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(col), style.SingleLine(true))
}

// waiting reports a track of a running job that has not started yet; nil
// is a song downloaded alone, whose job's tracks the screen does not read.
func waiting(it *domain.JobItem) bool {
	return it != nil && (it.Status == domain.ItemQueued || it.Status == domain.ItemResolving || it.Status == domain.ItemWaitingDownload)
}

// trackDownload downloads one song of the album alone; it sits faint at rest
// and rises to full strength via engine GroupHover/GroupFocusWithin/Hover when
// its row or button is pointed at or focused (0 Go bindings on hover).
func (a *App) trackDownload(k *Ink, th client.SearchHit) {
	b := ui.ButtonBase().Key("download").Style(
		stTrackDownloadBtn,
		ui.Animate(&ui.Transition{Opacity: true, Animation: ui.Animation{Duration: 120 * time.Millisecond, Ease: ui.EaseOut}}),
	).Label(locales.TileDownloadItem(th.Name))
	b.OnClick(func() {
		a.download(th)
	})
	b.Children(func() {
		ui.Icon(icDown).Style(style.FontSize(14), style.TextColor(k.Fg))
	})
}
