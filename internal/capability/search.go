package capability

import (
	"math"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// synonyms widen a capability's words with the ones people and agents use for them.
var synonyms = map[string]string{
	"download": "get fetch save grab rip add queue", "search": "find look query catalog song album artist",
	"jobs": "job download downloads queue task tasks", "list": "show all failed running recent",
	"delete": "remove rm clear", "cancel": "stop abort", "retry": "again rerun restart failed",
	"move": "reorder order priority next first last front back up down drag",
	"wait": "until finish done block", "watch": "follow events stream progress live",
	"lookup": "preview info metadata link", "quality": "codec bitrate lossless alac atmos hires",
	"logs": "log error errors debug", "config": "setting settings option options", "wrapper": "login account apple id signin",
	"system": "status server version health disk space", "library": "finished completed downloaded collection",
	"artists": "artist discography albums", "context": "server address remote nas host",
	"wrapper login": "sign signin log authenticate password", "wrapper logout": "signout logoff",
	"accounts": "account apple id region storefront multiple switch default login", "accounts set": "enable disable switch toggle default library sync region",
	"wrapper 2fa": "code two step verification sms", "jobs get": "detail details tracks show file files path output location folder where",
	"jobs cancel": "stop abort running current download", "jobs clear": "history completed failed", "jobs list": "history",
}

var stop = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "to": true, "and": true, "or": true,
	"in": true, "on": true, "for": true, "by": true, "with": true, "my": true, "me": true, "it": true, "is": true, "amdl": true,
}

type cjkMapping struct {
	zh string
	en string
}

// cjkKeywords maps common Chinese task terms onto English capability terms so
// Chinese queries match BM25 indices without changing English ranking.
var cjkKeywords = []cjkMapping{
	{"重新下载", "retry reset download"},
	{"退出登录", "wrapper logout signout"},
	{"两步验证", "wrapper 2fa verification code"},
	{"音乐视频", "music video"},
	{"播放列表", "playlist"},
	{"重新加载", "reload config"},
	{"下载", "download fetch grab rip"},
	{"歌曲", "song"},
	{"单曲", "song"},
	{"曲目", "track song"},
	{"专辑", "album"},
	{"唱片", "album"},
	{"歌单", "playlist"},
	{"艺人", "artist"},
	{"歌手", "artist"},
	{"搜索", "search catalog"},
	{"查找", "search find catalog"},
	{"预览", "lookup preview"},
	{"链接", "link url"},
	{"音质", "quality codec"},
	{"无损", "lossless alac quality"},
	{"码率", "bitrate quality"},
	{"任务", "jobs job"},
	{"队列", "queue move order"},
	{"排序", "move reorder order"},
	{"优先", "move priority"},
	{"等待", "wait finish"},
	{"监听", "watch stream events"},
	{"实时", "watch stream live"},
	{"取消", "cancel stop abort"},
	{"停止", "cancel stop"},
	{"终止", "cancel stop abort"},
	{"重试", "retry failed again"},
	{"失败", "failed"},
	{"删除", "delete remove"},
	{"移除", "delete remove"},
	{"清空", "clear"},
	{"清理", "clear"},
	{"曲库", "library"},
	{"资料库", "library"},
	{"暂停", "pause"},
	{"恢复", "resume"},
	{"继续", "resume"},
	{"重置", "reset"},
	{"修复", "repair alac"},
	{"检查", "check doctor"},
	{"诊断", "doctor check"},
	{"同步", "sync"},
	{"刷新", "sync refresh"},
	{"日志", "logs log"},
	{"错误", "error errors"},
	{"报错", "error logs"},
	{"配置", "config setting"},
	{"设置", "config setting"},
	{"参数", "config setting"},
	{"重载", "reload"},
	{"重启", "restart"},
	{"导出", "export"},
	{"导入", "import"},
	{"账号", "accounts account"},
	{"账户", "accounts account"},
	{"地区", "region storefront"},
	{"设备", "devices"},
	{"订阅", "subscription"},
	{"登录", "wrapper login signin"},
	{"登出", "wrapper logout signout"},
	{"注销", "wrapper logout signout"},
	{"验证码", "wrapper 2fa code"},
	{"规则", "rules rule"},
	{"标签", "rules tag"},
	{"路径", "rules path"},
	{"钩子", "hooks hook webhook"},
	{"回调", "hooks webhook"},
	{"通知", "hooks webhook"},
	{"迁移", "migrate migration"},
	{"转换", "migrate flac"},
	{"转码", "migrate flac"},
	{"状态", "status system"},
	{"健康", "health system"},
	{"空间", "disk space storage"},
	{"系统", "system"},
	{"统计", "stats"},
	{"服务器", "context server"},
	{"上下文", "context"},
	{"服务", "service"},
	{"版本", "version"},
	{"云端", "cloud"},
	{"上传", "cloud upload"},
	{"转移", "cloud transfer"},
	{"待处理", "pending"},
	{"待解析", "pending"},
	{"查看", "list get show"},
	{"列出", "list"},
	{"列表", "list"},
	{"显示", "list get show"},
	{"修改", "set update edit"},
	{"更改", "set update"},
	{"更新", "set update"},
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han) {
			return true
		}
	}
	return false
}

func expandCJK(text string) string {
	if !containsCJK(text) {
		return text
	}
	var b strings.Builder
	b.WriteString(text)
	for _, m := range cjkKeywords {
		if strings.Contains(text, m.zh) {
			b.WriteByte(' ')
			b.WriteString(m.en)
		}
	}
	return b.String()
}

