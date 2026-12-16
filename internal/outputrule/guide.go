package outputrule

import (
	_ "embed"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/language"

	"amdl/internal/buildinfo"
)

//go:generate go run ../../tools/ruleguide -out ../../docs

const (
	guideRawBase = "https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/"
	guideDocPath = "/docs/processing-rules-ai.md"
)

var (
	releaseTagRe     = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$`)
	describeOffsetRe = regexp.MustCompile(`-[0-9]+-g[0-9a-f]+$`)
)

// GuideURL can be overridden at build time with:
//
//	-ldflags "-X amdl/internal/outputrule.GuideURL=https://..."
//
// When left unset, init derives a raw GitHub URL pinned to the release tag in
// buildinfo.Version, falling back to main for development builds.
var GuideURL string

func init() {
	if strings.TrimSpace(GuideURL) == "" {
		GuideURL = guideURLForVersion(buildinfo.Version)
	}
}

func guideURLForVersion(version string) string {
	v := strings.TrimSpace(version)
	if isReleaseTag(v) {
		return guideRawBase + "refs/tags/" + v + guideDocPath
	}
	return guideRawBase + "refs/heads/main" + guideDocPath
}

func isReleaseTag(v string) bool {
	if !releaseTagRe.MatchString(v) {
		return false
	}
	if strings.HasSuffix(v, "-dirty") || strings.HasSuffix(v, "-ci") || describeOffsetRe.MatchString(v) {
		return false
	}
	return true
}

//go:embed guide.md.tmpl
var guideTemplate string

var promptLanguages = []language.Tag{language.English, language.SimplifiedChinese, language.TraditionalChinese, language.Japanese}
var promptMatcher = language.NewMatcher(promptLanguages)

// AgentPrompt accepts the app locale or a browser's Accept-Language header.
// The rule vocabulary and versioned guide link stay the same in every language.
func AgentPrompt(preferred string) string {
	_, i := language.MatchStrings(promptMatcher, preferred)
	var prompt string
	switch promptLanguages[i] {
	case language.SimplifiedChinese:
		prompt = `请先阅读下面的指南，帮我写一条 AMDL 规则来整理文件路径或音频标签。如果我还没说想改什么，请先问我。

请返回一条可直接导入的 JSON 规则，附上测试，验证哪些内容应该修改、哪些应该保留。请运行测试并修正问题，无法运行时请说明。`
	case language.TraditionalChinese:
		prompt = `請先閱讀下方指南，幫我寫一條 AMDL 規則來整理檔案路徑或音訊標籤。如果我還沒說想改什麼，請先問我。

請回傳一條可直接匯入的 JSON 規則，附上測試，驗證哪些內容應該修改、哪些應該保留。請執行測試並修正問題，若無法執行，請說明。`
	case language.Japanese:
		prompt = `以下のガイドを読んで、ファイルパスや音声タグを整理する AMDL のルールを 1 つ作成してください。変更内容が不明な場合は、先に私に確認してください。

そのままインポートできる JSON で、変更する内容と維持する内容を確認するテストも含めてください。テストを実行し、失敗したらルールを修正してください。実行できない場合はその旨を伝えてください。`
	default:
		prompt = `Help me create an AMDL rule for file paths or audio tags. Read the guide below and ask what I want to change if I haven't specified it yet.

Return one importable JSON rule with tests for what should change and what should stay the same. Run the tests and fix any failures. If you can't run them, say so.`
	}
	return prompt + "\n\n" + GuideURL
}

