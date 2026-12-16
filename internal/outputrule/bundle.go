package outputrule

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const (
	MaxBundleBytes = 1 << 20 // 1 MiB
	MaxBundleRules = 32
)

// Bundle is a portable multi-rule set sharing a version header and optional
// chain tests executed against all rules in order.
type Bundle struct {
	Version int        `json:"version"`
	Rules   []Document `json:"rules"`
	Tests   []TestCase `json:"tests,omitempty"`
}

// ExportBundle converts ordered persisted rules into a portable Bundle.
func ExportBundle(rules []Rule) Bundle {
	docs := make([]Document, 0, len(rules))
	for _, r := range rules {
		docs = append(docs, r.Document())
	}
	return Bundle{Version: DocumentVersion, Rules: docs}
}

// JSON formats b for clipboard sharing and file export.
func (b Bundle) JSON() string {
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(b)
	return strings.TrimSuffix(buf.String(), "\n")
}

// TextCheckResult is the unified validation result returned by CheckText for
// both a single rule document (Kind == "rule") and a multi-rule bundle
// (Kind == "bundle").
type TextCheckResult struct {
	Kind     string        `json:"kind"`
	Document *Document     `json:"document,omitempty"`
	Bundle   *Bundle       `json:"bundle,omitempty"`
	Verified bool          `json:"verified"`
	Results  []TestResult  `json:"results"`
	Rules    []CheckResult `json:"rules,omitempty"`
}

// ErrorText summarizes every assertion failure across per-rule and chain tests.
func (r TextCheckResult) ErrorText() string {
	var lines []string
	if r.Kind == "bundle" {
		for i, rr := range r.Rules {
			for j, tc := range rr.Results {
				for _, d := range tc.Differences {
					lines = append(lines, fmt.Sprintf("/rules/%d/tests/%d/expect/%s (%s): expected %s, got %s", i, j, d.Field, tc.Name, d.Expected, d.Actual))
				}
			}
		}
	}
	for i, tc := range r.Results {
		for _, d := range tc.Differences {
			lines = append(lines, fmt.Sprintf("/tests/%d/expect/%s (%s): expected %s, got %s", i, d.Field, tc.Name, d.Expected, d.Actual))
		}
	}
	return strings.Join(lines, "\n")
}

func unwrapJSONFence(text string) (string, error) {
	text = strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	if strings.HasPrefix(text, "```") {
		opener, body, ok := strings.Cut(text, "\n")
		language := strings.TrimSpace(opener[3:])
		if !ok || (language != "" && !strings.EqualFold(language, "json")) || !strings.HasSuffix(body, "\n```") {
			return "", InvalidError{fmt.Errorf("paste one JSON document or one complete json code block")}
		}
		text = strings.TrimSuffix(body, "\n```")
	}
	return text, nil
}

func isRuleNullPath(path []string) bool {
	return len(path) == 5 && path[0] == "tests" && path[2] == "expect" && path[3] == "tags"
}

func isBundleNullPath(path []string) bool {
	if isRuleNullPath(path) {
		return true
	}
	return len(path) == 7 && path[0] == "rules" && path[2] == "tests" && path[4] == "expect" && path[5] == "tags"
}

// JSON null would silently become a Go zero value, e.g. a null replacement
// would erase matching text. Allow it only for explicit absence assertions.
func checkAllowedNulls(text string, allowed func([]string) bool) error {
	dec := jsontext.NewDecoder(strings.NewReader(text))
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return InvalidError{err}
		}
		if tok.Kind() == 'n' {
			p := dec.StackPointer()
			path := slices.Collect(p.Tokens())
			if !allowed(path) {
				return InvalidError{fmt.Errorf("%s: null is only valid for an expected missing tag", p)}
			}
		}
	}
	return nil
}

func peekTopLevelKeys(text string) (map[string]bool, error) {
	dec := jsontext.NewDecoder(strings.NewReader(text))
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, InvalidError{err}
	}
	if tok.Kind() != '{' {
		return nil, InvalidError{fmt.Errorf("expected a JSON object")}
	}
	keys := map[string]bool{}
	for dec.PeekKind() != '}' {
		k, err := dec.ReadToken()
		if err != nil {
			return nil, InvalidError{err}
		}
		keys[k.String()] = true
		if err := dec.SkipValue(); err != nil {
			return nil, InvalidError{err}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return nil, InvalidError{err}
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, InvalidError{fmt.Errorf("unexpected trailing JSON data")}
	}
	return keys, nil
}

