package demo

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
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
	w.Header().Add("Vary", "Accept-Language")
	writeJSON(w, http.StatusOK, outputrule.Catalog(r.Header.Get("Accept-Language")))
}

func decodeDemoRuleBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	var raw jsontext.Value
	err := jsonv2.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), &raw)
	if err == nil && raw.Kind() != '{' {
		err = errors.New("expected a rule request object")
	}
	if err == nil {
		err = jsonv2.Unmarshal(raw, dst, jsonv2.RejectUnknownMembers(true))
	}
	if err == nil {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", err.Error())
	} else {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
	}
	return false
}

func (b *Backend) putRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req outputrule.RulePatch
	if !decodeDemoRuleBody(w, r, &req) {
		return
	}
	rule, err := b.rules.Put(r.Context(), id, req)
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
	if !decodeDemoRuleBody(w, r, &req) {
		return
	}
	if req.IDs == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "ids is required")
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

func (b *Backend) checkRule(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Document *string `json:"document"`
	}
	if !decodeDemoRuleBody(w, r, &req) {
		return
	}
	if req.Document == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "document is required")
		return
	}
	result, err := outputrule.CheckDocument(*req.Document)
	if err != nil {
		writeDemoRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (b *Backend) previewRules(w http.ResponseWriter, r *http.Request) {
	var req outputrule.PreviewInput
	if !decodeDemoRuleBody(w, r, &req) {
		return
	}
	b.mu.Lock()
	download, _ := b.config["download"].(map[string]any)
	req.LibraryPathFormat, _ = download["library_path_format"].(string)
	tags, _ := download["disabled_tags"].([]any)
	for _, v := range tags {
		if key, ok := v.(string); ok {
			req.DisabledTags = append(req.DisabledTags, key)
		}
	}
	b.mu.Unlock()
	var base []outputrule.Rule
	if !req.Isolated {
		base = b.rules.List().Rules
	}
	res, err := outputrule.Preview(base, req)
	if err != nil {
		writeDemoRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeDemoRuleError(w http.ResponseWriter, id string, err error) {
	var invalid outputrule.InvalidError
	switch {
	case errors.Is(err, outputrule.ErrAlreadyExists):
		writeError(w, http.StatusConflict, "rule_already_exists", "processing rule already exists: "+id)
	case errors.Is(err, outputrule.ErrNotFound):
		writeError(w, http.StatusNotFound, "rule_not_found", "no processing rule has id "+id)
	case errors.As(err, &invalid):
		writeError(w, http.StatusUnprocessableEntity, "invalid_rule", invalid.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}
