package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"amdl/internal/outputrule"
)

const (
	validRuleJSON   = `{"version":1,"actions":[{"processor":"set","params":{"field":"album","template":"{album} [{release_year}]","apply_to":"tags"}}],"tests":[{"input":{"album":"Echo","release_date":"2025-01-01"},"expect":{"tags":{"ALBUM":"Echo [2025]"}}}]}`
	failingRuleJSON = `{"version":1,"actions":[{"processor":"set","params":{"field":"album","template":"{album} [{release_year}]","apply_to":"tags"}}],"tests":[{"input":{"album":"Echo","release_date":"2025-01-01"},"expect":{"tags":{"ALBUM":"Echo [2024]"}}}]}`
)

func TestRulesCheckInlineFileStdinAndErrors(t *testing.T) {
	// 1. Inline JSON with passing test exits 0 and emits verified:true.
	r := run(t, nil, "", "rules", "check", "--document", validRuleJSON)
	var out map[string]any
	if r.code != exitOK || json.Unmarshal([]byte(r.stdout), &out) != nil || out["verified"] != true {
		t.Fatalf("rules check inline valid = %+v", r)
	}

	// 2. @path loads from file and reports test expectation mismatches with exit 1 (rule_test_failed)
	// while still printing the structured check result with differences on stdout.
	rulePath := filepath.Join(t.TempDir(), "rule.json")
	if err := os.WriteFile(rulePath, []byte(failingRuleJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	r = run(t, nil, "", "rules", "check", "--document", "@"+rulePath)
	out = nil
	if r.code != exitInternal || errorCode(t, r.stderr) != "rule_test_failed" ||
		json.Unmarshal([]byte(r.stdout), &out) != nil || out["verified"] != false {
		t.Fatalf("rules check @file failing test = %+v", r)
	}

	// 3. Stdin ("-") loads rule document cleanly.
	r = run(t, nil, validRuleJSON, "rules", "check", "--document", "-")
	out = nil
	if r.code != exitOK || json.Unmarshal([]byte(r.stdout), &out) != nil || out["verified"] != true {
		t.Fatalf("rules check stdin = %+v", r)
	}

	// 4. Invalid JSON / missing file / empty / oversized / usage errors exit 2.
	r = run(t, nil, "", "rules", "check", "--document", `{not-json}`)
	if r.code != exitInput || errorCode(t, r.stderr) != "invalid_rule" {
		t.Fatalf("rules check invalid json = %+v, want exit 2 invalid_rule", r)
	}
	r = run(t, nil, "", "rules", "check", "--document", "@"+filepath.Join(t.TempDir(), "missing.json"))
	if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
		t.Fatalf("rules check missing file = %+v, want exit 2 usage_error", r)
	}
	r = run(t, nil, "   \n", "rules", "check", "--document", "-")
	if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
		t.Fatalf("rules check blank stdin = %+v, want exit 2 usage_error", r)
	}
	oversized := strings.Repeat("a", outputrule.MaxBundleBytes+16)
	r = run(t, nil, oversized, "rules", "check", "--document", "-")
	if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" || !strings.Contains(r.stderr, "exceeds") {
		t.Fatalf("rules check oversized = %+v, want exit 2 usage_error exceeds", r)
	}
	for _, args := range [][]string{{"rules", "check"}, {"rules", "check", "--document", validRuleJSON, "extra"}} {
		r = run(t, nil, "", args...)
		if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
			t.Errorf("amdl %v = %+v, want exit 2 usage_error", args, r)
		}
	}
}

func TestRulesGuideAndPassthroughDocumentLoading(t *testing.T) {
	// rules guide outputs text directly and rejects extra args.
	r := run(t, nil, "", "rules", "guide")
	if r.code != exitOK || len(strings.TrimSpace(r.stdout)) == 0 {
		t.Fatalf("rules guide = %+v, want non-empty guide", r)
	}
	r = run(t, nil, "", "rules", "guide", "extra")
	if r.code != exitInput || errorCode(t, r.stderr) != "usage_error" {
		t.Fatalf("rules guide extra = %+v, want exit 2 usage_error", r)
	}

	// Passthrough rules set --document @file and rules import --document - read the document locally before sending.
	var lastMethod, lastPath string
	var lastBody map[string]any
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		lastMethod, lastPath = r.Method, r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		lastBody = nil
		_ = json.Unmarshal(raw, &lastBody)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	docFile := filepath.Join(t.TempDir(), "echo.json")
	if err := os.WriteFile(docFile, []byte(validRuleJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	r = run(t, srv, "", "rules", "set", "echo", "--document", "@"+docFile)
	if r.code != exitOK || lastMethod != http.MethodPut || lastPath != "/api/v1/rules/echo" || lastBody["document"] != validRuleJSON {
		t.Fatalf("rules set @file = %+v (req=%s %s body=%v)", r, lastMethod, lastPath, lastBody)
	}

	const bundle = `{"version":1,"rules":[` + validRuleJSON + `]}`
	r = run(t, srv, bundle, "rules", "import", "--document", "-")
	if r.code != exitOK || lastMethod != http.MethodPost || lastPath != "/api/v1/rules/import" || lastBody["document"] != bundle {
		t.Fatalf("rules import stdin = %+v (req=%s %s body=%v)", r, lastMethod, lastPath, lastBody)
	}

	// Oversized document for rules set fails locally without hitting the server.
	beforeHits := hits.Load()
	tooBig := bytes.Repeat([]byte(" "), outputrule.MaxDocumentBytes+10)
	r = run(t, srv, string(tooBig), "rules", "set", "echo", "--document", "-")
	if r.code != exitInput || hits.Load() != beforeHits {
		t.Fatalf("oversized rules set = %+v (hits %d -> %d)", r, beforeHits, hits.Load())
	}
}
