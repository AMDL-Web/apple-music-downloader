package app

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"

	"amdl/apps/desktop/internal/listening"
	"amdl/internal/mvstream"
	"amdl/internal/playerrpc"
)

const (
	// Native and Wasm video sessions share the same 50ms subtitle cadence while
	// captions are active, relaxing to 150ms when captions are off.
	videoSubtitleTick    = 50 * time.Millisecond
	videoIdleTickDivisor = 3
)

func videoTickShouldPoll(subsActive bool, idleTick *uint8) bool {
	if subsActive {
		*idleTick = 0
		return true
	}
	*idleTick++
	return *idleTick%videoIdleTickDivisor == 0
}

func splitVideoTarget(target string) (quality, streamID string) {
	t := strings.TrimSpace(target)
	if t == "local" {
		return "local", "local"
	}
	if strings.HasPrefix(t, "hls:") || strings.HasPrefix(t, "classic:") {
		return "", t
	}
	return t, ""
}

func isHLSStreamOption(s mvstream.StreamOption) bool {
	return s.Protocol == "hls" || strings.HasPrefix(s.ID, "hls:")
}

func isLocalStreamOption(s mvstream.StreamOption) bool {
	return s.Protocol == "local" || s.ID == "local" || strings.HasPrefix(s.ID, "local:")
}

func isClassicStreamOption(s mvstream.StreamOption) bool {
	return s.Protocol == "classic" || strings.HasPrefix(s.ID, "classic:")
}

func mergeVideoStreams(existing, incoming []mvstream.StreamOption) []mvstream.StreamOption {
	if len(incoming) == 0 {
		return existing
	}
	incomingHasHLS := slices.ContainsFunc(incoming, isHLSStreamOption)
	seen := make(map[string]bool, len(incoming)+len(existing))
	for _, s := range incoming {
		if s.ID != "" {
			seen[s.ID] = true
		}
	}
	out := make([]mvstream.StreamOption, 0, len(existing)+len(incoming))
	// Keep already-discovered local options at the front when absent from incoming.
	for _, s := range existing {
		if isLocalStreamOption(s) && s.ID != "" && !seen[s.ID] {
			out = append(out, s)
			seen[s.ID] = true
		}
	}
	// Always adopt incoming options from the latest resolution/discovery.
	addedIncoming := make(map[string]bool, len(incoming))
	for _, s := range incoming {
		if s.ID == "" || addedIncoming[s.ID] {
			continue
		}
		addedIncoming[s.ID] = true
		out = append(out, s)
	}
	// Preserve still-valid non-local options by protocol:
	// - When incoming contains HLS items from the refreshed master playlist,
	//   drop all previous hls: entries so expired signed URIs are never retained.
	// - Preserve existing classic: entries (and existing hls: entries only when
	//   incoming did not resolve HLS, e.g. switching to local/classic).
	for _, s := range existing {
		if s.ID == "" || seen[s.ID] || isLocalStreamOption(s) {
			continue
		}
		if isHLSStreamOption(s) && incomingHasHLS {
			continue
		}
		if !isClassicStreamOption(s) && !isHLSStreamOption(s) {
			continue
		}
		out = append(out, s)
		seen[s.ID] = true
	}
	return out
}

// videoSubtitleSession is the platform-independent subtitle & WebVTT origin
// calibration state machine shared by native and Wasm video sessions.
type videoSubtitleSession struct {
	tracks         []playerrpc.VideoSubtitleOption
	localSubtitles []subtitles.Track
	liveCCCues     []subtitles.Cue
	mediaOrigin    *time.Duration
	webVTTRaw      map[string][]string
}

func (s *videoSubtitleSession) setTracks(tracks []playerrpc.VideoSubtitleOption) {
	s.tracks = tracks
}

func (s *videoSubtitleSession) setLocalTracks(tracks []subtitles.Track) []playerrpc.VideoSubtitleOption {
	s.localSubtitles = tracks
	opts := make([]playerrpc.VideoSubtitleOption, 0, len(tracks))
	for i, tr := range tracks {
		name := strings.TrimSpace(tr.Name)
		if name == "" {
			name = strings.ToUpper(strings.TrimSpace(tr.Language))
		}
		if name == "" {
			name = "Closed Captions"
		}
		if tr.Kind == subtitles.KindCLCP || tr.Kind == subtitles.KindCC {
			if !strings.Contains(strings.ToUpper(name), "CC") {
				name += " (CC)"
			}
		}
		opts = append(opts, playerrpc.VideoSubtitleOption{
			ID:       "local:" + strconv.Itoa(i),
			Language: tr.Language,
			Name:     name,
			Kind:     tr.Kind,
			Forced:   tr.Forced,
		})
	}
	s.tracks = opts
	return opts
}

// resolvePreservedActive keeps the active subtitle selection across quality or
// audio switches on the same MV (exact ID match, or CC fallback).
func (s *videoSubtitleSession) resolvePreservedActive(activeID string) (string, bool) {
	activeID = strings.TrimSpace(activeID)
	if activeID == "" {
		return "", false
	}
	for _, sub := range s.tracks {
		if sub.ID == activeID {
			return activeID, true
		}
	}
	if strings.HasPrefix(activeID, "cc:") {
		for _, sub := range s.tracks {
			if strings.HasPrefix(sub.ID, "cc:") {
				return sub.ID, true
			}
		}
	}
	return "", false
}

func (s *videoSubtitleSession) webVTTURI(id string) string {
	id = strings.TrimSpace(id)
	if !strings.HasPrefix(id, "vtt:") {
		return ""
	}
	for _, sub := range s.tracks {
		if sub.ID == id && strings.TrimSpace(sub.URI) != "" {
			return strings.TrimSpace(sub.URI)
		}
	}
	return strings.TrimSpace(strings.TrimPrefix(id, "vtt:"))
}

