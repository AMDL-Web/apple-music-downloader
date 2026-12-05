//go:build !js

package player

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	engine "github.com/AMDL-Web/amcore-go/player"
	_ "github.com/AMDL-Web/amcore-go/player/heaac" // HE-AAC via wazero
	"github.com/egoist/mygo"

	"amdl/internal/client"
)

// Bands is the number of spectrum bands measured by the engine.
const Bands = engine.Bands

// Player owns the desktop playback queue, play order, prefetch-ahead, synced
// lyrics, OS media keys, and lazy amcore-go/player.Engine lifecycle.
// All exported methods must be called on the UI thread unless noted.
type Player struct {
	post     func(func())
	source   Source
	cacheDir string
	settings Settings

	// OnVolumeChange is called when volume changes via controls so the app can
	// persist it to settings.json.
	OnVolumeChange func(float64)
	// ArtworkBytes, if set, returns encoded cover image bytes for OS NowPlaying.
	ArtworkBytes func(url string) []byte

	eng       *engine.Engine
	cache     *engine.Cache
	mediaHook bool

	queue   []Track
	order   []int
	at      int
	shuffle bool
	repeat  RepeatMode
	volume  float64

	track      *Track
	info       *Stream
	activation uint64
	ready      bool
	loading    bool
	playing    bool
	quality    string
	err        string
	gen        int
	loadCancel context.CancelFunc
	pending    time.Duration

	lyrics       []LyricLine
	lyricsSynced bool
	lyricsLoaded bool
	lyricsTrack  string

	// fixture overrides engine state for deterministic UI tests & screenshots.
	fixture    bool
	fixturePos time.Duration
	fixtureDur time.Duration
}

// New creates a dormant Player; no audio device or cache is initialized until
// playback is enabled and a track is played.
func New(post func(func()), src Source, cacheDir string, s Settings) *Player {
	if post == nil {
		post = func(fn func()) { fn() }
	}
	vol := s.Volume
	if vol <= 0 || vol > 1 {
		vol = 0.8
	}
	return &Player{
		post:     post,
		source:   src,
		cacheDir: cacheDir,
		settings: s,
		at:       -1,
		volume:   vol,
	}
}

// Supported reports whether native audio playback is supported on this build.
func Supported() bool { return true }

// Enabled reports whether optional playback is currently enabled.
func (p *Player) Enabled() bool { return p.settings.Enabled }

// ApplySettings updates live playback preferences. Turning Enabled off stops
// active playback and releases audio/media resources.
func (p *Player) ApplySettings(s Settings) {
	wasEnabled := p.settings.Enabled
	p.settings = s
	if s.Volume >= 0 && s.Volume <= 1 {
		p.volume = s.Volume
	}
	if !s.Enabled {
		if wasEnabled {
			p.Stop()
			p.Clear()
		}
		return
	}
	if p.eng != nil {
		p.eng.Configure(s.SoundCheck, s.MatchSampleRate)
		p.eng.SetVolume(p.volume)
		p.applyCacheLimit()
	}
}

func (p *Player) ensureEngine() *engine.Engine {
	if p.eng != nil {
		return p.eng
	}
	if p.cacheDir != "" && p.settings.CacheMB > 0 {
		p.cache = engine.NewCache(p.cacheDir, int64(p.settings.CacheMB)<<20)
		p.cache.UserAgent = "AMDL-Desktop"
	}
	var opts []engine.EngineOption
	opts = append(opts, engine.WithFades())
	if p.cache != nil {
		opts = append(opts, engine.WithCache(p.cache))
	}
	p.eng = engine.NewEngine(engine.Events{
		Ended: func(ev engine.EndedEvent) {
			p.post(func() {
				if p.track != nil && ev.TrackID == p.track.ID && ev.Token == p.activation {
					p.onEnded()
				}
			})
		},
		Buffering: func(engine.BufferingEvent) {
			p.post(func() {})
		},
	}, opts...)
	p.eng.SetUserAgent("AMDL-Desktop")
	if p.source != nil {
		p.eng.SetHTTPClient(p.source.HTTPClient())
	}
	p.eng.Configure(p.settings.SoundCheck, p.settings.MatchSampleRate)
	p.eng.SetVolume(p.volume)
	if !p.mediaHook {
		p.mediaHook = true
		mygo.NowPlaying.OnCommand(func(cmd mygo.MediaCommand, pos time.Duration) {
			p.post(func() {
				if !p.settings.Enabled {
					return
				}
				switch cmd {
				case mygo.MediaPlay:
					if !p.playing {
						p.TogglePlay()
					}
				case mygo.MediaPause:
					if p.playing {
						p.TogglePlay()
					}
				case mygo.MediaNext:
					p.Next()
				case mygo.MediaPrevious:
					p.Prev()
				case mygo.MediaSeek:
					p.Seek(pos)
				}
			})
		})
	}
	return p.eng
}

