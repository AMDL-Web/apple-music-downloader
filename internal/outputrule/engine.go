package outputrule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"
)

var (
	// ErrNotFound is returned when a rule ID does not exist.
	ErrNotFound = errors.New("no processing rule has this id")
	// ErrInvalid indicates invalid rule configuration.
	ErrInvalid = errors.New("invalid processing rule")
)

var validRuleIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// InvalidError wraps rule validation errors for HTTP 422 mapping.
type InvalidError struct{ Err error }

func (e InvalidError) Error() string { return e.Err.Error() }
func (e InvalidError) Unwrap() error { return e.Err }

// ValidateID checks that id is a safe, URL-friendly rule identifier.
func ValidateID(id string) error {
	if !validRuleIDRe.MatchString(id) {
		return InvalidError{fmt.Errorf("rule id %q must start with a letter or digit and contain only letters, digits, ., _, or - (max 64 chars)", id)}
	}
	switch strings.ToLower(id) {
	case "catalog", "order", "preview":
		return InvalidError{fmt.Errorf("rule id %q is reserved", id)}
	}
	return nil
}

// NormalizeRule validates a rule against its registered processor, fills
// missing default field values, and rejects unknown or invalid parameters.
func NormalizeRule(r Rule) (Rule, error) {
	if err := ValidateID(r.ID); err != nil {
		return Rule{}, err
	}
	p, ok := Find(r.Processor)
	if !ok {
		return Rule{}, InvalidError{fmt.Errorf("unknown processor %q", r.Processor)}
	}
	out := r.Clone()
	out.Name = strings.TrimSpace(out.Name)
	if out.Name == "" {
		out.Name = p.Name
	}
	if utf8.RuneCountInString(out.Name) > 80 {
		return Rule{}, InvalidError{fmt.Errorf("rule name must be at most 80 characters")}
	}
	for k := range out.Params {
		if !slices.ContainsFunc(p.Fields, func(f Field) bool { return f.Key == k }) {
			return Rule{}, InvalidError{fmt.Errorf("%s has no parameter %q", p.Name, k)}
		}
	}
	norm := make(map[string]string, len(p.Fields))
	for _, f := range p.Fields {
		raw, present := out.Params[f.Key]
		val := raw
		if f.Type != FieldText {
			val = strings.TrimSpace(val)
		}
		// Defaults fill omitted keys only; an explicit empty value on a required
		// field (such as unchecking every multi_choice option) must fail 422.
		if !present {
			val = f.Default
		}
		switch f.Type {
		case FieldChoice:
			if val == "" {
				if !f.Optional {
					return Rule{}, InvalidError{fmt.Errorf("%s is required", f.Label)}
				}
			} else if !slices.Contains(f.Choices, val) {
				return Rule{}, InvalidError{fmt.Errorf("%s must be one of %s", f.Label, strings.Join(f.Choices, ", "))}
			}
		case FieldMultiChoice:
			tokens := parseMultiChoice(val)
			if len(tokens) == 0 && !f.Optional {
				return Rule{}, InvalidError{fmt.Errorf("select at least one value for %s", f.Label)}
			}
			for _, tok := range tokens {
				if !slices.Contains(f.Choices, tok) {
					return Rule{}, InvalidError{fmt.Errorf("%s contains unsupported choice %q", f.Label, tok)}
				}
			}
			// Preserve canonical catalog choice order so stored values are deterministic.
			ordered := make([]string, 0, len(tokens))
			for _, c := range f.Choices {
				if slices.Contains(tokens, c) {
					ordered = append(ordered, c)
				}
			}
			val = strings.Join(ordered, ",")
		case FieldText:
			if val == "" && !f.Optional {
				return Rule{}, InvalidError{fmt.Errorf("%s is required", f.Label)}
			}
		}
		norm[f.Key] = val
	}
	// Verify processor-specific constraints (e.g. regex compilation, tag key syntax, conditional fields).
	if _, err := p.compile(norm); err != nil {
		return Rule{}, InvalidError{err}
	}
	out.Params = norm
	return out, nil
}

