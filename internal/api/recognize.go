package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/recognize"

	"amdl/internal/applemusic"
	"amdl/internal/browsernet"
)

const (
	recognizeTimeout             = 25 * time.Second
	recognizeMaxSigsBody         = 5
	recognizeFallbackParallelism = 4
)

type recognizeSignaturesRequest struct {
	Storefront string                       `json:"storefront,omitempty"`
	Signatures []recognize.EncodedSignature `json:"signatures"`
}

type recognizeResponse struct {
	Matched    bool            `json:"matched"`
	Storefront string          `json:"storefront,omitempty"`
	Match      recognize.Match `json:"match"`
	Song       *searchHit      `json:"song,omitempty"`
	Editions   []*searchHit    `json:"editions,omitempty"`
}

func (s *Server) recognizeSignatures(w http.ResponseWriter, r *http.Request) {
	var req recognizeSignaturesRequest
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	if len(req.Signatures) == 0 || len(req.Signatures) > recognizeMaxSigsBody {
		writeError(w, 400, CodeInvalidRequest, "signatures must contain between 1 and 5 entries")
		return
	}
	for _, sig := range req.Signatures {
		if _, err := recognize.DecodeURI(sig.URI); err != nil {
			writeError(w, 400, CodeInvalidRequest, "invalid Shazam signature URI")
			return
		}
	}
	s.finishRecognize(w, r, req.Storefront, req.Signatures)
}

func (s *Server) finishRecognize(w http.ResponseWriter, r *http.Request, requestedStorefront string, sigs []recognize.EncodedSignature) {
	ctx, cancel := context.WithTimeout(r.Context(), recognizeTimeout)
	defer cancel()

	var (
		match recognize.Match
		err   error
	)
	if s.recognizeFn != nil {
		match, err = s.recognizeFn(ctx, sigs)
	} else {
		match, err = s.newShazamClient().RecognizeBest(ctx, sigs)
	}
	if err != nil {
		switch {
		case errors.Is(err, recognize.ErrInvalidSignature):
			writeError(w, 400, CodeInvalidRequest, err.Error())
		case errors.Is(err, recognize.ErrRateLimited):
			writeError(w, 429, CodeUpstreamRateLimited, "Recognition service is rate-limiting requests; try again shortly")
		default:
			writeError(w, 502, CodeUpstreamError, err.Error())
		}
		return
	}

	sf, err := s.resolveStorefront(requestedStorefront)
	if err != nil {
		writeError(w, 400, CodeInvalidRequest, err.Error())
		return
	}
	resp := recognizeResponse{
		Matched:    match.Matched,
		Storefront: sf,
		Match:      match,
	}
	if !match.Matched {
		writeJSON(w, 200, resp)
		return
	}

	// Enrich with authoritative Apple Music catalog metadata for the active storefront.
	resolvedSF, hits := s.resolveRecognizedCatalogSongs(ctx, sf, match)
	if resolvedSF != "" {
		resp.Storefront = resolvedSF
	}
	if len(hits) > 0 {
		s.rememberRecognizedHitPreviews(resp.Storefront, hits)
		s.markAppleLibrary(ctx, resp.Storefront, applemusic.SearchSongs, hits, nil)
		s.markResources(ctx, hits)
		hits = rankRecognizedHits(hits, match)
		resp.Song = hits[0]
		if len(hits) > 1 {
			resp.Editions = hits[1:]
		}
	}
	writeJSON(w, 200, resp)
}

// rankRecognizedHits filters obvious dirty ISRC collisions (unrelated artist
// and title) while preserving localized CJK/Latin titles, then stably orders
// editions: downloaded/in-library first, then richer audio quality and Shazam's
// canonical ID, while preserving ampapi's non-compilation-before-compilation order.
func rankRecognizedHits(hits []*searchHit, m recognize.Match) []*searchHit {
	if len(hits) <= 1 {
		return hits
	}
	filtered := make([]*searchHit, 0, len(hits))
	for _, h := range hits {
		if h != nil && recognize.IsLikelyDirtyISRCCollision(h.ID, h.Name, h.ArtistName, m) {
			continue
		}
		filtered = append(filtered, h)
	}
	if len(filtered) == 0 {
		filtered = hits
	}
	type scored struct {
		hit    *searchHit
		owned  int
		covers int
		score  int
	}
	items := make([]scored, len(filtered))
	for i, h := range filtered {
		owned := 0
		if h.Resource != nil {
			owned += 2
		}
		if h.InAppleLibrary != nil && *h.InAppleLibrary {
			owned += 1
		}
		// Prefer editions whose authoritative duration actually covers the
		// matched offset (avoids picking e.g. a 90s TV-size edit when Shazam
		// matched past 90s). Unknown duration (0) is treated as neutral.
		covers := 1
		if m.OffsetSec > 0 && h.DurationMS > 0 && float64(h.DurationMS)/1000.0 < m.OffsetSec+1.0 {
			covers = 0
		}
		score := 0
		if m.AppleMusicID != "" && h.ID == m.AppleMusicID {
			score += 2
		}
		for _, trait := range h.AudioTraits {
			switch trait {
			case "hi-res-lossless":
				score += 3
			case "atmos":
				score += 2
			case "lossless":
				score += 1
			}
		}
		items[i] = scored{hit: h, owned: owned, covers: covers, score: score}
	}
	slices.SortStableFunc(items, func(a, b scored) int {
		if a.covers != b.covers {
			return b.covers - a.covers
		}
		if a.owned != b.owned {
			return b.owned - a.owned
		}
		if a.score != b.score {
			return b.score - a.score
		}
		return 0
	})
	out := make([]*searchHit, len(items))
	for i, it := range items {
		out[i] = it.hit
	}
	return out
}

