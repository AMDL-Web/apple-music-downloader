package demo

import (
	"encoding/json"
	"errors"
	"net/http"

	"amdl/internal/domain"
	"amdl/internal/outputrule"
)

func newDemoRules() *outputrule.Manager {
	mgr, err := outputrule.NewManager(nil, nil)
	if err != nil {
		panic("demo: init rules manager: " + err.Error())
	}
	return mgr
}

func (b *Backend) listRules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, b.rules.List())
}

func (b *Backend) ruleCatalog(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"processors": outputrule.All})
}

func (b *Backend) putRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Name      *string           `json:"name"`
		Enabled   *bool             `json:"enabled"`
		Processor *string           `json:"processor"`
		Params    map[string]string `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	rule, err := b.rules.Put(r.Context(), id, outputrule.RulePatch{
		Name:      req.Name,
		Enabled:   req.Enabled,
		Processor: req.Processor,
		Params:    req.Params,
	})
	if err != nil {
		writeDemoRuleError(w, id, err)
		return
	}
	b.mu.Lock()
	b.invalidate(domain.StateRules)
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, rule)
}

func (b *Backend) deleteRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := b.rules.Delete(r.Context(), id); err != nil {
		writeDemoRuleError(w, id, err)
		return
	}
	b.mu.Lock()
	b.invalidate(domain.StateRules)
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (b *Backend) reorderRules(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	listing, err := b.rules.Reorder(r.Context(), req.IDs)
	if err != nil {
		writeDemoRuleError(w, "", err)
		return
	}
	b.mu.Lock()
	b.invalidate(domain.StateRules)
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, listing)
}

func (b *Backend) previewRules(w http.ResponseWriter, r *http.Request) {
	var req outputrule.PreviewInput
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	res, err := outputrule.Preview(b.rules.List().Rules, req)
	if err != nil {
		writeDemoRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeDemoRuleError(w http.ResponseWriter, id string, err error) {
	var invalid outputrule.InvalidError
	switch {
	case errors.Is(err, outputrule.ErrNotFound):
		writeError(w, http.StatusNotFound, "rule_not_found", "no processing rule has id "+id)
	case errors.As(err, &invalid):
		writeError(w, http.StatusUnprocessableEntity, "invalid_rule", invalid.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}
