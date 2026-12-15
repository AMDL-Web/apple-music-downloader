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
	"sync"

	"github.com/SyngUp/amcore-hiro-go/mp4"
	"github.com/SyngUp/amcore-hiro-go/playback"
	"github.com/SyngUp/amcore-hiro-go/player"

	"amdl/apps/desktop/internal/playeripc"
)

const localQuality = "local"

var errNoAccount = errors.New("no active subscription account")

// source implements the SDK's Session and AudioStore seams. Even a prepared
// successor probes the completed library before the online-only cache.
type source struct {
	*player.Cache
	ctx     context.Context
	scope   playback.Scope
	files   map[string][]string
	base    string
	refresh sync.Map
}

func newSource(ctx context.Context, start playeripc.Start) *source {
	s := &source{
		ctx: ctx, scope: playback.Scope{AccountID: start.Scope}, base: start.Base,
		Cache: player.NewCache(start.Cache, 512<<20), files: make(map[string][]string),
	}
	for id, paths := range start.Files {
		s.files[playback.ScopedID(s.scope.Key(), id)] = paths
	}
	return s
}

func (s *source) Scope() playback.Scope           { return s.scope }
func (s *source) Done() <-chan struct{}           { return s.ctx.Done() }
func (s *source) Ready() bool                     { return s.ctx.Err() == nil }
func (s *source) HTTPClient() *http.Client        { return http.DefaultClient }
func (s *source) Invalidate(req playback.Request) { s.refresh.Store(req.ID, true) }

func (s *source) Resolve(ctx context.Context, req playback.Request) (*playback.Stream, error) {
	if s.base == "" {
		return nil, errNoAccount
	}
	u := s.base + "/resolve/" + url.PathEscape(req.ID)
	if _, refresh := s.refresh.LoadAndDelete(req.ID); refresh {
		u += "?refresh=1"
	} else if req.Ahead {
		u += "?ahead=1"
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := s.HTTPClient().Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, playback.HTTPFailure(res)
	}
	var stream playback.Stream
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&stream); err != nil {
		return nil, err
	}
	stream.URL = s.base + "/audio/" + url.PathEscape(req.ID)
	return &stream, nil
}

func (s *source) Lookup(id, ask string) (*player.Download, *player.StreamInfo, bool) {
	for _, path := range s.files[id] {
		if dl, info := openLocal(path); dl != nil {
			return dl, info, true
		}
	}
	return s.Cache.Lookup(id, ask)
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
	header, err := mp4.ProbePlaybackHeader(f, fi.Size())
	if err != nil || (header.Codec != "alac" && header.Codec != "mp4a") {
		f.Close()
		return nil, nil
	}
	loudness, _ := mp4.ReadLoudnessAt(f, fi.Size())
	info := player.LoudnessInfo(&loudness)
	info.Size, info.Type, info.Quality = fi.Size(), "m4a", localQuality
	info.BitDepth, info.SampleRate = header.BitDepth, header.SampleRate
	dl, err := player.CachedFile(f)
	if err != nil {
		f.Close()
		return nil, nil
	}
	return dl, info
}