// CheckText validates either a single portable rule document or a multi-rule
// bundle (identified by a top-level "rules" array).
func CheckText(text string) (TextCheckResult, error) {
	if len(text) > MaxBundleBytes {
		return TextCheckResult{}, InvalidError{fmt.Errorf("input exceeds %d bytes", MaxBundleBytes)}
	}
	unwrapped, err := unwrapJSONFence(text)
	if err != nil {
		return TextCheckResult{}, err
	}
	keys, err := peekTopLevelKeys(unwrapped)
	if err != nil {
		return TextCheckResult{}, err
	}
	if keys["rules"] && keys["actions"] {
		return TextCheckResult{}, InvalidError{fmt.Errorf("provide either a single rule (actions) or a rule bundle (rules), not both")}
	}
	if keys["rules"] {
		b, err := parseBundleBody(unwrapped)
		if err != nil {
			return TextCheckResult{}, err
		}
		return CheckBundle(b)
	}
	res, err := CheckDocument(text)
	if err != nil {
		return TextCheckResult{}, err
	}
	doc := res.Document
	return TextCheckResult{
		Kind:     "rule",
		Document: &doc,
		Verified: res.Verified,
		Results:  res.Results,
	}, nil
}

func parseBundleBody(text string) (Bundle, error) {
	var b Bundle
	if err := checkAllowedNulls(text, isBundleNullPath); err != nil {
		return b, err
	}
	if err := jsonv2.Unmarshal([]byte(text), &b, jsonv2.RejectUnknownMembers(true)); err != nil {
		return b, InvalidError{err}
	}
	if err := checkVersion(b.Version); err != nil {
		return b, err
	}
	return b, nil
}

// CheckBundle validates every rule independently (including its own tests) and
// runs any top-level tests against the combined pipeline in order.
func CheckBundle(b Bundle) (TextCheckResult, error) {
	if err := checkVersion(b.Version); err != nil {
		return TextCheckResult{}, err
	}
	if len(b.Rules) < 1 || len(b.Rules) > MaxBundleRules {
		return TextCheckResult{}, InvalidError{fmt.Errorf("/rules: expected 1 to %d rules", MaxBundleRules)}
	}
	if len(b.Tests) > maxTests {
		return TextCheckResult{}, InvalidError{fmt.Errorf("/tests: at most %d tests", maxTests)}
	}

	perRule := make([]CheckResult, 0, len(b.Rules))
	normDocs := make([]Document, 0, len(b.Rules))
	compiledRules := make([]Rule, 0, len(b.Rules))
	anyTests := len(b.Tests) > 0
	allPassed := true

	for i, doc := range b.Rules {
		if len(doc.JSON()) > MaxDocumentBytes {
			return TextCheckResult{}, InvalidError{fmt.Errorf("/rules/%d: rule exceeds %d bytes", i, MaxDocumentBytes)}
		}
		res, err := Check(doc)
		if err != nil {
			return TextCheckResult{}, InvalidError{fmt.Errorf("/rules/%d: %w", i, err)}
		}
		perRule = append(perRule, res)
		normDocs = append(normDocs, res.Document)
		compiledRules = append(compiledRules, res.Document.Rule(fmt.Sprintf("bundle-%d", i+1), true))
		if len(res.Results) > 0 {
			anyTests = true
			allPassed = allPassed && res.Verified
		}
	}

	pipeline, err := Compile(compiledRules)
	if err != nil {
		return TextCheckResult{}, err
	}

	normBundle := Bundle{Version: DocumentVersion, Rules: normDocs, Tests: cloneTests(b.Tests)}
	if len(normBundle.JSON()) > MaxBundleBytes {
		return TextCheckResult{}, InvalidError{fmt.Errorf("normalized bundle exceeds %d bytes", MaxBundleBytes)}
	}

	chainResults := make([]TestResult, 0, len(b.Tests))
	for i, tc := range b.Tests {
		if err := tc.validate(); err != nil {
			return TextCheckResult{}, InvalidError{fmt.Errorf("/tests/%d/%w", i, err)}
		}
		if tc.Expect.Matched != nil {
			return TextCheckResult{}, InvalidError{fmt.Errorf("/tests/%d/expect/matched: matched is only valid on a single rule test, not a bundle chain test", i)}
		}
		in := PreviewInput{Sample: tc.Input.Sample, LibraryPathFormat: tc.Input.LibraryPathFormat, DisabledTags: tc.Input.DisabledTags}
		actual := pipeline.evaluate(in)
		diff := tc.Expect.compare(actual)
		tr := TestResult{Name: defaultIfEmpty(tc.Name, fmt.Sprintf("Test %d", i+1)), Actual: actual, Differences: diff, Passed: len(diff) == 0}
		allPassed = allPassed && tr.Passed
		chainResults = append(chainResults, tr)
	}

	return TextCheckResult{
		Kind:     "bundle",
		Bundle:   &normBundle,
		Verified: anyTests && allPassed,
		Results:  chainResults,
		Rules:    perRule,
	}, nil
}

