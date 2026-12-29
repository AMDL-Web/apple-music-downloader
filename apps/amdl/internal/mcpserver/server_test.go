package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"amdl/apps/amdl/skill"
	"amdl/internal/capability"
	"amdl/internal/client"
	"amdl/internal/demo"
)

type session struct {
	cs       *mcp.ClientSession
	mu       sync.Mutex
	progress []float64
}

type progressTransport struct {
	mcp.Transport
	s *session
}

func (t *progressTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	c, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &progressConnection{Connection: c, s: t.s}, nil
}

type progressConnection struct {
	mcp.Connection
	s *session
}

func (c *progressConnection) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if err != nil {
		return msg, err
	}
	// Record progress in wire order: the SDK dispatches notification handlers
	// on a separate queue that may still be pending when CallTool returns.
	if r, ok := msg.(*jsonrpc.Request); ok && r.Method == "notifications/progress" {
		var p mcp.ProgressNotificationParams
		if err := json.Unmarshal(r.Params, &p); err != nil {
			return nil, err
		}
		c.s.mu.Lock()
		c.s.progress = append(c.s.progress, p.Progress)
		c.s.mu.Unlock()
	}
	return msg, nil
}

func connect(t *testing.T, backend http.Handler) *session {
	t.Helper()
	srv := httptest.NewServer(backend)
	t.Cleanup(srv.Close)
	return connectTo(t, srv.URL)
}

// connectTo starts the MCP server against the amdl server at base.
func connectTo(t *testing.T, base string) *session {
	t.Helper()
	c, err := client.New(base)
	if err != nil {
		t.Fatal(err)
	}
	return connectClient(t, c)
}

func connectClient(t *testing.T, c *client.Client) *session {
	t.Helper()
	var err error
	c.RetryMin, c.RetryMax = time.Millisecond, 5*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st, ct := mcp.NewInMemoryTransports()
	if _, err := New(c, "test").Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	s := &session{}
	cl := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	if s.cs, err = cl.Connect(ctx, &progressTransport{Transport: ct, s: s}, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.cs.Close() })
	return s
}

func (s *session) callRaw(t *testing.T, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	p := &mcp.CallToolParams{Name: name, Arguments: args}
	p.SetProgressToken("p1")
	res, err := s.cs.CallTool(context.Background(), p)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("%s answered %q", name, text)
	}
	return out, res.IsError
}

func (s *session) call(t *testing.T, name string, args map[string]any) (map[string]any, bool) {
	t.Helper()
	c, ok := capability.Find(name)
	if !ok || c.Tool != name {
		t.Fatalf("unknown capability %q", name)
	}
	return s.callRaw(t, callerFor(effectiveSafety(c)), map[string]any{"tool": name, "arguments": args})
}

func TestExposesFourSafetyPartitionedMetaTools(t *testing.T) {
	t.Parallel()
	s := connect(t, http.NotFoundHandler())
	res, err := s.cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		got[tl.Name] = tl
	}
	wantNames := []string{toolSearch, toolCallRead, toolCallWrite, toolCallDestructive}
	if len(got) != len(wantNames) {
		t.Fatalf("tools/list returned %d tools (%v), want %d (%v)", len(got), res.Tools, len(wantNames), wantNames)
	}
	for _, name := range wantNames {
		if _, ok := got[name]; !ok {
			t.Fatalf("missing meta-tool %q", name)
		}
	}
	if !got[toolSearch].Annotations.ReadOnlyHint {
		t.Error("search_tools must be read-only")
	}
	if !got[toolCallRead].Annotations.ReadOnlyHint {
		t.Error("call_read must be read-only")
	}
	if got[toolCallWrite].Annotations.ReadOnlyHint || got[toolCallWrite].Annotations.DestructiveHint == nil || *got[toolCallWrite].Annotations.DestructiveHint {
		t.Errorf("call_write annotations = %+v, want non-read-only and non-destructive", got[toolCallWrite].Annotations)
	}
	if got[toolCallDestructive].Annotations.ReadOnlyHint || got[toolCallDestructive].Annotations.DestructiveHint == nil || !*got[toolCallDestructive].Annotations.DestructiveHint {
		t.Errorf("call_destructive annotations = %+v, want destructive", got[toolCallDestructive].Annotations)
	}
	rawTools, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawTools) > 4000 {
		t.Errorf("tools/list compact JSON is %d bytes, want <= 4000 bytes", len(rawTools))
	}

	// Browsing search_tools without a query covers every capability that names a tool.
	catalog, isErr := s.callRaw(t, toolSearch, map[string]any{})
	if isErr {
		t.Fatalf("search_tools() error: %v", catalog)
	}
	entries := catalog["tools"].([]any)
	seen := map[string]map[string]any{}
	for _, raw := range entries {
		m := raw.(map[string]any)
		seen[m["tool"].(string)] = m
		if _, hasSchema := m["input_schema"]; hasSchema {
			t.Errorf("browse entry %s included input_schema by default", m["tool"])
		}
	}
	wantCaps := 0
	for _, c := range capability.All {
		if c.Tool == "" {
			continue
		}
		wantCaps++
		m, ok := seen[c.Tool]
		if !ok {
			t.Errorf("capability %s missing from search_tools", c.Tool)
			continue
		}
		if wantCaller := callerFor(effectiveSafety(c)); m["caller"] != wantCaller {
			t.Errorf("%s caller = %v, want %s", c.Tool, m["caller"], wantCaller)
		}
	}
	if len(seen) != wantCaps {
		t.Errorf("search_tools returned %d capabilities, want %d", len(seen), wantCaps)
	}
}

