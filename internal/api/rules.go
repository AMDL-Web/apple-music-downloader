package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/outputrule"
)

// RuleSampleStore is the read-only library surface used by rule previews.
type RuleSampleStore interface {
	ListRuleSamples(ctx context.Context, albumID string, limit int) ([]db.RuleSampleRow, error)
}

// RulesService manages ordered built-in processing rules in SQLite and keeps
// the live pipeline synchronized.
type RulesService interface {
	List() outputrule.Listing
	ImportBundle(ctx context.Context, text string) ([]outputrule.Rule, error)
	Put(ctx context.Context, id string, patch outputrule.RulePatch) (outputrule.Rule, error)
	Delete(ctx context.Context, id string) error
	Reorder(ctx context.Context, ids []string) (outputrule.Listing, error)
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	if s.rules == nil {
		writeJSON(w, http.StatusOK, outputrule.Listing{Rules: []outputrule.Rule{}})
		return
	}
	writeJSON(w, http.StatusOK, s.rules.List())
}

func (s *Server) listRuleCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept-Language")
	writeJSON(w, http.StatusOK, outputrule.Catalog(r.Header.Get("Accept-Language")))
}

func (s *Server) rulesEditor(w http.ResponseWriter) (RulesService, bool) {
	if s.rules == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "processing rules cannot be edited in this process")
		return nil, false
	}
	return s.rules, true
}

// Keep the API's body limits and framing, then reject duplicate or misspelled
// keys just like portable documents. In particular, never let a second
// create_only value silently turn an import into an overwrite.
func decodeRuleBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	var raw json.RawMessage
	limit := maxJSONBodyBytes
	if _, ok := dst.(*ruleTextRequest); ok {
		limit = 6*outputrule.MaxBundleBytes + 1024 // worst-case \uXXXX JSON string escaping and framing
	}
	if !decodeJSONBodyLimit(w, r, &raw, false, limit) {
		return false
	}
	if len(raw) == 0 || raw[0] != '{' {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "expected a rule request object")
		return false
	}
	if err := jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
		var invalid outputrule.InvalidError
		if errors.As(err, &invalid) {
			writeRuleError(w, "", invalid)
			return false
		}
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return false
	}
	return true
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.rulesEditor(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "rule id cannot be empty")
		return
	}
	var req outputrule.RulePatch
	if !decodeRuleBody(w, r, &req) {
		return
	}
	rule, err := ed.Put(r.Context(), id, req)
	if err != nil {
		writeRuleError(w, id, err)
		return
	}
	s.invalidate(domain.StateRules)
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.rulesEditor(w)
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "rule id cannot be empty")
		return
	}
	if err := ed.Delete(r.Context(), id); err != nil {
		writeRuleError(w, id, err)
		return
	}
	s.invalidate(domain.StateRules)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) reorderRules(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.rulesEditor(w)
	if !ok {
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if !decodeRuleBody(w, r, &req) {
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "ids is required")
		return
	}
	listing, err := ed.Reorder(r.Context(), req.IDs)
	if err != nil {
		writeRuleError(w, "", err)
		return
	}
	s.invalidate(domain.StateRules)
	writeJSON(w, http.StatusOK, listing)
}

type ruleTextRequest struct {
	Document *string `json:"document"`
}

func ruleText(w http.ResponseWriter, r *http.Request) *string {
	var req ruleTextRequest
	if !decodeRuleBody(w, r, &req) {
		return nil
	}
	if req.Document == nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "document is required")
		return nil
	}
	return req.Document
}

func (s *Server) exportRules(w http.ResponseWriter, r *http.Request) {
	var rules []outputrule.Rule
	if s.rules != nil {
		rules = s.rules.List().Rules
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(outputrule.ExportBundle(rules).JSON()))
}

func (s *Server) importRules(w http.ResponseWriter, r *http.Request) {
	ed, ok := s.rulesEditor(w)
	if !ok {
		return
	}
	document := ruleText(w, r)
	if document == nil {
		return
	}
	added, err := ed.ImportBundle(r.Context(), *document)
	if err != nil {
		writeRuleError(w, "", err)
		return
	}
	s.invalidate(domain.StateRules)
	writeJSON(w, http.StatusOK, outputrule.Listing{Rules: added})
}

