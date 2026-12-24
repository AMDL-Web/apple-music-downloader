package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/recognize"

	"amdl/internal/applemusic"
	"amdl/internal/browsernet"
)

const (
	recognizeTimeout     = 25 * time.Second
	recognizeMaxSigsBody = 5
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

func (s *Server) resolveRecognizedCatalogSongs(ctx context.Context, primarySF string, m recognize.Match) (string, []*searchHit) {
	if s.catalog == nil {
		return primarySF, nil
	}
	storefronts := []string{primarySF}
	if primarySF != "us" {
		storefronts = append(storefronts, "us")
	}

	for _, sf := range storefronts {
		if sf == "" {
			continue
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
		if m.AppleMusicID != "" && !hasCanonical {
			if song, err := s.catalog.SongMetadata(ctx, sf, m.AppleMusicID); err == nil && song.ID != "" {
				hits = append([]*searchHit{songHit(sf, song)}, hits...)
			}
		}
		if len(hits) > 0 {
			return sf, hits
		}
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