func (p *Player) applyCacheLimit() {
	if p.cacheDir == "" {
		return
	}
	limit := int64(max(p.settings.CacheMB, 0)) << 20
	if p.cache == nil {
		if limit == 0 {
			return
		}
		p.cache = engine.NewCache(p.cacheDir, limit)
		p.cache.UserAgent = "AMDL-Desktop"
		if p.eng != nil {
			p.eng.SetCache(p.cache)
		}
		return
	}
	p.cache.SetLimit(limit)
}

// CacheSize returns the disk bytes used by the online playback cache.
func (p *Player) CacheSize() int64 {
	if p.cacheDir == "" {
		return 0
	}
	if p.cache != nil {
		return p.cache.Size()
	}
	return engine.NewCache(p.cacheDir, 0).Size()
}

// ClearCache deletes all cached online playback files.
func (p *Player) ClearCache() {
	if p.cacheDir == "" {
		return
	}
	if p.cache != nil {
		p.cache.Clear()
		return
	}
	engine.NewCache(p.cacheDir, 0).Clear()
}

// Close shuts down the engine and clears OS NowPlaying metadata.
func (p *Player) Close() {
	p.cancelLoad()
	if p.eng != nil {
		p.eng.Close()
		p.eng = nil
	}
	if p.mediaHook {
		mygo.NowPlaying.Clear()
	}
}

// Stop stops audio output while keeping the queue intact.
func (p *Player) Stop() {
	p.cancelLoad()
	p.playing = false
	p.loading = false
	p.ready = false
	p.fixture = false
	if p.eng != nil {
		p.eng.Stop()
		p.eng.ClearAhead()
	}
	if p.mediaHook {
		mygo.NowPlaying.Clear()
	}
}

// Clear stops playback and empties the queue and current track.
func (p *Player) Clear() {
	p.Stop()
	p.queue = nil
	p.order = nil
	p.at = -1
	p.track = nil
	p.info = nil
	p.err = ""
	p.lyrics = nil
	p.lyricsSynced = false
	p.lyricsLoaded = false
	p.lyricsTrack = ""
}

func (p *Player) cancelLoad() {
	p.gen++
	if p.loadCancel != nil {
		p.loadCancel()
		p.loadCancel = nil
	}
}

// PlayQueue replaces the queue with tracks and begins playing from start,
// skipping unavailable tracks forward.
func (p *Player) PlayQueue(tracks []Track, start int) {
	p.playQueue(tracks, start, true)
}

// PlayTrack replaces the queue with tracks and plays index i directly,
// staying on it with an error message if it fails.
func (p *Player) PlayTrack(tracks []Track, i int) {
	p.playQueue(tracks, i, false)
}

// PlayShuffled replaces the queue with tracks in random order and starts playing.
func (p *Player) PlayShuffled(tracks []Track) {
	if len(tracks) == 0 {
		return
	}
	p.shuffle = true
	p.playQueue(tracks, -1, true)
}

func (p *Player) playQueue(tracks []Track, start int, skipForward bool) {
	if !p.settings.Enabled || len(tracks) == 0 {
		return
	}
	p.fixture = false
	p.queue = append([]Track(nil), tracks...)
	p.order = make([]int, len(p.queue))
	for i := range p.order {
		p.order[i] = i
	}
	if p.shuffle {
		p.shuffleOrder(start)
		start = 0
	}
	if start < 0 {
		start = 0
	}
	if start >= len(p.order) {
		start = len(p.order) - 1
	}
	p.loadAt(start, skipForward, 0)
}

// PlayNext inserts tracks immediately after the active track (or starts playing
// them if nothing is queued).
func (p *Player) PlayNext(tracks []Track) { p.insert(tracks, true) }

// PlayLast appends tracks to the end of the queue (or starts playing if empty).
func (p *Player) PlayLast(tracks []Track) { p.insert(tracks, false) }