// Pipeline is an immutable, precompiled sequence of enabled processing rules.
// A nil Pipeline is valid and behaves as a zero-overhead no-op.
type Pipeline struct {
	rules        []Rule
	steps        []compiledProcessor
	affectsPaths bool
	affectsAlbum bool
	affectsTags  bool
}

// Compile validates and compiles rules into an immutable Pipeline. Disabled
// rules are validated and retained in Rules() but skipped during execution.
func Compile(rules []Rule) (*Pipeline, error) {
	seen := make(map[string]bool, len(rules))
	normRules := make([]Rule, 0, len(rules))
	steps := make([]compiledProcessor, 0, len(rules))
	var affectsPaths, affectsAlbum, affectsTags bool

	for _, r := range rules {
		norm, err := NormalizeRule(r)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", r.ID, err)
		}
		if seen[norm.ID] {
			return nil, InvalidError{fmt.Errorf("duplicate rule id %q", norm.ID)}
		}
		seen[norm.ID] = true
		normRules = append(normRules, norm)
		if !norm.Enabled {
			continue
		}
		p, _ := Find(norm.Processor)
		compiled, err := p.compile(norm.Params)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", norm.ID, InvalidError{err})
		}
		steps = append(steps, compiled)
		if compiled.affectsPaths {
			affectsPaths = true
		}
		if compiled.affectsAlbum {
			affectsAlbum = true
		}
		if compiled.affectsTags {
			affectsTags = true
		}
	}
	return &Pipeline{
		rules:        normRules,
		steps:        steps,
		affectsPaths: affectsPaths,
		affectsAlbum: affectsAlbum,
		affectsTags:  affectsTags,
	}, nil
}

// Rules returns a defensive copy of all configured rules in execution order.
func (p *Pipeline) Rules() []Rule {
	if p == nil || len(p.rules) == 0 {
		return []Rule{}
	}
	out := make([]Rule, len(p.rules))
	for i, r := range p.rules {
		out[i] = r.Clone()
	}
	return out
}

// AffectsPaths reports whether any enabled rule may alter output folder or file names.
func (p *Pipeline) AffectsPaths() bool {
	return p != nil && p.affectsPaths
}

// AffectsAlbumPath reports whether any enabled rule may alter album folder names.
func (p *Pipeline) AffectsAlbumPath() bool {
	return p != nil && p.affectsAlbum
}

// AffectsTags reports whether any enabled rule may alter embedded audio tags.
func (p *Pipeline) AffectsTags() bool {
	return p != nil && p.affectsTags
}

// ApplyOutputForPaths returns the path-template projection of meta.
func (p *Pipeline) ApplyOutputForPaths(meta OutputMetadata) OutputMetadata {
	if p == nil || !p.affectsPaths {
		return meta
	}
	out := meta
	for _, s := range p.steps {
		if s.stage == StageOutput && s.applyOutput != nil {
			s.applyOutput(&out, true)
		}
	}
	return out
}

// ApplyOutputForTags returns the tag-writing projection of meta.
func (p *Pipeline) ApplyOutputForTags(meta OutputMetadata) OutputMetadata {
	if p == nil || !p.affectsTags {
		return meta
	}
	out := meta
	for _, s := range p.steps {
		if s.stage == StageOutput && s.applyOutput != nil {
			s.applyOutput(&out, false)
		}
	}
	return out
}

// ApplyTags runs every enabled tags-stage processor against tags in order.
func (p *Pipeline) ApplyTags(tags *TagSet, ctx TagContext) {
	if p == nil || !p.affectsTags || tags == nil {
		return
	}
	for _, s := range p.steps {
		if s.stage == StageTags && s.applyTags != nil {
			s.applyTags(tags, ctx)
		}
	}
}

