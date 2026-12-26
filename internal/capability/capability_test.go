package capability

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestEveryOperationIsExposed(t *testing.T) {
	t.Parallel()
	ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ops) < 20 {
		t.Fatalf("parsed only %d operations from openapi.yaml", len(ops))
	}
	used := map[string]bool{}
	for _, c := range All {
		for _, id := range c.Ops {
			if _, ok := ops[id]; !ok {
				t.Errorf("%s calls %s, which openapi.yaml does not have", c.ID(), id)
			}
			used[id] = true
		}
	}
	for id := range NotExposed {
		if _, ok := ops[id]; !ok {
			t.Errorf("NotExposed lists %s, which openapi.yaml does not have", id)
		} else if used[id] {
			t.Errorf("%s is exposed by a capability; remove it from NotExposed", id)
		}
	}
	for id := range ops {
		if _, skipped := NotExposed[id]; !used[id] && !skipped {
			t.Errorf("operation %s has no capability; add one or list it in NotExposed with a reason", id)
		}
	}
}

func TestNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range All {
		for _, name := range []string{c.Command, c.Tool} {
			if name == "" {
				continue
			}
			if seen[name] {
				t.Errorf("%q is used twice", name)
			}
			seen[name] = true
		}
		if c.Summary == "" {
			t.Errorf("%s has no summary", c.ID())
		}
		if c.Tool != "" && strings.ContainsAny(c.Tool, " -.") {
			t.Errorf("tool %q is not snake_case", c.Tool)
		}
	}
}

func TestPositionalArgsExist(t *testing.T) {
	// Arguments that a command assembles itself rather than passing through.
	assembled := map[string]bool{"urls": true, "keys": true, "changes": true, "path": true}
	for _, c := range All {
		if len(c.Ops) == 0 {
			continue
		}
		op := Lookup(c.Ops[0])
		for _, a := range c.Args {
			if assembled[a] {
				continue
			}
			found := false
			for _, p := range op.Params {
				found = found || p.Name == a
			}
			for _, f := range op.BodyFields() {
				found = found || f.Name == a
			}
			if !found {
				t.Errorf("%s takes %q, which %s has neither as a parameter nor a body field", c.ID(), a, op.ID)
			}
		}
	}
}

func TestBuild(t *testing.T) {
	op := Lookup("listArtistAlbums")
	req, err := op.Build(map[string]any{"artist_id": "420368335", "limit": 50})
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != "GET" || req.Path != "/api/v1/artists/420368335/albums" || req.Query.Get("limit") != "50" {
		t.Errorf("request = %+v", req)
	}
	if _, err := op.Build(map[string]any{}); err == nil {
		t.Error("a missing path parameter should fail")
	}
	if _, err := op.Build(map[string]any{"artist_id": "1", "nope": "x"}); err == nil {
		t.Error("an unknown value should fail")
	}
	album, err := Lookup("getAlbum").Build(map[string]any{"album_id": "1783644603", "storefront": "cn"})
	if err != nil || album.Method != "GET" || album.Path != "/api/v1/albums/1783644603" || album.Query.Get("storefront") != "cn" {
		t.Errorf("album request = %+v, %v", album, err)
	}
	playlist, err := Lookup("getPlaylist").Build(map[string]any{"playlist_id": "pl.abc", "storefront": "cn"})
	if err != nil || playlist.Method != "GET" || playlist.Path != "/api/v1/playlists/pl.abc" || playlist.Query.Get("storefront") != "cn" {
		t.Errorf("playlist request = %+v, %v", playlist, err)
	}
	lookup := Lookup("lookupLink")
	req, err = lookup.Build(map[string]any{"url": "https://music.apple.com/us/album/x/1"})
	if err != nil || req.Body["url"] != "https://music.apple.com/us/album/x/1" || req.Method != "POST" {
		t.Errorf("lookup request = %+v, %v", req, err)
	}
	if out := Lookup("getDownload"); out.Output != "DownloadDetail" || out.OutputSchema["properties"] == nil {
		t.Errorf("getDownload output = %q", out.Output)
	}
	if !Lookup("streamLogs").Stream {
		t.Error("streamLogs should be a stream")
	}
}

func TestToolGroupsAreCanonical(t *testing.T) {
	for _, c := range All {
		if c.Tool == "" {
			if c.Group != "" {
				t.Errorf("%s has no MCP tool but sets group %q", c.ID(), c.Group)
			}
			continue
		}
		if !slices.Contains(Groups, c.Group) {
			t.Errorf("tool %s has invalid group %q; want one of %v", c.Tool, c.Group, Groups)
		}
	}
}

