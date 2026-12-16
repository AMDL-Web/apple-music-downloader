package outputrule

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"

	"amdl/internal/pathformat"
)

const (
	DocumentVersion = 1
	// Leave room for all 32 compact legacy steps to be exported with explicit
	// parameters, even when the old document already occupied 128 KiB.
	MaxDocumentBytes = 144 << 10
	maxTests         = 32
	maxSampleNumber  = 1<<31 - 1
)

// Document is a portable rule. Identity, position and activation belong to the
// library in which the user chooses to save the rule.
type Document struct {
	Version    int         `json:"version"`
	Name       string      `json:"name,omitempty"`
	Match      string      `json:"match,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
	Actions    []Action    `json:"actions"`
	Tests      []TestCase  `json:"tests,omitempty"`
}

func (r Rule) Document() Document {
	c := r.Clone()
	return Document{Version: DocumentVersion, Name: c.Name, Match: c.Match, Conditions: c.Conditions, Actions: c.Actions, Tests: c.Tests}
}

func (d Document) Rule(id string, enabled bool) Rule {
	return Rule{ID: id, Name: d.Name, Enabled: enabled, Match: d.Match, Conditions: d.Conditions, Actions: d.Actions, Tests: d.Tests}.Clone()
}

// JSON is the same shareable text used by both the clipboard and file export.
func (d Document) JSON() string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	// Document has only acyclic, JSON-native fields.
	_ = enc.Encode(d)
	return strings.TrimSuffix(b.String(), "\n")
}

type TestInput struct {
	Sample
	LibraryPathFormat string   `json:"library_path_format,omitempty"`
	DisabledTags      []string `json:"disabled_tags,omitempty"`
}

// A nil value in Tags asserts absence. An omitted key makes no assertion.
type Expectation struct {
	Matched         *bool              `json:"matched,omitempty"`
	Tags            map[string]*string `json:"tags,omitempty"`
	AlbumFolder     *string            `json:"album_folder,omitempty"`
	TrackFile       *string            `json:"track_file,omitempty"`
	CollisionFolder *string            `json:"collision_folder,omitempty"`
	PathChanged     *bool              `json:"path_changed,omitempty"`
}

type TestCase struct {
	Name   string      `json:"name,omitempty"`
	Input  *TestInput  `json:"input"`
	Expect Expectation `json:"expect"`
}

func clonePtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	return new(*v)
}

func cloneTests(tests []TestCase) []TestCase {
	out := slices.Clone(tests)
	for i := range out {
		tc := &out[i]
		if in := clonePtr(tc.Input); in != nil {
			in.Artists = slices.Clone(in.Artists)
			in.AlbumArtists = slices.Clone(in.AlbumArtists)
			in.DisabledTags = slices.Clone(in.DisabledTags)
			tc.Input = in
		}
		e := &tc.Expect
		e.Matched = clonePtr(e.Matched)
		e.PathChanged = clonePtr(e.PathChanged)
		e.AlbumFolder = clonePtr(e.AlbumFolder)
		e.TrackFile = clonePtr(e.TrackFile)
		e.CollisionFolder = clonePtr(e.CollisionFolder)
		e.Tags = maps.Clone(e.Tags)
		for k, v := range e.Tags {
			e.Tags[k] = clonePtr(v)
		}
	}
	return out
}

type CheckResult struct {
	Document Document     `json:"document"`
	Verified bool         `json:"verified"`
	Results  []TestResult `json:"results"`
}

type TestResult struct {
	Name        string        `json:"name"`
	Passed      bool          `json:"passed"`
	Actual      PreviewResult `json:"actual"`
	Differences []Difference  `json:"differences"`
}

type Difference struct {
	Field    string `json:"field"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// ErrorText is empty for a valid document with no failed assertions.
// Verified additionally requires that at least one test actually ran.
func (r CheckResult) ErrorText() string {
	var lines []string
	for i, t := range r.Results {
		for _, d := range t.Differences {
			lines = append(lines, fmt.Sprintf("/tests/%d/expect/%s (%s): expected %s, got %s", i, d.Field, t.Name, d.Expected, d.Actual))
		}
	}
	return strings.Join(lines, "\n")
}

// CheckDocument accepts only one raw document or one complete Markdown code
// block. JSON v2 rejects duplicate keys, wrong case and trailing data.
func CheckDocument(text string) (CheckResult, error) {
	d, err := parseDocument(text)
	if err != nil {
		return CheckResult{}, err
	}
	return Check(d)
}

func parseDocument(text string) (Document, error) {
	var d Document
	if len(text) > MaxDocumentBytes {
		return d, InvalidError{fmt.Errorf("rule exceeds %d bytes", MaxDocumentBytes)}
	}
	text = strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	if strings.HasPrefix(text, "```") {
		opener, body, ok := strings.Cut(text, "\n")
		language := strings.TrimSpace(opener[3:])
		if !ok || (language != "" && !strings.EqualFold(language, "json")) || !strings.HasSuffix(body, "\n```") {
			return d, InvalidError{fmt.Errorf("paste one JSON document or one complete json code block")}
		}
		text = strings.TrimSuffix(body, "\n```")
	}
	// JSON null would silently become a Go zero value, e.g. a null replacement
	// would erase matching text. Allow it only for explicit absence assertions.
	dec := jsontext.NewDecoder(strings.NewReader(text))
	for {
		tok, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return d, InvalidError{err}
		}
		if tok.Kind() == 'n' {
			p := dec.StackPointer()
			path := slices.Collect(p.Tokens())
			if len(path) != 5 || path[0] != "tests" || path[2] != "expect" || path[3] != "tags" {
				return d, InvalidError{fmt.Errorf("%s: null is only valid for an expected missing tag", p)}
			}
		}
	}
	if err := jsonv2.Unmarshal([]byte(text), &d, jsonv2.RejectUnknownMembers(true)); err != nil {
		return d, InvalidError{err}
	}
	if err := checkVersion(d.Version); err != nil {
		return d, err
	}
	return d, nil
}

