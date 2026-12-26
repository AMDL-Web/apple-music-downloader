package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/db"
	"amdl/internal/demo"
	"amdl/internal/domain"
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

func (a testDBRulesStore) UpsertOutputRules(ctx context.Context, entries []outputrule.StoredRule) error {
	rows := make([]db.OutputRuleRow, len(entries))
	for i, e := range entries {
		rows[i] = db.OutputRuleRow{ID: e.ID, Position: e.Position, RuleJSON: e.RuleJSON}
	}
	return a.s.UpsertOutputRules(ctx, rows)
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
	seedRuleSamples(t, deps.Store)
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
	doReq(http.MethodPut, "/api/v1/rules/strip-suffix", `{"actions":[{"processor":"text_replace","params":{"field":"album","match_mode":"regex","pattern":"( - (Single|EP))+$","replacement":"","apply_to":"both"}}]}`, http.StatusOK)
	doReq(http.MethodPut, "/api/v1/rules/year-only", `{"actions":[{"processor":"text_replace","params":{"field":"tag","tag_key":"DATE","match_mode":"regex","pattern":"(?s)^\\s*([0-9]{4}).*$","replacement":"$1","on_empty":"original"}}]}`, http.StatusOK)

	// Unknown or retired pre-release processor -> 422 invalid_rule.
	doReq(http.MethodPut, "/api/v1/rules/bad", `{"actions":[{"processor":"nope"}]}`, http.StatusUnprocessableEntity)
	doReq(http.MethodPut, "/api/v1/rules/bad", `{"actions":[{"processor":"format_date_tag","params":{"format":"YYYY"}}]}`, http.StatusUnprocessableEntity)
	doReq(http.MethodPut, "/api/v1/rules/bad", `{"actions":[{"processor":"write_tag","params":{"tag_key":"ORIGINALALBUM","template":"{album_raw}"}}]}`, http.StatusUnprocessableEntity)
	// Reserved ids -> 422 invalid_rule (PUT /rules/order routes to reorderRules).
	for _, reserved := range []string{"catalog", "check", "preview", "import", "export", "samples"} {
		doReq(http.MethodPut, "/api/v1/rules/"+reserved, `{"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`, http.StatusUnprocessableEntity)
	}

	// Reject old request shapes, extra keys and trailing JSON.
	doReq(http.MethodPut, "/api/v1/rules/bad", `{"processor":"remove_tag"}`, http.StatusBadRequest)
	for _, body := range []string{
		`{}`, `null`, `{"document":null}`, `{"document":{}}`, `{"document":"{}","save":true}`,
		`{"document":"{}"} {}`, `{"Document":"{}"}`, `{"document":"{}","document":"{}"}`,
	} {
		doReq(http.MethodPost, "/api/v1/rules/check", body, http.StatusBadRequest)
	}
	doReq(http.MethodPost, "/api/v1/rules/check", `{"document":"{}"}`, http.StatusUnprocessableEntity)

	// A duplicate key must never cancel the caller's overwrite protection.
	doReq(http.MethodPut, "/api/v1/rules/year-only", `{"create_only":true,"create_only":false,"enabled":false}`, http.StatusBadRequest)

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

func TestRuleCatalogNegotiatesOnlyThePrompt(t *testing.T) {
	t.Parallel()
	h := rulesServer(t)
	get := func(header string) client.RuleCatalogResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/rules/catalog", nil)
		if header != "" {
			req.Header.Set("Accept-Language", header)
		}
		r := serve(t, h, req)
		var catalog client.RuleCatalogResponse
		if r.Code != http.StatusOK || !slices.Contains(r.Header().Values("Vary"), "Accept-Language") {
			t.Fatalf("catalog %q: %d, Vary %v", header, r.Code, r.Header().Values("Vary"))
		}
		if err := json.Unmarshal(r.Body.Bytes(), &catalog); err != nil {
			t.Fatal(err)
		}
		return catalog
	}
	base := get("")
	for header, want := range map[string]string{
		"en-US": "en", "fr-FR": "en", "zh-CN": "zh-Hans", "zh-TW": "zh-Hant", "zh-HK": "zh-Hant",
		"zh-Hans-TW": "zh-Hans", "zh;q=0.2, ja-JP;q=0.9": "ja", "ja;q=0": "en",
	} {
		got := get(header)
		if got.AIGuide != outputrule.AgentPrompt(want) {
			t.Errorf("language preference %q did not select %s", header, want)
		}
		got.AIGuide = base.AIGuide
		if !reflect.DeepEqual(got, base) {
			t.Errorf("language preference %q changed the rule vocabulary or schema", header)
		}
	}
}