func TestSearchAndSuggestTools(t *testing.T) {
	var tools []Capability
	for _, c := range All {
		if c.Tool != "" {
			tools = append(tools, c)
		}
	}
	if hits := SearchTools(tools, "reset_resource"); len(hits) == 0 || hits[0].Tool != "reset_resource" {
		t.Errorf("SearchTools(reset_resource) = %v, want reset_resource first", hits)
	}
	if hits := SearchTools(tools, "search_catalog start_download"); len(hits) < 2 || hits[0].Tool != "search_catalog" || hits[1].Tool != "start_download" {
		t.Errorf("SearchTools(search_catalog start_download) = %v, want search_catalog then start_download", hits)
	}
	if hits := SearchTools(tools, "retry failed download"); len(hits) == 0 || hits[0].Tool != "retry_job" {
		t.Errorf("SearchTools(retry failed download) = %v, want retry_job first", hits)
	}
	if hits := SearchTools(tools, "history"); len(hits) == 0 || hits[0].Tool != "clear_downloads" {
		t.Errorf("SearchTools(history) = %v, want clear_downloads first", hits)
	}
	if hits := Search(All, "stop the current download"); len(hits) == 0 || hits[0].Command != "jobs cancel" {
		t.Errorf("Search(stop the current download) = %v, want jobs cancel first", hits)
	}
	if hits := SearchTools(tools, "stop the current download"); len(hits) == 0 || hits[0].Tool != "cancel_job" {
		t.Errorf("SearchTools(stop the current download) = %v, want cancel_job first", hits)
	}
	var appleTools []Capability
	for _, c := range tools {
		if c.Group == "apple" {
			appleTools = append(appleTools, c)
		}
	}
	if hits := SearchTools(appleTools, "songs"); len(hits) == 0 || hits[0].Tool != "list_apple_library" {
		t.Errorf("SearchTools(apple, songs) = %v, want list_apple_library first", hits)
	}
	if hits := SearchTools(appleTools, "start"); len(hits) != 0 {
		t.Errorf("SearchTools(apple, start) = %v, want no hits from stripped sibling start_download", hits)
	}
	if got := SuggestTools(tools, "get_stauts"); len(got) < 2 || got[0] != "get_stats" || got[1] != "get_status" {
		t.Errorf("SuggestTools(get_stauts) = %v, want get_stats then get_status", got)
	}
}