func (s *Server) checkRule(w http.ResponseWriter, r *http.Request) {
	document := ruleText(w, r)
	if document == nil {
		return
	}
	result, err := outputrule.CheckText(*document)
	if err != nil {
		writeRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) previewRules(w http.ResponseWriter, r *http.Request) {
	var req outputrule.PreviewInput
	if !decodeRuleBody(w, r, &req) {
		return
	}
	base := s.previewSettings(&req)
	res, err := outputrule.Preview(base, req)
	if err != nil {
		writeRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeRuleError(w http.ResponseWriter, id string, err error) {
	var invalid outputrule.InvalidError
	switch {
	case errors.Is(err, outputrule.ErrAlreadyExists):
		writeError(w, http.StatusConflict, CodeRuleAlreadyExists, "processing rule already exists: "+id)
	case errors.Is(err, outputrule.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeRuleNotFound, "no processing rule has id "+id)
	case errors.As(err, &invalid):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidRule, invalid.Error())
	default:
		writeStoreError(w, "update processing rules", err)
	}
}

func (s *Server) previewSettings(req *outputrule.PreviewInput) []outputrule.Rule {
	var base []outputrule.Rule
	if !req.Isolated && s.rules != nil {
		base = s.rules.List().Rules
	}
	cfg := s.currentConfig().Download
	req.LibraryPathFormat = cfg.LibraryPathFormat
	req.DisabledTags = cfg.DisabledTags
	return base
}

func (s *Server) listRuleSamples(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	if q.Has("limit") && (err != nil || limit < 1) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "limit must be a positive integer")
		return
	}
	samples, err := s.ruleSamples(r.Context(), q.Get("album_id"), limit)
	if err != nil {
		writeStoreError(w, "list rule samples", err)
		return
	}
	writeJSON(w, http.StatusOK, outputrule.LibrarySamples{Samples: samples})
}

func (s *Server) previewRulesLibrary(w http.ResponseWriter, r *http.Request) {
	var req outputrule.LibraryPreviewRequest
	if !decodeRuleBody(w, r, &req) {
		return
	}
	if req.Limit < 0 {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "limit cannot be negative")
		return
	}
	samples, err := s.ruleSamples(r.Context(), req.AlbumID, req.Limit)
	if err != nil {
		writeStoreError(w, "list rule samples", err)
		return
	}
	in := outputrule.PreviewInput{DraftRule: req.DraftRule, Isolated: req.Isolated}
	base := s.previewSettings(&in)
	result, err := outputrule.PreviewLibrary(base, in, samples)
	if err != nil {
		writeRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) ruleSamples(ctx context.Context, albumID string, limit int) ([]outputrule.LibrarySample, error) {
	if s.ruleSampleStore == nil {
		return []outputrule.LibrarySample{}, nil
	}
	rows, err := s.ruleSampleStore.ListRuleSamples(ctx, albumID, limit)
	if err != nil {
		return nil, err
	}
	samples := make([]outputrule.LibrarySample, 0, len(rows))
	for _, row := range rows {
		samples = append(samples, outputrule.NewLibrarySample(outputrule.Sample{
			AlbumID: row.AlbumID, SongID: row.SongID,
			SongNumber: row.SongNumber, TrackNumber: row.TrackNumber, TrackCount: row.TrackCount,
			AlbumTrackCount: row.AlbumTrackCount, DiscNumber: row.DiscNumber, DiscCount: row.DiscCount,
			Title: row.Title, Artist: row.Artist, Album: row.Album, AlbumArtist: row.AlbumArtist,
			ReleaseDate: row.ReleaseDate, UPC: row.UPC, ISRC: row.ISRC,
			HasLyrics: row.HasLyrics, Codec: row.Codec,
			Quality: row.Quality, BitDepth: row.BitDepth, SampleRate: row.SampleRate,
		}))
	}
	return samples, nil
}