func TestSearchToolsDiscoveryAndFilters(t *testing.T) {
	t.Parallel()
	s := connect(t, http.NotFoundHandler())

	// Query defaults to include_schema=true and puts exact tool name first.
	out, isErr := s.callRaw(t, toolSearch, map[string]any{"query": "search_catalog"})
	if isErr {
		t.Fatalf("search_tools(search_catalog) = %v", out)
	}
	hits := out["tools"].([]any)
	if len(hits) == 0 || hits[0].(map[string]any)["tool"] != "search_catalog" {
		t.Fatalf("first hit = %v, want search_catalog", hits)
	}
	schema, _ := json.Marshal(hits[0].(map[string]any)["input_schema"])
	for _, want := range []string{`"term"`, `"songs"`, `"required":["term"]`} {
		if !strings.Contains(string(schema), want) {
			t.Errorf("search_catalog schema lacks %s: %s", want, schema)
		}
	}

	// Destructive safety filter includes set_config and cancel_job (alsoDestructive).
	destOut, isErr := s.callRaw(t, toolSearch, map[string]any{"safety": "destructive"})
	if isErr {
		t.Fatalf("search_tools(safety=destructive) = %v", destOut)
	}
	destNames := map[string]bool{}
	for _, raw := range destOut["tools"].([]any) {
		m := raw.(map[string]any)
		destNames[m["tool"].(string)] = true
		if m["caller"] != toolCallDestructive {
			t.Errorf("destructive tool %s has caller %v", m["tool"], m["caller"])
		}
	}
	for _, must := range []string{"delete_job", "delete_cloud_library_tracks", "set_config", "cancel_job", "delete_account", "run_migration", "delete_hook", "delete_library_pending", "reset_library_sync"} {
		if !destNames[must] {
			t.Errorf("destructive filter missing %s (got %v)", must, destNames)
		}
	}

	// Group filter narrows cleanly.
	appleOut, isErr := s.callRaw(t, toolSearch, map[string]any{"group": "apple", "include_schema": true})
	if isErr {
		t.Fatalf("search_tools(group=apple) = %v", appleOut)
	}
	appleHits := appleOut["tools"].([]any)
	if len(appleHits) != 16 {
		t.Errorf("group=apple returned %d tools, want 16", len(appleHits))
	}
	if _, ok := appleHits[0].(map[string]any)["input_schema"]; !ok {
		t.Error("include_schema=true did not include input_schema")
	}

	// Invalid filters return invalid_request.
	for _, bad := range []map[string]any{
		{"group": "nope"},
		{"safety": "admin"},
		{"limit": 0},
		{"limit": 999},
	} {
		errOut, errFlag := s.callRaw(t, toolSearch, bad)
		if e := errorOf(t, errOut); !errFlag || e["code"] != "invalid_request" {
			t.Errorf("search_tools(%v) = %v, want invalid_request", bad, errOut)
		}
	}
}

func TestSafetyPartitionEnforcement(t *testing.T) {
	t.Parallel()
	s := connect(t, http.NotFoundHandler())

	for _, tc := range []struct {
		caller string
		tool   string
		want   string
	}{
		{toolCallRead, "start_download", toolCallWrite},
		{toolCallRead, "delete_job", toolCallDestructive},
		{toolCallWrite, "get_status", toolCallRead},
		{toolCallWrite, "set_config", toolCallDestructive},
		{toolCallWrite, "cancel_job", toolCallDestructive},
		{toolCallWrite, "run_migration", toolCallDestructive},
		{toolCallDestructive, "get_status", toolCallRead},
		{toolCallDestructive, "start_download", toolCallWrite},
	} {
		out, isErr := s.callRaw(t, tc.caller, map[string]any{"tool": tc.tool})
		e := errorOf(t, out)
		if !isErr || e["code"] != "wrong_safety_tier" {
			t.Errorf("%s(%s) = %v, want wrong_safety_tier", tc.caller, tc.tool, out)
			continue
		}
		det, _ := e["details"].(map[string]any)
		if det["expected_caller"] != tc.want {
			t.Errorf("%s(%s) expected_caller = %v, want %s", tc.caller, tc.tool, det["expected_caller"], tc.want)
		}
	}

	// Unknown tool returns unknown_tool with did_you_mean.
	out, isErr := s.callRaw(t, toolCallRead, map[string]any{"tool": "get_stauts"})
	e := errorOf(t, out)
	if !isErr || e["code"] != "unknown_tool" {
		t.Fatalf("unknown tool = %v, want unknown_tool", out)
	}
	suggestions, _ := e["details"].(map[string]any)["did_you_mean"].([]any)
	if len(suggestions) < 2 || suggestions[0] != "get_stats" || suggestions[1] != "get_status" {
		t.Errorf("did_you_mean = %v, want get_stats then get_status", suggestions)
	}
}

func TestRuleCheckThenExplicitImport(t *testing.T) {
	t.Parallel()
	c, err := client.NewWith(demo.Address, demo.New(time.Now).Transport())
	if err != nil {
		t.Fatal(err)
	}
	s := connectClient(t, c)
	const doc = `{"version":1,"actions":[{"processor":"set","params":{"field":"album","template":"{album} [{release_year}]","apply_to":"tags"}}],"tests":[{"input":{"album":"Echo","release_date":"2025-01-01"},"expect":{"tags":{"ALBUM":"Echo [2025]"}}}]}`
	check := func(text string) (map[string]any, bool) {
		return s.callRaw(t, toolCallRead, map[string]any{"tool": "check_rule", "arguments": map[string]any{"document": text}})
	}
	if out, failed := check("@rule.json"); !failed || errorOf(t, out)["code"] != "invalid_rule" {
		t.Fatalf("check_rule must take inline JSON: %v", out)
	}
	out, failed := check(strings.Replace(doc, "[2025]", "[2024]", 1))
	if failed || out["verified"] != false {
		t.Fatalf("check_rule mismatch: %v", out)
	}
	diff := out["results"].([]any)[0].(map[string]any)["differences"].([]any)[0].(map[string]any)
	if diff["field"] != "tags/ALBUM" || diff["actual"] != "Echo [2025]" || diff["expected"] != "Echo [2024]" {
		t.Fatalf("incorrect differences: %v", diff)
	}
	out, failed = check(doc)
	if failed || out["verified"] != true {
		t.Fatalf("check_rule: %v", out)
	}
	// Preview the checked actions as an unsaved draft, using different sample data.
	draft := out["document"].(map[string]any)
	delete(draft, "version")
	draft["id"], draft["enabled"] = "echo", true
	preview, failed := s.call(t, "preview_rules", map[string]any{
		"isolated": true, "draft_rule": draft, "album": "Morning", "release_date": "2026-02-04",
	})
	if failed || preview["after_tags"].(map[string]any)["ALBUM"] != "Morning [2026]" {
		t.Fatalf("preview_rules: %v", preview)
	}
	save := map[string]any{"tool": "set_rule", "arguments": map[string]any{"id": "echo", "document": doc, "create_only": true}}
	if _, failed := s.callRaw(t, toolCallRead, save); !failed {
		t.Fatal("read tier accepted set_rule")
	}
	if out, failed := s.call(t, "list_rules", nil); failed || len(out["rules"].([]any)) != 0 {
		t.Fatalf("unexpected mutation: %v", out)
	}
	if out, failed := s.callRaw(t, toolCallWrite, save); failed || out["id"] != "echo" || len(out["tests"].([]any)) != 1 {
		t.Fatalf("set_rule: %v", out)
	}
	if out, failed := s.call(t, "list_rules", nil); failed || len(out["rules"].([]any)) != 1 {
		t.Fatalf("list_rules: %v", out)
	}
}

func TestRulesMatchAgentSkill(t *testing.T) {
	t.Parallel()
	for _, r := range rules {
		if !strings.Contains(skill.Text, r) {
			t.Errorf("SKILL.md does not contain rule %q", r)
		}
	}
	reg := buildRegistry(nil)
	wantCount := fmt.Sprintf("all %d capabilities", len(reg.order))
	if !strings.Contains(skill.Text, wantCount) {
		t.Errorf("SKILL.md should report %q to match internal/capability.All", wantCount)
	}
}