func (p *Player) insert(tracks []Track, next bool) {
	if !p.settings.Enabled || len(tracks) == 0 {
		return
	}
	if p.at < 0 || len(p.order) == 0 {
		p.playQueue(tracks, 0, true)
		return
	}
	q, o := len(p.queue), len(p.order)
	if next {
		q, o = p.order[p.at]+1, p.at+1
	}
	for k, i := range p.order {
		if i >= q {
			p.order[k] = i + len(tracks)
		}
	}
	add := make([]int, len(tracks))
	for i := range add {
		add[i] = q + i
	}
	p.queue = slices.Insert(slices.Clip(p.queue), q, tracks...)
	p.order = slices.Insert(slices.Clip(p.order), o, add...)
	if p.ready {
		p.prefetchNext()
	}
}

// Remove deletes queue track index i if it comes after the active track.
func (p *Player) Remove(i int) bool {
	k := p.orderAt(i)
	if k < 0 || k <= p.at {
		return false
	}
	queue := slices.Delete(slices.Clone(p.queue), i, i+1)
	order := make([]int, 0, len(p.order)-1)
	for _, v := range p.order {
		switch {
		case v < i:
			order = append(order, v)
		case v > i:
			order = append(order, v-1)
		}
	}
	p.queue, p.order = queue, order
	if p.ready {
		p.prefetchNext()
	}
	return true
}

// Move moves queue track i to play-order slot at (must be after the active track).
func (p *Player) Move(i, at int) bool {
	k := p.orderAt(i)
	if k <= p.at || at <= p.at || at >= len(p.order) || at == k {
		return false
	}
	order := slices.Clone(p.order)
	order = slices.Insert(slices.Delete(order, k, k+1), at, i)
	if p.shuffle {
		p.order = order
	} else {
		queue := make([]Track, len(order))
		for j, v := range order {
			queue[j] = p.queue[v]
		}
		p.queue = queue
		p.order = make([]int, len(queue))
		for j := range p.order {
			p.order[j] = j
		}
	}
	if p.ready {
		p.prefetchNext()
	}
	return true
}

// ClearNext removes everything scheduled to play after the active track.
func (p *Player) ClearNext() {
	if p.at < 0 || p.at+1 >= len(p.order) {
		return
	}
	order := slices.Clone(p.order[:p.at+1])
	given := slices.Clone(order)
	slices.Sort(given)
	queue := make([]Track, len(given))
	to := make(map[int]int, len(given))
	for n, i := range given {
		queue[n], to[i] = p.queue[i], n
	}
	for k, i := range order {
		order[k] = to[i]
	}
	p.queue, p.order = queue, order
	if p.eng != nil {
		p.eng.ClearAhead()
	}
}

func (p *Player) orderAt(i int) int {
	for k, v := range p.order {
		if v == i {
			return k
		}
	}
	return -1
}

func (p *Player) shuffleOrder(first int) {
	rand.Shuffle(len(p.order), func(i, j int) { p.order[i], p.order[j] = p.order[j], p.order[i] })
	for i, v := range p.order {
		if v == first {
			p.order[0], p.order[i] = p.order[i], p.order[0]
			break
		}
	}
}

// ToggleShuffle flips shuffle mode while keeping the active track current.
func (p *Player) ToggleShuffle() {
	p.shuffle = !p.shuffle
	if len(p.order) == 0 {
		return
	}
	cur := p.order[max(p.at, 0)]
	if p.shuffle {
		p.shuffleOrder(cur)
		p.at = 0
	} else {
		for i := range p.order {
			p.order[i] = i
		}
		p.at = cur
	}
	if p.ready {
		p.prefetchNext()
	}
}

// CycleRepeat cycles Off -> All -> One -> Off.
func (p *Player) CycleRepeat() {
	p.repeat = (p.repeat + 1) % 3
	if p.ready {
		p.prefetchNext()
	}
}

// Jump switches playback to queue index i.
func (p *Player) Jump(i int) {
	if k := p.orderAt(i); k >= 0 {
		p.loadAt(k, false, 0)
	}
}

// Next advances to the next track in play order.
func (p *Player) Next() {
	if len(p.order) == 0 {
		return
	}
	at := p.at + 1
	if at >= len(p.order) {
		at = 0
	}
	p.loadAt(at, true, 0)
}

// Prev plays the previous track in play order.
func (p *Player) Prev() {
	if len(p.order) == 0 {
		return
	}
	at := p.at - 1
	if at < 0 {
		at = len(p.order) - 1
	}
	p.loadAt(at, false, 0)
}

