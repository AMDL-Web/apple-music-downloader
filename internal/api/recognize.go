package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"amdl/internal/applemusic"
	"amdl/internal/recognize"
)

const (
	recognizeTimeout     = 25 * time.Second
	recognizeMaxWindows  = 3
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

func (s *Server) recognizeFile(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, recognize.MaxAudioFileBytes+(1<<20))
	mr, err := r.MultipartReader()
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeError(w, 413, CodeRequestTooLarge, "audio clip exceeds 64 MiB limit")
			return
		}
		writeError(w, 400, CodeInvalidRequest, "expected multipart/form-data request")
		return
	}

	var (
		storefront string
		filename   string
		audioData  []byte
	)
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, 413, CodeRequestTooLarge, "audio clip exceeds 64 MiB limit")
				return
			}
			writeError(w, 400, CodeInvalidRequest, "failed to read multipart upload")
			return
		}
		name := part.FormName()
		switch name {
		case "storefront":
			b, _ := io.ReadAll(io.LimitReader(part, 32))
			storefront = strings.TrimSpace(string(b))
		case "file":
			filename = part.FileName()
			b, readErr := io.ReadAll(io.LimitReader(part, recognize.MaxAudioFileBytes+1))
			part.Close()
			if readErr != nil {
				var maxErr *http.MaxBytesError
				if errors.As(readErr, &maxErr) {
					writeError(w, 413, CodeRequestTooLarge, "audio clip exceeds 64 MiB limit")
					return
				}
				writeError(w, 400, CodeInvalidRequest, "failed to read audio file")
				return
			}
			if len(b) > recognize.MaxAudioFileBytes {
				writeError(w, 413, CodeRequestTooLarge, "audio clip exceeds 64 MiB limit")
				return
			}
			audioData = b
			continue
		}
		part.Close()
	}

	if len(audioData) == 0 {
		writeError(w, 400, CodeInvalidRequest, "file field is required")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), recognizeTimeout)
	defer cancel()

	pcm, err := recognize.DecodeTo16kMono(ctx, filename, audioData)
	if err != nil {
		writeError(w, 400, CodeInvalidRequest, err.Error())
		return
	}
	wins, err := recognize.SelectWindows(pcm, recognizeMaxWindows)
	if err != nil {
		writeError(w, 400, CodeInvalidRequest, err.Error())
		return
	}
	sigs := make([]recognize.EncodedSignature, 0, len(wins))
	for _, wnd := range wins {
		sig := recognize.Generate(wnd.Samples)
		uri, err := sig.EncodeURI()
		if err != nil {
			writeError(w, 500, CodeInternalError, "failed to encode audio signature")
			return
		}
		sigs = append(sigs, recognize.EncodedSignature{
			URI:      uri,
			SampleMS: sig.DurationMS(),
			StartSec: wnd.StartSec,
		})
	}
	s.finishRecognize(w, r, storefront, sigs)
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
		if isLikelyDirtyISRCCollision(h, m) {
			continue
		}
		filtered = append(filtered, h)
	}
	if len(filtered) == 0 {
		filtered = hits
	}
	// Stable sort preserves upstream non-compilation vs compilation order on ties.
	type scored struct {
		hit   *searchHit
		owned int
		score int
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
		items[i] = scored{hit: h, owned: owned, score: score}
	}
	slices.SortStableFunc(items, func(a, b scored) int {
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

func isLikelyDirtyISRCCollision(h *searchHit, m recognize.Match) bool {
	if h == nil || (m.AppleMusicID != "" && h.ID == m.AppleMusicID) {
		return false
	}
	if strings.TrimSpace(m.Artist) == "" || strings.TrimSpace(m.Title) == "" {
		return false
	}
	// If either artist or title shares any normalized token (handling localized
	// titles where artist matches, or artist aliases where title matches), keep it.
	if hasTokenOverlap(h.ArtistName, m.Artist) || hasTokenOverlap(h.Name, m.Title) {
		return false
	}
	// When both scripts are non-Latin vs Latin (e.g. Japanese artist vs romanized),
	// avoid dropping a legitimate localized entry.
	if hasNonLatin(h.ArtistName) != hasNonLatin(m.Artist) {
		return false
	}
	return true
}

func hasTokenOverlap(a, b string) bool {
	ta := normalizeTokens(a)
	tb := normalizeTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(ta))
	for _, tok := range ta {
		set[tok] = struct{}{}
	}
	for _, tok := range tb {
		if _, ok := set[tok]; ok {
			return true
		}
	}
	return false
}

func normalizeTokens(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func hasNonLatin(s string) bool {
	for _, r := range s {
		if r > 0x024F && unicode.IsLetter(r) {
			return true
		}
	}
	return false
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
		if m.ISRC != "" {
			if songs, err := s.catalog.SongsByISRC(ctx, sf, m.ISRC); err == nil && len(songs) > 0 {
				hits := make([]*searchHit, 0, len(songs))
				for _, song := range songs {
					hits = append(hits, songHit(sf, song))
				}
				return sf, hits
			}
		}
		if m.AppleMusicID != "" {
			if song, err := s.catalog.SongMetadata(ctx, sf, m.AppleMusicID); err == nil && song.ID != "" {
				return sf, []*searchHit{songHit(sf, song)}
			}
		}
	}
	return primarySF, nil
}

func (s *Server) newShazamClient() *recognize.ShazamClient {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if rawProxy := strings.TrimSpace(s.currentConfig().Catalog.Proxy); rawProxy != "" {
		if u, err := url.Parse(rawProxy); err == nil {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	return recognize.NewShazamClient(&http.Client{
		Timeout:   15 * time.Second,
		Transport: tr,
	})
}