// FormatFixPrompt packages a failing rule or bundle JSON together with its
// checker diagnostics so a user can paste it straight back to an AI assistant.
func FormatFixPrompt(preferred, source, errorDetail string) string {
	_, i := language.MatchStrings(promptMatcher, preferred)
	var intro string
	switch promptLanguages[i] {
	case language.SimplifiedChinese:
		intro = "下面这条 AMDL 处理规则校验未通过，请根据报错或测试差异修正规则，保留测试预期并重新校验后返回完整 JSON："
	case language.TraditionalChinese:
		intro = "下面這條 AMDL 處理規則驗證未通過，請根據錯誤或測試差異修正規則，保留測試預期並重新驗證後回傳完整 JSON："
	case language.Japanese:
		intro = "以下の AMDL 処理ルールが検証に失敗しました。エラーまたはテスト差分に基づいてルールを修正し、テストの期待値を保ったまま完全な JSON を返してください："
	default:
		intro = "This AMDL processing rule failed validation. Fix the rule based on the errors or test differences below without weakening expectations, and return the corrected JSON:"
	}
	var b strings.Builder
	b.WriteString(intro)
	b.WriteString("\n\nErrors:\n")
	b.WriteString(strings.TrimSpace(errorDetail))
	if s := strings.TrimSpace(source); s != "" {
		b.WriteString("\n\nCurrent JSON:\n```json\n")
		b.WriteString(s)
		b.WriteString("\n```")
	}
	return b.String()
}

// Guide generates the GitHub document from the editor and schema definitions.
func Guide() string {
	var actions, inputs strings.Builder
	for _, p := range All {
		fmt.Fprintf(&actions, "### `%s` (%s)\n\n%s\n\n", p.ID, p.Stage, p.Description)
		for _, f := range p.Fields {
			fmt.Fprintf(&actions, "- `%s`", f.Key)
			if w := f.ShowWhen; w != nil {
				relation := "="
				if w.Not {
					relation = "!="
				}
				fmt.Fprintf(&actions, " · only when `%s %s %s`", w.Key, relation, w.Value)
			}
			if len(f.Choices) > 0 {
				if f.Type == FieldMultiChoice {
					actions.WriteString(" · comma-separated choices")
				}
				actions.WriteString(" · " + codeList(f.Choices))
			}
			if !f.Optional && f.Default == "" {
				actions.WriteString(" · required")
			} else {
				fmt.Fprintf(&actions, " · default `%s`", strconv.Quote(f.Default))
			}
			actions.WriteByte('\n')
		}
		if p.HasEntries {
			fmt.Fprintf(&actions, "- action-level `entries` · JSON object mapping non-empty input keys to non-empty output values (1–%d entries) · required\n", maxMapEntries)
		}
		actions.WriteByte('\n')
	}
	props := sampleProperties()
	for _, kind := range []string{"string", "integer", "boolean", "array"} {
		var fields []string
		for _, k := range slices.Sorted(maps.Keys(props)) {
			if props[k].(schemaObject)["type"] == kind {
				fields = append(fields, k)
			}
		}
		if len(fields) == 0 {
			continue
		}
		if kind == "array" {
			kind = "array of strings"
		}
		fmt.Fprintf(&inputs, "- %s · %s\n", kind, codeList(fields))
	}
	fieldsOfType := func(kind string) []string {
		var out []string
		for _, f := range ConditionFields {
			if ConditionFieldTypes[f] == kind {
				out = append(out, f)
			}
		}
		return out
	}
	return strings.NewReplacer(
		"@VERSION@", strconv.Itoa(DocumentVersion),
		"@LIMIT_KIB@", strconv.Itoa(MaxDocumentBytes>>10),
		"@BUNDLE_MAX_RULES@", strconv.Itoa(MaxBundleRules),
		"@ACTIONS@", strings.TrimSpace(actions.String()),
		"@CONDITION_FIELDS@", codeList(ConditionFields),
		"@BOOL_FIELDS@", codeList(fieldsOfType("bool")),
		"@LIST_FIELDS@", codeList(fieldsOfType("list")),
		"@NUMBER_FIELDS@", codeList(fieldsOfType("number")),
		"@OPS@", codeList(ConditionOps),
		"@TRACK_FIELDS@", codeList(TrackFields),
		"@OUTPUT_FIELDS@", codeList(OutputFields),
		"@TAG_FIELDS@", codeList(slices.DeleteFunc(slices.Clone(TemplateFields), IsOutputField)),
		"@MANAGED@", codeList(slices.Sorted(maps.Keys(managedTagKeys))),
		"@SAMPLE_FIELDS@", strings.TrimSpace(inputs.String()),
		"@PATH@", defaultTestPath,
	).Replace(guideTemplate)
}

func codeList(keys []string) string { return "`" + strings.Join(keys, "`, `") + "`" }
