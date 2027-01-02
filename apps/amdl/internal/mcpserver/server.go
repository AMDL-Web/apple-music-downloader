// Package mcpserver serves AMDL's capabilities to an MCP client through four
// safety-partitioned progressive-disclosure tools (search_tools, call_read,
// call_write, call_destructive) over stdio. Each underlying capability comes
// from internal/capability, its input schema from internal/api/openapi.yaml,
// and each call goes to an amdl server through internal/client.
package mcpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"amdl/apps/amdl/internal/jobview"
	"amdl/internal/capability"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/progress"
)

// Rules are the sentences the instructions share, word for word, with the
// agent skill (apps/amdl/skill), which a test checks.
var rules = []string{
	"Find music with search_catalog (or list_artist_albums for an artist hit), pass the hits' url values to start_download, then follow each job_id with wait_for_job, calling it again while it answers done=false.",
	"Signing in to Apple is done by a person, never by an agent: do not ask for, type, read or store an Apple ID password or two-step code.",
	"Do not route around a refusal.",
	"For processing rules, fetch the guide at guide_url from list_rule_catalog. Include positive and negative tests, then call check_rule with the rule or bundle JSON text. Inspect chain and per-rule differences until verified is true. Use preview_rules_library to check the impact on library tracks. Only with user approval, append enabled rules with import_rules or create one named rule with set_rule and create_only=true, then read back list_rules.",
}

const (
	toolSearch          = "search_tools"
	toolCallRead        = "call_read"
	toolCallWrite       = "call_write"
	toolCallDestructive = "call_destructive"
)

type capabilityEntry struct {
	cap    capability.Capability
	safety capability.Safety
	tool   *mcp.Tool
	schema map[string]any
	run    runner
}

type registry struct {
	caps  []capability.Capability
	byID  map[string]capabilityEntry
	order []capabilityEntry
}

func buildRegistry(c *client.Client) *registry {
	h := handlers{c: c}
	custom := h.custom()
	r := &registry{byID: make(map[string]capabilityEntry)}
	for _, cap := range capability.All {
		if cap.Tool == "" {
			continue
		}
		t := tool(cap)
		run, ok := custom[cap.Tool]
		if !ok {
			run = h.passthrough(cap)
		}
		e := capabilityEntry{
			cap:    cap,
			safety: effectiveSafety(cap),
			tool:   t,
			schema: t.InputSchema.(map[string]any),
			run:    run,
		}
		r.caps = append(r.caps, cap)
		r.byID[cap.Tool] = e
		r.order = append(r.order, e)
	}
	return r
}

func buildInstructions(reg *registry) string {
	var b strings.Builder
	b.WriteString("amdl downloads music from Apple Music through an amdl server using 4 progressive-disclosure tools: ")
	b.WriteString("search_tools (discover capabilities and input schemas), call_read (read-only), call_write (non-destructive writes), and call_destructive (destructive or high-impact — confirm with the user first).\n")
	b.WriteString(rules[0])
	b.WriteString("\nQuick start: call_read(tool=\"search_catalog\", arguments={term, types?, limit?}), call_write(tool=\"start_download\", arguments={urls}), call_read(tool=\"wait_for_job\", arguments={job_id}), call_read(tool=\"get_status\"). Call search_tools to inspect parameters for any other capability.\n")
	b.WriteString("Capabilities by group:\n")
	for _, g := range capability.Groups {
		var names []string
		for _, e := range reg.order {
			if e.cap.Group == g {
				names = append(names, e.cap.Tool)
			}
		}
		if len(names) > 0 {
			fmt.Fprintf(&b, "- %s: %s\n", g, strings.Join(names, ", "))
		}
	}
	b.WriteString(rules[1])
	b.WriteString("\nA tool error carries a code and often a hint. ")
	b.WriteString(rules[2])
	b.WriteString("\n")
	b.WriteString(rules[3])
	return b.String()
}

// New returns an MCP server exposing AMDL's capabilities through four
// safety-partitioned progressive-disclosure tools calling the server behind c.
func New(c *client.Client, version string) *mcp.Server {
	reg := buildRegistry(c)
	s := mcp.NewServer(&mcp.Implementation{Name: "amdl", Title: "AMDL", Version: version},
		&mcp.ServerOptions{Instructions: buildInstructions(reg)})

	for _, mt := range metaTools(reg) {
		s.AddTool(mt.tool, wrap(mt.schema, mt.run))
	}
	return s
}

type metaToolDef struct {
	tool   *mcp.Tool
	schema map[string]any
	run    runner
}

func metaTools(reg *registry) []metaToolDef {
	searchSchema := obj(map[string]any{
		"query":          withDescription(str, "Task keywords or capability name, such as \"retry failed download\" or \"reset_resource\". Omit to browse capabilities."),
		"group":          withDescription(map[string]any{"type": "string", "enum": capability.Groups}, "Optional domain group filter."),
		"safety":         withDescription(map[string]any{"type": "string", "enum": []string{string(capability.Read), string(capability.Write), string(capability.Destructive)}}, "Optional effective safety tier filter."),
		"limit":          map[string]any{"type": "integer", "minimum": 1, "maximum": len(reg.order), "description": "Maximum capabilities to return (default 5 with query, all when browsing)."},
		"include_schema": withDescription(toggle, "Include each capability's input_schema (default true with query, false when browsing)."),
	})
	callSchema := func(toolDesc string) map[string]any {
		return obj(map[string]any{
			"tool":      withDescription(str, toolDesc),
			"arguments": map[string]any{"type": "object", "description": "Arguments matching the capability's input_schema; omit when it takes none."},
		}, "tool")
	}

	readSchema := callSchema("Exact read-only capability name, such as search_catalog, wait_for_job, or get_status.")
	writeSchema := callSchema("Exact write capability name, such as start_download, retry_job, or download_resource.")
	destructiveSchema := callSchema("Exact destructive capability name, such as cancel_job, delete_job, reset_resource, or set_config.")

	return []metaToolDef{
		{
			tool: &mcp.Tool{
				Name:        toolSearch,
				Description: "Search AMDL capabilities by task, name, group, or safety tier and return each match's exact name, caller (call_read, call_write, or call_destructive), description, and JSON input schema.",
				InputSchema: searchSchema,
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(false)},
			},
			schema: searchSchema,
			run:    reg.searchTools,
		},
		{
			tool: &mcp.Tool{
				Name:        toolCallRead,
				Description: "Invoke a read-only AMDL capability (catalog search/lookup, job status and wait_for_job, library and Apple library queries, cloud transfer previews, accounts, config, logs). Use search_tools to inspect parameters.",
				InputSchema: readSchema,
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: ptr(true)},
			},
			schema: readSchema,
			run:    reg.callTier(capability.Read),
		},
		{
			tool: &mcp.Tool{
				Name:        toolCallWrite,
				Description: "Invoke a non-destructive write AMDL capability (start_download, retry_job, move_job, download_resource, repair_resource_alac, pause_resource, resume_resource, check_library, sync_apple_library, cloud uploads and transfers, update_account). Use search_tools to inspect parameters.",
				InputSchema: writeSchema,
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
			},
			schema: writeSchema,
			run:    reg.callTier(capability.Write),
		},
		{
			tool: &mcp.Tool{
				Name:        toolCallDestructive,
				Description: "Invoke a destructive or high-impact AMDL capability (cancel_job, delete_job, clear_queue, clear_downloads, reset_resource, delete_resource, delete_account, delete_cloud_library_tracks, set_config). Confirm with the user first.",
				InputSchema: destructiveSchema,
				Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: ptr(true), OpenWorldHint: ptr(true)},
			},
			schema: destructiveSchema,
			run:    reg.callTier(capability.Destructive),
		},
	}
}

