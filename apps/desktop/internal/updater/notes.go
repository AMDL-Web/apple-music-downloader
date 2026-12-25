package updater

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

// ReleaseLevel describes the user-facing impact tier of a release.
type ReleaseLevel string

const (
	LevelStandard  ReleaseLevel = "standard"
	LevelImportant ReleaseLevel = "important"
	LevelBreaking  ReleaseLevel = "breaking"
)

// ParseReleaseLevel parses a release impact level string (case-insensitive).
func ParseReleaseLevel(s string) (ReleaseLevel, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(LevelStandard):
		return LevelStandard, true
	case string(LevelImportant):
		return LevelImportant, true
	case string(LevelBreaking):
		return LevelBreaking, true
	default:
		return LevelStandard, false
	}
}

// Rank returns the severity ordering of l (standard < important < breaking).
func (l ReleaseLevel) Rank() int {
	switch l {
	case LevelBreaking:
		return 2
	case LevelImportant:
		return 1
	default:
		return 0
	}
}

// ChangeKind classifies a release-note subsection into a visual & semantic tier.
type ChangeKind string

const (
	ChangeBreaking     ChangeKind = "breaking"
	ChangeMigration    ChangeKind = "migration"
	ChangeSecurity     ChangeKind = "security"
	ChangeFeatures     ChangeKind = "features"
	ChangeImprovements ChangeKind = "improvements"
	ChangeFixes        ChangeKind = "fixes"
	ChangeOther        ChangeKind = "other"
)

// Rank returns the display ordering of k (breaking first, other last).
func (k ChangeKind) Rank() int {
	switch k {
	case ChangeBreaking:
		return 0
	case ChangeMigration:
		return 1
	case ChangeSecurity:
		return 2
	case ChangeFeatures:
		return 3
	case ChangeImprovements:
		return 4
	case ChangeFixes:
		return 5
	default:
		return 6
	}
}

// ReleaseSection is a single structured section inside a localized release note.
type ReleaseSection struct {
	Kind     ChangeKind
	Title    string
	Version  string // non-empty when aggregated across multiple releases
	Markdown string
}

// LocalizedNotes holds the parsed release summary and tiered sections for one language.
type LocalizedNotes struct {
	Locale   string
	Summary  string
	Sections []ReleaseSection
	Raw      string
}

// ParsedReleaseNotes is the structured representation of one or more release notes.
type ParsedReleaseNotes struct {
	Version       string
	Level         ReleaseLevel
	AutoInstall   bool
	Versions      []string
	CompareURL    string
	Locales       map[string]*LocalizedNotes
	DefaultLocale string
}

// Empty reports whether no renderable release-note content was extracted.
func (p *ParsedReleaseNotes) Empty() bool {
	if p == nil || len(p.Locales) == 0 {
		return true
	}
	for _, loc := range p.Locales {
		if loc != nil && (strings.TrimSpace(loc.Summary) != "" || len(loc.Sections) > 0 || strings.TrimSpace(loc.Raw) != "") {
			return false
		}
	}
	return true
}

// HasBreaking reports whether the release (or any skipped intermediate release)
// is marked as breaking.
func (p *ParsedReleaseNotes) HasBreaking() bool {
	return p != nil && p.Level == LevelBreaking
}

// RequiresManualInstall reports whether automatic background installation must
// be overridden and deferred to an explicit user confirmation.
func (p *ParsedReleaseNotes) RequiresManualInstall() bool {
	if p == nil {
		return false
	}
	return p.Level == LevelBreaking || !p.AutoInstall
}

// AvailableLocales returns the locales present in p in stable display order.
func (p *ParsedReleaseNotes) AvailableLocales() []string {
	if p == nil || len(p.Locales) == 0 {
		return nil
	}
	var out []string
	for _, preferred := range []string{"en", "zh-Hans"} {
		if loc, ok := p.Locales[preferred]; ok && loc != nil {
			out = append(out, preferred)
		}
	}
	var extras []string
	for k, loc := range p.Locales {
		if k == "en" || k == "zh-Hans" || loc == nil {
			continue
		}
		extras = append(extras, k)
	}
	sort.Strings(extras)
	return append(out, extras...)
}