// TogglePlay pauses or resumes playback (or retries loading on error).
func (p *Player) TogglePlay() {
	if p.fixture {
		p.playing = !p.playing
		return
	}
	if !p.ready {
		switch {
		case p.loading:
			p.playing = !p.playing
			p.syncMedia()
		case len(p.order) > 0:
			p.loadAt(max(p.at, 0), false, p.pending)
		}
		return
	}
	if p.playing {
		p.playing = false
		p.ensureEngine().Pause()
		p.syncMedia()
		return
	}
	p.playing = true
	if _, err := p.ensureEngine().Resume(); err != nil {
		p.playing = false
		p.err = err.Error()
	}
	p.syncMedia()
}

// Seek jumps playback to pos.
func (p *Player) Seek(pos time.Duration) {
	if pos < 0 {
		pos = 0
	}
	if p.fixture {
		p.fixturePos = min(pos, p.fixtureDur)
		return
	}
	if !p.ready {
		p.pending = pos
		return
	}
	_, _ = p.ensureEngine().Seek(pos)
	p.syncMedia()
}

// SetVolume sets the linear volume control in [0, 1].
func (p *Player) SetVolume(v float64) {
	v = min(max(v, 0), 1)
	p.volume = v
	if p.eng != nil {
		p.volume = p.eng.SetVolume(v)
	}
	if p.OnVolumeChange != nil {
		p.OnVolumeChange(p.volume)
	}
}

func (p *Player) qualityAsk() string {
	return Ask(p.settings.Quality, p.settings.Atmos)
}

func (p *Player) loadAt(at int, skipForward bool, startAt time.Duration) {
	if at < 0 || at >= len(p.order) {
		return
	}
	p.cancelLoad()
	gen := p.gen
	ctx, cancel := context.WithCancel(context.Background())
	p.loadCancel = cancel

	eng := p.ensureEngine()
	if p.source != nil {
		eng.SetHTTPClient(p.source.HTTPClient())
	}
	eng.Stop()

	p.at = at
	tr := p.queue[p.order[at]]
	p.track = &tr
	p.info = nil
	p.ready = false
	p.loading = true
	p.playing = true
	p.err = ""
	p.pending = startAt
	p.quality = p.qualityAsk()
	p.syncMedia()
	p.loadLyrics(tr)

	ask := p.quality
	online := p.settings.Online
	src := p.source
	key := aheadKey(tr.ID, ask, online)

	go func() {
		if src == nil {
			p.post(func() {
				if p.gen != gen {
					return
				}
				p.loading = false
				p.playing = false
				p.err = errNotConnected.Error()
			})
			return
		}
		var h *engine.TrackHandle
		var st *Stream
		var err error

		if claimed := eng.ClaimAhead(ctx, key); claimed != nil {
			h = claimed
			st = streamFromHandle(claimed)
		} else {
			st, err = src.Resolve(ctx, tr.ID, ask, online, tr.Storefront)
			if err == nil && st != nil {
				h, err = p.openStream(ctx, eng, tr, ask, key, st)
			}
		}
		if err != nil {
			p.post(func() {
				if p.gen != gen {
					return
				}
				p.loading = false
				p.playing = false
				p.err = friendlyError(err)
				p.syncMedia()
				if skipForward && p.at+1 < len(p.order) {
					p.loadAt(p.at+1, true, 0)
				}
			})
			return
		}

		// Preserve album loudness when playing an album in order.
		h.AlbumLoudness = tr.FromAlbum && !p.shuffle && st != nil && (st.AlbumGain != 0 || st.AlbumPeak != 0)
		p.post(func() {
			if p.gen != gen {
				h.Close()
				return
			}
			act, actErr := eng.Activate(h, engine.ActivationRequest{
				Position:   p.pending,
				Generation: int64(gen),
				Paused:     !p.playing,
			})
			if actErr != nil {
				h.Close()
				p.loading = false
				p.playing = false
				p.err = friendlyError(actErr)
				p.syncMedia()
				return
			}
			p.activation = act.Token
			p.info = st
			p.ready = true
			p.loading = false
			p.err = ""
			p.pending = 0
			p.announceTrack(tr)
			p.prefetchNext()
		})
	}()
}

