package ui

import (
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/playeripc"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Playback lives on the UI thread. Player ticks update only the transport;
// track lists subscribe to the selected song and play/pause, not position.
type Playback struct {
	Installed, Outdated, Available, Busy, InstallError *ui.Signal[bool]
	Inspecting                                         *ui.Signal[bool]
	Details                                            *ui.Signal[*playeripc.Details]
	Inspect                                            func(string)
	Configure                                          func(playeripc.AudioPreferences)
	State                                              *ui.Signal[listening.Status]
	Lines                                              *ui.Signal[[]listening.Line]
	current                                            *ui.Signal[listening.Track]
	playing, expanded, present                         *ui.Signal[bool]
	pane                                               *ui.Signal[playerPane]
	origin                                             ui.Element
	videoOrigin                                        ui.Element
	beforeMute                                         float64
	order                                              *ui.Signal[[]listening.Track]
	original                                           []listening.Track
	Play                                               func([]listening.Track, listening.Start)
	SongCredits                                        func(context.Context, listening.Track) listening.Track
	SongMotion                                         func(ctx context.Context, storefront, songID string) string
	TrackStreams                                       func(ctx context.Context, songID string) ([]playeripc.TrackStream, error)
	SwitchStream                                       func(playeripc.StreamSwitch)
	SwitchingStream                                    *ui.Signal[string]
	qualityMenu                                        *ui.Signal[string]
	streamsCache                                       map[string][]playeripc.TrackStream
	streamsSig                                         *ui.Signal[[]playeripc.TrackStream]
	streamsLoading                                     *ui.Signal[bool]
	streamsSong                                        string
	streamsCancel                                      context.CancelFunc
	qualityOrder                                       qualityOrderDrag
	Send                                               func(string, float64)
	Manage                                             func(remove bool)
	HideInstall                                        bool
	HideOutputDevice                                   bool
	HideCache                                          bool
	RemoteSource                                       *ui.Signal[bool]
	Video                                              *ui.Signal[*ui.VideoPlayer]
	NextVideo                                          *ui.Signal[*ui.VideoPlayer]
	VideoSwitching, VideoSwitchFailed                  *ui.Signal[bool]
	VideoFloating                                      *ui.Signal[bool]
	ToggleVideoWindow                                  func()
	VideoQuality                                       *ui.Signal[string]
	VideoQualities                                     *ui.Signal[[]string]
	VideoChoicesLoading                                *ui.Signal[bool]
	LoadVideoChoices                                   func()
	SwitchVideoQuality                                 func(string)
	Fullscreen                                         *ui.Signal[bool]
	ToggleFullscreen                                   func()
}

func NewPlayback(installed bool) *Playback {
	return &Playback{
		Installed: ui.NewSignal(installed), Outdated: ui.NewSignal(false), Available: ui.NewSignal(false), Busy: ui.NewSignal(false), InstallError: ui.NewSignal(false),
		Inspecting: ui.NewSignal(false), Details: ui.NewSignal[*playeripc.Details](nil),
		State: ui.NewSignalFunc(listening.Status{}, nil), current: ui.NewSignal(listening.Track{}),
		playing: ui.NewSignal(false), expanded: ui.NewSignal(false), present: ui.NewSignal(false), pane: ui.NewSignal(lyricsPane),
		Lines: ui.NewSignalFunc([]listening.Line(nil), nil), order: ui.NewSignalFunc([]listening.Track(nil), slices.Equal),
		RemoteSource: ui.NewSignal(false), SwitchingStream: ui.NewSignal(""),
		qualityMenu: ui.NewSignal(""), streamsCache: map[string][]playeripc.TrackStream{},
		streamsSig:          ui.NewSignalFunc([]playeripc.TrackStream(nil), nil),
		streamsLoading:      ui.NewSignal(false),
		Video:               ui.NewSignalFunc[*ui.VideoPlayer](nil, nil),
		NextVideo:           ui.NewSignal[*ui.VideoPlayer](nil),
		VideoSwitching:      ui.NewSignal(false),
		VideoSwitchFailed:   ui.NewSignal(false),
		VideoFloating:       ui.NewSignal(false),
		VideoQuality:        ui.NewSignal(""),
		VideoQualities:      ui.NewSignalFunc([]string(nil), slices.Equal),
		VideoChoicesLoading: ui.NewSignal(false),
		Fullscreen:          ui.NewSignal(false),
	}
}

func (p *Playback) Enabled() bool      { return p.Installed.Get() && p.Available.Get() && !p.Busy.Get() }
func (p *Playback) CanPlayVideo() bool { return p.Available.Get() && !p.Busy.Get() }

func (p *Playback) mainVideo() *ui.VideoPlayer {
	if p.VideoFloating.Get() {
		return nil
	}
	return p.Video.Get()
}

// Playing includes the pending transport intent during a track change.
func (p *Playback) Playing() bool            { return p.playing.Get() }
func (p *Playback) Current() listening.Track { return p.current.Get() }

func (p *Playback) Begin(q []listening.Track, start listening.Start) {
	p.original = q
	p.order.Set(q)
	p.Lines.Set(nil)
	p.playing.Set(true)
	p.Update(listening.Status{ID: q[start.Index].ID, Index: start.Index, Loading: true, Volume: start.Volume, Shuffle: start.Shuffle, Repeat: start.Repeat})
}

func (p *Playback) Update(st listening.Status) {
	if st.Details != nil {
		p.Details.Set(st.Details)
		p.Inspecting.Set(false)
		st.Details = nil
	}
	prev := p.State.Peek()
	if st.ID != prev.ID {
		p.Lines.Set(nil)
	}
	// A loading decoder reports Playing=false even when it will start
	// automatically. Preserve Pause/Resume until this selection is ready.
	if st.Loading && st.Failure == "" {
		if !prev.Loading || prev.ID != st.ID || (st.Order == nil && prev.Index != st.Index) {
			p.playing.Set(true)
		}
	} else {
		p.playing.Set(st.Playing && st.Failure == "")
	}
	if st.Order != nil {
		q := p.original
		if st.Shuffle {
			q = shuffledTracks(q, st.Order)
		}
		p.order.Set(q)
		st.Order = nil
	}
	var track listening.Track
	if q := p.order.Peek(); st.Index >= 0 && st.Index < len(q) && q[st.Index].ID == st.ID {
		track = q[st.Index]
	}
	p.current.Set(track)
	p.State.Set(st)
}

// Keep each occurrence's source row and credits across shuffle, including
// playlists with several copies of the same song.
func shuffledTracks(original []listening.Track, order []int) []listening.Track {
	if len(order) != len(original) {
		return original
	}
	q := make([]listening.Track, len(order))
	for i, slot := range order {
		if slot < 0 || slot >= len(original) {
			return original
		}
		q[i] = original[slot]
	}
	return q
}

func (p *Playback) Clear() {
	p.original = nil
	p.order.Set(nil)
	p.expanded.Set(false)
	p.pane.Set(lyricsPane)
	p.SwitchingStream.Set("")
	if p.streamsCancel != nil {
		p.streamsCancel()
		p.streamsCancel = nil
	}
	p.streamsSong = ""
	clear(p.streamsCache)
	p.streamsSig.Set(nil)
	p.streamsLoading.Set(false)
	p.Video.Set(nil)
	p.NextVideo.Set(nil)
	p.VideoSwitching.Set(false)
	p.VideoSwitchFailed.Set(false)
	p.VideoQuality.Set("")
	p.VideoQualities.Set(nil)
	p.VideoChoicesLoading.Set(false)
	p.Update(listening.Status{})
}

func (p *Playback) HasNext() bool {
	st := p.State.Get()
	return st.Repeat == 2 || st.Index+1 < len(p.order.Get())
}

func (p *Playback) Previous() {
	p.Send("previous", 0)
}

func (p *Playback) play(q []listening.Track, index int) {
	if index >= 0 && index < len(q) {
		st := p.State.Peek()
		p.Play(q, listening.Start{Index: index, Shuffle: st.Shuffle, Repeat: st.Repeat, Origin: q[index].Origin})
	}
}

// Play All starts in display order, even after shuffling or looping one
// song in a different queue. Repeat All still applies to the new list.
func (p *Playback) playAll(q []listening.Track, index int) {
	if index >= 0 && index < len(q) {
		start := listening.Start{Index: index, Origin: q[index].Origin}
		if p.State.Peek().Repeat == 2 {
			start.Repeat = 2
		}
		p.Play(q, start)
	}
}

func (p *Playback) playFrom(i int) {
	if q := p.order.Peek(); i >= 0 && i < len(q) {
		switch p.State.Peek().Failure {
		case "account", "component", "version":
			// The old process or its account binding cannot be reused.
			p.play(q, i)
		default:
			p.Send("playAt", float64(i))
		}
	}
}

func (p *Playback) Resume() {
	st := p.State.Peek()
	if st.Failure != "" {
		p.playFrom(st.Index)
	} else {
		if st.Loading {
			p.playing.Set(true)
		}
		p.Send("resume", 0)
	}
}

func (p *Playback) Pause() {
	if p.State.Peek().Loading {
		p.playing.Set(false)
	}
	p.Send("pause", 0)
}

func (p *Playback) toggle() {
	if p.playing.Peek() {
		p.Pause()
	} else {
		p.Resume()
	}
}

func onValue(on bool) float64 {
	if on {
		return 1
	}
	return 0
}

func jobItemRightsRestricted(it *domain.JobItem) bool {
	return it != nil && it.Status == domain.ItemUnavailable &&
		(store.IsRightsUnavailable(it.StatusMessage) || store.IsRightsUnavailable(it.Error))
}

func albumTrackRightsRestricted(t client.AlbumTrack, it *domain.JobItem) bool {
	if jobItemRightsRestricted(it) {
		return true
	}
	return t.State == domain.AudioUnavailable && t.DurationMS <= 0
}

func (a *App) detailItemsByAdamID() map[string]*domain.JobItem {
	j := a.Store.Detail()
	if j == nil {
		return nil
	}
	items := a.Store.JobItems(j.ID)
	if len(items) == 0 {
		return nil
	}
	byID := make(map[string]*domain.JobItem, len(items))
	for i := range items {
		if aid := items[i].AdamID; aid != "" {
			if _, exists := byID[aid]; !exists {
				byID[aid] = &items[i]
			}
		}
	}
	return byID
}

// The primary queue is the track list on screen. A job can be visible
// while catalog metadata loads and may contain only part of the album.
func (a *App) firstPlayable() (index int, item string) {
	p := a.Player
	page := &a.Store.Search.Album
	if page.ID != "" && page.Status == store.SearchReady {
		byAdam := a.detailItemsByAdamID()
		for i, t := range page.Album.Tracks {
			isVideo := t.Kind == "music-video"
			if (!isVideo && !p.Enabled()) || (isVideo && !p.CanPlayVideo()) {
				continue
			}
			if ampapi.IsCatalogID(t.ID) && !albumTrackRightsRestricted(t, byAdam[t.ID]) {
				return i, ""
			}
		}
	} else if job := a.Store.Detail(); job != nil {
		items := a.Store.JobItems(job.ID)
		for i := range items {
			isVideo := items[i].Kind == "music-video"
			if (!isVideo && !p.Enabled()) || (isVideo && !p.CanPlayVideo()) {
				continue
			}
			if ampapi.IsCatalogID(items[i].AdamID) && !jobItemRightsRestricted(&items[i]) {
				return -1, items[i].ID
			}
		}
	}
	return -1, ""
}

func (a *App) playerCollection(live bool) {
	if a.Player == nil {
		return
	}
	ui.Show(func() bool {
		if !a.Player.Enabled() && !a.Player.CanPlayVideo() {
			return false
		}
		_ = a.sig.revAlbum.Get()
		_ = a.sig.revJobStatus.Get()
		_ = a.sig.revRecords.Get()
		// Standalone music videos provide an independent play button on the 16:9 poster.
		if a.Store.Search.Album.ID == "" && a.Store.Detail().IsMusicVideo() {
			return false
		}
		index, id := a.firstPlayable()
		return index >= 0 || id != ""
	}, func() {
		button(buttonOnArt, locales.PlayerPlayAll(), icPlayerPlay).Key("play-all").OnClick(func() {
			if !live || (!a.Player.Enabled() && !a.Player.CanPlayVideo()) {
				return
			}
			if index, item := a.firstPlayable(); index >= 0 {
				q, idx := a.albumQueue(index)
				a.Player.playAll(q, idx)
				if idx >= 0 && idx < len(q) && q[idx].IsVideo {
					a.Player.expanded.Set(true)
				}
			} else if item != "" {
				q, idx := a.jobQueue(item)
				a.Player.playAll(q, idx)
				if idx >= 0 && idx < len(q) && q[idx].IsVideo {
					a.Player.expanded.Set(true)
				}
			}
		})
	})
}

func (a *App) playAlbum(index int) {
	q, idx := a.albumQueue(index)
	a.Player.play(q, idx)
	if idx >= 0 && idx < len(q) && q[idx].IsVideo {
		a.Player.expanded.Set(true)
	}
}
func (a *App) playJob(item string) {
	q, idx := a.jobQueue(item)
	a.Player.play(q, idx)
	if idx >= 0 && idx < len(q) && q[idx].IsVideo {
		a.Player.expanded.Set(true)
	}
}

func albumPageOrigin(page *store.AlbumPage) listening.Origin {
	if page == nil {
		return listening.Origin{}
	}
	if page.Kind() == domain.ResourcePlaylist {
		if page.From.Playlist != "" {
			catalogID := ""
			if page.ID != "" && page.ID != page.From.Playlist {
				catalogID = page.ID
			}
			return listening.Origin{
				Kind:      listening.OriginPlaylist,
				ID:        page.From.Playlist,
				CatalogID: catalogID,
				Version:   page.From.Version,
			}
		}
		if id := firstNonEmptyStr(page.Album.ID, page.ID); id != "" {
			return listening.Origin{Kind: listening.OriginPlaylist, ID: id}
		}
		return listening.Origin{}
	}
	if id := firstNonEmptyStr(page.Album.ID, page.ID); id != "" {
		return listening.Origin{Kind: listening.OriginAlbum, ID: id}
	}
	return listening.Origin{}
}

func jobOrigin(j *store.Job) listening.Origin {
	if j == nil || j.Type == "song" {
		return listening.Origin{}
	}
	switch j.ResourceKind {
	case domain.ResourceAlbum:
		if j.ResourceID != "" {
			return listening.Origin{Kind: listening.OriginAlbum, ID: j.ResourceID}
		}
	case domain.ResourcePlaylist:
		if j.ResourceID != "" {
			return listening.Origin{Kind: listening.OriginPlaylist, ID: j.ResourceID}
		}
	}
	switch j.Type {
	case "station":
		if u, err := ampapi.ParseURL(j.Input, "album"); err == nil && u.Type == ampapi.TypeStation && u.ID != "" {
			return listening.Origin{Kind: listening.OriginStation, ID: u.ID}
		}
	case "artist":
		return listening.Origin{Kind: listening.OriginArtist}
	}
	return listening.Origin{}
}

func (a *App) albumQueue(index int) ([]listening.Track, int) {
	page := &a.Store.Search.Album
	tracks := page.Album.Tracks
	if index < 0 || index >= len(tracks) {
		return nil, -1
	}
	album := albumOf(page)
	bg := firstNonEmptyStr(page.Album.ArtworkBgColor, page.Hit.ArtworkBgColor)
	sf := firstNonEmptyStr(page.Album.Storefront, page.Storefront, a.Store.SearchRegion())
	origin := albumPageOrigin(page)
	albumID := firstNonEmptyStr(page.Album.ID, page.ID)
	// A playlist's title and curator are not a song's album and artist.
	if page.Kind() == domain.ResourcePlaylist {
		album.title, album.artist, album.motion = "", "", ""
		albumID = ""
	}
	byAdam := a.detailItemsByAdamID()
	q := make([]listening.Track, 0, len(tracks))
	start := -1
	for i, t := range tracks {
		if ampapi.IsCatalogID(t.ID) && !albumTrackRightsRestricted(t, byAdam[t.ID]) {
			if i == index {
				start = len(q)
			}
			art, color := t.ArtworkURL, t.ArtworkBgColor
			if art == "" {
				art, color = album.artwork, bg
			}
			artistID := ""
			if t.ArtistName == "" && albumID != "" {
				artistID = firstNonEmptyStr(page.Album.ArtistID, page.Hit.ArtistID)
			}
			q = append(q, listening.Track{
				Entry: albumEntry(page.ID, i), ID: t.ID, Title: t.Name, Artist: firstNonEmptyStr(t.ArtistName, album.artist),
				Album: firstNonEmptyStr(t.AlbumName, album.title), Cover: art, Background: color, Motion: album.motion,
				Storefront: firstNonEmptyStr(store.LinkStorefront(t.URL), sf), AlbumID: songAlbumID(albumID, t.ID, t.URL), ArtistID: artistID,
				Duration: time.Duration(t.DurationMS) * time.Millisecond, Origin: origin, IsVideo: t.Kind == "music-video",
			})
		}
	}
	return q, start
}

func (a *App) jobQueue(item string) ([]listening.Track, int) {
	j := a.Store.Detail()
	if j == nil {
		return nil, -1
	}
	var q []listening.Track
	var master, albumID string
	if j.ResourceKind == domain.ResourceAlbum {
		master, albumID = j.MotionArtworkURL, j.ResourceID
	}
	origin := jobOrigin(j)
	start := -1
	items := a.Store.JobItems(j.ID)
	for i := range items {
		t := items[i]
		if !ampapi.IsCatalogID(t.AdamID) || jobItemRightsRestricted(&items[i]) {
			continue
		}
		if t.ID == item {
			start = len(q)
		}
		art := firstNonEmptyStr(t.ArtworkURL, j.ArtworkURL)
		var bg string
		if art == j.ArtworkURL {
			bg = j.ArtworkBgColor
		}
		q = append(q, listening.Track{Entry: t.ID, ID: t.AdamID, Title: t.Title, Artist: t.Artist, Album: t.Album, Cover: art, Background: bg, Motion: master,
			Storefront: firstNonEmptyStr(j.Storefront, a.Store.SearchRegion()), AlbumID: albumID, Duration: time.Duration(t.DurationMS) * time.Millisecond, Origin: origin, IsVideo: t.Kind == "music-video"})
	}
	return q, start
}

// Use a song’s album relationship or its own Apple album link. Never
// borrow a playlist ID or follow an album link for a different track.
func songAlbumID(album, song, rawURL string) string {
	if ampapi.IsCatalogID(album) {
		return album
	}
	u, err := ampapi.ParseURL(rawURL, "album")
	if err == nil && u.Type == ampapi.TypeAlbum && ampapi.IsCatalogID(u.ID) && (u.TrackID == "" || u.TrackID == song) {
		return u.ID
	}
	return ""
}

func (a *App) playerSearch(h client.SearchHit) {
	if a.Player == nil || !ampapi.IsCatalogID(h.ID) {
		return
	}
	isVideo := h.Type == "music-video"
	canPlay := func() bool {
		if isVideo {
			if !a.Player.CanPlayVideo() {
				return false
			}
		} else if !a.Player.Enabled() {
			return false
		}
		_ = a.sig.revRecords.Get()
		if r := a.Store.HitRecord(h); r != nil && r.SongState == domain.AudioUnavailable && h.DurationMS <= 0 {
			return false
		}
		return true
	}
	ui.Show(canPlay, func() {
		a.playerEntry(h.ID, "", func() {
			t := listening.Track{ID: h.ID, Title: h.Name, Artist: h.ArtistName, ArtistID: h.ArtistID, Album: h.AlbumName,
				Cover: h.ArtworkURL, Background: h.ArtworkBgColor, Storefront: firstNonEmptyStr(store.LinkStorefront(h.URL), a.Store.SearchRegion()),
				Duration: time.Duration(h.DurationMS) * time.Millisecond, IsVideo: isVideo}
			t.AlbumID = songAlbumID(h.AlbumID, h.ID, h.URL)
			a.Player.play([]listening.Track{t}, 0)
			if isVideo {
				a.Player.expanded.Set(true)
			}
		})
	})
}

func albumEntry(page string, index int) string {
	return page + ":" + strconv.Itoa(index)
}

func (a *App) playerNumber(number ui.Element, id string, index int, item string, playable func() bool) {
	a.playerNumberWithKind(number, id, index, item, false, playable)
}

func (a *App) playerNumberWithKind(number ui.Element, id string, index int, item string, isVideo bool, playable func() bool) {
	p := a.Player
	if p == nil || !ampapi.IsCatalogID(id) {
		return
	}
	entry := item
	play := func() { a.playJob(item) }
	if item == "" {
		entry = albumEntry(a.Store.Search.Album.ID, index)
		play = func() { a.playAlbum(index) }
	}
	canPlay := func() bool {
		ok := p.Enabled()
		if isVideo {
			ok = p.CanPlayVideo()
		}
		return ok && (playable == nil || playable())
	}
	number.Style(s.When(canPlay, s.GroupHover(s.Opacity(0)), s.GroupFocusWithin(s.Opacity(0))),
		s.When(func() bool { return canPlay() && p.Current().ID == id && p.Current().Entry == entry }, s.Opacity(0)))
	ui.Show(canPlay, func() { a.playerEntry(id, entry, play) })
}

func (a *App) playerEntry(id, entry string, play func()) {
	p := a.Player
	current := func() bool { return p.Current().ID == id && (entry == "" || p.Current().Entry == entry) }
	playing := func() bool { return current() && p.playing.Get() }
	b := ui.ButtonBase().Key("play-"+id).Style(s.Position(s.Absolute), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
		s.Opacity(0), s.GroupHover(s.Opacity(1)), s.GroupFocusWithin(s.Opacity(1)), s.When(current, s.Opacity(1)))
	var hovered *ui.Signal[bool]
	iconSize := float32(17)
	if entry != "" {
		hovered = ui.NewSignal(false)
		b.OnHover(hovered.Set)
		// Center the transparent hit box directly over the track-number column
		// so single- and multi-digit indices share the exact same icon axis
		// without drawing a box-inside-box frame on top of the row highlight.
		b.Style(s.Width(trackControl), s.Height(trackControl),
			s.Left(trackPadX+(trackNumber-trackControl)*.5), s.Top(trackPadY+(trackNamesHeight-trackControl)*.5))
		iconSize = 14
	} else {
		const size = songHeight - 2*padTile
		// The row centers the cover vertically inside its one-DIP border.
		b.Style(s.Left(padTile), s.Top(padTile-1), s.Width(size), s.Height(size), s.Radius(radiusControl),
			s.Background(s.RGBA(0, 0, 0, .48)), s.Hover(s.Background(s.RGBA(0, 0, 0, .60))))
	}
	label := func() string {
		if playing() {
			return locales.PlayerPause()
		}
		return locales.PlayerPlay()
	}
	b.Label(label).OnClick(func() {
		if current() {
			p.toggle()
		} else {
			play()
		}
	})
	iconColor := func() s.Color {
		if entry == "" {
			return s.RGB(255, 255, 255)
		}
		if current() {
			return adaptiveInk.Accent
		}
		if hovered.Get() {
			return adaptiveInk.Fg
		}
		return adaptiveInk.Muted
	}
	b.Children(func() {
		ui.Icon(func() *ui.SVG {
			if playing() {
				return icPlayerPause
			}
			return icPlayerPlay
		}).Style(s.FontSize(iconSize), s.TextColor(iconColor))
	})
}