// ForLocale selects the best LocalizedNotes matching uiLocale (falling back to
// English or DefaultLocale).
func (p *ParsedReleaseNotes) ForLocale(uiLocale string) *LocalizedNotes {
	if p == nil || len(p.Locales) == 0 {
		return nil
	}
	norm := strings.ToLower(strings.TrimSpace(uiLocale))
	if strings.HasPrefix(norm, "zh") {
		if loc := p.Locales["zh-Hans"]; loc != nil {
			return loc
		}
	}
	if strings.HasPrefix(norm, "en") {
		if loc := p.Locales["en"]; loc != nil {
			return loc
		}
	}
	if p.DefaultLocale != "" {
		if loc := p.Locales[p.DefaultLocale]; loc != nil {
			return loc
		}
	}
	if loc := p.Locales["en"]; loc != nil {
		return loc
	}
	for _, k := range p.AvailableLocales() {
		if loc := p.Locales[k]; loc != nil {
			return loc
		}
	}
	return nil
}

type releaseMetaHeader struct {
	Schema      int               `json:"schema"`
	Version     string            `json:"version"`
	Level       string            `json:"level"`
	AutoInstall *bool             `json:"auto_install"`
	Summary     map[string]string `json:"summary"`
}

const (
	releaseMetaPrefix   = "<!-- amdl-release:"
	downloadsFooterMark = "<!-- amdl-downloads-footer -->"
	autoChangelogMark   = "<!-- amdl-auto-changelog -->"
)

var (
	metaCommentRe     = regexp.MustCompile(`(?m)^\s*<!--\s*amdl-release:\s*(\{.*?\})\s*-->\s*$`)
	fullChangelogRe   = regexp.MustCompile(`\[[^\]]*Full Changelog[^\]]*\]\((https?://[^)\s]+)\)`)
	bilingualNavRe    = regexp.MustCompile(`(?i)\[(?:English|简体中文)\]\(#(?:english|简体中文)\)`)
	headingRe         = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)
	footerHeadingRe   = regexp.MustCompile(`(?i)^#{2,3}\s+(packages\s*&\s*install|安装包与说明|desktop\s+app|桌面端|downloads?|下载说明)\b`)
	upgradeQuoteHead  = regexp.MustCompile(`(?i)^>\s*(\*\*|__)?\s*(upgrade\s+notes|migration\s+notes|从\s*` + "`?" + `v?[\d.x]+` + "`?" + `\s*升级说明|升级说明|迁移说明)`)
	breakingKeywordRe = regexp.MustCompile(`(?i)\bbreaking(\s+changes?)?\b|破坏性|重大变更|不兼容`)
	migrateKeywordRe  = regexp.MustCompile(`(?i)\b(upgrade|migration|migrate|deprecat)\w*\b|升级|迁移|注意事项|废弃`)
	securityKeywordRe = regexp.MustCompile(`(?i)\b(security|cve)\b|安全`)
	featureKeywordRe  = regexp.MustCompile(`(?i)\b(new\s+features?|features?|highlights?|what'?s\s+new)\b|新功能|新增|亮点|核心特性`)
	improveKeywordRe  = regexp.MustCompile(`(?i)\b(improvements?|enhancements?|performance|polish|refactor|changed)\b|优化|改进|体验|性能|打磨`)
	fixKeywordRe      = regexp.MustCompile(`(?i)\b(bug\s*fix(es)?|fix(es)?|resolved)\b|修复|问题修复`)
)

