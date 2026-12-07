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
	"wrapper login": "sign signin log authenticate password", "wrapper logout": "signout logoff", "wrapper keygen": "key token secret generate random gateway cloudflare worker",
	"accounts": "account apple id region storefront multiple switch default login", "accounts set": "enable disable switch toggle default library sync region",
	"wrapper 2fa": "code two step verification sms", "jobs get": "detail details tracks show file files path output location folder where",
}

var stop = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "to": true, "and": true, "or": true,
	"in": true, "on": true, "for": true, "by": true, "with": true, "my": true, "me": true, "it": true, "is": true, "amdl": true,
}

func searchTerms(c Capability) []string {
	text := c.Command + " " + strings.ReplaceAll(c.Tool, "_", " ") + " " + c.Group + " " + c.Summary + " " + strings.Join(c.Args, " ")
	for _, w := range strings.Fields(c.Command) {
		text += " " + synonyms[w]
	}
	text += " " + synonyms[c.Command]
	return tokens(text)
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

// Search ranks items matching a free-text task or capability name, best first.
// Exact tool or command matches rank above BM25 hits.
func Search(items []Capability, text string) []Capability {
	if len(items) == 0 {
		return nil
	}
	docs := make([][]string, len(items))
	df := map[string]int{}
	avg := 0.0
	for i, c := range items {
		docs[i] = searchTerms(c)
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
	query := tokens(text)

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
	for _, c := range Search(items, norm) {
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
