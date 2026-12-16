package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"amdl/internal/db"
	"amdl/internal/outputrule"
)

type testDBRulesStore struct {
	s *db.Store
}

func (a testDBRulesStore) LoadOutputRules(ctx context.Context) ([]outputrule.StoredRule, error) {
	rows, err := a.s.LoadOutputRules(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]outputrule.StoredRule, len(rows))
	for i, r := range rows {
		out[i] = outputrule.StoredRule{ID: r.ID, Position: r.Position, RuleJSON: r.RuleJSON}
	}
	return out, nil
}

func (a testDBRulesStore) UpsertOutputRule(ctx context.Context, id string, ruleJSON []byte) error {
	return a.s.UpsertOutputRule(ctx, id, ruleJSON)
}

func (a testDBRulesStore) DeleteOutputRule(ctx context.Context, id string) (bool, error) {
	return a.s.DeleteOutputRule(ctx, id)
}

func (a testDBRulesStore) ReorderOutputRules(ctx context.Context, ids []string) error {
	return a.s.ReorderOutputRules(ctx, ids)
}

func rulesServer(t *testing.T) http.Handler {
	t.Helper()
	deps := fillDeps(t, Deps{})
	mgr, err := outputrule.NewManager(testDBRulesStore{s: deps.Store}, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	deps.Rules = mgr
	return newServer(t, deps).Routes()
}

func TestRulesRoutesAndContract(t *testing.T) {
	t.Parallel()
	h := rulesServer(t)

	doReq := func(method, path, body string, wantStatus int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := serve(t, h, req)
		if rec.Code != wantStatus {
			t.Fatalf("%s %s: status=%d, want %d; body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
		}
		return rec
	}

	// Empty list + catalog.
	rec := doReq(http.MethodGet, "/api/v1/rules", "", http.StatusOK)
	var list outputrule.Listing
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Rules) != 0 {
		t.Fatalf("GET /rules: %+v err=%v", list, err)
	}

	rec = doReq(http.MethodGet, "/api/v1/rules/catalog", "", http.StatusOK)
	var cat struct {
		Processors []outputrule.Processor `json:"processors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &cat); err != nil || len(cat.Processors) != len(outputrule.All) {
		t.Fatalf("GET /rules/catalog: len=%d err=%v", len(cat.Processors), err)
	}

	// Create two rules.
	doReq(http.MethodPut, "/api/v1/rules/strip-suffix", `{"processor":"strip_album_suffix","params":{"suffixes":"single,ep","apply_to":"both"}}`, http.StatusOK)
	doReq(http.MethodPut, "/api/v1/rules/year-only", `{"processor":"format_date_tag","params":{"format":"YYYY"}}`, http.StatusOK)

	// Invalid processor -> 422 invalid_rule.
	doReq(http.MethodPut, "/api/v1/rules/bad", `{"processor":"nope"}`, http.StatusUnprocessableEntity)
	// Reserved id -> 422 invalid_rule.
	doReq(http.MethodPut, "/api/v1/rules/catalog", `{"processor":"format_date_tag"}`, http.StatusUnprocessableEntity)

	// Reorder.
	rec = doReq(http.MethodPut, "/api/v1/rules/order", `{"ids":["year-only","strip-suffix"]}`, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Rules) != 2 || list.Rules[0].ID != "year-only" {
		t.Fatalf("PUT /rules/order: %+v err=%v", list, err)
	}

	// Preview.
	rec = doReq(http.MethodPost, "/api/v1/rules/preview", `{"album":"Midnight - Single","album_artist":"Ado","album_id":"999","release_date":"2026-04-12"}`, http.StatusOK)
	var prev outputrule.PreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if prev.AfterAlbumFolder != "Ado/Midnight" || prev.CollisionFolder != "Ado/Midnight [999]" || prev.AfterTags["DATE"] != "2026" {
		t.Fatalf("unexpected preview: %+v", prev)
	}

	// Delete + 404 on missing.
	doReq(http.MethodDelete, "/api/v1/rules/year-only", "", http.StatusOK)
	doReq(http.MethodDelete, "/api/v1/rules/missing", "", http.StatusNotFound)
}