// recognizeFallbackStorefronts returns the ordered fallback storefronts to try
// after primarySF misses: remaining served storefronts (active local accounts
// in position order, then ready remote wrapper regions sorted alphabetically),
// followed by "us" as a final read-only catalog fallback when not already listed.
func (s *Server) recognizeFallbackStorefronts(primarySF string) []string {
	primarySF = strings.ToLower(strings.TrimSpace(primarySF))
	seen := make(map[string]bool, 4)
	if primarySF != "" {
		seen[primarySF] = true
	}
	var out []string
	add := func(raw string) {
		sf := strings.ToLower(strings.TrimSpace(raw))
		if sf == "" || seen[sf] || !applemusic.ValidStorefront(sf) {
			return
		}
		seen[sf] = true
		out = append(out, sf)
	}
	if s.tokens != nil {
		for _, sf := range s.tokens.ServedRegions() {
			add(sf)
		}
	}
	add("us")
	return out
}

func (s *Server) lookupRecognizedStorefront(ctx context.Context, sf string, m recognize.Match) []*searchHit {
	if sf == "" || ctx.Err() != nil {
		return nil
	}
	var hits []*searchHit
	hasCanonical := false
	if m.ISRC != "" {
		if songs, err := s.catalog.SongsByISRC(ctx, sf, m.ISRC); err == nil && len(songs) > 0 {
			hits = make([]*searchHit, 0, len(songs)+1)
			for _, song := range songs {
				if m.AppleMusicID != "" && song.ID == m.AppleMusicID {
					hasCanonical = true
				}
				hits = append(hits, songHit(sf, song))
			}
		}
	}
	// Always merge Shazam's canonical Apple Music ID when SongsByISRC
	// omitted it (e.g. a Remastered Hi-Res edition issued under a new ISRC
	// while Shazam's track record still carries the original ISRC).
	if m.AppleMusicID != "" && !hasCanonical && ctx.Err() == nil {
		if song, err := s.catalog.SongMetadata(ctx, sf, m.AppleMusicID); err == nil && song.ID != "" {
			hits = append([]*searchHit{songHit(sf, song)}, hits...)
		}
	}
	return hits
}

func (s *Server) resolveRecognizedCatalogSongs(ctx context.Context, primarySF string, m recognize.Match) (string, []*searchHit) {
	if s.catalog == nil {
		return primarySF, nil
	}
	// Fast path: check the primary storefront alone so normal hits never spend
	// extra catalog quota on fallback storefronts.
	if hits := s.lookupRecognizedStorefront(ctx, primarySF, m); len(hits) > 0 {
		return primarySF, hits
	}
	fallbacks := s.recognizeFallbackStorefronts(primarySF)
	if len(fallbacks) == 0 || ctx.Err() != nil {
		return primarySF, nil
	}
	if len(fallbacks) == 1 {
		if hits := s.lookupRecognizedStorefront(ctx, fallbacks[0], m); len(hits) > 0 {
			return fallbacks[0], hits
		}
		return primarySF, nil
	}

	type fallbackResult struct {
		sf   string
		hits []*searchHit
	}
	n := len(fallbacks)
	results := make([]fallbackResult, n)
	done := make([]bool, n)
	cancels := make([]context.CancelFunc, n)

	var (
		mu      sync.Mutex
		nextIdx int
		bestIdx = n
		wg      sync.WaitGroup
	)
	workers := min(n, recognizeFallbackParallelism)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if nextIdx >= bestIdx || nextIdx >= n || ctx.Err() != nil {
					mu.Unlock()
					return
				}
				idx := nextIdx
				nextIdx++
				taskCtx, cancel := context.WithCancel(ctx)
				cancels[idx] = cancel
				mu.Unlock()

				hits := s.lookupRecognizedStorefront(taskCtx, fallbacks[idx], m)
				cancel()

				mu.Lock()
				done[idx] = true
				if len(hits) > 0 {
					results[idx] = fallbackResult{sf: fallbacks[idx], hits: hits}
					if idx < bestIdx {
						bestIdx = idx
						// Cancel any in-flight lower-priority storefronts while
						// letting higher-priority ones (< idx) finish.
						for j := idx + 1; j < nextIdx; j++ {
							if !done[j] && cancels[j] != nil {
								cancels[j]()
							}
						}
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	if bestIdx < n {
		return results[bestIdx].sf, results[bestIdx].hits
	}
	return primarySF, nil
}

func (s *Server) newShazamClient() *recognize.ShazamClient {
	rt := browsernet.ControlOrDefaultRoundTripper()
	if rawProxy := strings.TrimSpace(s.currentConfig().Catalog.Proxy); rawProxy != "" {
		if base, ok := rt.(*http.Transport); ok {
			if u, err := url.Parse(rawProxy); err == nil {
				cloned := base.Clone()
				cloned.Proxy = http.ProxyURL(u)
				rt = cloned
			}
		}
	}
	return recognize.NewShazamClient(&http.Client{
		Timeout:   15 * time.Second,
		Transport: rt,
	})
}