// ParseReleaseNotes parses single-version or multi-version release notes
// (including machine-readable <!-- amdl-release: ... --> metadata, raw YAML
// frontmatter, bilingual curated notes, legacy prose notes, and auto-generated
// RC changelogs) into a structured, severity-ranked ParsedReleaseNotes.
func ParseReleaseNotes(version, raw string) *ParsedReleaseNotes {
	cleanVer := strings.TrimPrefix(strings.TrimSpace(version), "v")
	out := &ParsedReleaseNotes{
		Version:     cleanVer,
		Level:       LevelStandard,
		AutoInstall: true,
		Locales:     map[string]*LocalizedNotes{},
	}
	text := normalizeNewlines(strings.TrimSpace(raw))
	if text == "" {
		return out
	}

	chunks := splitVersionChunks(cleanVer, text)
	multi := len(chunks) > 1

	type sectionEntry struct {
		sec ReleaseSection
		seq int
	}
	localeSummaries := map[string][]string{}
	localeSections := map[string][]sectionEntry{}
	localeRaw := map[string][]string{}
	seq := 0

	for _, ch := range chunks {
		if ch.version != "" {
			out.Versions = append(out.Versions, ch.version)
		}
		parsedChunk := parseSingleReleaseChunk(ch.version, ch.body)
		if out.CompareURL == "" && parsedChunk.compareURL != "" {
			out.CompareURL = parsedChunk.compareURL
		}
		if parsedChunk.level.Rank() > out.Level.Rank() {
			out.Level = parsedChunk.level
		}
		if !parsedChunk.autoInstall {
			out.AutoInstall = false
		}
		for locKey, locData := range parsedChunk.locales {
			if s := strings.TrimSpace(locData.Summary); s != "" {
				if multi && ch.version != "" {
					localeSummaries[locKey] = append(localeSummaries[locKey], "**v"+ch.version+"** — "+s)
				} else {
					localeSummaries[locKey] = append(localeSummaries[locKey], s)
				}
			}
			if r := strings.TrimSpace(locData.Raw); r != "" {
				localeRaw[locKey] = append(localeRaw[locKey], r)
			}
			for _, sec := range locData.Sections {
				if multi && ch.version != "" {
					sec.Version = ch.version
				}
				localeSections[locKey] = append(localeSections[locKey], sectionEntry{sec: sec, seq: seq})
				seq++
			}
		}
	}

	if out.Level == LevelBreaking {
		out.AutoInstall = false
	}

	allLocs := map[string]struct{}{}
	for k := range localeSummaries {
		allLocs[k] = struct{}{}
	}
	for k := range localeSections {
		allLocs[k] = struct{}{}
	}
	for k := range localeRaw {
		allLocs[k] = struct{}{}
	}
	for locKey := range allLocs {
		entries := localeSections[locKey]
		sort.SliceStable(entries, func(i, j int) bool {
			ri, rj := entries[i].sec.Kind.Rank(), entries[j].sec.Kind.Rank()
			if ri != rj {
				return ri < rj
			}
			return entries[i].seq < entries[j].seq
		})
		secs := make([]ReleaseSection, len(entries))
		for i, e := range entries {
			secs[i] = e.sec
		}
		out.Locales[locKey] = &LocalizedNotes{
			Locale:   locKey,
			Summary:  strings.Join(localeSummaries[locKey], "\n\n"),
			Sections: secs,
			Raw:      strings.Join(localeRaw[locKey], "\n\n---\n\n"),
		}
	}

	if _, ok := out.Locales["en"]; ok {
		out.DefaultLocale = "en"
	} else if avail := out.AvailableLocales(); len(avail) > 0 {
		out.DefaultLocale = avail[0]
	}
	return out
}

type versionChunk struct {
	version string
	body    string
}

// splitVersionChunks splits mygo's NotesSince multi-version output
// ("## 2.8.1\n\n...\n\n## 2.8.0\n\n...") into per-version chunks. Single-version
// release notes remain a single chunk.
func splitVersionChunks(defaultVersion, text string) []versionChunk {
	lines := strings.Split(text, "\n")
	type splitPoint struct {
		line    int
		version string
	}
	var points []splitPoint
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(line, "## ") && !strings.HasPrefix(line, "###") {
			title := strings.TrimSpace(strings.TrimPrefix(line, "## "))
			if !IsDevVersion(title) {
				points = append(points, splitPoint{
					line:    i,
					version: strings.TrimPrefix(title, "v"),
				})
			}
		}
	}
	if len(points) == 0 {
		return []versionChunk{{version: defaultVersion, body: text}}
	}
	// Only treat as version chunks when the document actually starts with a
	// version heading (ignoring any leading metadata comment).
	firstNonBlank := 0
	for firstNonBlank < len(lines) && strings.TrimSpace(lines[firstNonBlank]) == "" {
		firstNonBlank++
	}
	if points[0].line != firstNonBlank {
		return []versionChunk{{version: defaultVersion, body: text}}
	}

	chunks := make([]versionChunk, 0, len(points))
	for i, pt := range points {
		end := len(lines)
		if i+1 < len(points) {
			end = points[i+1].line
		}
		body := strings.TrimSpace(strings.Join(lines[pt.line+1:end], "\n"))
		chunks = append(chunks, versionChunk{
			version: pt.version,
			body:    body,
		})
	}
	return chunks
}

