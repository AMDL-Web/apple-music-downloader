package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/db"
	"amdl/internal/demo"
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
	if prev.AfterAlbumFolder != "library/Ado/Midnight" || prev.CollisionFolder != "library/Ado/Midnight [999]" || prev.AfterTags["DATE"] != "2026" {
		t.Fatalf("unexpected preview: %+v", prev)
	}

	// Delete + 404 on missing.
	doReq(http.MethodDelete, "/api/v1/rules/year-only", "", http.StatusOK)
	doReq(http.MethodDelete, "/api/v1/rules/missing", "", http.StatusNotFound)
}

func TestRuleEditorRoundTrip(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"server", "demo"} {
		t.Run(backend, func(t *testing.T) {
			t.Parallel()
			var c *client.Client
			var err error
			if backend == "server" {
				c, err = client.New(newHTTPServer(t, rulesServer(t)).URL)
			} else {
				c, err = client.NewWith(demo.Address, demo.New(time.Now).Transport())
			}
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			catalog, err := c.RuleCatalogDetails(ctx)
			if err != nil || !slices.Contains(catalog.ConditionFields, "artist_count") || !slices.Contains(catalog.ConditionOps, "gt") || !slices.Contains(catalog.TemplateFields, "artist_raw") {
				t.Fatalf("incomplete editor catalog: %+v, %v", catalog, err)
			}
			proc := "artist_separator"
			rule, err := c.PutRule(ctx, "credits", client.RuleWrite{
				Processor: &proc, Params: map[string]string{"separator": "; ", "targets": "artist", "apply_to": "tags"},
				Match: "any", Conditions: []outputrule.Condition{{Field: "artist_count", Op: "gt", Value: "1"}, {Field: "genre", Op: "eq", Value: "Rock"}},
				Actions: []outputrule.Action{{Processor: "write_tag", Params: map[string]string{"tag_key": "ORIGINALARTIST", "template": "{artist_raw}"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			sample := client.RulePreviewRequest{Artists: []string{"A", "B"}, Artist: "A & B", Genre: "Pop", DraftRule: &rule}
			preview, err := c.PreviewRules(ctx, sample)
			if err != nil || preview.Matched == nil || !*preview.Matched || preview.AfterTags["ARTIST"] != "A; B" || preview.AfterTags["ORIGINALARTIST"] != "A & B" {
				t.Fatalf("compound preview = %+v, %v", preview, err)
			}
			sample.Artists = []string{"A & B"}
			preview, err = c.PreviewRules(ctx, sample)
			if err != nil || preview.Matched == nil || *preview.Matched || len(preview.ChangedTags) > 0 {
				t.Fatalf("nonmatch preview = %+v, %v", preview, err)
			}
			// Live preview uses the saved path and tag preferences in both backends.
			settings := map[string]any{"download": map[string]any{
				"library_path_format": "Music/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}",
				"disabled_tags":       []string{"GENRE"},
			}}
			if _, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, settings); err != nil {
				t.Fatal(err)
			}
			sample.Artists = []string{"A", "B"}
			sample.Album = "Set"
			sample.Title = "Song"
			preview, err = c.PreviewRules(ctx, sample)
			if err != nil || preview.AfterAlbumFolder != "Music/Set" || !strings.Contains(preview.AfterTrackFile, "A & B - Song") || preview.AfterTags["GENRE"] != "" {
				t.Fatalf("preview ignored saved settings: %+v, %v", preview, err)
			}
			off := false
			rule, err = c.PutRule(ctx, "credits", client.RuleWrite{Enabled: &off})
			if err != nil || rule.Enabled || len(rule.Conditions) != 2 || len(rule.Actions) != 1 {
				t.Fatalf("toggle lost actions or conditions: %+v, %v", rule, err)
			}
			rule, err = c.PutRule(ctx, "credits", client.RuleWrite{Conditions: []outputrule.Condition{}, Actions: []outputrule.Action{}})
			if err != nil || len(rule.Conditions) != 0 || len(rule.Actions) != 0 || rule.Params["separator"] != "; " {
				t.Fatalf("clear optional arrays: %+v, %v", rule, err)
			}
		})
	}
}