func assertDraft202012Schema(t *testing.T, name string, raw map[string]any) {
	t.Helper()
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("%s: marshal schema: %v", name, err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(data, &s); err != nil {
		t.Errorf("%s: invalid JSON Schema Draft 2020-12: %v", name, err)
		return
	}
	if _, err := s.Resolve(nil); err != nil {
		t.Errorf("%s: JSON Schema Draft 2020-12 resolve failed: %v", name, err)
	}
}

func assertValidSchemaNode(t *testing.T, path string, node any) {
	t.Helper()
	m, ok := node.(map[string]any)
	if !ok {
		return
	}
	if tv, exists := m["type"]; exists {
		switch typ := tv.(type) {
		case string:
			if typ == "" {
				t.Errorf("%s.type is empty string", path)
			}
		case []any:
			if len(typ) == 0 {
				t.Errorf("%s.type is empty array", path)
			}
			for i, el := range typ {
				if s, ok := el.(string); !ok || s == "" {
					t.Errorf("%s.type[%d] = %T (%v), want non-empty string", path, i, el, el)
				}
			}
		default:
			t.Errorf("%s.type = %T (%v), want string or []string", path, tv, tv)
		}
	}
	for _, strKey := range []string{"description", "format", "title"} {
		if v, exists := m[strKey]; exists {
			if _, ok := v.(string); !ok {
				t.Errorf("%s.%s = %T (%v), want string", path, strKey, v, v)
			}
		}
	}
	for _, arrKey := range []string{"anyOf", "oneOf", "allOf", "required", "enum"} {
		if v, exists := m[arrKey]; exists {
			list, ok := v.([]any)
			if !ok || len(list) == 0 {
				t.Errorf("%s.%s = %T (%v), want non-empty array", path, arrKey, v, v)
				continue
			}
			if arrKey == "anyOf" || arrKey == "oneOf" || arrKey == "allOf" {
				for i, sub := range list {
					subMap, ok := sub.(map[string]any)
					if !ok || len(subMap) == 0 {
						t.Errorf("%s.%s[%d] = %T (%v), want non-empty schema object", path, arrKey, i, sub, sub)
						continue
					}
					assertValidSchemaNode(t, fmt.Sprintf("%s.%s[%d]", path, arrKey, i), subMap)
				}
			}
		}
	}
	if items, exists := m["items"]; exists {
		im, ok := items.(map[string]any)
		if !ok || len(im) == 0 {
			t.Errorf("%s.items = %T (%v), want non-empty schema object", path, items, items)
		} else {
			assertValidSchemaNode(t, path+".items", im)
		}
	}
	if props, exists := m["properties"]; exists {
		pm, ok := props.(map[string]any)
		if !ok {
			t.Errorf("%s.properties = %T, want object", path, props)
		} else {
			for k, pv := range pm {
				sub, ok := pv.(map[string]any)
				if !ok || len(sub) == 0 {
					t.Errorf("%s.properties.%s = %T (%v), want non-empty schema object", path, k, pv, pv)
					continue
				}
				assertValidSchemaNode(t, path+".properties."+k, sub)
			}
		}
	}
	if ap, exists := m["additionalProperties"]; exists {
		if apm, ok := ap.(map[string]any); ok {
			assertValidSchemaNode(t, path+".additionalProperties", apm)
		}
	}
}

func TestOperationSchemasHaveNoTruncatedEmptyObjects(t *testing.T) {
	t.Parallel()
	ops, err := Operations()
	if err != nil {
		t.Fatal(err)
	}
	for id, op := range ops {
		for _, p := range op.Params {
			assertDraft202012Schema(t, id+".params."+p.Name, p.Schema)
			assertValidSchemaNode(t, id+".params."+p.Name, p.Schema)
		}
		if op.Body != nil {
			assertDraft202012Schema(t, id+".body", op.Body)
			assertValidSchemaNode(t, id+".body", op.Body)
		}
		if op.OutputSchema != nil {
			assertDraft202012Schema(t, id+".output", op.OutputSchema)
			assertValidSchemaNode(t, id+".output", op.OutputSchema)
		}
	}
	// Specifically verify deeply nested draft_rule fields in previewRules and previewRulesLibrary.
	for _, opID := range []string{"previewRules", "previewRulesLibrary"} {
		op := ops[opID]
		var draft Field
		for _, f := range op.BodyFields() {
			if f.Name == "draft_rule" {
				draft = f
			}
		}
		if draft.Description == "" {
			t.Errorf("%s.draft_rule lost its sibling description", opID)
		}
		props := asMap(draft.Schema["properties"])
		tests := asMap(props["tests"])
		testProps := asMap(asMap(tests["items"])["properties"])
		inputProps := asMap(asMap(testProps["input"])["properties"])
		title := asMap(inputProps["title"])
		if title["type"] != "string" {
			t.Errorf("%s draft_rule.tests.items.input.title.type = %#v, want \"string\"", opID, title["type"])
		}
		artists := asMap(inputProps["artists"])
		if artists["type"] != "array" || asMap(artists["items"])["type"] != "string" {
			t.Errorf("%s draft_rule.tests.items.input.artists = %#v, want array of string", opID, artists)
		}
		expectTags := asMap(asMap(asMap(testProps["expect"])["properties"])["tags"])
		anyOf, ok := asMap(expectTags["additionalProperties"])["anyOf"].([]any)
		if !ok || len(anyOf) != 2 {
			t.Errorf("%s draft_rule.tests.items.expect.tags.additionalProperties.anyOf = %#v, want 2-item array", opID, asMap(expectTags["additionalProperties"])["anyOf"])
		}
	}
}

func TestParseSpecHandlesCyclicRefAndDeepNesting(t *testing.T) {
	t.Parallel()
	const doc = `
openapi: 3.1.0
paths:
  /deep:
    post:
      operationId: deepOp
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/L0'
      responses:
        '200':
          description: ok
  /cycle:
    post:
      operationId: cycleOp
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/Node'
      responses:
        '200':
          description: ok
  /mutual:
    post:
      operationId: mutualOp
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/Expr'
      responses:
        '200':
          description: ok
  /shared:
    post:
      operationId: sharedOp
      requestBody:
        content:
          application/json:
            schema:
              $ref: '#/components/schemas/Pair'
      responses:
        '200':
          description: ok
components:
  schemas:
    L0:
      type: object
      properties:
        a: { type: object, properties: { b: { type: object, properties: { c: { type: object, properties: { d: { type: object, properties: { e: { type: object, properties: { f: { type: object, properties: { g: { type: object, properties: { h: { type: object, properties: { leaf: { type: string, description: "deep leaf" } } } } } } } } } } } } } } } } }
    Node:
      type: object
      properties:
        value:
          type: string
        next:
          $ref: '#/components/schemas/Node'
    Expr:
      type: object
      properties:
        kind:
          type: string
        group:
          $ref: '#/components/schemas/Group'
    Group:
      type: object
      properties:
        label:
          type: string
        inner:
          $ref: '#/components/schemas/Expr'
    Leaf:
      type: object
      properties:
        code:
          type: string
    Shared:
      type: object
      properties:
        first:
          $ref: '#/components/schemas/Leaf'
        second:
          $ref: '#/components/schemas/Leaf'
    Pair:
      type: object
      properties:
        left:
          $ref: '#/components/schemas/Shared'
          description: left branch
        right:
          $ref: '#/components/schemas/Shared'
          description: right branch
`
	ops, err := parseSpec([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	// Traverse 9 nested object levels (> 18 JSON tree steps) without truncation.
	cur := ops["deepOp"].Body
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "leaf"} {
		cur = asMap(asMap(cur["properties"])[k])
	}
	if cur["type"] != "string" || cur["description"] != "deep leaf" {
		t.Fatalf("deep leaf = %#v, want string with description", cur)
	}
	// Cyclic $ref terminates and preserves non-cyclic sibling fields.
	nodeProps := asMap(ops["cycleOp"].Body["properties"])
	if asMap(nodeProps["value"])["type"] != "string" {
		t.Fatalf("cycle Node.value = %#v, want string", nodeProps["value"])
	}
	// Mutual recursion (Expr -> Group -> Expr) terminates and preserves both levels.
	exprProps := asMap(ops["mutualOp"].Body["properties"])
	groupProps := asMap(asMap(exprProps["group"])["properties"])
	if asMap(exprProps["kind"])["type"] != "string" || asMap(groupProps["label"])["type"] != "string" {
		t.Fatalf("mutual recursion corrupted fields: expr=%#v group=%#v", exprProps, groupProps)
	}
	// Shared non-cyclic DAG $ref expands EVERY branch fully with distinct sibling descriptions.
	pairProps := asMap(ops["sharedOp"].Body["properties"])
	for _, tc := range []struct {
		branch string
		desc   string
	}{{"left", "left branch"}, {"right", "right branch"}} {
		br := asMap(pairProps[tc.branch])
		if br["description"] != tc.desc {
			t.Fatalf("shared %s description = %#v, want %q", tc.branch, br["description"], tc.desc)
		}
		brProps := asMap(br["properties"])
		for _, sub := range []string{"first", "second"} {
			leafCode := asMap(asMap(asMap(brProps[sub])["properties"])["code"])
			if leafCode["type"] != "string" {
				t.Fatalf("shared %s.%s.code = %#v, want string", tc.branch, sub, leafCode)
			}
		}
	}
}

func TestSearchSupportsChineseTaskQueries(t *testing.T) {
	t.Parallel()
	var tools []Capability
	for _, c := range All {
		if c.Tool != "" {
			tools = append(tools, c)
		}
	}
	for _, tc := range []struct {
		query   string
		wantCmd string
		wantMCP string
	}{
		{"下载歌曲", "download", "start_download"},
		{"重试失败的下载", "jobs retry", "retry_job"},
		{"搜索专辑", "search", "search_catalog"},
		{"查看错误日志", "logs list", "get_logs"},
		{"取消下载", "jobs cancel", "cancel_job"},
		{"修改配置", "config set", "set_config"},
	} {
		cliHits := Search(All, tc.query)
		if len(cliHits) == 0 || !slices.ContainsFunc(cliHits[:min(3, len(cliHits))], func(c Capability) bool { return c.Command == tc.wantCmd }) {
			t.Errorf("Search(%q) top hits = %v, want %q in top 3", tc.query, cliHits[:min(3, len(cliHits))], tc.wantCmd)
		}
		mcpHits := SearchTools(tools, tc.query)
		if len(mcpHits) == 0 || !slices.ContainsFunc(mcpHits[:min(3, len(mcpHits))], func(c Capability) bool { return c.Tool == tc.wantMCP }) {
			t.Errorf("SearchTools(%q) top hits = %v, want %q in top 3", tc.query, mcpHits[:min(3, len(mcpHits))], tc.wantMCP)
		}
	}
}