// StoredRule is one persisted output_rules row in SQLite.
type StoredRule struct {
	ID       string
	Position int
	RuleJSON json.RawMessage
}

// Store persists ordered processing rules in SQLite (amdl.db).
type Store interface {
	LoadOutputRules(ctx context.Context) ([]StoredRule, error)
	UpsertOutputRule(ctx context.Context, id string, ruleJSON []byte) error
	DeleteOutputRule(ctx context.Context, id string) (bool, error)
	ReorderOutputRules(ctx context.Context, ids []string) error
}

// EncodeRule serializes r to JSON for persistence.
func EncodeRule(r Rule) (json.RawMessage, error) {
	return json.Marshal(r)
}

// DecodeRule deserializes a persisted rule row.
func DecodeRule(raw json.RawMessage) (Rule, error) {
	var r Rule
	if err := json.Unmarshal(raw, &r); err != nil {
		return Rule{}, err
	}
	return r, nil
}

// RulePatch updates a rule through PUT /api/v1/rules/{id}. Nil fields preserve
// existing values when editing an existing rule.
type RulePatch struct {
	Name      *string
	Enabled   *bool
	Processor *string
	Params    map[string]string
}

// Manager holds the live compiled Pipeline (read lock-free by the downloader)
// and serializes CRUD/reorder mutations backed by Store.
type Manager struct {
	store Store
	mu    sync.Mutex
	cur   atomic.Pointer[Pipeline]
}

// NewManager initializes a Manager with initial rules (already validated or empty).
func NewManager(store Store, initial []Rule) (*Manager, error) {
	p, err := Compile(initial)
	if err != nil {
		return nil, err
	}
	m := &Manager{store: store}
	m.cur.Store(p)
	return m, nil
}

// Pipeline returns the current immutable compiled pipeline. Nil-safe.
func (m *Manager) Pipeline() *Pipeline {
	if m == nil {
		return nil
	}
	return m.cur.Load()
}

// List returns all configured rules in execution order.
func (m *Manager) List() Listing {
	if m == nil {
		return Listing{Rules: []Rule{}}
	}
	return Listing{Rules: m.cur.Load().Rules()}
}