func TestSearchThenDownloadInTwoCalls(t *testing.T) {
	t.Parallel()
	var submitted atomic.Value
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/search":
			if r.URL.Query().Get("types") != "albums" || r.URL.Query().Get("limit") != "1" {
				t.Errorf("search query = %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"term":"igor","storefront":"us","albums":{"items":[{"id":"1","type":"album","name":"IGOR","url":"https://music.apple.com/us/album/igor/1"}]}}`)
		case "/api/v1/downloads":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			submitted.Store(body)
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"accepted":1,"rejected":0,"results":[{"url":"https://music.apple.com/us/album/igor/1","status":"accepted","resource":{"kind":"album","id":"1"},
				"job":{"id":"job_a","input":"x","type":"album","status":"queued","title":"IGOR","total_items":0,"completed_items":0,"skipped_items":0,"failed_items":0,"cancelled_items":0,"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"}}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	hits, isErr := s.call(t, "search_catalog", map[string]any{"term": "igor", "types": []string{"albums"}, "limit": 1})
	url := hits["albums"].(map[string]any)["items"].([]any)[0].(map[string]any)["url"].(string)
	if isErr || url == "" {
		t.Fatalf("search = %v", hits)
	}
	out, isErr := s.call(t, "start_download", map[string]any{"urls": []string{url}, "include": "singles", "codec_priority": []string{"alac"}})
	acc := out["accepted"].([]any)
	if isErr || len(acc) != 1 || acc[0].(map[string]any)["job_id"] != "job_a" || acc[0].(map[string]any)["resource"].(map[string]any)["id"] != "1" {
		t.Fatalf("start_download = %v", out)
	}
	body := submitted.Load().(map[string]any)
	if body["overrides"].(map[string]any)["quality_priority"].([]any)[0] != "alac" {
		t.Errorf("submitted = %v", body)
	}
	if body["include"] != "singles" {
		t.Errorf("submitted include = %v, want singles", body["include"])
	}

	// music_videos must be advertised in start_download's include enum and accepted.
	schemaProps := customSchemas["start_download"]["properties"].(map[string]any)
	incEnum := schemaProps["include"].(map[string]any)["enum"].([]string)
	if !slices.Contains(incEnum, "music_videos") {
		t.Fatalf("start_download include enum = %v, missing music_videos", incEnum)
	}
	if _, isErr := s.call(t, "start_download", map[string]any{"urls": []string{url}, "include": "music_videos"}); isErr {
		t.Fatal("start_download rejected valid include=music_videos")
	}
	if got := submitted.Load().(map[string]any)["include"]; got != "music_videos" {
		t.Errorf("submitted include = %v, want music_videos", got)
	}
	if _, isErr := s.call(t, "start_download", map[string]any{"urls": []string{url}, "include": "bogus"}); !isErr {
		t.Error("start_download accepted invalid include=bogus")
	}
}

func TestErrorsAreToolErrors(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"error":{"code":"job_not_found","message":"job job_x not found"}}`)
	}))
	out, isErr := s.call(t, "retry_job", map[string]any{"job_id": "job_x"})
	if !isErr || out["error"].(map[string]any)["code"] != "job_not_found" {
		t.Errorf("retry_job = %v, isError %v", out, isErr)
	}
	out, isErr = s.call(t, "lookup_link", map[string]any{})
	if !isErr || out["error"].(map[string]any)["code"] != "invalid_request" {
		t.Errorf("lookup_link without url = %v", out)
	}
}

// batchBackend answers POST /downloads with status and body.
func batchBackend(status int, body string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/downloads" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	})
}

func errorOf(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	e, ok := out["error"].(map[string]any)
	if !ok {
		t.Fatalf("not an error result: %v", out)
	}
	return e
}

func TestStartDownloadWithNothingAcceptedIsAnError(t *testing.T) {
	t.Parallel()
	s := connect(t, batchBackend(http.StatusUnprocessableEntity, `{"error":{"code":"no_urls_accepted","message":"no URL was accepted",
		"details":{"accepted":0,"rejected":1,"results":[{"url":"https://example.com/x","status":"invalid",
		"error":{"code":"invalid_link","message":"not an Apple Music link"}}]}}}`))
	out, isErr := s.call(t, "start_download", map[string]any{"urls": []string{"https://example.com/x"}})
	e := errorOf(t, out)
	if !isErr || e["code"] != "no_urls_accepted" {
		t.Fatalf("start_download = %v, isError %v", out, isErr)
	}
	rejected := e["details"].(map[string]any)["rejected"].([]any)
	if len(rejected) != 1 || rejected[0].(map[string]any)["code"] != "invalid_link" {
		t.Errorf("details = %v", e["details"])
	}
}

func TestStartDownloadOfRunningLinksIsNotAnError(t *testing.T) {
	t.Parallel()
	s := connect(t, batchBackend(http.StatusUnprocessableEntity, `{"error":{"code":"no_urls_accepted","message":"no URL was accepted",
		"details":{"accepted":0,"rejected":1,"results":[{"url":"https://music.apple.com/us/album/igor/1","status":"duplicate_active",
		"existing_job_id":"job_a","error":{"code":"duplicate_active","message":"already running"}}]}}}`))
	out, isErr := s.call(t, "start_download", map[string]any{"urls": []string{"https://music.apple.com/us/album/igor/1"}})
	rejected, _ := out["rejected"].([]any)
	if isErr || len(rejected) != 1 || rejected[0].(map[string]any)["existing_job_id"] != "job_a" {
		t.Errorf("start_download = %v, isError %v", out, isErr)
	}
}

func TestBadArgumentsNameTheField(t *testing.T) {
	t.Parallel()
	s := connect(t, http.NotFoundHandler())
	for _, tc := range []struct {
		tool  string
		args  map[string]any
		field string
	}{
		{"start_download", map[string]any{"urls": "https://music.apple.com/us/album/igor/1"}, "urls"},
		{"start_download", map[string]any{"urls": []any{1}}, "urls"},
		{"start_download", map[string]any{"urls": []string{"x"}, "bogus": true}, "bogus"},
		{"get_status", map[string]any{"verbose": true}, ""},
		{"set_rule", map[string]any{"id": "credits", "actions": []string{"bad"}}, "actions"},
		{"list_jobs", map[string]any{"limit": "5"}, "limit"},
		{"list_jobs", map[string]any{"limit": 1.5}, "limit"},
		{"set_config", map[string]any{"changes": []string{"a"}}, "changes"},
		{"get_job", map[string]any{"job_id": 7}, "job_id"},
		{"start_download", map[string]any{"urls": []string{"x"}, "codec_fallback": "yes"}, "codec_fallback"},
		{"start_download", map[string]any{}, "urls"},
	} {
		out, isErr := s.call(t, tc.tool, tc.args)
		e := errorOf(t, out)
		msg, _ := e["message"].(string)
		if !isErr || e["code"] != "invalid_request" || (tc.field != "" && !strings.Contains(msg, tc.field)) {
			t.Errorf("%s %v = %v, want invalid_request mentioning %q", tc.tool, tc.args, out, tc.field)
		}
	}
}

func TestGetConfigOfAnUnknownKeyIsConfigKeyNotFound(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"config":{"logging":{"level":"info"}}}`)
	}))
	out, isErr := s.call(t, "get_config", map[string]any{"keys": []string{"logging.level"}})
	if isErr || out["logging.level"] != "info" {
		t.Errorf("get_config = %v", out)
	}
	out, isErr = s.call(t, "get_config", map[string]any{"keys": []string{"logging.nope"}})
	if e := errorOf(t, out); !isErr || e["code"] != "config_key_not_found" {
		t.Errorf("get_config of an unknown key = %v", out)
	}
}