func (r *registry) searchTools(_ context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	query, _ := args["query"].(string)
	query = strings.TrimSpace(query)
	group, _ := args["group"].(string)
	if group != "" && !slices.Contains(capability.Groups, group) {
		return nil, argError{fmt.Sprintf("group must be one of %s", strings.Join(capability.Groups, ", "))}
	}
	safety, _ := args["safety"].(string)
	if safety != "" && safety != string(capability.Read) && safety != string(capability.Write) && safety != string(capability.Destructive) {
		return nil, argError{"safety must be one of read, write, destructive"}
	}

	var pool []capability.Capability
	for _, e := range r.order {
		if group != "" && e.cap.Group != group {
			continue
		}
		if safety != "" && string(e.safety) != safety {
			continue
		}
		pool = append(pool, e.cap)
	}

	matched := pool
	if query != "" {
		matched = capability.SearchTools(pool, query)
	}

	limit := len(matched)
	if query != "" {
		limit = 5
	}
	if _, hasLimit := args["limit"]; hasLimit {
		limit = intArg(args, "limit", limit)
		if limit < 1 || limit > len(r.order) {
			return nil, argError{fmt.Sprintf("limit must be between 1 and %d", len(r.order))}
		}
	}
	includeSchema := query != ""
	if v, ok := args["include_schema"].(bool); ok {
		includeSchema = v
	}

	total := len(matched)
	if len(matched) > limit {
		matched = matched[:limit]
	}
	items := make([]map[string]any, 0, len(matched))
	for _, c := range matched {
		e := r.byID[c.Tool]
		item := map[string]any{
			"tool":        c.Tool,
			"caller":      callerFor(e.safety),
			"group":       c.Group,
			"safety":      e.safety,
			"description": e.tool.Description,
			"annotations": e.tool.Annotations,
		}
		if includeSchema {
			item["input_schema"] = e.schema
		}
		items = append(items, item)
	}
	return map[string]any{"tools": items, "total": total}, nil
}

func (r *registry) callTier(tier capability.Safety) runner {
	return func(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (any, error) {
		name, err := stringArg(args, "tool")
		if err != nil {
			return nil, err
		}
		entry, ok := r.byID[name]
		if !ok {
			var details json.RawMessage
			if near := capability.SuggestTools(r.caps, name); len(near) > 0 {
				details, _ = json.Marshal(map[string]any{"did_you_mean": near})
			}
			return nil, toolError{
				code:    "unknown_tool",
				msg:     fmt.Sprintf("unknown tool %q; use %s to find available capabilities", name, toolSearch),
				details: details,
			}
		}
		if entry.safety != tier {
			want := callerFor(entry.safety)
			details, _ := json.Marshal(map[string]any{"expected_caller": want, "safety": entry.safety})
			return nil, toolError{
				code:    "wrong_safety_tier",
				msg:     fmt.Sprintf("%s is a %s tool; invoke it with %s instead", name, entry.safety, want),
				details: details,
			}
		}
		inner := map[string]any{}
		if raw, ok := args["arguments"].(map[string]any); ok {
			for k, v := range raw {
				inner[k] = v
			}
		}
		if err := checkArgs(entry.schema, inner); err != nil {
			return nil, argError{fmt.Sprintf("%s: %s (call %s with query %q to inspect its input_schema)", name, err.Error(), toolSearch, name)}
		}
		return entry.run(ctx, req, inner)
	}
}

func effectiveSafety(c capability.Capability) capability.Safety {
	return c.Safety
}

func callerFor(s capability.Safety) string {
	switch s {
	case capability.Read:
		return toolCallRead
	case capability.Write:
		return toolCallWrite
	default:
		return toolCallDestructive
	}
}

// Run serves the tools over in and out, the process's stdin and stdout, until
// ctx ends or the client leaves. A line-level pre-filter intercepts malformed
// JSON (-32700) and invalid JSON-RPC frames (-32600) before the SDK's
// IOTransport so the session stays alive while preserving full SDK protocol
// version negotiation and MCP 2025-03-26 JSON-RPC batch support.
func Run(ctx context.Context, c *client.Client, version string, in io.Reader, out io.Writer) error {
	pr, pw := io.Pipe()
	sw := &syncWriteCloser{w: out}
	go filterStdioFrames(in, pw, sw, mcp.DefaultMaxLineLength)
	err := New(c, version).Run(ctx, &mcp.IOTransport{
		Reader: pr,
		Writer: sw,
	})
	_ = pr.Close()
	return err
}

// syncWriteCloser serializes full newline-delimited frames written by the SDK
// transport and by the malformed-frame error writer, without closing the
// caller's underlying writer (such as os.Stdout).
type syncWriteCloser struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriteCloser) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (s *syncWriteCloser) Close() error { return nil }

