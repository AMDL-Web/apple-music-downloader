package api

import (
	"context"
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
	writeJSON(w, http.StatusOK, map[string]any{"processors": outputrule.All})
}

func (s *Server) rulesEditor(w http.ResponseWriter) (RulesService, bool) {
	if s.rules == nil {
		writeError(w, http.StatusServiceUnavailable, CodeFeatureUnavailable, "processing rules cannot be edited in this process")
		return nil, false
	}
	return s.rules, true
}

type ruleWrite struct {
	Name      *string           `json:"name"`
	Enabled   *bool             `json:"enabled"`
	Processor *string           `json:"processor"`
	Params    map[string]string `json:"params"`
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
	var req ruleWrite
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	rule, err := ed.Put(r.Context(), id, outputrule.RulePatch{
		Name:      req.Name,
		Enabled:   req.Enabled,
		Processor: req.Processor,
		Params:    req.Params,
	})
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
	if !decodeJSONBody(w, r, &req, true) {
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

func (s *Server) previewRules(w http.ResponseWriter, r *http.Request) {
	var req outputrule.PreviewInput
	if !decodeJSONBody(w, r, &req, true) {
		return
	}
	var base []outputrule.Rule
	if s.rules != nil {
		base = s.rules.List().Rules
	}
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
	case errors.Is(err, outputrule.ErrNotFound):
		writeError(w, http.StatusNotFound, CodeRuleNotFound, "no processing rule has id "+id)
	case errors.As(err, &invalid):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidRule, invalid.Error())
	default:
		writeStoreError(w, "update processing rules", err)
	}
}