func TestMCPConfigRedactsWrapperToken(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"config":{"wrapper":{"enabled":true,"address":"https://wrapper.example.com","token":"secret-bearer"}},"persisted":true}`)
	}))
	all, isErr := s.call(t, "get_config", map[string]any{})
	if isErr {
		t.Fatalf("get_config all failed: %v", all)
	}
	if cfg, _ := all["config"].(map[string]any); cfg != nil {
		if wv, _ := cfg["wrapper"].(map[string]any); wv["token"] != "..." {
			t.Fatalf("get_config all wrapper.token = %v, want \"...\"", wv["token"])
		}
	}
	one, isErr := s.call(t, "get_config", map[string]any{"keys": []string{"wrapper.token"}})
	if isErr || one["wrapper.token"] != "..." {
		t.Fatalf("get_config wrapper.token = %v, want \"...\"", one)
	}
	setOut, isErr := s.call(t, "set_config", map[string]any{"changes": map[string]any{"wrapper.token": "secret-bearer"}})
	if isErr {
		t.Fatalf("set_config failed: %v", setOut)
	}
	if cfg, _ := setOut["config"].(map[string]any); cfg["wrapper.token"] != "..." {
		t.Fatalf("set_config wrapper.token = %v, want \"...\"", cfg["wrapper.token"])
	}
}

func TestSetConfigEchoesOnlyTheKeysSet(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"config":{"catalog":{"language":"ja"},"logging":{"level":"debug","access_log":false}},"persisted":true}`)
	}))
	out, isErr := s.call(t, "set_config", map[string]any{"changes": map[string]any{"logging.level": "debug"}})
	cfg, _ := out["config"].(map[string]any)
	if isErr || len(cfg) != 1 || cfg["logging.level"] != "debug" || out["persisted"] != true {
		t.Errorf("set_config = %v, want only logging.level and persisted", out)
	}
}

func TestUnreachableServerSaysWhereAndWhatToDo(t *testing.T) {
	t.Parallel()
	dead := httptest.NewServer(http.NotFoundHandler())
	base := dead.URL
	dead.Close()
	s := connectTo(t, base)
	for _, tool := range []string{"get_status", "search_catalog"} {
		args := map[string]any{}
		if tool == "search_catalog" {
			args["term"] = "lemon"
		}
		out, isErr := s.call(t, tool, args)
		e := errorOf(t, out)
		if !isErr || e["code"] != "server_unreachable" || e["message"] != "the amdl server does not answer at "+base || e["hint"] == nil {
			t.Errorf("%s = %v", tool, out)
		}
	}
}