func (p *Player) openStream(ctx context.Context, eng *engine.Engine, tr Track, ask, key string, st *Stream) (*engine.TrackHandle, error) {
	info := &engine.StreamInfo{
		URL:        st.URL,
		Type:       st.Type,
		Quality:    st.Quality,
		NoAtmos:    st.NoAtmos,
		BitRate:    st.BitRate,
		SampleRate: st.SampleRate,
		BitDepth:   st.BitDepth,
		Size:       st.Size,
		Peak:       st.Peak,
		Gain:       st.Gain,
		AlbumPeak:  st.AlbumPeak,
		AlbumGain:  st.AlbumGain,
	}
	// Only cache online streams; local downloaded files already live on disk.
	cacheQuality := ""
	if st.Source == "online" {
		cacheQuality = ask
	}
	return eng.OpenTrack(ctx, engine.TrackRequest{
		Key:              key,
		TrackID:          tr.ID,
		CacheID:          tr.ID,
		Quality:          cacheQuality,
		URL:              st.URL,
		ExpectedDuration: tr.Length(),
		Info:             info,
		Format: engine.Format{
			Codec:      st.Codec,
			SampleRate: st.SampleRate,
			BitDepth:   st.BitDepth,
		},
	})
}

func streamFromHandle(h *engine.TrackHandle) *Stream {
	if h == nil || h.Info == nil {
		return nil
	}
	src := "online"
	if strings.Contains(h.Info.URL, "source=local") {
		src = "local"
	}
	return &Stream{
		Source:     src,
		URL:        h.Info.URL,
		Type:       h.Info.Type,
		Quality:    h.Info.Quality,
		Codec:      h.Format.Codec,
		BitDepth:   h.Info.BitDepth,
		SampleRate: h.Info.SampleRate,
		BitRate:    h.Info.BitRate,
		Size:       h.Info.Size,
		NoAtmos:    h.Info.NoAtmos,
		Gain:       h.Info.Gain,
		Peak:       h.Info.Peak,
		AlbumGain:  h.Info.AlbumGain,
		AlbumPeak:  h.Info.AlbumPeak,
	}
}

func aheadKey(id, ask string, online bool) string {
	flag := "0"
	if online {
		flag = "1"
	}
	return id + "\x00" + ask + "\x00" + flag
}

func (p *Player) upNext() (Track, bool) {
	if p.at < 0 || p.at >= len(p.order) || p.repeat == RepeatOne {
		return Track{}, false
	}
	at := p.at + 1
	if at >= len(p.order) {
		if p.repeat != RepeatAll {
			return Track{}, false
		}
		at = 0
	}
	if at == p.at {
		return Track{}, false
	}
	return p.queue[p.order[at]], true
}

func (p *Player) prefetchNext() {
	if p.eng == nil || p.source == nil {
		return
	}
	next, ok := p.upNext()
	if !ok {
		p.eng.ClearAhead()
		return
	}
	ask := p.qualityAsk()
	online := p.settings.Online
	key := aheadKey(next.ID, ask, online)
	if p.eng.AheadKey() == key {
		return
	}
	src := p.source
	eng := p.eng
	eng.Prefetch(context.Background(), key, func(ctx context.Context) (*engine.TrackHandle, error) {
		st, err := src.Resolve(ctx, next.ID, ask, online, next.Storefront)
		if err != nil {
			return nil, err
		}
		return p.openStream(ctx, eng, next, ask, key, st)
	})
}

func (p *Player) onEnded() {
	if p.repeat == RepeatOne {
		if _, err := p.ensureEngine().Resume(); err == nil {
			p.playing = true
			p.syncMedia()
		}
		return
	}
	if p.at+1 >= len(p.order) && p.repeat == RepeatOff {
		p.playing = false
		p.syncMedia()
		return
	}
	p.Next()
}

func (p *Player) loadLyrics(tr Track) {
	if p.lyricsTrack == tr.ID && p.lyricsLoaded {
		return
	}
	p.lyrics = nil
	p.lyricsSynced = false
	p.lyricsLoaded = false
	p.lyricsTrack = tr.ID
	src := p.source
	if src == nil {
		p.lyricsLoaded = true
		return
	}
	lang := p.settings.LyricsLanguage
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := src.Lyrics(ctx, tr.ID, tr.Storefront, lang)
		p.post(func() {
			if p.lyricsTrack != tr.ID {
				return
			}
			p.lyricsLoaded = true
			if err == nil && res != nil {
				p.lyrics = res.Lines
				p.lyricsSynced = res.Synced
			}
		})
	}()
}