type parsedChunk struct {
	level       ReleaseLevel
	autoInstall bool
	compareURL  string
	locales     map[string]*LocalizedNotes
}

func parseSingleReleaseChunk(version, raw string) parsedChunk {
	res := parsedChunk{
		level:       LevelStandard,
		autoInstall: true,
		locales:     map[string]*LocalizedNotes{},
	}
	body := raw

	var (
		meta            *releaseMetaHeader
		hasExplicitLvl  bool
		hasExplicitAuto bool
	)

	// 1. Extract machine-readable <!-- amdl-release: {...} --> comment if present.
	if m := metaCommentRe.FindStringSubmatchIndex(body); m != nil {
		jsonPayload := body[m[2]:m[3]]
		var parsed releaseMetaHeader
		if err := json.Unmarshal([]byte(jsonPayload), &parsed); err == nil {
			meta = &parsed
		}
		body = strings.TrimSpace(body[:m[0]] + "\n" + body[m[1]:])
	}

	// 2. Fallback: extract raw YAML frontmatter if present (e.g. direct source file).
	if fm, rest, ok := extractYAMLFrontmatter(body); ok {
		if meta == nil {
			meta = fm
		}
		body = rest
	}

	if meta != nil {
		if lvl, ok := ParseReleaseLevel(meta.Level); ok {
			res.level = lvl
			hasExplicitLvl = true
		}
		if meta.AutoInstall != nil {
			res.autoInstall = *meta.AutoInstall
			hasExplicitAuto = true
		}
	}

	// 3. Strip appended auto-generated changelog and downloads footer / asset tables.
	body = stripAutoChangelogText(body)
	body = stripDownloadsFooterText(body)

	// 4. Extract Full Changelog URL and strip top-level `# vX.Y.Z` & bilingual nav line.
	if m := fullChangelogRe.FindStringSubmatch(body); len(m) == 2 {
		res.compareURL = strings.TrimSpace(m[1])
	}
	body = stripTopChrome(body)

	// 5. Split bilingual (`## English` / `## 简体中文`) or mono-lingual content.
	buckets := splitLocaleBuckets(body)
	hasBreakingSection := false
	hasMigrationSection := false

	for locKey, locBody := range buckets {
		summary, sections := parseLocaleSections(locBody, locKey)
		if summary == "" && meta != nil && meta.Summary != nil {
			summary = strings.TrimSpace(meta.Summary[locKey])
		}
		for _, sec := range sections {
			if sec.Kind == ChangeBreaking {
				hasBreakingSection = true
			}
			if sec.Kind == ChangeMigration {
				hasMigrationSection = true
			}
		}
		if summary == "" && len(sections) == 0 && strings.TrimSpace(locBody) == "" {
			continue
		}
		res.locales[locKey] = &LocalizedNotes{
			Locale:   locKey,
			Summary:  summary,
			Sections: sections,
			Raw:      strings.TrimSpace(locBody),
		}
	}

	// 6. Safety escalation: any Breaking Changes section always enforces
	// LevelBreaking + manual install, regardless of metadata.
	if hasBreakingSection {
		res.level = LevelBreaking
		res.autoInstall = false
	} else if !hasExplicitLvl && hasMigrationSection && res.level.Rank() < LevelImportant.Rank() {
		res.level = LevelImportant
	}
	if res.level == LevelBreaking {
		res.autoInstall = false
	} else if !hasExplicitAuto {
		res.autoInstall = true
	}

	_ = version
	return res
}