func TestResultsAreTextOnlyAndSearchDropsTheArtworkPalette(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"term":"igor","albums":{"items":[{"id":"1","name":"IGOR","adam_id":12345678901234567,
			"artwork_bg_color":"ffffff","artwork_text_color1":"000000","artwork_text_color4":"111111","audio_traits":["lossless"]}]}}`)
	}))
	for _, keep := range []bool{false, true} {
		args := map[string]any{"term": "igor"}
		if keep {
			args["artwork_colors"] = true
		}
		res, err := s.cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      toolCallRead,
			Arguments: map[string]any{"tool": "search_catalog", "arguments": args},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.StructuredContent != nil || len(res.Content) != 1 {
			t.Errorf("result repeats itself: structured %v, %d content blocks", res.StructuredContent, len(res.Content))
		}
		text := res.Content[0].(*mcp.TextContent).Text
		hasPalette := strings.Contains(text, "artwork_bg_color") || strings.Contains(text, "artwork_text_color")
		if hasPalette != keep {
			t.Errorf("artwork_colors=%v: palette present = %v in %s", keep, hasPalette, text)
		}
		if !strings.Contains(text, `"audio_traits"`) || !strings.Contains(text, "12345678901234567") {
			t.Errorf("the rest of the hit changed: %s", text)
		}
	}
}

const jobJSON = `{"id":"job_a","input":"x","type":"album","status":%q,"title":"IGOR","total_items":2,
	"completed_items":%d,"skipped_items":0,"failed_items":0,"cancelled_items":0,"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:00Z"}`

func itemJSON(id string, index int, status string) string {
	return fmt.Sprintf(`{"id":%q,"job_id":"job_a","adam_id":"1","kind":"song","index":%d,"has_lyrics":false,"status":%q,
		"progress":{"download":0,"decrypt":0,"resolved":false,"remuxed":false,"verified":false,"tagged":false,"saved":false},
		"created_at":"2026-10-30T10:00:00Z","updated_at":"2026-10-30T10:00:0%dZ"}`, id, index, status, index)
}

func TestWaitForJobReportsProgressAndTheEnd(t *testing.T) {
	progressEvery = 0
	t.Cleanup(func() { progressEvery = time.Second })
	var details atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads/job_a":
			if details.Add(1) == 1 {
				fmt.Fprintf(w, `{"job":`+jobJSON+`,"items":[%s,%s],"hooks":[],"event_cursor":5}`, "running", 0,
					itemJSON("i1", 1, "queued"), itemJSON("i2", 2, "queued"))
				return
			}
			fmt.Fprintf(w, `{"job":`+jobJSON+`,"items":[%s,%s],"hooks":[],"event_cursor":9}`, "completed", 2,
				itemJSON("i1", 1, "completed"), itemJSON("i2", 2, "completed"))
		case "/api/v1/downloads/job_a/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "id: 6\nevent: item_completed\ndata: {\"id\":6,\"job_id\":\"job_a\",\"item_id\":\"i1\",\"type\":\"item_completed\",\"payload\":%s,\"created_at\":\"2026-10-30T10:00:01Z\"}\n\n", itemJSON("i1", 1, "completed"))
			fmt.Fprintf(w, "id: 7\nevent: item_completed\ndata: {\"id\":7,\"job_id\":\"job_a\",\"item_id\":\"i2\",\"type\":\"item_completed\",\"payload\":%s,\"created_at\":\"2026-10-30T10:00:02Z\"}\n\n", itemJSON("i2", 2, "completed"))
		default:
			http.NotFound(w, r)
		}
	}))
	out, isErr := s.call(t, "wait_for_job", map[string]any{"job_id": "job_a", "timeout_s": 10})
	if isErr || out["done"] != true {
		t.Fatalf("wait_for_job = %v", out)
	}
	job := out["job"].(map[string]any)
	if job["status"] != "completed" || job["album_progress"].(map[string]any)["percent"].(float64) != 100 {
		t.Errorf("job = %v", job)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.progress) < 2 || s.progress[0] != 0 {
		t.Errorf("progress notifications = %v, want 0 then higher", s.progress)
	}
	for i := 1; i < len(s.progress); i++ {
		if s.progress[i] <= s.progress[i-1] {
			t.Errorf("progress went %v", s.progress)
		}
	}
}

func TestEveryToolAndParameterIsDescribed(t *testing.T) {
	t.Parallel()
	for _, c := range capability.All {
		if c.Tool == "" {
			continue
		}
		tl := tool(c)
		if strings.TrimSpace(tl.Description) == "" {
			t.Errorf("%s has no description", c.Tool)
		}
		props := tl.InputSchema.(map[string]any)["properties"].(map[string]any)
		for name, p := range props {
			if d, _ := p.(map[string]any)["description"].(string); strings.TrimSpace(d) == "" {
				t.Errorf("%s: parameter %s has no description", c.Tool, name)
			}
		}
	}
}

func TestLibraryRecordToolsReachTheirRoutes(t *testing.T) {
	t.Parallel()
	var got sync.Map
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := make([]byte, 512)
		n, _ := r.Body.Read(raw)
		got.Store(r.Method+" "+r.URL.Path, string(raw[:n]))
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		fmt.Fprint(w, `{"status":"queued","id":"pl.x","items":[],"total":0}`)
	}))
	for _, c := range []struct {
		tool, route string
		args        map[string]any
		body        string
	}{
		{"download_resource", "POST /api/v1/library/albums/1/download", map[string]any{"kind": "albums", "id": "1", "codec": "aac", "now": true}, `"codec":"aac"`},
		{"delete_resource", "DELETE /api/v1/library/albums/1", map[string]any{"kind": "albums", "id": "1"}, ""},
	} {
		if out, isErr := s.call(t, c.tool, c.args); isErr {
			t.Errorf("%s failed: %v", c.tool, out)
			continue
		}
		body, ok := got.Load(c.route)
		if !ok {
			t.Errorf("%s did not call %s", c.tool, c.route)
		} else if !strings.Contains(body.(string), c.body) {
			t.Errorf("%s sent %q, want it to hold %q", c.tool, body, c.body)
		}
	}
}

func TestLibraryCheckToolKeepsTheRequestedID(t *testing.T) {
	t.Parallel()
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("check_id") == "7" {
			fmt.Fprint(w, `{"check":{"id":7,"checked":12}}`)
			return
		}
		// Legacy servers return the latest check even for an unknown ID.
		fmt.Fprint(w, `{"check":{"id":8,"checked":37}}`)
	}))
	for _, tc := range []struct {
		args map[string]any
		want float64
	}{{map[string]any{}, 8}, {map[string]any{"check_id": 7}, 7}} {
		out, isErr := s.call(t, "get_library_check", tc.args)
		check, _ := out["check"].(map[string]any)
		if isErr || check["id"] != tc.want {
			t.Errorf("get_library_check(%v) = %v", tc.args, out)
		}
	}
	out, isErr := s.call(t, "get_library_check", map[string]any{"check_id": 9})
	apiErr, _ := out["error"].(map[string]any)
	if !isErr || apiErr["code"] != "resource_not_found" || out["check"] != nil {
		t.Errorf("wrong check returned for missing ID: %v", out)
	}
}

func TestResetResourcePreservesOverwriteConfirmation(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["replace_slots"]) != "[]" {
			t.Errorf("expected an explicit empty selection, got %s", body["replace_slots"])
		}
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":{"code":"overwrite_changed","message":"review again"}}`)
	}))
	args := map[string]any{"kind": "albums", "id": "7", "what": "audio", "replace_slots": nil}
	if out, bad := s.call(t, "reset_resource", args); !bad || errorOf(t, out)["code"] != "invalid_request" || calls.Load() != 0 {
		t.Errorf("null selection = %v, calls = %d, want rejection before sending", out, calls.Load())
	}
	args["replace_slots"] = []string{}
	if out, bad := s.call(t, "reset_resource", args); !bad || errorOf(t, out)["code"] != "overwrite_changed" || calls.Load() != 1 {
		t.Errorf("empty selection = %v, calls = %d, want conflict without retry", out, calls.Load())
	}
}

func TestAccountToolsTakeARegionAndReachTheirRoutes(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts" {
			fmt.Fprint(w, `{"accounts":[{"id":"a1","name":"a","region":"us","state":"active"},{"id":"b2","name":"b","region":"jp","state":"active"}]}`)
			return
		}
		raw := make([]byte, 512)
		n, _ := r.Body.Read(raw)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+string(raw[:n]))
		mu.Unlock()
		fmt.Fprint(w, `{"deleted":"b2","logged_out":true,"kind":"albums","items":[],"total":0}`)
	}))
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"update_account", map[string]any{"account_id": "jp", "library_sync": true, "position": 0}},
		{"delete_account", map[string]any{"account_id": "b2"}},
		{"list_apple_library", map[string]any{"kind": "albums", "account": "jp"}},
		{"sync_apple_library", map[string]any{"account": "us"}},
	} {
		if out, isErr := s.call(t, c.tool, c.args); isErr {
			t.Errorf("%s failed: %v", c.tool, out)
		}
	}
	if out, isErr := s.call(t, "delete_account", map[string]any{"account_id": "fr"}); !isErr || out["error"] == nil {
		t.Errorf("an unknown account should be a tool error: %v", out)
	}
	want := []string{
		`PATCH /api/v1/accounts/b2 {"library_sync":true,"position":0}`,
		"DELETE /api/v1/accounts/b2 ",
		"GET /api/v1/apple-library/albums?account=b2 ",
		`POST /api/v1/apple-library/sync {"account":"a1"}`,
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Errorf("requests = %q, want %q", seen, want)
	}
}