// ImportBundle validates and appends all rules from a single rule or bundle
// JSON document to the manager, assigning unique non-reserved IDs.
func (m *Manager) ImportBundle(ctx context.Context, text string) ([]Rule, error) {
	report, err := CheckText(text)
	if err != nil {
		return nil, err
	}
	if msg := report.ErrorText(); msg != "" {
		return nil, InvalidError{errors.New(msg)}
	}
	var docs []Document
	if report.Kind == "bundle" && report.Bundle != nil {
		docs = report.Bundle.Rules
	} else if report.Document != nil {
		docs = []Document{*report.Document}
	}
	if len(docs) == 0 {
		return nil, InvalidError{fmt.Errorf("no rules to import")}
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.cur.Load().Rules()
	taken := make(map[string]bool, len(existing)+len(docs))
	for _, r := range existing {
		taken[r.ID] = true
	}

	added := make([]Rule, 0, len(docs))
	next := append([]Rule(nil), existing...)
	for _, doc := range docs {
		id := allocateRuleID(doc.Name, taken)
		taken[id] = true
		r := doc.Rule(id, true)
		added = append(added, r)
		next = append(next, r)
	}

	if err := CheckRuleSetBounds(next); err != nil {
		return nil, err
	}
	compiled, err := Compile(next)
	if err != nil {
		return nil, err
	}

	if m.store != nil {
		batch := make([]StoredRule, 0, len(added))
		for _, r := range added {
			raw, err := EncodeRule(r)
			if err != nil {
				return nil, err
			}
			batch = append(batch, StoredRule{ID: r.ID, RuleJSON: raw})
		}
		if err := m.store.UpsertOutputRules(ctx, batch); err != nil {
			return nil, err
		}
	}
	m.cur.Store(compiled)
	out := make([]Rule, len(added))
	for i, r := range added {
		out[i] = r.Clone()
	}
	return out, nil
}

// CheckRuleSetBounds enforces the same rule-count and total bundle size caps
// across Put, ImportBundle, and startup migrations so ExportBundle always
// round-trips through CheckText.
func CheckRuleSetBounds(rules []Rule) error {
	if len(rules) > MaxBundleRules {
		return InvalidError{fmt.Errorf("cannot store more than %d processing rules", MaxBundleRules)}
	}
	if len(rules) > 0 && len(ExportBundle(rules).JSON()) > MaxBundleBytes {
		return InvalidError{fmt.Errorf("total processing rules exceed %d bytes", MaxBundleBytes)}
	}
	return nil
}

func allocateRuleID(name string, taken map[string]bool) string {
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(name) && b.Len() < 48; i++ {
		c := name[i]
		switch {
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + ('a' - 'A'))
			prevDash = false
		case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
			b.WriteByte(c)
			prevDash = false
		case !prevDash && b.Len() > 0:
			b.WriteByte('-')
			prevDash = true
		}
	}
	base := strings.TrimRight(b.String(), "-")
	if base == "" {
		base = "rule"
	}
	cand := base
	for i := 2; taken[cand] || ValidateID(cand) != nil; i++ {
		cand = fmt.Sprintf("%s-%d", base, i)
	}
	return cand
}