func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// extractYAMLFrontmatter parses our small structured YAML frontmatter subset
// (level, auto_install, summary.en, summary.zh-Hans) when raw source markdown
// is passed without having been rendered through render-release-notes.mjs.
func extractYAMLFrontmatter(s string) (*releaseMetaHeader, string, bool) {
	if !strings.HasPrefix(s, "---\n") {
		return nil, s, false
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return nil, s, false
	}
	afterEnd := rest[end+4:]
	if afterEnd != "" && afterEnd[0] != '\n' {
		return nil, s, false
	}
	block := rest[:end]
	body := strings.TrimSpace(afterEnd)

	meta := &releaseMetaHeader{Summary: map[string]string{}}
	inSummary := false
	for _, rawLine := range strings.Split(block, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if inSummary && (strings.HasPrefix(rawLine, " ") || strings.HasPrefix(rawLine, "\t")) {
			if k, v, ok := strings.Cut(trimmed, ":"); ok {
				meta.Summary[strings.TrimSpace(k)] = unquoteYAML(v)
			}
			continue
		}
		inSummary = false
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		switch key {
		case "level":
			meta.Level = unquoteYAML(val)
		case "auto_install":
			switch strings.ToLower(unquoteYAML(val)) {
			case "true":
				b := true
				meta.AutoInstall = &b
			case "false":
				b := false
				meta.AutoInstall = &b
			}
		case "summary":
			if val == "" {
				inSummary = true
			}
		}
	}
	if len(meta.Summary) == 0 {
		meta.Summary = nil
	}
	return meta, body, true
}

func unquoteYAML(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

func stripAutoChangelogText(s string) string {
	lines := strings.Split(s, "\n")
	cut := len(lines)
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if trimmed == autoChangelogMark {
			cut = i
			for cut > 0 && strings.TrimSpace(lines[cut-1]) == "" {
				cut--
			}
			if cut > 0 && isHorizontalRule(lines[cut-1]) {
				cut--
			}
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines[:cut], "\n"))
}

func stripDownloadsFooterText(s string) string {
	if idx := strings.Index(s, downloadsFooterMark); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
		s = strings.TrimSpace(strings.TrimSuffix(s, "---"))
	}
	lines := strings.Split(s, "\n")
	cut := len(lines)
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if footerHeadingRe.MatchString(trimmed) {
			cut = i
			// Also drop an immediately preceding horizontal rule.
			for cut > 0 && strings.TrimSpace(lines[cut-1]) == "" {
				cut--
			}
			if cut > 0 && isHorizontalRule(lines[cut-1]) {
				cut--
			}
			break
		}
	}
	return strings.TrimSpace(strings.Join(lines[:cut], "\n"))
}

func stripTopChrome(s string) string {
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	skippedTitle := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !skippedTitle && strings.HasPrefix(trimmed, "# ") && !strings.HasPrefix(trimmed, "##") {
			skippedTitle = true
			continue
		}
		if bilingualNavRe.MatchString(trimmed) {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func splitLocaleBuckets(body string) map[string]string {
	lines := strings.Split(body, "\n")
	type marker struct {
		line   int
		locale string
	}
	var markers []marker
	inFence := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(trimmed, "## ") && !strings.HasPrefix(trimmed, "###") {
			title := strings.TrimSpace(strings.TrimPrefix(trimmed, "## "))
			switch strings.ToLower(title) {
			case "english":
				markers = append(markers, marker{line: i, locale: "en"})
			case "简体中文", "中文", "simplified chinese":
				markers = append(markers, marker{line: i, locale: "zh-Hans"})
			}
		}
	}
	if len(markers) == 0 {
		loc := "en"
		if looksPredominantlyCJK(body) {
			loc = "zh-Hans"
		}
		return map[string]string{loc: body}
	}

	buckets := map[string]string{}
	for i, mk := range markers {
		end := len(lines)
		if i+1 < len(markers) {
			end = markers[i+1].line
		}
		// Trim trailing horizontal rules that separate language blocks.
		for end > mk.line+1 && (strings.TrimSpace(lines[end-1]) == "" || isHorizontalRule(lines[end-1])) {
			end--
		}
		seg := strings.TrimSpace(strings.Join(lines[mk.line+1:end], "\n"))
		if seg != "" {
			if prev := buckets[mk.locale]; prev != "" {
				buckets[mk.locale] = prev + "\n\n" + seg
			} else {
				buckets[mk.locale] = seg
			}
		}
	}
	return buckets
}

func parseLocaleSections(body, locale string) (summary string, sections []ReleaseSection) {
	lines := strings.Split(body, "\n")
	var introLines []string
	var curTitle string
	var curLines []string
	inSection := false
	inFence := false

	flush := func() {
		if !inSection {
			return
		}
		md := strings.TrimSpace(strings.Join(curLines, "\n"))
		if md != "" && !isIgnoredSectionHeading(curTitle) {
			sections = append(sections, ReleaseSection{
				Kind:     classifySectionHeading(curTitle),
				Title:    curTitle,
				Markdown: md,
			})
		}
		curTitle = ""
		curLines = nil
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
		}
		if !inFence {
			if m := headingRe.FindStringSubmatch(trimmed); m != nil && (len(m[1]) == 2 || len(m[1]) == 3) {
				flush()
				inSection = true
				curTitle = strings.TrimSpace(m[2])
				continue
			}
		}
		if inSection {
			curLines = append(curLines, line)
		} else {
			introLines = append(introLines, line)
		}
	}
	flush()

	// Extract legacy `> **Upgrade notes...**` / `> **从 ... 升级说明**` blockquotes
	// from the intro into a dedicated ChangeMigration section so historical
	// releases also get a structured upgrade callout card.
	cleanIntro, migrationSecs := extractLegacyUpgradeQuotes(introLines, locale)
	summary = strings.TrimSpace(cleanIntro)
	if len(migrationSecs) > 0 {
		sections = append(migrationSecs, sections...)
	}
	return summary, sections
}