// delete_job deletes as the apps do: it asks for a record's run to take its
// record.
func TestDeleteJobAsksForTheRecord(t *testing.T) {
	t.Parallel()
	var query atomic.Value
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query.Store(r.Method + " " + r.URL.Path + "?" + r.URL.RawQuery)
		fmt.Fprint(w, `{"status":"deleted","deleted":"record","resource":{"kind":"album","id":"100"}}`)
	}))
	out, isErr := s.call(t, "delete_job", map[string]any{"job_id": "job_r"})
	if isErr || out["deleted"] != "record" || query.Load() != "DELETE /api/v1/downloads/job_r?record=true" {
		t.Errorf("delete_job = %v (error %v), request %v", out, isErr, query.Load())
	}
}

func TestExtendedCapabilitiesReachTheirRoutes(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/accounts" {
			fmt.Fprint(w, `{"accounts":[{"id":"a1","name":"a","region":"us","state":"active"},{"id":"b2","name":"b","region":"jp","state":"active"}]}`)
			return
		}
		raw := make([]byte, 512)
		n, _ := r.Body.Read(raw)
		mu.Lock()
		seen = append(seen, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(raw[:n])))
		mu.Unlock()
		fmt.Fprint(w, `{"ok":true}`)
	}))
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"set_rule", map[string]any{"id": "credits", "actions": []any{map[string]any{"processor": "set", "params": map[string]string{"field": "tag", "tag_key": "ORIGINALARTIST", "template": "{artist_raw}"}}}, "conditions": []any{}}},
		{"delete_cloud_library_tracks", map[string]any{"account_id": "jp", "cloud_ids": []any{12, 42}, "mode": "everywhere"}},
		{"list_migrations", nil},
		{"scan_migration", map[string]any{"tool_id": "faststart-m4a-v1", "scope": "db"}},
		{"run_migration", map[string]any{"tool_id": "alac-to-flac-v1", "scope": "db", "cover_mode": "all_jpeg"}},
		{"download_apple_library", map[string]any{"kind": "albums", "account": "jp", "preview": true}},
		{"get_stats", map[string]any{"days": 7}},
		{"list_library_pending", map[string]any{"state": "failed"}},
		{"reset_library_sync", map[string]any{"account": "us"}},
		{"list_hooks", nil},
		{"set_hook", map[string]any{"name": "ntfy", "preset": "ntfy", "values": map[string]any{"topic": "amdl"}}},
	} {
		if out, isErr := s.call(t, tc.tool, tc.args); isErr {
			t.Errorf("%s failed: %v", tc.tool, out)
		}
	}
	want := []string{
		`PUT /api/v1/rules/credits {"actions":[{"params":{"field":"tag","tag_key":"ORIGINALARTIST","template":"{artist_raw}"},"processor":"set"}],"conditions":[]}`,
		`DELETE /api/v1/cloud-library/tracks {"account_id":"jp","cloud_ids":[12,42],"mode":"everywhere"}`,
		"GET /api/v1/system/upgrades",
		`POST /api/v1/system/upgrades/faststart-m4a-v1/scan {"scope":"db"}`,
		`POST /api/v1/system/upgrades/alac-to-flac-v1/run {"cover_mode":"all_jpeg","scope":"db"}`,
		`POST /api/v1/apple-library/download {"account":"b2","kind":"albums","preview":true}`,
		"GET /api/v1/stats?days=7",
		"GET /api/v1/library/pending?state=failed",
		`POST /api/v1/library-sync/reset {"account":"a1"}`,
		"GET /api/v1/hooks",
		`PUT /api/v1/hooks/ntfy {"preset":"ntfy","values":{"topic":"amdl"}}`,
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

func TestRuleLibraryToolsAndBundle(t *testing.T) {
	t.Parallel()
	c, err := client.NewWith(demo.Address, demo.New(time.Now).Transport())
	if err != nil {
		t.Fatal(err)
	}
	s := connectClient(t, c)
	for _, name := range []string{"import_rules", "export_rules", "list_rule_samples", "preview_rules_library"} {
		out, failed := s.callRaw(t, toolSearch, map[string]any{"query": name})
		hits, _ := out["tools"].([]any)
		if failed || len(hits) == 0 || hits[0].(map[string]any)["tool"] != name {
			t.Fatalf("discover %s: %v", name, out)
		}
	}
	const bundle = `{"version":1,"rules":[{"version":1,"actions":[{"processor":"remove_tag","params":{"tag_key":"TITLE"}}]}]}`
	args := map[string]any{"document": bundle}
	if out, failed := s.call(t, "check_rule", args); failed || out["kind"] != "bundle" {
		t.Fatalf("check_rule: %v", out)
	}
	write := map[string]any{"tool": "import_rules", "arguments": args}
	if _, failed := s.callRaw(t, toolCallRead, write); !failed {
		t.Fatal("read tier imported rules")
	}
	if out, failed := s.callRaw(t, toolCallWrite, write); failed || len(out["rules"].([]any)) != 1 {
		t.Fatalf("import_rules: %v", out)
	}
	if out, failed := s.call(t, "export_rules", nil); failed || len(out["rules"].([]any)) != 1 || out["version"] != float64(1) {
		t.Fatalf("export_rules: %v", out)
	}
	samples, failed := s.call(t, "list_rule_samples", map[string]any{"limit": 1})
	if failed || len(samples["samples"].([]any)) != 1 {
		t.Fatalf("list_rule_samples: %v", samples)
	}
	first := samples["samples"].([]any)[0].(map[string]any)
	out, failed := s.call(t, "preview_rules_library", map[string]any{"album_id": first["album_id"], "limit": 1})
	if failed || out["changed"] != float64(1) || out["items"].([]any)[0].(map[string]any)["song_id"] != first["song_id"] {
		t.Fatalf("preview_rules_library: %v", out)
	}
}

func TestEveryToolInputSchemaIsValidJSONSchema(t *testing.T) {
	t.Parallel()
	var walk func(path string, node any)
	walk = func(path string, node any) {
		m, ok := node.(map[string]any)
		if !ok {
			return
		}
		if tv, ok := m["type"]; ok {
			switch typ := tv.(type) {
			case string:
				if typ == "" {
					t.Errorf("%s.type is empty", path)
				}
			case []any:
				if len(typ) == 0 {
					t.Errorf("%s.type is empty array", path)
				}
			default:
				t.Errorf("%s.type = %T (%v), want string", path, tv, tv)
			}
		}
		for _, k := range []string{"description", "format"} {
			if v, ok := m[k]; ok {
				if _, ok := v.(string); !ok {
					t.Errorf("%s.%s = %T (%v), want string", path, k, v, v)
				}
			}
		}
		if items, ok := m["items"]; ok {
			im, ok := items.(map[string]any)
			if !ok || len(im) == 0 {
				t.Errorf("%s.items = %T (%v), want non-empty object", path, items, items)
			} else {
				walk(path+".items", im)
			}
		}
		if anyOf, ok := m["anyOf"]; ok {
			list, ok := anyOf.([]any)
			if !ok || len(list) == 0 {
				t.Errorf("%s.anyOf = %T (%v), want non-empty array", path, anyOf, anyOf)
			} else {
				for i, sub := range list {
					sm, ok := sub.(map[string]any)
					if !ok || len(sm) == 0 {
						t.Errorf("%s.anyOf[%d] = %T (%v), want non-empty object", path, i, sub, sub)
					} else {
						walk(fmt.Sprintf("%s.anyOf[%d]", path, i), sm)
					}
				}
			}
		}
		if props, ok := m["properties"].(map[string]any); ok {
			for k, v := range props {
				sm, ok := v.(map[string]any)
				if !ok || len(sm) == 0 {
					t.Errorf("%s.properties.%s = %T (%v), want non-empty schema object", path, k, v, v)
					continue
				}
				walk(path+".properties."+k, sm)
			}
		}
		if ap, ok := m["additionalProperties"].(map[string]any); ok {
			walk(path+".additionalProperties", ap)
		}
	}
	checkDraft202012 := func(name string, schema any) {
		data, err := json.Marshal(schema)
		if err != nil {
			t.Fatalf("%s: marshal schema: %v", name, err)
		}
		var s jsonschema.Schema
		if err := json.Unmarshal(data, &s); err != nil {
			t.Errorf("%s: invalid Draft 2020-12 schema: %v", name, err)
			return
		}
		if _, err := s.Resolve(nil); err != nil {
			t.Errorf("%s: Draft 2020-12 resolve failed: %v", name, err)
		}
	}
	for _, c := range capability.All {
		if c.Tool == "" {
			continue
		}
		tl := tool(c)
		checkDraft202012(c.Tool, tl.InputSchema)
		walk(c.Tool, tl.InputSchema)
	}
}

func TestCLIMCPSafetyTiersAndSkillCountMatchCapability(t *testing.T) {
	t.Parallel()
	mcpCount := 0
	for _, c := range capability.All {
		if c.Tool == "" {
			continue
		}
		mcpCount++
		if got := effectiveSafety(c); got != c.Safety {
			t.Errorf("%s (%s): MCP effectiveSafety = %s, capability.Safety = %s", c.Tool, c.Command, got, c.Safety)
		}
	}
	wantPhrase := fmt.Sprintf("all %d capabilities", mcpCount)
	if !strings.Contains(skill.Text, wantPhrase) {
		t.Errorf("SKILL.md does not mention %q", wantPhrase)
	}
}

func TestRunReturnsParseErrorOnMalformedJSONAndStaysAlive(t *testing.T) {
	t.Parallel()
	c, err := client.New("http://127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runErr := make(chan error, 1)
	go func() {
		err := Run(ctx, c, "test", inR, outW)
		_ = outW.Close()
		runErr <- err
	}()

	sc := bufio.NewScanner(outR)
	sc.Buffer(nil, 1<<20)
	readMsg := func() map[string]any {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("unexpected EOF reading MCP stdout (err=%v)", sc.Err())
		}
		var msg map[string]any
		if err := json.Unmarshal(sc.Bytes(), &msg); err != nil {
			t.Fatalf("stdout line not valid JSON: %q (%v)", sc.Text(), err)
		}
		return msg
	}
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}

	// 1. Malformed JSON before initialize yields -32700 and keeps session alive.
	send(`{not valid json`)
	msg := readMsg()
	if errObj, _ := msg["error"].(map[string]any); errObj == nil || errObj["code"] != float64(jsonrpc.CodeParseError) {
		t.Fatalf("first malformed line = %v, want -32700 Parse error", msg)
	}

	// 2. Normal initialize handshake succeeds on the same live session.
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`)
	msg = readMsg()
	if msg["id"] != float64(1) || msg["result"] == nil {
		t.Fatalf("initialize = %v, want result for id 1", msg)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// 3. Another malformed JSON line yields -32700; invalid JSON-RPC object yields -32600.
	send(`still-broken`)
	msg = readMsg()
	if errObj, _ := msg["error"].(map[string]any); errObj == nil || errObj["code"] != float64(jsonrpc.CodeParseError) {
		t.Fatalf("second malformed line = %v, want -32700 Parse error", msg)
	}
	send(`{}`)
	msg = readMsg()
	if errObj, _ := msg["error"].(map[string]any); errObj == nil || errObj["code"] != float64(jsonrpc.CodeInvalidRequest) {
		t.Fatalf("empty object = %v, want -32600 Invalid Request", msg)
	}

	// 4. Subsequent valid request still succeeds on the same session.
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	msg = readMsg()
	if msg["id"] != float64(2) || msg["result"] == nil {
		t.Fatalf("tools/list = %v, want result for id 2", msg)
	}

	_ = inW.Close()
	if err := <-runErr; err != nil {
		t.Fatalf("Run returned error %v; want nil on clean EOF", err)
	}
}

func TestRunSupportsMCP20250326JSONRPCBatchingAlongsideParseErrorRecovery(t *testing.T) {
	t.Parallel()
	c, err := client.New("http://127.0.0.1:9")
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	runErr := make(chan error, 1)
	go func() {
		err := Run(ctx, c, "test", inR, outW)
		_ = outW.Close()
		runErr <- err
	}()

	sc := bufio.NewScanner(outR)
	sc.Buffer(nil, 1<<20)
	readRaw := func() []byte {
		t.Helper()
		if !sc.Scan() {
			t.Fatalf("unexpected EOF reading MCP stdout (err=%v)", sc.Err())
		}
		return append([]byte(nil), sc.Bytes()...)
	}
	send := func(line string) {
		t.Helper()
		if _, err := io.WriteString(inW, line+"\n"); err != nil {
			t.Fatalf("write stdin: %v", err)
		}
	}

	// Negotiate MCP 2025-03-26 (which supports JSON-RPC batching).
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"legacy","version":"1"}}}`)
	var initResp map[string]any
	if err := json.Unmarshal(readRaw(), &initResp); err != nil || initResp["result"] == nil {
		t.Fatalf("initialize = %v (err=%v)", initResp, err)
	}
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)

	// Malformed JSON and empty batch return JSON-RPC errors without killing session.
	send(`{bad`)
	var errResp map[string]any
	if err := json.Unmarshal(readRaw(), &errResp); err != nil || errResp["error"].(map[string]any)["code"] != float64(jsonrpc.CodeParseError) {
		t.Fatalf("bad json = %v, want -32700", errResp)
	}
	send(`[]`)
	if err := json.Unmarshal(readRaw(), &errResp); err != nil || errResp["error"].(map[string]any)["code"] != float64(jsonrpc.CodeInvalidRequest) {
		t.Fatalf("empty batch = %v, want -32600", errResp)
	}

	// Valid MCP 2025-03-26 JSON-RPC batch array returns a JSON array with both responses.
	send(`[{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}},{"jsonrpc":"2.0","id":3,"method":"ping","params":{}}]`)
	var batchResp []map[string]any
	rawBatch := readRaw()
	if err := json.Unmarshal(rawBatch, &batchResp); err != nil || len(batchResp) != 2 {
		t.Fatalf("batch response = %s (err=%v), want 2-element JSON array", rawBatch, err)
	}
	gotIDs := map[float64]bool{}
	for _, item := range batchResp {
		if item["result"] == nil {
			t.Fatalf("batch item missing result: %v", item)
		}
		gotIDs[item["id"].(float64)] = true
	}
	if !gotIDs[2] || !gotIDs[3] {
		t.Fatalf("batch response ids = %v, want 2 and 3", gotIDs)
	}

	_ = inW.Close()
	if err := <-runErr; err != nil {
		t.Fatalf("Run returned error %v; want nil on clean EOF", err)
	}
}

