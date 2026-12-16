package demo

import (
	_ "embed"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"net/http"
	"strconv"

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
	limit := int64(1 << 20)
	if _, ok := dst.(*ruleTextRequest); ok {
		limit = 6*outputrule.MaxBundleBytes + 1024 // worst-case \uXXXX JSON string escaping and framing
	}
	err := jsonv2.UnmarshalRead(http.MaxBytesReader(w, r.Body, limit), &raw)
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

type ruleTextRequest struct {
	Document *string `json:"document"`
}

func ruleText(w http.ResponseWriter, r *http.Request) *string {
	var req ruleTextRequest
	if !decodeDemoRuleBody(w, r, &req) {
		return nil
	}
	if req.Document == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "document is required")
		return nil
	}
	return req.Document
}

func (b *Backend) exportRules(w http.ResponseWriter, r *http.Request) {
	rules := b.rules.List().Rules
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(outputrule.ExportBundle(rules).JSON() + "\n"))
}

func (b *Backend) importRules(w http.ResponseWriter, r *http.Request) {
	document := ruleText(w, r)
	if document == nil {
		return
	}
	added, err := b.rules.ImportBundle(r.Context(), *document)
	if err != nil {
		writeDemoRuleError(w, "", err)
		return
	}
	b.mu.Lock()
	b.invalidate(domain.StateRules)
	b.mu.Unlock()
	writeJSON(w, http.StatusOK, outputrule.Listing{Rules: added})
}

func (b *Backend) checkRule(w http.ResponseWriter, r *http.Request) {
	document := ruleText(w, r)
	if document == nil {
		return
	}
	result, err := outputrule.CheckText(*document)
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
	base := b.previewSettings(&req)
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

func (b *Backend) previewSettings(req *outputrule.PreviewInput) []outputrule.Rule {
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
	return base
}

func (b *Backend) listRuleSamples(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	if q.Has("limit") && (err != nil || limit < 1) {
		writeError(w, http.StatusBadRequest, "invalid_request", "limit must be a positive integer")
		return
	}
	samples := demoRuleSamples(q.Get("album_id"), limit)
	writeJSON(w, http.StatusOK, outputrule.LibrarySamples{Samples: samples})
}

func (b *Backend) previewRulesLibrary(w http.ResponseWriter, r *http.Request) {
	var req outputrule.LibraryPreviewRequest
	if !decodeDemoRuleBody(w, r, &req) {
		return
	}
	if req.Limit < 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "limit cannot be negative")
		return
	}
	samples := demoRuleSamples(req.AlbumID, req.Limit)
	in := outputrule.PreviewInput{DraftRule: req.DraftRule, Isolated: req.Isolated}
	base := b.previewSettings(&in)
	result, err := outputrule.PreviewLibrary(base, in, samples)
	if err != nil {
		writeDemoRuleError(w, "", err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

//go:embed rule_samples.json
var demoRuleData []byte

var demoTracksForRules = func() []outputrule.Sample {
	var tracks []outputrule.Sample
	if err := jsonv2.Unmarshal(demoRuleData, &tracks, jsonv2.RejectUnknownMembers(true)); err != nil {
		panic("demo: decode rule samples: " + err.Error())
	}
	return tracks
}()

func demoRuleSamples(albumID string, limit int) []outputrule.LibrarySample {
	out := make([]outputrule.LibrarySample, 0, len(demoTracksForRules))
	for _, track := range demoTracksForRules {
		if albumID == "" || track.AlbumID == albumID {
			out = append(out, outputrule.NewLibrarySample(track))
			if len(out) == limit {
				break
			}
		}
	}
	return out
}