// Put creates or updates rule id and publishes the recompiled pipeline atomically.
func (m *Manager) Put(ctx context.Context, id string, patch RulePatch) (Rule, error) {
	if err := ValidateID(id); err != nil {
		return Rule{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	rules := m.cur.Load().Rules()
	idx := slices.IndexFunc(rules, func(r Rule) bool { return r.ID == id })
	var candidate Rule
	if idx >= 0 {
		candidate = rules[idx].Clone()
	} else {
		candidate = Rule{ID: id, Enabled: true}
	}
	if patch.Name != nil {
		candidate.Name = *patch.Name
	}
	if patch.Enabled != nil {
		candidate.Enabled = *patch.Enabled
	}
	if patch.Processor != nil {
		if candidate.Processor != *patch.Processor && patch.Params == nil {
			candidate.Params = nil
		}
		candidate.Processor = *patch.Processor
	}
	if patch.Params != nil {
		candidate.Params = make(map[string]string, len(patch.Params))
		maps.Copy(candidate.Params, patch.Params)
	}

	norm, err := NormalizeRule(candidate)
	if err != nil {
		return Rule{}, err
	}
	next := append([]Rule(nil), rules...)
	if idx >= 0 {
		next[idx] = norm
	} else {
		next = append(next, norm)
	}
	compiled, err := Compile(next)
	if err != nil {
		return Rule{}, err
	}
	if m.store != nil {
		raw, err := EncodeRule(norm)
		if err != nil {
			return Rule{}, err
		}
		if err := m.store.UpsertOutputRule(ctx, norm.ID, raw); err != nil {
			return Rule{}, err
		}
	}
	m.cur.Store(compiled)
	return norm.Clone(), nil
}

// Delete removes rule id, returning ErrNotFound when absent.
func (m *Manager) Delete(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	rules := m.cur.Load().Rules()
	idx := slices.IndexFunc(rules, func(r Rule) bool { return r.ID == id })
	if idx < 0 {
		return ErrNotFound
	}
	next := slices.Delete(append([]Rule(nil), rules...), idx, idx+1)
	compiled, err := Compile(next)
	if err != nil {
		return err
	}
	if m.store != nil {
		deleted, err := m.store.DeleteOutputRule(ctx, id)
		if err != nil {
			return err
		}
		if !deleted {
			return ErrNotFound
		}
	}
	m.cur.Store(compiled)
	return nil
}

// Reorder updates rule execution order. ids must be an exact permutation of
// the currently stored rule IDs.
func (m *Manager) Reorder(ctx context.Context, ids []string) (Listing, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	rules := m.cur.Load().Rules()
	if len(ids) != len(rules) {
		return Listing{}, InvalidError{fmt.Errorf("order must list all %d rules exactly once", len(rules))}
	}
	byID := make(map[string]Rule, len(rules))
	for _, r := range rules {
		byID[r.ID] = r
	}
	seen := make(map[string]bool, len(ids))
	next := make([]Rule, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			return Listing{}, InvalidError{fmt.Errorf("duplicate rule id %q in order", id)}
		}
		r, ok := byID[id]
		if !ok {
			return Listing{}, InvalidError{fmt.Errorf("unknown rule id %q in order", id)}
		}
		seen[id] = true
		next = append(next, r)
	}
	compiled, err := Compile(next)
	if err != nil {
		return Listing{}, err
	}
	if m.store != nil {
		if err := m.store.ReorderOutputRules(ctx, ids); err != nil {
			return Listing{}, err
		}
	}
	m.cur.Store(compiled)
	return Listing{Rules: compiled.Rules()}, nil
}

// PreviewInput holds sample metadata for live UI before/after preview.
type PreviewInput struct {
	Title       string `json:"title,omitempty"`
	Artist      string `json:"artist,omitempty"`
	Album       string `json:"album,omitempty"`
	AlbumArtist string `json:"album_artist,omitempty"`
	AlbumID     string `json:"album_id,omitempty"`
	Genre       string `json:"genre,omitempty"`
	ReleaseDate string `json:"release_date,omitempty"`
	RecordLabel string `json:"record_label,omitempty"`
	ISRC        string `json:"isrc,omitempty"`
	UPC         string `json:"upc,omitempty"`
	Copyright   string `json:"copyright,omitempty"`
	Codec       string `json:"codec,omitempty"`
	Quality     string `json:"quality,omitempty"`
	ALACBroken  string `json:"alac_broken,omitempty"`
	DraftRule   *Rule  `json:"draft_rule,omitempty"`
}

// PreviewResult shows the before/after effect of a rule pipeline on sample metadata.
type PreviewResult struct {
	BeforeAlbumFolder string            `json:"before_album_folder"`
	AfterAlbumFolder  string            `json:"after_album_folder"`
	BeforeTrackFile   string            `json:"before_track_file,omitempty"`
	AfterTrackFile    string            `json:"after_track_file,omitempty"`
	CollisionFolder   string            `json:"collision_folder,omitempty"`
	BeforeTags        map[string]string `json:"before_tags"`
	AfterTags         map[string]string `json:"after_tags"`
	ChangedTags       []string          `json:"changed_tags,omitempty"`
	PathChanged       bool              `json:"path_changed"`
	AffectsAlbumPath  bool              `json:"affects_album_path"`
}

// Preview evaluates rules (optionally merging in.DraftRule in-place or at the
// end) against sample metadata without persisting anything.
func Preview(baseRules []Rule, in PreviewInput) (PreviewResult, error) {
	rules := make([]Rule, 0, len(baseRules)+1)
	for _, r := range baseRules {
		rules = append(rules, r.Clone())
	}
	if in.DraftRule != nil {
		draft := in.DraftRule.Clone()
		if draft.ID == "" {
			// New unsaved rule: generate a fresh non-colliding temporary ID so we
			// never overwrite a persisted rule that happens to be named "preview-draft".
			draft.ID = uniqueTempRuleID(rules)
			rules = append(rules, draft)
		} else if idx := slices.IndexFunc(rules, func(r Rule) bool { return r.ID == draft.ID }); idx >= 0 {
			rules[idx] = draft
		} else {
			rules = append(rules, draft)
		}
	}
	pipeline, err := Compile(rules)
	if err != nil {
		return PreviewResult{}, err
	}

	raw := OutputMetadata{
		Title:       defaultIfEmpty(in.Title, "Midnight"),
		Artist:      defaultIfEmpty(in.Artist, "Artist Name"),
		Album:       defaultIfEmpty(in.Album, "Midnight - Single"),
		AlbumArtist: defaultIfEmpty(in.AlbumArtist, "Artist Name"),
		Genre:       defaultIfEmpty(in.Genre, "Pop"),
	}
	albumID := defaultIfEmpty(in.AlbumID, "1440857781")
	releaseDate := defaultIfEmpty(in.ReleaseDate, "2026-04-12")
	recordLabel := defaultIfEmpty(in.RecordLabel, "Example Records")
	isrc := defaultIfEmpty(in.ISRC, "USUM72600001")
	upc := defaultIfEmpty(in.UPC, "00602465000001")
	copyright := defaultIfEmpty(in.Copyright, "℗ 2026 Example Records")
	codec := defaultIfEmpty(in.Codec, "alac")
	quality := defaultIfEmpty(in.Quality, "24-bit/96 kHz")
	alacBroken := in.ALACBroken
	if alacBroken == "" && hasProcessor(rules, ProcessorTagOnALACDamage) {
		alacBroken = "result=damaged; noEnd=1; frames=2108; format=24/96000; bad=#124@11.517:noEnd; by=amdl"
	}
	alacStatus, alacFrames, alacBad, alacFormat := parsePreviewALACBroken(alacBroken)

	pathOut := pipeline.ApplyOutputForPaths(raw)
	tagOut := pipeline.ApplyOutputForTags(raw)

	beforeTags := buildPreviewTagSet(raw, releaseDate, recordLabel, isrc, upc, copyright)
	afterTags := buildPreviewTagSet(tagOut, releaseDate, recordLabel, isrc, upc, copyright)
	// Preserve sort-tag alignment when output-stage rules transform display fields.
	if afterTags.AlbumSort == raw.Album {
		afterTags.AlbumSort = tagOut.Album
	}
	if afterTags.TitleSort == raw.Title {
		afterTags.TitleSort = tagOut.Title
	}
	if afterTags.ArtistSort == raw.Artist {
		afterTags.ArtistSort = tagOut.Artist
	}
	if afterTags.AlbumArtistSort == raw.AlbumArtist {
		afterTags.AlbumArtistSort = tagOut.AlbumArtist
	}

	pipeline.ApplyTags(&afterTags, TagContext{
		Raw:         raw,
		Transformed: tagOut,
		ReleaseDate: releaseDate,
		RecordLabel: recordLabel,
		ISRC:        isrc,
		UPC:         upc,
		Copyright:   copyright,
		Codec:       codec,
		Quality:     quality,
		ALACBroken:  alacBroken,
		ALACStatus:  alacStatus,
		ALACFrames:  alacFrames,
		ALACBad:     alacBad,
		ALACFormat:  alacFormat,
	})

	beforeMap := tagSetToMap(beforeTags)
	afterMap := tagSetToMap(afterTags)
	var changed []string
	allKeys := make(map[string]struct{}, len(beforeMap)+len(afterMap))
	for k := range beforeMap {
		allKeys[k] = struct{}{}
	}
	for k := range afterMap {
		allKeys[k] = struct{}{}
	}
	for k := range allKeys {
		if beforeMap[k] != afterMap[k] {
			changed = append(changed, k)
		}
	}
	slices.Sort(changed)

	ext := "m4a"
	if strings.EqualFold(codec, "flac") {
		ext = "flac"
	}
	beforeFolder := raw.AlbumArtist + "/" + raw.Album
	afterFolder := pathOut.AlbumArtist + "/" + pathOut.Album
	beforeFile := "01. " + raw.Title + "." + ext
	afterFile := "01. " + pathOut.Title + "." + ext
	res := PreviewResult{
		BeforeAlbumFolder: beforeFolder,
		AfterAlbumFolder:  afterFolder,
		BeforeTrackFile:   beforeFile,
		AfterTrackFile:    afterFile,
		BeforeTags:        beforeMap,
		AfterTags:         afterMap,
		ChangedTags:       changed,
		PathChanged:       beforeFolder != afterFolder || beforeFile != afterFile,
		AffectsAlbumPath:  pipeline.AffectsAlbumPath(),
	}
	if res.AffectsAlbumPath {
		res.CollisionFolder = pathOut.AlbumArtist + "/" + pathOut.Album + " [" + albumID + "]"
	}
	return res, nil
}

func uniqueTempRuleID(existing []Rule) string {
	taken := make(map[string]bool, len(existing))
	for _, r := range existing {
		taken[r.ID] = true
	}
	for i := 1; ; i++ {
		cand := fmt.Sprintf("draft-preview-%d", i)
		if !taken[cand] {
			return cand
		}
	}
}

func parsePreviewALACBroken(raw string) (status, frames, bad, format string) {
	if strings.TrimSpace(raw) == "" {
		return "", "", "", ""
	}
	status = "damaged"
	for _, part := range strings.Split(raw, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "result":
			if v != "" {
				status = v
			}
		case "frames":
			frames = v
		case "noEnd", "bad_frames":
			if bad == "" {
				bad = v
			}
		case "format":
			format = v
		}
	}
	return status, frames, bad, format
}