func TestStartDownloadTracksPendingSongToJobID(t *testing.T) {
	t.Parallel()
	const songURL = "https://music.apple.com/us/song/idol/1680872726"
	var polls atomic.Int32
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"accepted":1,"rejected":0,"results":[{"url":%q,"status":"pending","pending_id":9}]}`, songURL)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/9":
			switch polls.Add(1) {
			case 1:
				fmt.Fprint(w, `{"pending_id":9,"kind":"song","catalog_id":"1680872726","status":"resolving","updated_at":"2026-10-30T10:00:00Z"}`)
			case 2:
				fmt.Fprint(w, `{"pending_id":9,"kind":"song","catalog_id":"1680872726","status":"queued_for_picker","resource":{"kind":"album","id":"1680872700"},"updated_at":"2026-10-30T10:00:01Z"}`)
			default:
				fmt.Fprint(w, `{"pending_id":9,"kind":"song","catalog_id":"1680872726","status":"job_created","resource":{"kind":"album","id":"1680872700"},"job_ids":["job_a"],"updated_at":"2026-10-30T10:00:02Z"}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	// Default resolve wait follows pending_id to a real job_id + resource.
	out, isErr := s.call(t, "start_download", map[string]any{"urls": []string{songURL}})
	if isErr {
		t.Fatalf("start_download failed: %v", out)
	}
	acc := out["accepted"].([]any)
	if len(acc) != 1 {
		t.Fatalf("accepted = %v", acc)
	}
	item := acc[0].(map[string]any)
	if item["status"] != "accepted" || item["job_id"] != "job_a" || item["pending_id"] != float64(9) {
		t.Fatalf("start_download resolved item = %v, want status=accepted job_id=job_a pending_id=9", item)
	}
	res, _ := item["resource"].(map[string]any)
	if res == nil || res["kind"] != "album" || res["id"] != "1680872700" {
		t.Fatalf("resource = %v, want album 1680872700", res)
	}

	// resolve_timeout_s=0 returns pending_id immediately without polling and hints get_library_pending.
	polls.Store(0)
	outImmediate, isErr := s.call(t, "start_download", map[string]any{"urls": []string{songURL}, "resolve_timeout_s": 0})
	if isErr {
		t.Fatalf("start_download immediate failed: %v", outImmediate)
	}
	imm := outImmediate["accepted"].([]any)[0].(map[string]any)
	if imm["status"] != "pending" || imm["pending_id"] != float64(9) || polls.Load() != 0 {
		t.Fatalf("immediate item = %v (polls=%d), want status=pending pending_id=9 polls=0", imm, polls.Load())
	}
	if hint, _ := imm["hint"].(string); !strings.Contains(hint, "get_library_pending") {
		t.Fatalf("immediate hint = %q, want mention of get_library_pending", hint)
	}
}