func (p *Player) syncMedia() {
	if !p.mediaHook {
		return
	}
	if p.track == nil {
		mygo.NowPlaying.Clear()
		return
	}
	state := mygo.PlaybackPaused
	if p.playing {
		state = mygo.PlaybackPlaying
	}
	mygo.NowPlaying.SetPlayback(state, p.Position())
}

func (p *Player) announceTrack(tr Track) {
	if !p.mediaHook {
		return
	}
	state := mygo.PlaybackPaused
	if p.playing {
		state = mygo.PlaybackPlaying
	}
	var art []byte
	if p.ArtworkBytes != nil && tr.ArtworkURL != "" {
		art = p.ArtworkBytes(tr.ArtworkURL)
	}
	mygo.NowPlaying.Set(mygo.NowPlayingInfo{
		Title:    tr.Name,
		Artist:   tr.Artist,
		Album:    tr.Album,
		Artwork:  art,
		Duration: p.Duration(),
		Position: p.Position(),
		State:    state,
		Commands: mygo.MediaPlay | mygo.MediaPause | mygo.MediaNext | mygo.MediaPrevious | mygo.MediaSeek,
	})
}

func friendlyError(err error) string {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Message != "" {
		return apiErr.Message
	}
	return err.Error()
}

// Read-only state accessors used by the UI.

func (p *Player) Current() *Track         { return p.track }
func (p *Player) Stream() *Stream         { return p.info }
func (p *Player) Queue() []Track          { return p.queue }
func (p *Player) PlayOrder() ([]int, int) { return p.order, p.at }
func (p *Player) Shuffle() bool           { return p.shuffle }
func (p *Player) Repeat() RepeatMode      { return p.repeat }
func (p *Player) Volume() float64         { return p.volume }
func (p *Player) Playing() bool           { return p.playing }
func (p *Player) Ready() bool             { return p.ready || p.fixture }
func (p *Player) Err() string             { return p.err }

func (p *Player) Loading() bool {
	if p.fixture {
		return false
	}
	if p.loading {
		return true
	}
	if p.eng != nil {
		return p.eng.State().Starved
	}
	return false
}

func (p *Player) Position() time.Duration {
	if p.fixture {
		return p.fixturePos
	}
	if !p.ready || p.eng == nil {
		return p.pending
	}
	return p.eng.State().Position
}

func (p *Player) Duration() time.Duration {
	if p.fixture && p.fixtureDur > 0 {
		return p.fixtureDur
	}
	if p.track == nil {
		return 0
	}
	if p.track.DurationMS > 0 {
		return p.track.Length()
	}
	if p.info != nil && p.info.DurationMS > 0 {
		return time.Duration(p.info.DurationMS) * time.Millisecond
	}
	if p.eng != nil {
		return p.eng.State().Duration
	}
	return 0
}

func (p *Player) Downloaded() (float64, bool) {
	if p.fixture {
		return 1, true
	}
	if p.eng == nil {
		return 0, false
	}
	return p.eng.Downloaded()
}

func (p *Player) Lyrics() ([]LyricLine, bool, bool) {
	return p.lyrics, p.lyricsSynced, p.lyricsLoaded
}

// ActiveLyricIndex returns the index of the lyric line active at pos, or -1.
func ActiveLyricIndex(lines []LyricLine, pos time.Duration) int {
	if len(lines) == 0 {
		return -1
	}
	ms := pos.Milliseconds()
	idx := -1
	for i, ln := range lines {
		if ln.AtMS <= ms {
			idx = i
		} else {
			break
		}
	}
	return idx
}

// SetFixture loads deterministic playback state for UI tests and screenshots
// without opening an audio output device.
func (p *Player) SetFixture(tracks []Track, at int, st *Stream, lines []LyricLine, synced bool, pos, dur time.Duration, playing bool) {
	p.Stop()
	p.fixture = true
	p.queue = append([]Track(nil), tracks...)
	p.order = make([]int, len(p.queue))
	for i := range p.order {
		p.order[i] = i
	}
	if at >= 0 && at < len(p.queue) {
		p.at = at
		tr := p.queue[at]
		p.track = &tr
		p.lyricsTrack = tr.ID
	} else {
		p.at = -1
		p.track = nil
	}
	p.info = st
	p.lyrics = lines
	p.lyricsSynced = synced
	p.lyricsLoaded = true
	p.fixturePos = pos
	p.fixtureDur = dur
	p.playing = playing
	p.ready = true
	p.loading = false
	p.err = ""
}
