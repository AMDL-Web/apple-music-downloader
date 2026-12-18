//go:build !js

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playeripc"
)

const localQuality = "local"

var errNoAccount = errors.New("no active subscription account")

type streamOverride struct {
	song string
	sw   playeripc.StreamSwitch
}

// source implements the SDK's Session and AudioStore seams. Even a prepared
// successor probes the completed library before the online-only cache.
type source struct {
	*player.Cache
	ctx          context.Context
	scope        playback.Scope
	files        map[string][]string
	fileBitrates map[string]int
	bitrates     sync.Map // streamKey -> encoded bits/s, scoped to this queue
	base         string
	refresh      sync.Map
	override     atomic.Pointer[streamOverride]
}

func newSource(ctx context.Context, start playeripc.Start) *source {
	s := &source{
		ctx: ctx, scope: playback.Scope{AccountID: start.Scope}, base: start.Base,
		Cache: player.NewCache(start.Cache, start.CacheBytes()), files: start.Files, fileBitrates: start.FileBitrates,
	}
	return s
}

func (s *source) Scope() playback.Scope    { return s.scope }
func (s *source) Done() <-chan struct{}    { return s.ctx.Done() }
func (s *source) Ready() bool              { return s.ctx.Err() == nil }
func (s *source) HTTPClient() *http.Client { return http.DefaultClient }

// Refreshes are consumed by the same rendition, even when the user
// changes streaming quality while a previous request is still in flight.
type rendition struct {
	id, quality string
	policy      playback.QualityPolicy
}

func (s *source) Invalidate(req playback.Request) {
	s.refresh.Store(rendition{req.ID, req.Quality, req.Policy}, true)
}

func (s *source) Resolve(ctx context.Context, req playback.Request) (*playback.Stream, error) {
	if s.base == "" {
		return nil, errNoAccount
	}
	query := playeripc.StreamQuery(req)
	audioURL := s.base + "/audio/" + url.PathEscape(req.ID) + "?" + query.Encode()
	if _, refresh := s.refresh.LoadAndDelete(rendition{req.ID, req.Quality, req.Policy}); refresh {
		query.Set("refresh", "1")
	} else if req.Ahead {
		query.Set("ahead", "1")
	}
	u := s.base + "/resolve/" + url.PathEscape(req.ID) + "?" + query.Encode()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.HTTPClient().Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotAcceptable {
		return nil, playback.ErrQualityUnavailable
	}
	if res.StatusCode != http.StatusOK {
		return nil, playback.HTTPFailure(res)
	}
	var stream playback.Stream
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&stream); err != nil {
		return nil, err
	}
	stream.URL = audioURL
	return &stream, nil
}

// SignalPath identifies the active rendition but does not expose StreamInfo's
// encoded bitrate. Keep that fact at the two AudioStore entry points. A
// successor or a fallback can be prepared before the current track ends.
type streamKey struct{ song, quality string }

func (s *source) Download(ctx context.Context, id, ask string, info *player.StreamInfo, opts player.DownloadOptions) *player.Download {
	song := id[strings.LastIndexByte(id, '/')+1:]
	s.bitrates.Store(streamKey{song, info.Quality}, info.BitRate)
	return s.Cache.Download(ctx, id, ask, info, opts)
}

func (s *source) Lookup(id, ask string) (*player.Download, *player.StreamInfo, bool) {
	return s.lookup(id, ask, s.override.Load())
}

// Each staging request has its own selection. A superseding switch or
// same-song prefetch must not change which copy the decoder is opening.
type selectedStore struct {
	*source
	target playeripc.StreamSwitch
}

func (s *selectedStore) Lookup(id, ask string) (*player.Download, *player.StreamInfo, bool) {
	return s.lookup(id, ask, &streamOverride{song: id[strings.LastIndexByte(id, '/')+1:], sw: s.target})
}

func (s *source) lookup(id, ask string, ov *streamOverride) (*player.Download, *player.StreamInfo, bool) {
	// Only streaming caches are quality- and policy-specific. A download
	// from this queue's library takes precedence under every online policy,
	// unless the listener explicitly chose an online stream (or a specific
	// local copy) for the current song.
	song := id[strings.LastIndexByte(id, '/')+1:]
	skipLocal := false
	if ov != nil && ov.song == song {
		if ov.sw.Slot == playeripc.SlotLocal {
			if files := s.files[song]; ov.sw.LocalIndex >= 0 && ov.sw.LocalIndex < len(files) {
				path := files[ov.sw.LocalIndex]
				if dl, info := openLocal(path); dl != nil {
					info.Quality = localQuality + "/" + strconv.Itoa(ov.sw.LocalIndex)
					info.BitRate = s.fileBitrates[path]
					s.bitrates.Store(streamKey{song, info.Quality}, info.BitRate)
					return dl, info, true
				}
			}
		} else if playeripc.IsPlayableOnlineSlot(ov.sw.Slot) {
			skipLocal = true
		}
	}
	if !skipLocal {
		for i, path := range s.files[song] {
			if dl, info := openLocal(path); dl != nil {
				// SignalPath retains the quality key of this specific handle.
				// Keep a repeated song opening a different file independent.
				info.Quality = localQuality + "/" + strconv.Itoa(i)
				info.BitRate = s.fileBitrates[path]
				s.bitrates.Store(streamKey{song, info.Quality}, info.BitRate)
				return dl, info, true
			}
		}
	}
	dl, info, ok := s.Cache.Lookup(id, ask)
	if ok && info != nil {
		s.bitrates.Store(streamKey{song, info.Quality}, info.BitRate)
	}
	return dl, info, ok
}

func openLocal(path string) (*player.Download, *player.StreamInfo) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	info, err := player.ProbeFile(f, fi.Size())
	if err != nil {
		f.Close()
		return nil, nil
	}
	dl, err := player.CachedFile(f)
	if err != nil {
		f.Close()
		return nil, nil
	}
	return dl, info
}