func TestStartDownloadSharesBatchDeadlineAndPropagatesBackendErrors(t *testing.T) {
	t.Parallel()
	const (
		u1   = "https://music.apple.com/us/song/a/1001"
		u2   = "https://music.apple.com/us/song/b/1002"
		u3   = "https://music.apple.com/us/song/c/1003"
		uErr = "https://music.apple.com/us/song/e/1500"
	)
	s := connect(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			var req struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.WriteHeader(http.StatusAccepted)
			if len(req.URLs) == 1 && req.URLs[0] == uErr {
				fmt.Fprintf(w, `{"accepted":1,"rejected":0,"results":[{"url":%q,"status":"pending","pending_id":500}]}`, uErr)
				return
			}
			fmt.Fprintf(w, `{"accepted":3,"rejected":0,"results":[
				{"url":%q,"status":"pending","pending_id":101},
				{"url":%q,"status":"pending","pending_id":102},
				{"url":%q,"status":"pending","pending_id":103}
			]}`, u1, u2, u3)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/library/pending/10"):
			fmt.Fprintf(w, `{"pending_id":%s,"status":"resolving","updated_at":"2026-10-30T10:00:00Z"}`, strings.TrimPrefix(r.URL.Path, "/api/v1/library/pending/"))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/pending/500":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"code":"store_error","message":"sqlite failed"}}`)
		default:
			http.NotFound(w, r)
		}
	}))

	// 1. 3 unresolved pending URLs with resolve_timeout_s=1 MUST share one 1s deadline (< 2s, NOT 3s+).
	start := time.Now()
	out, isErr := s.call(t, "start_download", map[string]any{"urls": []string{u1, u2, u3}, "resolve_timeout_s": 1})
	elapsed := time.Since(start)
	if isErr {
		t.Fatalf("batch timeout returned tool error: %v", out)
	}
	if elapsed > 2200*time.Millisecond {
		t.Fatalf("3 pending URLs with resolve_timeout_s=1 took %v, want single shared ~1s deadline", elapsed)
	}
	acc := out["accepted"].([]any)
	if len(acc) != 3 {
		t.Fatalf("accepted = %v, want 3 pending items", acc)
	}
	for _, raw := range acc {
		item := raw.(map[string]any)
		if item["status"] != "pending" || !strings.Contains(item["hint"].(string), "get_library_pending") {
			t.Fatalf("timed out item = %v, want status=pending with get_library_pending hint", item)
		}
	}

	// 2. HTTP 500 during pending resolution MUST return a tool error, NOT a fake "still resolving" hint.
	errOut, isErr := s.call(t, "start_download", map[string]any{"urls": []string{uErr}, "resolve_timeout_s": 2})
	if !isErr {
		t.Fatalf("HTTP 500 masked as success: %v", errOut)
	}
	errObj, _ := errOut["error"].(map[string]any)
	if errObj == nil || errObj["code"] != "store_error" {
		t.Fatalf("HTTP 500 error = %v, want store_error", errOut)
	}
}