func (s *videoSubtitleSession) onLiveCaptions(cues []subtitles.Cue, activeID string) ([]subtitles.Cue, bool) {
	s.liveCCCues = cues
	if strings.HasPrefix(strings.TrimSpace(activeID), "cc:") {
		return cues, true
	}
	return nil, false
}

func (s *videoSubtitleSession) onMediaOrigin(origin time.Duration, activeID string) ([]subtitles.Cue, bool) {
	o := origin
	s.mediaOrigin = &o
	uri := s.webVTTURI(activeID)
	if uri == "" {
		return nil, false
	}
	raw, hit := s.webVTTRaw[uri]
	if !hit {
		return nil, false
	}
	return subtitles.MergeWebVTTSegmentsWithOptions(raw, subtitles.WebVTTOptions{MediaOrigin: s.mediaOrigin}), true
}

func (s *videoSubtitleSession) selectTrack(id string) (cues []subtitles.Cue, fetchURI string, ready bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, "", true
	}
	if idxStr, ok := strings.CutPrefix(id, "local:"); ok {
		if idx, err := strconv.Atoi(idxStr); err == nil && idx >= 0 && idx < len(s.localSubtitles) {
			return s.localSubtitles[idx].Cues, "", true
		}
		return nil, "", true
	}
	if strings.HasPrefix(id, "cc:") {
		return s.liveCCCues, "", true
	}
	if uri := s.webVTTURI(id); uri != "" {
		if raw, hit := s.webVTTRaw[uri]; hit {
			return subtitles.MergeWebVTTSegmentsWithOptions(raw, subtitles.WebVTTOptions{MediaOrigin: s.mediaOrigin}), "", true
		}
		return nil, uri, false
	}
	return nil, "", true
}

func (s *videoSubtitleSession) storeWebVTT(uri string, raw []string, activeID string) ([]subtitles.Cue, bool) {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return nil, false
	}
	if s.webVTTRaw == nil {
		s.webVTTRaw = make(map[string][]string)
	}
	s.webVTTRaw[uri] = raw
	if s.webVTTURI(activeID) == uri {
		return subtitles.MergeWebVTTSegmentsWithOptions(raw, subtitles.WebVTTOptions{MediaOrigin: s.mediaOrigin}), true
	}
	return nil, false
}

type activeVideoChoices struct {
	ctx         context.Context
	track       listening.Track
	resolved    listening.ResolvedVideo
	stillActive func() bool
}

type activeVideoSubtitles struct {
	ctx         context.Context
	subs        *videoSubtitleSession
	httpClient  *http.Client
	stillActive func() bool
}

func (a *App) loadVideoChoices() {
	if a.view == nil || a.view.Player == nil {
		return
	}
	lib := a.player.library
	p := a.view.Player
	vc, ok := a.activeVideoForChoices()
	if !ok || lib == nil || p.VideoChoicesLoading.Peek() {
		return
	}
	caps := a.videoCapabilities()
	ctx := vc.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	p.VideoChoicesLoading.Set(true)
	go func() {
		choices, streams, audioTracks, err := lib.VideoStreamChoicesWithCaps(ctx, vc.track, vc.resolved, caps)
		a.postNoSync(func() {
			if a.quitting || !vc.stillActive() || a.view == nil || a.view.Player == nil {
				return
			}
			p.VideoChoicesLoading.Set(false)
			if err != nil && a.log != nil {
				a.log.Warn("video sources unavailable", "video", vc.track.ID, "error", err)
			}
			if len(choices) > 0 {
				p.VideoQualities.Set(choices)
			}
			if len(streams) > 0 {
				p.VideoStreams.Set(mergeVideoStreams(p.VideoStreams.Peek(), streams))
			}
			if len(audioTracks) > 0 {
				p.VideoAudioTracks.Set(audioTracks)
			}
		})
	}()
}

func (a *App) applyPublishedVideoSubtitles(subs *videoSubtitleSession, tracks []playerrpc.VideoSubtitleOption) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	p := a.view.Player
	subs.setTracks(tracks)
	p.VideoSubtitles.Set(tracks)
	if activeSub := p.VideoSubtitleID.Peek(); activeSub != "" {
		if nextID, ok := subs.resolvePreservedActive(activeSub); ok {
			a.selectVideoSubtitle(nextID)
		} else {
			p.VideoSubtitleID.Set("")
			p.VideoSubtitleCues.Set(nil)
		}
	}
}

func (a *App) selectVideoSubtitle(id string) {
	if a.view == nil || a.view.Player == nil {
		return
	}
	p := a.view.Player
	id = strings.TrimSpace(id)
	p.VideoSubtitleID.Set(id)
	vs, ok := a.activeVideoForSubtitles()
	if id == "" || !ok || vs.subs == nil {
		p.VideoSubtitleCues.Set(nil)
		return
	}
	cues, fetchURI, ready := vs.subs.selectTrack(id)
	if ready {
		p.VideoSubtitleCues.Set(cues)
		return
	}
	if fetchURI == "" {
		p.VideoSubtitleCues.Set(nil)
		return
	}
	ctx := vs.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	hc := vs.httpClient
	go func() {
		raw, err := listening.FetchWebVTTSegments(ctx, hc, fetchURI)
		if err != nil || ctx.Err() != nil {
			return
		}
		a.postNoSync(func() {
			if a.quitting || !vs.stillActive() || a.view == nil || a.view.Player == nil {
				return
			}
			if cues, apply := vs.subs.storeWebVTT(fetchURI, raw, a.view.Player.VideoSubtitleID.Peek()); apply {
				a.view.Player.VideoSubtitleCues.Set(cues)
			}
		})
	}()
}
