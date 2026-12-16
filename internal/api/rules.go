package api

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"strings"

	"amdl/internal/domain"
	"amdl/internal/outputrule"
)

// RulesService manages ordered built-in processing rules in SQLite and keeps
// the live pipeline synchronized.
type RulesService interface {
	List() outputrule.Listing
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
	if !decodeJSONBody(w, r, &raw, false) {
		return false
	}
	if len(raw) == 0 || raw[0] != '{' {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "expected a rule request object")
		return false
	}
	if err := jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true)); err != nil {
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

func (s *Server) checkRule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Document *string `json:"document"`
	}
	if !decodeRuleBody(w, r, &req) {
		return
	}
	if req.Document == nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "document is required")
		return
	}
	result, err := outputrule.CheckDocument(*req.Document)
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
	var base []outputrule.Rule
	if !req.Isolated && s.rules != nil {
		base = s.rules.List().Rules
	}
	cfg := s.currentConfig().Download
	req.LibraryPathFormat = cfg.LibraryPathFormat
	req.DisabledTags = cfg.DisabledTags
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