func extractLegacyUpgradeQuotes(lines []string, locale string) (string, []ReleaseSection) {
	var keep []string
	var extracted []ReleaseSection
	for i := 0; i < len(lines); {
		trimmed := strings.TrimSpace(lines[i])
		if upgradeQuoteHead.MatchString(trimmed) {
			j := i
			var qLines []string
			for j < len(lines) {
				t := strings.TrimSpace(lines[j])
				if strings.HasPrefix(t, ">") {
					content := strings.TrimPrefix(t, ">")
					content = strings.TrimPrefix(content, " ")
					qLines = append(qLines, content)
					j++
					continue
				}
				break
			}
			title := defaultMigrationTitle(locale)
			if len(qLines) > 0 {
				first := strings.TrimSpace(qLines[0])
				cleanedFirst := strings.Trim(first, "*_ ")
				if cleanedFirst != "" {
					title = cleanedFirst
					qLines = qLines[1:]
				}
			}
			body := strings.TrimSpace(strings.Join(qLines, "\n"))
			if body != "" {
				extracted = append(extracted, ReleaseSection{
					Kind:     ChangeMigration,
					Title:    title,
					Markdown: body,
				})
			}
			i = j
			continue
		}
		keep = append(keep, lines[i])
		i++
	}
	return strings.TrimSpace(strings.Join(keep, "\n")), extracted
}

func defaultMigrationTitle(locale string) string {
	if strings.HasPrefix(strings.ToLower(locale), "zh") {
		return "升级与迁移说明"
	}
	return "Upgrade & Migration"
}

func isIgnoredSectionHeading(title string) bool {
	lower := strings.ToLower(strings.TrimSpace(title))
	switch {
	case strings.Contains(lower, "packages & install"),
		strings.Contains(lower, "安装包与说明"),
		lower == "desktop app",
		lower == "桌面端",
		lower == "downloads",
		lower == "下载说明":
		return true
	default:
		return false
	}
}

func classifySectionHeading(title string) ChangeKind {
	t := strings.TrimSpace(title)
	switch {
	case breakingKeywordRe.MatchString(t):
		return ChangeBreaking
	case migrateKeywordRe.MatchString(t):
		return ChangeMigration
	case securityKeywordRe.MatchString(t):
		return ChangeSecurity
	case featureKeywordRe.MatchString(t):
		return ChangeFeatures
	case improveKeywordRe.MatchString(t):
		return ChangeImprovements
	case fixKeywordRe.MatchString(t):
		return ChangeFixes
	default:
		return ChangeOther
	}
}

func isHorizontalRule(line string) bool {
	t := strings.TrimSpace(line)
	if len(t) < 3 {
		return false
	}
	ch := t[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] != ch && t[i] != ' ' {
			return false
		}
	}
	return true
}

func looksPredominantlyCJK(s string) bool {
	cjk, latin := 0, 0
	for _, r := range s {
		switch {
		case (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF):
			cjk++
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
			latin++
		}
	}
	return cjk > 20 && cjk*3 >= latin
}