func testRuleBackends(t *testing.T, test func(*testing.T, *client.Client)) {
	t.Helper()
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
			test(t, c)
		})
	}
}

func TestRuleEditorRoundTrip(t *testing.T) {
	t.Parallel()
	testRuleBackends(t, func(t *testing.T, c *client.Client) {
		ctx := t.Context()
		catalog, err := c.RuleCatalogDetails(ctx)
		if err != nil || !slices.Contains(catalog.ConditionFields, "artist_count") || !slices.Contains(catalog.ConditionOps, "gt") || !slices.Contains(catalog.TemplateFields, "artist_raw") {
			t.Fatalf("incomplete editor catalog: %+v, %v", catalog, err)
		}
		if catalog.GuideURL == "" || len(catalog.Schema) == 0 || len(catalog.Presets) == 0 {
			t.Fatal("missing rule document guide, schema or presets")
		}
		if !strings.HasSuffix(catalog.AIGuide, catalog.GuideURL) || strings.Count(catalog.AIGuide, catalog.GuideURL) != 1 || strings.Contains(catalog.AIGuide, "```") {
			t.Fatal("catalog must return an agent prompt with one guide link, without the full manual")
		}
		for _, preset := range catalog.Presets {
			report, err := c.CheckRule(ctx, preset.Document.JSON())
			if err != nil || report.Verified || len(report.Results) != 0 {
				t.Fatalf("preset %s must be valid but unverified: %+v, %v", preset.ID, report, err)
			}
		}
		rule, err := c.PutRule(ctx, "credits", client.RuleWrite{
			Match: "any", Conditions: []outputrule.Condition{{Field: "artist_count", Op: "gt", Value: "1"}, {Field: "genre", Op: "eq", Value: "Rock"}},
			Actions: []outputrule.Action{
				{Processor: "join", Params: map[string]string{"separator": "; ", "targets": "artist", "apply_to": "tags"}},
				{Processor: "set", Params: map[string]string{"field": "tag", "tag_key": "ORIGINALARTIST", "template": "{artist_raw}"}},
			},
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
		sample.Isolated = true
		sample.ReleaseDate = "2024-05-01"
		sample.DraftRule = &client.Rule{
			Enabled: true,
			Actions: []outputrule.Action{{Processor: outputrule.ProcessorTextReplace, Params: map[string]string{
				"field": "tag", "tag_key": "DATE", "match_mode": "regex", "pattern": `(?s)^\s*([0-9]{4}).*$`, "replacement": "$1", "on_empty": "original",
			}}},
		}
		preview, err = c.PreviewRules(ctx, sample)
		if err != nil || preview.AfterAlbumFolder != "Music/Set" || preview.AfterTags["GENRE"] != "" || preview.AfterTags["DATE"] != "2024" || preview.AfterTags["ARTIST"] != "A & B" || preview.AfterTags["ORIGINALARTIST"] != "" {
			t.Fatalf("isolated preview applied saved rules or lost settings: %+v, %v", preview, err)
		}
		off := false
		rule, err = c.PutRule(ctx, "credits", client.RuleWrite{Enabled: &off})
		if err != nil || rule.Enabled || len(rule.Conditions) != 2 || len(rule.Actions) != 2 {
			t.Fatalf("toggle lost actions or conditions: %+v, %v", rule, err)
		}
		rule, err = c.PutRule(ctx, "credits", client.RuleWrite{Conditions: []outputrule.Condition{}, Actions: rule.Actions[:1]})
		if err != nil || len(rule.Conditions) != 0 || len(rule.Actions) != 1 || rule.Actions[0].Params["separator"] != "; " {
			t.Fatalf("clear optional arrays: %+v, %v", rule, err)
		}
		if _, err := c.PutRule(ctx, "credits", client.RuleWrite{Actions: []outputrule.Action{}}); client.ErrorCode(err) != "invalid_rule" {
			t.Fatalf("accepted empty actions: %v", err)
		}
	})
}

func TestRuleDocumentCheckAndImport(t *testing.T) {
	t.Parallel()
	testRuleBackends(t, func(t *testing.T, c *client.Client) {
		ctx := t.Context()
		doc := `{"version":1,"name":"Year","actions":[{"processor":"text_replace","params":{"field":"tag","tag_key":"DATE","match_mode":"regex","pattern":"(?s)^\\s*([0-9]{4}).*$","replacement":"$1","on_empty":"original"}}],"tests":[{"name":"year","input":{"release_date":"2020-01-01"},"expect":{"matched":true,"tags":{"DATE":"2020","ORIGINALALBUM":null}}}]}`
		bad := strings.Replace(doc, `"DATE":"2020"`, `"DATE":"2021"`, 1)
		if _, err := c.CheckRule(ctx, strings.Replace(doc, "expect", "expext", 1)); client.ErrorCode(err) != "invalid_rule" {
			t.Fatalf("unknown property: %v", err)
		}
		failed, err := c.CheckRule(ctx, bad)
		if err != nil || failed.Verified || len(failed.Results) != 1 || failed.Results[0].Passed || !slices.Equal(failed.Results[0].Differences, []outputrule.Difference{{Field: "tags/DATE", Expected: "2021", Actual: "2020"}}) {
			t.Fatalf("expected a repairable mismatch: %+v, %v", failed, err)
		}
		checked, err := c.CheckRule(ctx, "```json\n"+doc+"\n```")
		if err != nil || checked.Kind != "rule" || checked.Document == nil || checked.Bundle != nil || !checked.Verified || len(checked.Results) != 1 || checked.Results[0].Actual.AfterTags["DATE"] != "2020" {
			t.Fatalf("check: %+v, %v", checked, err)
		}
		for _, raw := range []string{bad, doc, `{"version":1,"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}`} {
			local, err := outputrule.CheckText(raw)
			if err != nil {
				t.Fatal(err)
			}
			remote, err := c.CheckRule(ctx, raw)
			if err != nil || !reflect.DeepEqual(&local, remote) {
				t.Fatalf("offline and served reports disagree: %v\n%+v\n%+v", err, local, remote)
			}
		}
		if list, err := c.Rules(ctx); err != nil || len(list.Rules) != 0 {
			t.Fatalf("check mutated rules: %+v, %v", list, err)
		}
		save := client.RuleWrite{Document: &doc, CreateOnly: true}
		rule, err := c.PutRule(ctx, "year", save)
		if err != nil || rule.Document().JSON() != checked.Document.JSON() {
			t.Fatalf("import: %+v, %v", rule, err)
		}
		if _, err := c.PutRule(ctx, "year", save); client.ErrorCode(err) != "rule_already_exists" {
			t.Fatalf("expected conflict: %v", err)
		}
		for _, patch := range []client.RuleWrite{{Document: &bad}, {Document: &doc, Tests: []outputrule.TestCase{}}} {
			if _, err := c.PutRule(ctx, "year", patch); client.ErrorCode(err) != "invalid_rule" {
				t.Fatalf("expected invalid_rule: %v", err)
			}
		}
		list, err := c.Rules(ctx)
		if err != nil || len(list.Rules) != 1 || list.Rules[0].Document().JSON() != checked.Document.JSON() {
			t.Fatalf("failed imports changed rules: %+v, %v", list, err)
		}
		off := false
		rule, err = c.PutRule(ctx, "year", client.RuleWrite{Enabled: &off})
		if err != nil || rule.Enabled || len(rule.Tests) != 1 {
			t.Fatalf("toggle lost tests: %+v, %v", rule, err)
		}
		rule, err = c.PutRule(ctx, "year", client.RuleWrite{Tests: []outputrule.TestCase{}})
		if err != nil || len(rule.Tests) != 0 || rule.Enabled {
			t.Fatalf("clear tests: %+v, %v", rule, err)
		}
	})
}

func TestRuleBundleRoundTrip(t *testing.T) {
	t.Parallel()
	testRuleBackends(t, func(t *testing.T, c *client.Client) {
		ctx := t.Context()
		const doc = `{"version":1,"name":"Import","actions":[{"processor":"remove_tag","params":{"tag_key":"GENRE"}}]}`
		bundle := `{"version":1,"rules":[` + doc + "," + doc + `],"tests":[{"input":{"genre":"Jazz"},"expect":{"tags":{"GENRE":null}}}]}`
		bad := strings.Replace(bundle, `"GENRE":null`, `"GENRE":"Rock"`, 1)
		if _, err := c.ImportRules(ctx, bad); client.ErrorCode(err) != "invalid_rule" {
			t.Fatalf("import of failed test: %v", err)
		}
		if _, err := c.ImportRules(ctx, `{"version":1,"rules":[]}`); client.ErrorCode(err) != "invalid_rule" {
			t.Fatalf("empty bundle: %v", err)
		}
		if got, err := c.ExportRules(ctx); err != nil || got.Version != 1 || got.Rules == nil || len(got.Rules) != 0 {
			t.Fatalf("failed imports persisted: %+v %v", got, err)
		}
		// The escaped request envelope exceeds 1 MiB. The decoded text fits exactly.
		text := "```json\n" + bundle + "\n```"
		text += strings.Repeat(" ", outputrule.MaxBundleBytes-len(text))
		got, err := c.CheckRule(ctx, text)
		if err != nil || got.Kind != "bundle" || got.Bundle == nil || got.Document != nil || len(got.Rules) != 2 || len(got.Results) != 1 || !got.Verified {
			t.Fatalf("bundle check: %+v %v", got, err)
		}
		added, err := c.ImportRules(ctx, text)
		if err != nil || len(added.Rules) != 2 || added.Rules[0].ID != "import-2" || added.Rules[1].ID != "import-3" || !added.Rules[0].Enabled {
			t.Fatalf("bundle import: %+v %v", added, err)
		}
		single, err := c.ImportRules(ctx, doc)
		if err != nil || len(single.Rules) != 1 || single.Rules[0].ID != "import-4" {
			t.Fatalf("single import: %+v %v", single, err)
		}
		exported, err := c.ExportRules(ctx)
		if err != nil || len(exported.Rules) != 3 || exported.Rules[0].JSON() != added.Rules[0].Document().JSON() || len(exported.Tests) != 0 {
			t.Fatalf("export: %+v %v", exported, err)
		}
		// A valid 4-rule bundle (~400 KiB, each rule <128 KiB) with heavy '&' content that 6x-expands under HTML-escaped JSON must not hit 413.
		ampRule := `{"version":1,"name":"Amp","actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}],"tests":[{"name":"amp","input":{"title":"` + strings.Repeat("&", 100000) + `"},"expect":{"tags":{"COMPOSER":null}}}]}`
		ampDoc := `{"version":1,"rules":[` + strings.Join([]string{ampRule, ampRule, ampRule, ampRule}, ",") + `]}`
		if ampRes, err := c.CheckRule(ctx, ampDoc); err != nil || ampRes.Kind != "bundle" || !ampRes.Verified {
			t.Fatalf("heavy-escape bundle check failed: %+v err=%v", ampRes, err)
		}
		// Even when a third-party JSON encoder escapes every '&' as \u0026 (~2.34 MB envelope), the server accepts it.
		escapedEnvelope, err := json.Marshal(map[string]string{"document": ampDoc})
		if err != nil {
			t.Fatal(err)
		}
		if len(escapedEnvelope) <= 2*outputrule.MaxBundleBytes {
			t.Fatalf("test setup: expected >2 MiB escaped envelope, got %d bytes", len(escapedEnvelope))
		}
		if _, err := c.Call(ctx, http.MethodPost, "/api/v1/rules/check", nil, json.RawMessage(escapedEnvelope)); err != nil {
			t.Fatalf("HTML-escaped 1 MiB bundle failed: %v", err)
		}
		// Importing & exporting that '&'-heavy bundle over HTTP must return raw
		// unescaped JSON (<= 1 MiB) that CheckText accepts verbatim.
		if _, err := c.ImportRules(ctx, ampDoc); err != nil {
			t.Fatalf("import '&'-heavy bundle: %v", err)
		}
		rawExport, err := c.Call(ctx, http.MethodGet, "/api/v1/rules/export", nil, nil)
		if err != nil {
			t.Fatalf("raw HTTP export: %v", err)
		}
		if len(rawExport) > outputrule.MaxBundleBytes {
			t.Fatalf("HTTP export bloated past 1 MiB (%d bytes)", len(rawExport))
		}
		if strings.HasSuffix(string(rawExport), "\n") {
			t.Fatal("HTTP export must not append trailing newline past exact 1 MiB bound")
		}
		if res, err := outputrule.CheckText(string(rawExport)); err != nil || res.Kind != "bundle" || len(res.Rules) != 7 {
			t.Fatalf("raw HTTP export failed CheckText: %+v err=%v", res, err)
		}
	})
}

func TestRuleLibraryPreview(t *testing.T) {
	t.Parallel()
	testRuleBackends(t, func(t *testing.T, c *client.Client) {
		ctx := t.Context()
		all, err := c.RuleSamples(ctx, "", 0)
		if err != nil || all.Samples == nil || len(all.Samples) != 4 {
			t.Fatalf("samples: %+v %v", all, err)
		}
		first := all.Samples[0]
		one, err := c.RuleSamples(ctx, first.AlbumID, 1)
		if err != nil || len(one.Samples) != 1 || !reflect.DeepEqual(one.Samples[0], first) || first.Sample.SongID != first.SongID || first.Sample.AlbumID != first.AlbumID {
			t.Fatalf("filtered: %+v %v", one, err)
		}
		settings := map[string]any{"download": map[string]any{"library_path_format": "Music/{AlbumName}/{SongNumber:02d}. {SongName}", "disabled_tags": []string{"GENRE"}}}
		if _, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, settings); err != nil {
			t.Fatal(err)
		}
		if _, err := c.ImportRules(ctx, `{"version":1,"actions":[{"processor":"remove_tag","params":{"tag_key":"TITLE"}}]}`); err != nil {
			t.Fatal(err)
		}
		req := client.RuleLibraryPreviewRequest{AlbumID: first.AlbumID}
		allRules, err := c.PreviewRulesLibrary(ctx, req)
		if err != nil || allRules.Total != 2 || allRules.Matched != 2 || allRules.Changed != 2 || len(allRules.Items) != 2 {
			t.Fatalf("saved preview: %+v %v", allRules, err)
		}
		req.Isolated = true
		req.DraftRule = &client.Rule{
			Enabled:    true,
			Conditions: []outputrule.Condition{{Field: "title", Op: "eq", Value: first.Sample.Title}},
			Actions: []outputrule.Action{{Processor: "set", Params: map[string]string{
				"field": "title", "template": "Edited", "apply_to": "paths",
			}}},
		}
		report, err := c.PreviewRulesLibrary(ctx, req)
		if err != nil || report.Total != 2 || report.Matched != 1 || report.Changed != 1 || len(report.Items) != 2 {
			t.Fatalf("draft preview: %+v %v", report, err)
		}
		item := report.Items[0]
		if item.SongID != first.SongID || item.Label != first.Label || item.AlbumID != first.AlbumID ||
			item.Preview.AfterAlbumFolder != "Music/"+first.Sample.Album || item.Preview.AfterTrackFile != "01. Edited.m4a" ||
			item.Preview.AfterTags["GENRE"] != "" || item.Preview.AfterTags["TITLE"] != first.Sample.Title ||
			item.Preview.BeforeTags["ISRC"] != "" || report.Items[1].Preview.PathChanged {
			t.Fatalf("metadata or isolation: %+v", report)
		}
		req.AlbumID = "missing"
		if empty, err := c.PreviewRulesLibrary(ctx, req); err != nil || empty.Items == nil || empty.Total != 0 {
			t.Fatalf("empty preview: %+v %v", empty, err)
		}
		req.DraftRule = &client.Rule{}
		if _, err := c.PreviewRulesLibrary(ctx, req); client.ErrorCode(err) != "invalid_rule" {
			t.Fatalf("empty selection still validates draft: %v", err)
		}
	})
}

func seedRuleSamples(t *testing.T, store *db.Store) {
	t.Helper()
	now := time.Unix(1700000000, 0).UTC()
	for _, id := range []string{"10", "20"} {
		if _, err := store.AddAlbum(t.Context(), db.AlbumAdd{ID: id, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		err := store.ApplyAlbumRead(t.Context(), db.AlbumRead{
			Album: domain.Album{ID: id, Name: "Set " + id, ArtistName: "Duo", Genre: "Rock", ReleaseTrackCount: 2}, Now: now,
			Tracks: []domain.Track{
				{SongID: id + "1", Name: "First", DiscNumber: 1, TrackNumber: 1, SongNumber: 1},
				{SongID: id + "2", Name: "Second", DiscNumber: 1, TrackNumber: 2, SongNumber: 2},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestRulesWithoutSampleStore(t *testing.T) {
	t.Parallel()
	s := &Server{}
	rec := requestJSON(t, http.HandlerFunc(s.listRuleSamples), http.MethodGet, "/api/v1/rules/samples", "")
	var out outputrule.LibrarySamples
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.Samples == nil || len(out.Samples) != 0 {
		t.Fatalf("missing store: %s, %v", rec.Body, err)
	}
}

func TestRulesPreviewAcceptsPortableDocumentAndHonorsDraftEnabled(t *testing.T) {
	t.Parallel()
	h := rulesServer(t)

	doc := `{"version":1,"name":"Strip","conditions":[{"field":"album","op":"suffix","value":" - EP"}],"actions":[{"processor":"text_replace","params":{"field":"album","match_mode":"regex","pattern":" - EP$","replacement":"","apply_to":"both"}}]}`

	// 1. POST /api/v1/rules/preview accepts portable Document (version: 1, no enabled) and executes actions.
	rec := requestJSON(t, h, http.MethodPost, "/api/v1/rules/preview", `{"album":"Sky - EP","draft_rule":`+doc+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview with portable document = %d %s", rec.Code, rec.Body.String())
	}
	var prev outputrule.PreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if prev.Matched == nil || !*prev.Matched || prev.AfterTags["ALBUM"] != "Sky" || !prev.PathChanged {
		t.Fatalf("portable document preview = %+v, want matched=true ALBUM=Sky", prev)
	}

	// 2. POST /api/v1/rules/preview/library accepts portable Document too.
	libDoc := `{"version":1,"name":"Rename","actions":[{"processor":"set","params":{"field":"title","template":"Edited","apply_to":"paths"}}]}`
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/rules/preview/library", `{"album_id":"10","isolated":true,"draft_rule":`+libDoc+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview/library with portable document = %d %s", rec.Code, rec.Body.String())
	}
	var libRes outputrule.LibraryPreviewResult
	if err := json.Unmarshal(rec.Body.Bytes(), &libRes); err != nil {
		t.Fatal(err)
	}
	if libRes.Total != 2 || libRes.Matched != 2 || libRes.Changed != 2 {
		t.Fatalf("preview/library portable document = %+v, want total=2 matched=2 changed=2", libRes)
	}

	// 3. Explicit enabled: false skips actions and reports matched=false.
	rec = requestJSON(t, h, http.MethodPost, "/api/v1/rules/preview", `{"album":"Sky - EP","draft_rule":{"name":"Strip","enabled":false,"conditions":[{"field":"album","op":"suffix","value":" - EP"}],"actions":[{"processor":"text_replace","params":{"field":"album","match_mode":"regex","pattern":" - EP$","replacement":"","apply_to":"both"}}]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview with disabled draft = %d %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatal(err)
	}
	if prev.Matched == nil || *prev.Matched || prev.PathChanged || prev.AfterTags["ALBUM"] != "Sky - EP" {
		t.Fatalf("disabled draft preview = %+v, want matched=false and unchanged ALBUM", prev)
	}

	// 4. Wrong document version -> 422 invalid_rule; unknown member -> 400 invalid_request.
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/rules/preview", `{"draft_rule":{"version":2,"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}}`), http.StatusUnprocessableEntity, CodeInvalidRule)
	assertErrorCode(t, requestJSON(t, h, http.MethodPost, "/api/v1/rules/preview", `{"draft_rule":{"bogus":true,"actions":[{"processor":"remove_tag","params":{"tag_key":"COMPOSER"}}]}}`), http.StatusBadRequest, CodeInvalidRequest)
}