func checkVersion(v int) error {
	if v != DocumentVersion {
		return InvalidError{fmt.Errorf("/version: expected %d, got %d", DocumentVersion, v)}
	}
	return nil
}

// Check compiles once, then runs each case independently, without the user's
// saved rules, demo fixtures, network, filesystem or database.
func Check(d Document) (CheckResult, error) {
	if err := checkVersion(d.Version); err != nil {
		return CheckResult{}, err
	}
	if len(d.Tests) > maxTests {
		return CheckResult{}, InvalidError{fmt.Errorf("/tests: at most %d tests", maxTests)}
	}
	p, err := Compile([]Rule{d.Rule("check", true)})
	if err != nil {
		return CheckResult{}, err
	}
	r := p.rules[0]
	report := CheckResult{Document: r.Document(), Verified: len(r.Tests) > 0, Results: make([]TestResult, 0, len(r.Tests))}
	if len(report.Document.JSON()) > MaxDocumentBytes {
		return CheckResult{}, InvalidError{fmt.Errorf("normalized document exceeds %d bytes", MaxDocumentBytes)}
	}
	for i, tc := range r.Tests {
		if err := tc.validate(); err != nil {
			return CheckResult{}, InvalidError{fmt.Errorf("/tests/%d/%w", i, err)}
		}
		in := PreviewInput{Sample: tc.Input.Sample, LibraryPathFormat: tc.Input.LibraryPathFormat, DisabledTags: tc.Input.DisabledTags, DraftRule: &r}
		actual := p.evaluate(in)
		diff := tc.Expect.compare(actual)
		result := TestResult{Name: defaultIfEmpty(tc.Name, fmt.Sprintf("Test %d", i+1)), Actual: actual, Differences: diff, Passed: len(diff) == 0}
		report.Verified = report.Verified && result.Passed
		report.Results = append(report.Results, result)
	}
	return report, nil
}

func (tc TestCase) validate() error {
	if tc.Input == nil {
		return fmt.Errorf("input: provide a sample object")
	}
	in := tc.Input
	for _, n := range []struct {
		key   string
		value int
	}{
		{"song_number", in.SongNumber}, {"disc_number", in.DiscNumber}, {"disc_count", in.DiscCount},
		{"track_number", in.TrackNumber}, {"track_count", in.TrackCount}, {"bit_depth", in.BitDepth}, {"sample_rate", in.SampleRate},
	} {
		if n.value < 0 || n.value > maxSampleNumber {
			return fmt.Errorf("input/%s: expected 0 to %d", n.key, maxSampleNumber)
		}
	}
	if pat := tc.Input.LibraryPathFormat; pat != "" {
		if len(pat) > 4096 {
			return fmt.Errorf("input/library_path_format: maximum 4096 bytes")
		}
		if err := pathformat.ValidateLibrary(pat); err != nil {
			return fmt.Errorf("input/library_path_format: %w", err)
		}
	}
	e := tc.Expect
	if e.Matched == nil && e.PathChanged == nil && e.AlbumFolder == nil && e.TrackFile == nil && e.CollisionFolder == nil && len(e.Tags) == 0 {
		return fmt.Errorf("expect: provide at least one assertion")
	}
	seen := map[string]bool{}
	for _, k := range slices.Sorted(maps.Keys(e.Tags)) {
		v := e.Tags[k]
		if k != strings.TrimSpace(k) || seen[strings.ToUpper(k)] {
			return fmt.Errorf("expect/tags/%s: ambiguous tag name", k)
		}
		seen[strings.ToUpper(k)] = true
		if err := validateTagKey(k); err != nil {
			return fmt.Errorf("expect/tags/%s: %w", k, err)
		}
		if v != nil && *v == "" {
			return fmt.Errorf("expect/tags/%s: use null to assert absence", k)
		}
	}
	return nil
}

func (e Expectation) compare(a PreviewResult) []Difference {
	diffs := []Difference{}
	compare := func(key, want, got string) {
		if want != got {
			diffs = append(diffs, Difference{Field: key, Expected: want, Actual: got})
		}
	}
	if e.Matched != nil {
		compare("matched", strconv.FormatBool(*e.Matched), strconv.FormatBool(*a.Matched))
	}
	if e.PathChanged != nil {
		compare("path_changed", strconv.FormatBool(*e.PathChanged), strconv.FormatBool(a.PathChanged))
	}
	if e.AlbumFolder != nil {
		compare("album_folder", *e.AlbumFolder, a.AfterAlbumFolder)
	}
	if e.TrackFile != nil {
		compare("track_file", *e.TrackFile, a.AfterTrackFile)
	}
	if e.CollisionFolder != nil {
		compare("collision_folder", *e.CollisionFolder, a.CollisionFolder)
	}
	actual := map[string]string{}
	for k, v := range a.AfterTags {
		actual[strings.ToUpper(k)] = v
	}
	for _, k := range slices.Sorted(maps.Keys(e.Tags)) {
		want := e.Tags[k]
		got, ok := actual[strings.ToUpper(k)]
		if (want == nil && !ok) || (want != nil && ok && *want == got) {
			continue
		}
		label := "<absent>"
		if want != nil {
			label = *want
		}
		if !ok {
			got = "<absent>"
		}
		diffs = append(diffs, Difference{Field: "tags/" + k, Expected: label, Actual: got})
	}
	return diffs
}