func hasProcessor(rules []Rule, id string) bool {
	for _, r := range rules {
		if r.Enabled && r.Processor == id {
			return true
		}
	}
	return false
}

func defaultIfEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func buildPreviewTagSet(m OutputMetadata, releaseDate, label, isrc, upc, copyright string) TagSet {
	return TagSet{
		Title:           m.Title,
		Artist:          m.Artist,
		Album:           m.Album,
		AlbumArtist:     m.AlbumArtist,
		Genre:           m.Genre,
		Date:            releaseDate,
		Copyright:       copyright,
		Publisher:       label,
		TitleSort:       m.Title,
		ArtistSort:      m.Artist,
		AlbumSort:       m.Album,
		AlbumArtistSort: m.AlbumArtist,
		Custom: map[string]string{
			"PERFORMER":   m.Artist,
			"RELEASETIME": releaseDate,
			"LABEL":       label,
			"ISRC":        isrc,
			"UPC":         upc,
		},
	}
}

func tagSetToMap(t TagSet) map[string]string {
	m := map[string]string{}
	add := func(k, v string) {
		if v != "" {
			m[k] = v
		}
	}
	add("TITLE", t.Title)
	add("ARTIST", t.Artist)
	add("ALBUM", t.Album)
	add("ALBUMARTIST", t.AlbumArtist)
	add("COMPOSER", t.Composer)
	add("GENRE", t.Genre)
	add("DATE", t.Date)
	add("COPYRIGHT", t.Copyright)
	add("PUBLISHER", t.Publisher)
	add("TITLESORT", t.TitleSort)
	add("ARTISTSORT", t.ArtistSort)
	add("ALBUMSORT", t.AlbumSort)
	add("ALBUMARTISTSORT", t.AlbumArtistSort)
	add("COMPOSERSORT", t.ComposerSort)
	for k, v := range t.Custom {
		if v != "" {
			m[k] = v
		}
	}
	return m
}