func filterStdioFrames(in io.Reader, pw *io.PipeWriter, sw *syncWriteCloser, maxLine int) {
	defer func() { _ = pw.Close() }()
	if maxLine <= 0 {
		maxLine = mcp.DefaultMaxLineLength
	}
	br := bufio.NewReader(in)
	for {
		line, tooLong, err := readLineBounded(br, maxLine)
		if tooLong {
			if werr := writeJSONRPCError(sw, jsonrpc.CodeParseError, "Parse error: frame exceeds maximum line length"); werr != nil {
				return
			}
			if err != nil {
				return
			}
			continue
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			if !json.Valid(trimmed) {
				if werr := writeJSONRPCError(sw, jsonrpc.CodeParseError, "Parse error"); werr != nil {
					return
				}
			} else if verr := validateJSONRPCFrame(trimmed); verr != nil {
				if werr := writeJSONRPCError(sw, jsonrpc.CodeInvalidRequest, "Invalid Request: "+verr.Error()); werr != nil {
					return
				}
			} else {
				frame := make([]byte, len(trimmed)+1)
				copy(frame, trimmed)
				frame[len(trimmed)] = '\n'
				if _, werr := pw.Write(frame); werr != nil {
					return
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func validateJSONRPCFrame(trimmed []byte) error {
	if trimmed[0] == '[' {
		var batch []json.RawMessage
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			return err
		}
		if len(batch) == 0 {
			return errors.New("empty batch")
		}
		seenIDs := map[any]bool{}
		for _, elem := range batch {
			msg, err := jsonrpc.DecodeMessage(elem)
			if err != nil {
				return err
			}
			if req, ok := msg.(*jsonrpc.Request); ok && req.ID.IsValid() {
				rawID := req.ID.Raw()
				if seenIDs[rawID] {
					return fmt.Errorf("duplicate batch request id %v", rawID)
				}
				seenIDs[rawID] = true
			}
		}
		return nil
	}
	_, err := jsonrpc.DecodeMessage(trimmed)
	return err
}

func readLineBounded(br *bufio.Reader, maxLine int) (line []byte, tooLong bool, err error) {
	for {
		frag, rerr := br.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(frag) > maxLine {
				tooLong = true
				line = nil
			} else {
				line = append(line, frag...)
			}
		}
		if rerr == bufio.ErrBufferFull {
			continue
		}
		return line, tooLong, rerr
	}
}

func writeJSONRPCError(w io.Writer, code int64, message string) error {
	payload, err := json.Marshal(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      any    `json:"id"`
		Error   struct {
			Code    int64  `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		JSONRPC: "2.0",
		ID:      nil,
		Error: struct {
			Code    int64  `json:"code"`
			Message string `json:"message"`
		}{Code: code, Message: message},
	})
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	_, err = w.Write(payload)
	return err
}

type runner func(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (any, error)

// wrap decodes the arguments, checks them against the tool's schema and turns
// the result or error into a tool result: the JSON as text, once. The tools
// declare no output schema, so structured content would only repeat it.
func wrap(schema map[string]any, run runner) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := map[string]any{}
		if len(req.Params.Arguments) > 0 {
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return errorResult("invalid_request", "arguments are not a JSON object: "+err.Error(), nil), nil
			}
		}
		if err := checkArgs(schema, args); err != nil {
			return errorResult("invalid_request", err.Error(), nil), nil
		}
		out, err := run(ctx, req, args)
		if err != nil {
			var api *client.APIError
			if errors.As(err, &api) {
				return errorResult(api.Code, api.Message, api.Details), nil
			}
			var te toolError
			if errors.As(err, &te) {
				return errorResult(te.code, te.msg, te.details), nil
			}
			var ae argError
			if errors.As(err, &ae) {
				return errorResult("invalid_request", ae.msg, nil), nil
			}
			return unreachable(err), nil
		}
		raw, err := toJSON(out)
		if err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
	}
}

// checkArgs rejects an argument the tool does not declare and one of the wrong
// JSON type, naming the field. Null usually counts as absent, but omitting
// replace_slots would opt a reset out of overwrite checks.
func checkArgs(schema map[string]any, args map[string]any) error {
	props, _ := schema["properties"].(map[string]any)
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if _, ok := props[name]; !ok {
			return fmt.Errorf("unknown argument %q; %s", name, takes(props))
		}
	}
	for _, name := range names {
		if args[name] == nil && name != "replace_slots" {
			delete(args, name)
			continue
		}
		prop, _ := props[name].(map[string]any)
		if want := wantType(prop, args[name]); want != "" {
			return fmt.Errorf("%s must be %s", name, want)
		}
	}
	return nil
}

func takes(props map[string]any) string {
	if len(props) == 0 {
		return "this tool takes no arguments"
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Strings(names)
	return "this tool takes " + strings.Join(names, ", ")
}

// wantType names the JSON type a property asks for when v is not one, and is
// empty when v fits or the schema states no plain type.
func wantType(prop map[string]any, v any) string {
	t, _ := prop["type"].(string)
	switch t {
	case "string":
		if _, ok := v.(string); !ok {
			return "a string"
		}
	case "integer":
		if n, ok := v.(float64); !ok || n != math.Trunc(n) {
			return "a whole number"
		}
	case "number":
		if _, ok := v.(float64); !ok {
			return "a number"
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			return "true or false"
		}
	case "object":
		if _, ok := v.(map[string]any); !ok {
			return "an object"
		}
	case "array":
		items, _ := prop["items"].(map[string]any)
		want := "an array"
		switch items["type"] {
		case "string":
			want = "an array of strings"
		case "object":
			want = "an array of objects"
		}
		list, ok := v.([]any)
		if !ok {
			return want
		}
		for _, x := range list {
			if wantType(items, x) != "" {
				return want
			}
		}
	}
	return ""
}

func errorResult(code, message string, details json.RawMessage) *mcp.CallToolResult {
	body := map[string]any{"code": code, "message": message}
	if len(details) > 0 {
		body["details"] = details
	}
	raw, _ := json.Marshal(map[string]any{"error": body}) // strings and raw JSON
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

// unreachableHint is what an agent can do when the server does not answer.
const unreachableHint = "start the amdl backend (amdl service start, or amdl serve), or give amdl mcp --server <url> in this MCP client's config"

// unreachable is the tool error for a server that did not answer: every tool
// says it the same way, naming the address rather than the request.
func unreachable(err error) *mcp.CallToolResult {
	msg := err.Error()
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		if u, perr := url.Parse(urlErr.URL); perr == nil {
			msg = "the amdl server does not answer at " + u.Scheme + "://" + u.Host
		}
	}
	raw, _ := json.Marshal(map[string]any{"error": map[string]any{ // strings only
		"code": "server_unreachable", "message": msg, "hint": unreachableHint}})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}

type argError struct{ msg string }

func (e argError) Error() string { return e.msg }

type toolError struct {
	code    string
	msg     string
	details json.RawMessage
}

func (e toolError) Error() string { return e.msg }

func toJSON(v any) (json.RawMessage, error) {
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(v)
}

// tool describes a capability as an MCP tool.
func tool(c capability.Capability) *mcp.Tool {
	t := &mcp.Tool{Name: c.Tool, Description: or(c.ToolSummary, c.Summary) + ".", InputSchema: inputSchema(c)}
	s := effectiveSafety(c)
	ann := &mcp.ToolAnnotations{ReadOnlyHint: s == capability.Read, OpenWorldHint: ptr(openWorld[c.Tool])}
	if s != capability.Read {
		ann.DestructiveHint = ptr(s == capability.Destructive)
		ann.IdempotentHint = idempotent[c.Tool]
	}
	t.Annotations = ann
	return t
}

// openWorld are the tools that contact Apple's external services or a
// configured remote repair endpoint rather than only the amdl server's own state.
var openWorld = map[string]bool{"search_catalog": true, "list_artist_albums": true, "get_album": true, "get_playlist": true, "lookup_link": true, "probe_quality": true, "repair_resource_alac": true, "sync_apple_library": true, "list_cloud_library_tracks": true, "edit_cloud_library_tracks": true, "delete_cloud_library_tracks": true, "create_cloud_library_upload": true, "preview_cloud_library_transfer": true, "create_cloud_library_transfer": true, "retry_cloud_library_job": true}

// idempotent are the changing tools that a repeat leaves as the first call did.
var idempotent = map[string]bool{
	"start_download": true, "cancel_job": true, "delete_job": true, "move_job": true,
	"pause_resource": true, "resume_resource": true,
	"delete_library_pending": true, "reset_library_sync": true,
	"set_hooks_enabled": true, "delete_hook": true,
	"reorder_rules": true, "delete_rule": true,
	"cancel_migration": true, "dismiss_migration": true,
}

func ptr[T any](v T) *T { return &v }

// inputSchema is the JSON Schema of a tool's arguments: the custom ones'
// declared below, the rest the operation's parameters and body fields.
func inputSchema(c capability.Capability) map[string]any {
	if s, ok := customSchemas[c.Tool]; ok {
		return s
	}
	op := capability.Lookup(c.Ops[0])
	props := map[string]any{}
	var required []string
	describe := func(name string, schema map[string]any, desc string) map[string]any {
		if d, ok := paramDescriptions[c.Tool+"."+name]; ok {
			desc = d
		} else if d, ok := paramDescriptions[name]; ok && desc == "" {
			desc = d
		}
		return withDescription(schema, desc)
	}
	for _, p := range op.Params {
		props[p.Name] = describe(p.Name, p.Schema, p.Description)
		if p.Required {
			required = append(required, p.Name)
		}
	}
	for _, f := range op.BodyFields() {
		props[f.Name] = describe(f.Name, f.Schema, f.Description)
		if f.Required {
			required = append(required, f.Name)
		}
	}
	if paletteTools[c.Tool] {
		props[paletteArg] = withDescription(toggle, "Keep the artwork color fields (artwork_bg_color, artwork_text_color1 to 4), which are left out by default.")
	}
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

// paramDescriptions word the parameters whose spec description is missing or
// written for an HTTP client: by "tool.param", else by parameter name where the
// spec has none.
var paramDescriptions = map[string]string{
	"job_id":                        "The job's id, job_<32 hex>.",
	"url":                           "One Apple Music link, such as the url of a search hit.",
	"search_catalog.types":          "The groups to search: any of songs, albums, playlists, artists, music-videos; default all five.",
	"search_catalog.storefront":     storefrontRef,
	"list_artist_albums.storefront": storefrontRef,
	"get_album.storefront":          storefrontRef,
	"get_playlist.storefront":       storefrontRef,
	"get_logs.cursor":               "Only entries after this sequence number: the next_cursor of the previous page.",
	"get_logs.limit":                "Maximum number of entries to return; default 200.",

	"update_account.account_id":                  accountRef,
	"delete_account.account_id":                  accountRef,
	"update_account.library_sync":                "Poll the account's library for new albums to download; takes effect while library_sync.enabled is on.",
	"update_account.apple_library":               "Keep a local copy of the account's Apple Music library.",
	"list_apple_library.account":                 accountRef + " Omit for the default account.",
	"list_apple_library_playlist_tracks.account": accountRef + " Omit for the default account.",
	"sync_apple_library.account":                 accountRef + " Omit for the default account.",
	"download_apple_library.account":             accountRef + " Omit for the default account.",
	"reset_library_sync.account":                 accountRef + " Omit for the default account.",
	"set_hooks_enabled.enabled":                  "Set true to enable job hooks globally, or false to disable every hook.",
	"set_hook.type":                              "Hook type; only \"webhook\" can be created or edited through the API.",
	"set_hook.enabled":                           "Set true to enable this hook or false to disable it; omit to keep the current value.",
	"set_rule.enabled":                           "Set true to enable this processing rule or false to disable it; omit to keep the current value.",
	"reorder_rules.ids":                          "Ordered list containing every configured rule id exactly once.",
	"preview_rules_library.draft_rule":           "Optional unsaved rule merged by ID or appended for all selected tracks.",
	"preview_rules.draft_rule":                   "Optional unsaved rule merged in-place or appended for live preview.",
}

const storefrontRef = "A two-letter storefront such as us or jp. Valid values are the regions of the logged-in accounts (the region of each account in list_accounts); omit it for the default account's region. Search in another region to find what its catalog has; each hit's url carries that storefront."

const accountRef = "An account id from list_accounts, an Apple ID, or a region such as jp when exactly one active account serves it."

// paletteTools are the tools whose answer carries the artwork color palette of
// each hit, which a model has no use for; paletteArg brings it back.
var paletteTools = map[string]bool{"search_catalog": true, "list_artist_albums": true, "get_album": true, "get_playlist": true, "lookup_link": true}

const paletteArg = "artwork_colors"

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func withDescription(schema map[string]any, desc string) map[string]any {
	out := make(map[string]any, len(schema)+1)
	for k, v := range schema {
		out[k] = v
	}
	if desc != "" {
		out["description"] = strings.Join(strings.Fields(desc), " ")
	}
	return out
}

func obj(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

var (
	str    = map[string]any{"type": "string"}
	strs   = map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	jobID  = map[string]any{"type": "string", "description": "The job's id, job_<32 hex>."}
	toggle = map[string]any{"type": "boolean"}
)

var customSchemas = map[string]map[string]any{
	"start_download": obj(map[string]any{
		"urls":                withDescription(strs, "Apple Music links or search hit URLs. A song selects one track in its parent album. Submit the album URL without ?i= to download the rest."),
		"include":             withDescription(map[string]any{"type": "string", "enum": []string{"all", "albums", "singles", "live", "compilations", "appears_on", "music_videos", "raw"}}, "For an artist link, which Apple Music shelf to download: all (default, the four primary shelves excluding appears_on), albums, singles, live, compilations, appears_on, music_videos, or raw (Apple's unfiltered /artists/{id}/albums list including alternate editions and guest credits)."),
		"codec_priority":      withDescription(strs, "Codec order for this download, such as [\"alac\",\"aac\"]; omit for the server's setting."),
		"codec_fallback":      withDescription(toggle, "Fall back to the next codec when one is unavailable; omit for the server's setting."),
		"max_sample_rate":     map[string]any{"type": "integer", "description": "Highest ALAC sample rate in Hz."},
		"max_bit_depth":       map[string]any{"type": "integer", "description": "Highest ALAC bit depth."},
		"music_video_quality": withDescription(map[string]any{"type": "string", "enum": []string{"2160p", "1080p", "720p", "480p", "sd"}}, "Maximum music video resolution tier (2160p, 1080p, 720p, 480p, sd); omit for the server's setting."),
		"resolve_timeout_s":   map[string]any{"type": "integer", "minimum": 0, "maximum": 60, "description": "Seconds to wait (shared across the batch) for pending links needing catalog resolution so job_id/job_ids are returned directly; default 15, pass 0 to return pending_id immediately and follow up with get_library_pending."},
	}, "urls"),
	"delete_job": obj(map[string]any{
		"job_id": withDescription(str, "The finished job to delete; a record's run deletes its record."),
	}, "job_id"),
	"list_jobs": obj(map[string]any{
		"status": withDescription(strs, "Job statuses to keep: queued, running, completed, failed, cancelled."),
		"type":   withDescription(strs, "Exact stored types: album (including selected songs), playlist, music-video or station. Deprecated song and artist match imported history only."),
		"q":      withDescription(str, "Text to find in the title, artist name or link."),
		"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "description": "Jobs per page, default 50."},
		"offset": map[string]any{"type": "integer", "minimum": 0, "description": "Jobs to skip, default 0; pass offset plus the rows returned to read the next page."},
	}),
	"get_job": obj(map[string]any{
		"job_id": jobID,
		"detail": map[string]any{"type": "string", "enum": []string{"summary", "full"},
			"description": "summary (default): the job, its album progress and one short entry per track; full: every field the API has."},
	}, "job_id"),
	"wait_for_job": obj(map[string]any{
		"job_id":    jobID,
		"timeout_s": map[string]any{"type": "integer", "minimum": 1, "maximum": maxWait, "description": "How long to wait, default 120 seconds. On done=false call again. A finished job answers done=true at once, with hooks_running=true while its post-download hooks still run."},
	}, "job_id"),
	"get_status": obj(map[string]any{}),
	"get_config": obj(map[string]any{
		"keys": withDescription(strs, "Dotted keys such as download.quality_priority; omit for the whole runtime config."),
	}),
	"set_config": obj(map[string]any{
		"changes": map[string]any{"type": "object", "description": "Dotted runtime config keys and their new values, such as {\"logging.level\": \"debug\"}."},
	}, "changes"),
}

// progressEvery is the least time between two progress notifications.
var progressEvery = time.Second

// pendingPollInterval bounds how frequently start_download polls pending_adds
// while resolving a single-song link.
var pendingPollInterval = jobview.DefaultPendingPoll

const (
	defaultResolveTimeoutS = 15
	maxResolveTimeoutS     = 60
)

// maxWait bounds one wait_for_job call, so a client that drops the request
// stream loses at most this much and simply calls again.
const maxWait = 300

type handlers struct{ c *client.Client }

func (h handlers) custom() map[string]runner {
	return map[string]runner{
		"start_download": h.startDownload,
		"list_jobs":      h.listJobs,
		"delete_job":     h.deleteJob,
		"get_job":        h.getJob,
		"wait_for_job":   h.waitForJob,
		"get_status":     h.getStatus,
		"get_config":     h.getConfig,
		"set_config":     h.setConfig,
	}
}

// passthrough sends the operation built from the arguments and returns the
// answer as is.
func (h handlers) passthrough(c capability.Capability) runner {
	op := capability.Lookup(c.Ops[0])
	return func(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
		keepPalette := false
		if paletteTools[c.Tool] {
			keepPalette, _ = args[paletteArg].(bool)
			delete(args, paletteArg)
		}
		values, err := typed(op, args)
		if err != nil {
			return nil, err
		}
		if !op.ExactAccount() {
			if err := h.c.ResolveAccounts(ctx, values); err != nil {
				return nil, err
			}
		}
		req, err := op.Build(values)
		if err != nil {
			return nil, argError{err.Error()}
		}
		var body any
		if req.Body != nil {
			body = req.Body
		}
		raw, err := h.c.Call(ctx, req.Method, req.Path, req.Query, body)
		if err != nil {
			return raw, err
		}
		if len(raw) == 0 {
			return map[string]any{"ok": true}, nil
		}
		if paletteTools[c.Tool] && !keepPalette {
			raw = jobview.DropPalette(raw)
		}
		return raw, nil
	}
}

// typed converts JSON arguments to what capability.Operation.Build takes:
// whole numbers for integer parameters and string lists for simple arrays.
// Leave arrays of objects intact, including [] used to clear an optional list.
func typed(op capability.Operation, args map[string]any) (map[string]any, error) {
	types := map[string]string{}
	for _, p := range op.Params {
		types[p.Name] = p.Type()
	}
	for _, f := range op.BodyFields() {
		if !f.ObjectArray() && !f.IntegerArray() {
			t, _ := f.Schema["type"].(string)
			types[f.Name] = t
		}
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		switch types[k] {
		case "integer":
			n, ok := v.(float64)
			if !ok || n != float64(int64(n)) {
				return nil, argError{k + " must be a whole number"}
			}
			out[k] = int(n)
		case "array":
			list, ok := v.([]any)
			if !ok {
				return nil, argError{k + " must be an array"}
			}
			var ss []string
			for _, x := range list {
				ss = append(ss, fmt.Sprint(x))
			}
			out[k] = ss
		default:
			out[k] = v
		}
	}
	return out, nil
}

func stringArg(args map[string]any, name string) (string, error) {
	s, ok := args[name].(string)
	if !ok || s == "" {
		return "", argError{name + " is required"}
	}
	return s, nil
}

func stringsArg(args map[string]any, name string) []string {
	list, _ := args[name].([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func intArg(args map[string]any, name string, def int) int {
	if n, ok := args[name].(float64); ok {
		return int(n)
	}
	return def
}

func (h handlers) startDownload(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	urls := stringsArg(args, "urls")
	if len(urls) == 0 {
		return nil, argError{"urls is required"}
	}
	overrides := map[string]any{}
	if v := stringsArg(args, "codec_priority"); len(v) > 0 {
		overrides["quality_priority"] = v
	}
	if v, ok := args["codec_fallback"].(bool); ok {
		overrides["codec_alternative"] = v
	}
	if v := intArg(args, "max_sample_rate", 0); v > 0 {
		overrides["alac_max_sample_rate"] = v
	}
	if v := intArg(args, "max_bit_depth", 0); v > 0 {
		overrides["alac_max_bit_depth"] = v
	}
	if v, _ := args["music_video_quality"].(string); v != "" {
		overrides["music_video_quality"] = v
	}
	body := map[string]any{"urls": urls}
	if len(overrides) > 0 {
		body["overrides"] = overrides
	}
	if include, _ := args["include"].(string); include != "" {
		if !domain.ValidArtistInclude(include) {
			return nil, argError{"include must be all, albums, singles, live, compilations, appears_on, music_videos or raw"}
		}
		body["include"] = include
	}
	resolveTimeoutS := defaultResolveTimeoutS
	if _, has := args["resolve_timeout_s"]; has {
		resolveTimeoutS = intArg(args, "resolve_timeout_s", defaultResolveTimeoutS)
		if resolveTimeoutS < 0 || resolveTimeoutS > maxResolveTimeoutS {
			return nil, argError{fmt.Sprintf("resolve_timeout_s must be between 0 and %d", maxResolveTimeoutS)}
		}
	}
	raw, err := h.c.Call(ctx, http.MethodPost, "/api/v1/downloads", nil, body)
	var batch domain.BatchSubmitResponse
	var refused *client.APIError
	if err != nil {
		if !errors.As(err, &refused) || refused.Code != "no_urls_accepted" || json.Unmarshal(refused.Details, &batch) != nil {
			return nil, err
		}
	} else if err := json.Unmarshal(raw, &batch); err != nil {
		return nil, err
	}
	type accepted struct {
		URL string `json:"url"`
		// Status is accepted, pending (the records appear once the link is
		// read) or already_downloaded.
		Status    string              `json:"status"`
		JobID     string              `json:"job_id,omitempty"`
		JobIDs    []string            `json:"job_ids,omitempty"`
		PendingID int64               `json:"pending_id,omitempty"`
		Resource  *domain.ResourceRef `json:"resource,omitempty"`
		// Hint is set when codec_priority was given and the link was
		// already downloaded, or when a pending add is still resolving.
		Hint string `json:"hint,omitempty"`
	}
	type rejected struct {
		URL           string `json:"url"`
		Status        string `json:"status"`
		Code          string `json:"code,omitempty"`
		Message       string `json:"message,omitempty"`
		ExistingJobID string `json:"existing_job_id,omitempty"`
	}
	out := struct {
		Accepted []accepted `json:"accepted"`
		Rejected []rejected `json:"rejected"`
	}{Accepted: []accepted{}, Rejected: []rejected{}}

	// Wait across all pending links under ONE shared deadline so multiple
	// pending URLs never multiply resolve_timeout_s and backend errors (such
	// as HTTP 500) are surfaced rather than disguised as "still resolving".
	pendingOutcomes := map[int64]jobview.PendingOutcome{}
	if resolveTimeoutS > 0 {
		var tracks []jobview.PendingTrack
		seenPending := map[int64]bool{}
		for _, r := range batch.Results {
			if r.Status == domain.SubmitPending && r.PendingID > 0 && !seenPending[r.PendingID] {
				seenPending[r.PendingID] = true
				tracks = append(tracks, jobview.PendingTrack{URL: r.URL, PendingID: r.PendingID})
			}
		}
		if len(tracks) > 0 {
			outcomes, perr := jobview.WaitPendingBatch(ctx, h.c, tracks, time.Duration(resolveTimeoutS)*time.Second, pendingPollInterval)
			if perr != nil {
				return nil, perr
			}
			for _, o := range outcomes {
				pendingOutcomes[o.PendingID] = o
			}
		}
	}

	codecOrder := stringsArg(args, "codec_priority")
	for _, r := range batch.Results {
		if r.Taken() {
			a := accepted{URL: r.URL, Status: string(r.Status), PendingID: r.PendingID, Resource: r.Resource}
			if r.Job != nil {
				a.JobID = r.Job.ID
			}
			if r.Status == domain.SubmitPending && r.PendingID > 0 {
				if outcome, waited := pendingOutcomes[r.PendingID]; waited {
					switch {
					case outcome.Failed:
						out.Rejected = append(out.Rejected, rejected{
							URL: r.URL, Status: "failed", Code: "pending_resolve_failed", Message: outcome.Error,
						})
						continue
					case outcome.Removed:
						out.Rejected = append(out.Rejected, rejected{
							URL: r.URL, Status: "removed", Code: "pending_removed", Message: outcome.Error,
						})
						continue
					case outcome.Status == domain.PendingStatusJobCreated && len(outcome.JobIDs) > 0:
						a.Status = string(domain.SubmitAccepted)
						a.JobID = outcome.JobIDs[0]
						if len(outcome.JobIDs) > 1 {
							a.JobIDs = outcome.JobIDs
						}
						a.Resource = outcome.Resource
					case outcome.Status == domain.PendingStatusCompleted:
						if outcome.AlreadyDownloaded {
							a.Status = string(domain.SubmitAlreadyDownloaded)
						} else {
							a.Status = string(domain.SubmitAccepted)
						}
						a.Resource = outcome.Resource
					default:
						statusWord := string(outcome.Status)
						if statusWord == "" {
							statusWord = string(domain.PendingStatusResolving)
						}
						a.Resource = outcome.Resource
						a.Hint = fmt.Sprintf("still %s (pending_id %d); call get_library_pending with pending_id %d to check progress and retrieve job_ids", statusWord, r.PendingID, r.PendingID)
					}
				} else {
					a.Hint = fmt.Sprintf("queued as pending_id %d for catalog resolution; call get_library_pending with pending_id %d to check progress and retrieve job_ids", r.PendingID, r.PendingID)
				}
			}
			if len(codecOrder) > 0 && a.Status == string(domain.SubmitAlreadyDownloaded) && a.Resource != nil {
				a.Hint = fmt.Sprintf("already downloaded, so codec_priority changed nothing; download_resource with kind %ss, id %s and codec %s adds that quality as another file", a.Resource.Kind, a.Resource.ID, codecOrder[0])
			}
			out.Accepted = append(out.Accepted, a)
			continue
		}
		rj := rejected{URL: r.URL, Status: string(r.Status), ExistingJobID: r.ExistingJobID}
		if r.Error != nil {
			rj.Code, rj.Message = r.Error.Code, r.Error.Message
		}
		out.Rejected = append(out.Rejected, rj)
	}
	if refused != nil && !batch.AllDuplicates() {
		// Nothing was queued and not because the links are already running:
		// an error, as in the CLI, with the reasons per link.
		details, _ := json.Marshal(map[string]any{"rejected": out.Rejected}) // strings only
		return nil, &client.APIError{Status: refused.Status, Code: refused.Code, Message: "no URL was accepted; see details.rejected", Details: details}
	}
	if len(out.Accepted) == 0 && len(out.Rejected) > 0 && !batch.AllDuplicates() {
		details, _ := json.Marshal(map[string]any{"rejected": out.Rejected})
		return nil, &client.APIError{Status: http.StatusUnprocessableEntity, Code: "no_urls_accepted", Message: "no URL was accepted; see details.rejected", Details: details}
	}
	return out, nil
}

func (h handlers) listJobs(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	limit := intArg(args, "limit", 50)
	if _, has := args["limit"]; has && (limit < 1 || limit > 200) {
		return nil, argError{"limit must be between 1 and 200"}
	}
	offset := intArg(args, "offset", 0)
	if _, has := args["offset"]; has && offset < 0 {
		return nil, argError{"offset must be at least 0"}
	}
	q := client.ListQuery{Limit: limit, Offset: offset,
		Types: stringsArg(args, "type")}
	for _, s := range stringsArg(args, "status") {
		q.Status = append(q.Status, domain.JobStatus(s))
	}
	q.Search, _ = args["q"].(string)
	list, err := h.c.Downloads(ctx, q)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(list.Downloads))
	for _, j := range list.Downloads {
		rows = append(rows, jobview.Row(j))
	}
	return map[string]any{"jobs": rows, "total": list.Total, "offset": list.Offset, "status_counts": list.StatusCounts}, nil
}

// deleteJob deletes a job as the apps do: with record=true, a record's run
// deletes its record.
func (h handlers) deleteJob(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	id, err := stringArg(args, "job_id")
	if err != nil {
		return nil, err
	}
	req, err := capability.Lookup("deleteDownload").Build(map[string]any{"job_id": id, "record": true})
	if err != nil {
		return nil, argError{err.Error()}
	}
	return h.c.Call(ctx, req.Method, req.Path, req.Query, nil)
}

func (h handlers) getJob(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	id, err := stringArg(args, "job_id")
	if err != nil {
		return nil, err
	}
	var detail string
	if rawDetail, exists := args["detail"]; exists && rawDetail != nil {
		s, ok := rawDetail.(string)
		if !ok || (s != "summary" && s != "full") {
			return nil, argError{"detail must be summary or full"}
		}
		detail = s
	}
	d, err := h.c.Download(ctx, id)
	if err != nil {
		return nil, err
	}
	if detail == "full" {
		return d, nil
	}
	return jobview.Summary(d), nil
}

// waitForJob follows a job until it finishes or the timeout passes, sending a
// progress notification at most once a second when the client asked for them.
func (h handlers) waitForJob(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (any, error) {
	id, err := stringArg(args, "job_id")
	if err != nil {
		return nil, err
	}
	timeout := intArg(args, "timeout_s", 120)
	if v, ok := args["timeout_s"].(float64); (!ok && args["timeout_s"] != nil) || v != float64(int64(v)) {
		return nil, argError{"timeout_s must be a whole number"}
	}
	if timeout < 1 || timeout > maxWait {
		return nil, argError{fmt.Sprintf("timeout_s must be between 1 and %d", maxWait)}
	}
	wctx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	token := req.Params.GetProgressToken()
	var d client.DownloadDetail
	var index map[string]int
	var last time.Time
	lastPercent := -1
	notify := func() {
		if token == nil || req.Session == nil {
			return
		}
		a := progress.AlbumProgress(d.Job.Status, d.Items)
		if a.Percent == lastPercent || time.Since(last) < progressEvery {
			return
		}
		last, lastPercent = time.Now(), a.Percent
		msg := fmt.Sprintf("%d/%d tracks", a.OnDisk, a.Total)
		if d.Job.Title != "" {
			msg = d.Job.Title + " · " + msg
		}
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ // a lost notification is only a missed update
			ProgressToken: token, Progress: float64(a.Percent), Total: 100, Message: msg})
	}
	err = h.c.FollowJob(wctx, id, client.JobHandlers{
		StopAtTerminal: true,
		Detail:         func(dd client.DownloadDetail) { d, index = dd, jobview.Index(dd); notify() },
		Event:          func(ev domain.Event) { jobview.Apply(&d, index, ev); notify() },
	})
	switch {
	case errors.Is(err, client.ErrJobGone):
		return nil, &client.APIError{Status: http.StatusNotFound, Code: "job_not_found", Message: "job " + id + " no longer exists"}
	case err != nil && wctx.Err() != nil && ctx.Err() == nil:
		// The timeout passed: report where the job is, which may be the end.
		if fresh, ferr := h.c.Download(ctx, id); ferr == nil {
			d = fresh
		}
	case err != nil:
		return nil, err
	}
	if !client.Terminal(d.Job.Status) && err == nil {
		if d, err = h.c.Download(ctx, id); err != nil {
			return nil, err
		}
	}
	out := map[string]any{"done": client.Terminal(d.Job.Status), "job": jobview.Summary(d)}
	if out["done"] == true && d.HooksRunning() {
		out["hooks_running"] = true
	}
	return out, nil
}

// getStatus gathers what an agent checks before downloading: the server, its
// health, the wrapper, its accounts and the library watcher. A section that fails carries
// its error instead.
func (h handlers) getStatus(ctx context.Context, _ *mcp.CallToolRequest, _ map[string]any) (any, error) {
	fetchSection := func(path string) any {
		raw, err := h.c.Call(ctx, http.MethodGet, path, nil, nil)
		if err != nil {
			var api *client.APIError
			if errors.As(err, &api) && len(raw) == 0 {
				return map[string]any{"error": map[string]any{"code": api.Code, "message": api.Message}}
			}
			return map[string]any{"error": map[string]any{"code": "server_unreachable", "message": err.Error()}}
		}
		return raw
	}
	sys := fetchSection("/api/v1/system")
	if _, ok := sys.(json.RawMessage); !ok {
		return nil, errors.New("the amdl server does not answer at " + h.c.Base())
	}
	var (
		healthVal   any
		healthOK    bool
		wrapperVal  any
		accountsVal any
		syncVal     any
		wg          sync.WaitGroup
	)
	wg.Add(4)
	go func() {
		defer wg.Done()
		if h2, err := h.c.Health(ctx); err == nil {
			healthVal, healthOK = h2, true
		}
	}()
	go func() { defer wg.Done(); wrapperVal = fetchSection("/api/v1/wrapper/status") }()
	go func() { defer wg.Done(); accountsVal = fetchSection("/api/v1/accounts") }()
	go func() { defer wg.Done(); syncVal = fetchSection("/api/v1/library-sync") }()
	wg.Wait()

	out := map[string]any{
		"system":       sys,
		"wrapper":      wrapperVal,
		"accounts":     accountsVal,
		"library_sync": syncVal,
	}
	if healthOK {
		out["health"] = healthVal
	}
	return out, nil
}

func redactMCPConfig(cfg map[string]any) {
	if wrapper, ok := cfg["wrapper"].(map[string]any); ok {
		if tok, ok := wrapper["token"].(string); ok && tok != "" {
			wrapper["token"] = "..."
		}
	}
	if download, ok := cfg["download"].(map[string]any); ok {
		if tok, ok := download["alac_repair_remote_token"].(string); ok && tok != "" {
			download["alac_repair_remote_token"] = "..."
		}
	}
}

func (h handlers) getConfig(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	raw, err := h.c.Call(ctx, http.MethodGet, "/api/v1/config", nil, nil)
	if err != nil {
		return nil, err
	}
	var resp map[string]any
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	cfg, _ := resp["config"].(map[string]any)
	redactMCPConfig(cfg)
	keys := stringsArg(args, "keys")
	if len(keys) == 0 {
		return resp, nil
	}
	out := map[string]any{}
	for _, k := range keys {
		v, ok := dig(cfg, k)
		if !ok {
			return nil, &client.APIError{Status: http.StatusNotFound, Code: "config_key_not_found", Message: k + " is not a runtime config key"}
		}
		out[k] = v
	}
	return out, nil
}

func dig(m map[string]any, key string) (any, bool) {
	var cur any = m
	for _, part := range strings.Split(key, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func (h handlers) setConfig(ctx context.Context, _ *mcp.CallToolRequest, args map[string]any) (any, error) {
	changes, ok := args["changes"].(map[string]any)
	if !ok || len(changes) == 0 {
		return nil, argError{"changes is required: an object of dotted keys and values"}
	}
	patch := map[string]any{}
	for key, v := range changes {
		// Never forward masked secret placeholders ("...") returned by get_config
		// back to PUT /api/v1/config so round-tripping config edits cannot
		// overwrite real saved credentials.
		if (key == "wrapper.token" || key == "download.alac_repair_remote_token") && v == "..." {
			continue
		}
		parts := strings.Split(key, ".")
		node := patch
		for _, p := range parts[:len(parts)-1] {
			next, ok := node[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				node[p] = next
			}
			node = next
		}
		node[parts[len(parts)-1]] = v
	}
	raw, err := h.c.Call(ctx, http.MethodPut, "/api/v1/config", nil, patch)
	if err != nil {
		return nil, err
	}
	// The answer is the whole runtime config; echo only the keys set, as the
	// CLI does.
	var resp struct {
		Config         map[string]any `json:"config"`
		Persisted      bool           `json:"persisted"`
		PendingRestart []string       `json:"pending_restart"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, err
	}
	redactMCPConfig(resp.Config)
	set := map[string]any{}
	for key := range changes {
		if v, ok := dig(resp.Config, key); ok {
			set[key] = v
		}
	}
	return map[string]any{"config": set, "persisted": resp.Persisted, "pending_restart": orEmpty(resp.PendingRestart)}, nil
}

// orEmpty keeps a missing list an empty array in the answer.
func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