func cliSearchTerms(c Capability) []string {
	text := c.Command + " " + c.Summary + " " + strings.Join(c.Args, " ")
	for _, w := range strings.Fields(c.Command) {
		text += " " + synonyms[w]
	}
	text += " " + synonyms[c.Command]
	return tokens(text)
}

func toolSearchTerms(c Capability, toolNames map[string]bool) []string {
	desc := c.Summary
	if c.ToolSummary != "" {
		desc += " " + stripOtherToolRefs(c.ToolSummary, c.Tool, toolNames)
	}
	text := strings.ReplaceAll(c.Tool, "_", " ") + " " + c.Group + " " + c.Command + " " + desc + " " + strings.Join(c.Args, " ")
	for _, w := range strings.Fields(c.Command) {
		text += " " + synonyms[w]
	}
	text += " " + synonyms[c.Command]
	return tokens(text)
}

// stripOtherToolRefs drops snake_case references to sibling MCP tools from a
// capability's ToolSummary so cross-links (e.g. "follow with wait_for_job") do
// not pollute searches for those other tools.
func stripOtherToolRefs(text, self string, toolNames map[string]bool) string {
	fields := strings.Fields(text)
	kept := make([]string, 0, len(fields))
	for _, f := range fields {
		clean := strings.TrimFunc(strings.ToLower(f), func(r rune) bool {
			return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
		})
		if clean != self && toolNames[clean] {
			continue
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, " ")
}

func tokens(s string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(f) > 1 && !stop[f] {
			out = append(out, strings.TrimSuffix(f, "s"))
		}
	}
	return out
}

func bm25(query, doc []string, df map[string]int, n int, avg float64) float64 {
	const k1, b = 1.2, 0.75
	tf := map[string]int{}
	for _, t := range doc {
		tf[t]++
	}
	score := 0.0
	for _, q := range query {
		f := float64(tf[q])
		if f == 0 {
			continue
		}
		idf := math.Log(1 + (float64(n)-float64(df[q])+0.5)/(float64(df[q])+0.5))
		score += idf * f * (k1 + 1) / (f + k1*(1-b+b*float64(len(doc))/avg))
	}
	return score
}

// Search ranks CLI capabilities matching a free-text task or command name, best first.
func Search(items []Capability, text string) []Capability {
	return rankWith(items, text, func(c Capability) []string { return cliSearchTerms(c) })
}

// SearchTools ranks MCP capabilities matching a free-text task or tool name,
// indexing each capability's summary, MCP description (with sibling tool
// cross-references stripped across the full capability table), and group.
func SearchTools(items []Capability, text string) []Capability {
	names := make(map[string]bool, len(All)+len(items))
	for _, c := range All {
		if c.Tool != "" {
			names[c.Tool] = true
		}
	}
	for _, c := range items {
		if c.Tool != "" {
			names[c.Tool] = true
		}
	}
	return rankWith(items, text, func(c Capability) []string { return toolSearchTerms(c, names) })
}

func rankWith(items []Capability, text string, terms func(Capability) []string) []Capability {
	if len(items) == 0 {
		return nil
	}
	docs := make([][]string, len(items))
	df := map[string]int{}
	avg := 0.0
	for i, c := range items {
		docs[i] = terms(c)
		seen := map[string]bool{}
		for _, t := range docs[i] {
			if !seen[t] {
				df[t]++
				seen[t] = true
			}
		}
		avg += float64(len(docs[i]))
	}
	avg /= float64(len(items))
	if avg == 0 {
		avg = 1
	}

	raw := strings.TrimSpace(strings.ToLower(text))
	rawFields := map[string]bool{}
	for _, f := range strings.Fields(raw) {
		rawFields[f] = true
	}
	query := tokens(expandCJK(text))

	type scored struct {
		c Capability
		s float64
	}
	var hits []scored
	for i, c := range items {
		s := bm25(query, docs[i], df, len(items), avg)
		if c.Tool != "" && (c.Tool == raw || rawFields[c.Tool]) {
			s += 100
		} else if c.Command != "" && c.Command == raw {
			s += 100
		}
		if s > 0 {
			hits = append(hits, scored{c, s})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].s > hits[j].s })
	out := make([]Capability, len(hits))
	for i, h := range hits {
		out[i] = h.c
	}
	return out
}

// SuggestTools names up to three MCP tools close to typed: first those spelled
// almost the same, then the best matches by meaning.
func SuggestTools(items []Capability, typed string) []string {
	norm := strings.TrimSpace(strings.ToLower(typed))
	if norm == "" {
		return nil
	}
	var out []string
	add := func(name string) {
		if name != "" && len(out) < 3 && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	type near struct {
		name string
		cost int
	}
	var nearby []near
	for _, c := range items {
		if c.Tool == "" {
			continue
		}
		d := EditDistance(norm, c.Tool)
		if d <= 2 || (len(norm) >= 3 && strings.Contains(c.Tool, norm)) {
			nearby = append(nearby, near{c.Tool, d})
		}
	}
	sort.SliceStable(nearby, func(i, j int) bool { return nearby[i].cost < nearby[j].cost })
	for _, n := range nearby {
		add(n.name)
	}
	for _, c := range SearchTools(items, norm) {
		add(c.Tool)
	}
	return out
}

// EditDistance is the Levenshtein distance between a and b.
func EditDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}
