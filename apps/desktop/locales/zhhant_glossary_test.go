package locales

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type zhHantForbiddenRule struct {
	term    string
	want    string
	allowed []string // compound terms legitimately containing term (e.g. 去識別化)
}

// zhHantForbiddenTerms enforces Taiwan Traditional Chinese (zh-TW) terminology
// across zh-Hant.json and all zh-Hant strings in locales/*.go so Mainland
// Chinese terms and in-app synonym drift cannot regress.
var zhHantForbiddenTerms = []zhHantForbiddenRule{
	// Core product glossary rules.
	{term: "播放列表", want: "播放清單"},
	{term: "歌單", want: "播放清單"},
	{term: "列表", want: "清單"},
	{term: "移轉", want: "遷移"},
	{term: "憑據", want: "憑證"},
	{term: "外置", want: "外部"},
	{term: "識曲", want: "辨識 / 聽歌辨識"},
	{term: "識別", want: "辨識", allowed: []string{"去識別化"}},
	{term: "正則", want: "正規表示式"},
	{term: "記錄", want: "紀錄（名詞統一用紀錄，僅動詞保留）", allowed: []string{"已記錄"}},
	{term: "曲庫", want: "資料庫 / 目錄"},
	{term: "防抖", want: "合併延遲"},
	{term: "按需", want: "依需求"},
	{term: "排障", want: "疑難排解"},
	{term: "去敏", want: "去識別化"},
	{term: "告警", want: "警示"},
	{term: "巡檢", want: "檢查"},
	{term: "啟動項", want: "啟動設定 / 開機啟動"},
	{term: "優選", want: "選擇最佳 / 首選"},
	{term: "混縮", want: "混音"},
	{term: "回退", want: "退回 / 改用 / 遞補 / 備援"},
	{term: "部音樂影片", want: "支音樂影片", allowed: []string{"全部音樂影片"}},
	{term: "字號", want: "字級"},
	{term: "佈局", want: "版面配置"},
	{term: "新配置", want: "新版面配置 / 新設定"},

	// Common Simplified-to-Traditional Mainland carryover terms.
	{term: "默認", want: "預設"},
	{term: "設置", want: "設定"},
	{term: "文件", want: "檔案"},
	{term: "檔案名", want: "檔名"},
	{term: "軟件", want: "軟體"},
	{term: "鏈接", want: "連結"},
	{term: "刷新", want: "重新整理"},
	{term: "緩存", want: "快取"},
	{term: "內存", want: "記憶體"},
	{term: "視頻", want: "影片"},
	{term: "音頻", want: "音訊"},
	{term: "支持", want: "支援"},
	{term: "創建", want: "建立"},
	{term: "獲取", want: "取得"},
	{term: "加載", want: "載入"},
	{term: "彈窗", want: "彈出視窗"},
	{term: "界面", want: "介面"},
	{term: "數據", want: "資料"},
	{term: "信息", want: "資訊"},
	{term: "屏幕", want: "螢幕"},
	{term: "點擊", want: "點選"},
	{term: "拖拽", want: "拖曳"},
	{term: "當前", want: "目前"},
	{term: "批量", want: "批次"},
	{term: "本地", want: "本機"},
	{term: "端口", want: "連接埠"},
	{term: "密鑰", want: "金鑰"},
	{term: "字段", want: "欄位"},
	{term: "複選框", want: "核取方塊"},
	{term: "佔位符", want: "預留位置"},
	{term: "校驗", want: "驗證"},
	{term: "實例", want: "執行個體"},
	{term: "組件", want: "元件"},
	{term: "導出", want: "匯出"},
	{term: "導入", want: "匯入"},
	{term: "保存", want: "儲存"},
	{term: "打印", want: "列印"},
	{term: "重啟", want: "重新啟動"},
	{term: "發送", want: "傳送"},
	{term: "聯繫", want: "聯絡"},
	{term: "賬號", want: "帳號"},
	{term: "圖標", want: "圖示"},
	{term: "菜單", want: "選單"},
	{term: "搜索", want: "搜尋"},
	{term: "過濾", want: "篩選"},
	{term: "激活", want: "啟用"},
	{term: "禁止", want: "停用"},
	{term: "用戶", want: "使用者", allowed: []string{"用戶端"}},
	{term: "網絡", want: "網路"},
	{term: "服務器", want: "伺服器"},
	{term: "服務端", want: "伺服器"},
	{term: "進程", want: "程序"},
	{term: "線程", want: "執行緒"},
	{term: "字體", want: "字型"},
	{term: "劉海", want: "瀏海"},
	{term: "懸停", want: "游標停留"},
	{term: "採樣", want: "取樣"},
	{term: "源端", want: "來源"},
	{term: "遍歷", want: "掃描 / 走訪"},
	{term: "存量", want: "現有"},
	{term: "控制台", want: "主控台"},
	{term: "轉義幀", want: "逃逸幀"},
	{term: "匹配", want: "符合 / 比對 / 對應"},
	{term: "報錯", want: "回報錯誤", allowed: []string{"回報錯誤"}},
	{term: "起播", want: "開始播放", allowed: []string{"收起播放器"}},
	{term: "拖入", want: "拖放"},
}

type zhHantViolation struct {
	loc  string
	term string
	want string
	text string
}

type zhHantSample struct {
	loc  string
	text string
}

func findZhHantViolations(samples []zhHantSample) []zhHantViolation {
	var out []zhHantViolation
	for _, sm := range samples {
		for _, rule := range zhHantForbiddenTerms {
			cleaned := sm.text
			for _, ok := range rule.allowed {
				cleaned = strings.ReplaceAll(cleaned, ok, "")
			}
			if strings.Contains(cleaned, rule.term) {
				out = append(out, zhHantViolation{
					loc:  sm.loc,
					term: rule.term,
					want: rule.want,
					text: sm.text,
				})
			}
		}
	}
	return out
}

func isZhHantFieldName(name string) bool {
	return strings.EqualFold(name, "zhhant") || strings.EqualFold(name, "zh_hant")
}

func structZhHantFieldIndex(st *ast.StructType) int {
	if st == nil || st.Fields == nil {
		return -1
	}
	idx := 0
	for _, f := range st.Fields.List {
		if len(f.Names) == 0 {
			idx++
			continue
		}
		for _, n := range f.Names {
			if isZhHantFieldName(n.Name) {
				return idx
			}
			idx++
		}
	}
	return -1
}

func isFmtSprintfCall(fun ast.Expr) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Sprintf" {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "fmt"
}

// collectZhHantSamplesFromAST extracts all zh-Hant strings across Go AST files:
//   - pickLang(en, zhHans, zhHant, ja) 3rd argument (only fully static literals,
//     concatenations, const/var/short-decl bindings, whitelisted fmt.Sprintf,
//     and statically initialized zhHant struct fields)
//   - keyed and positional struct literals with zhHant / ZhHant fields
//   - map literals and index assignments keyed by "zh-Hant"
//   - selector assignments x.zhHant = ...
//   - full CaseClause.Body subtrees of case "zh-Hant": (excluding pickLang itself)
//
// Any dynamic or partially unresolvable expression in any of the above positions
// is recorded in unresolved so refactors cannot silently blind the guard.
func collectZhHantSamplesFromAST(fset *token.FileSet, files []*ast.File) (samples []zhHantSample, unresolved []string) {
	// Pass 1: collect named struct types containing a zhHant field and all
	// identifier bindings (const / var / := / =) across files.
	namedStructIdx := map[string]int{}
	identBindings := map[string][]ast.Expr{}

	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if fd, ok := n.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name != nil && fd.Name.Name == "pickLang" {
				return false
			}
			switch node := n.(type) {
			case *ast.TypeSpec:
				if st, ok := node.Type.(*ast.StructType); ok {
					if idx := structZhHantFieldIndex(st); idx >= 0 {
						namedStructIdx[node.Name.Name] = idx
					}
				}
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if i < len(node.Values) {
						identBindings[name.Name] = append(identBindings[name.Name], node.Values[i])
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range node.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && i < len(node.Rhs) {
						identBindings[id.Name] = append(identBindings[id.Name], node.Rhs[i])
					}
				}
			}
			return true
		})
	}

	locOf := func(pos token.Pos) string {
		p := fset.Position(pos)
		return fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
	}

	// resolveStaticStrings succeeds (ok=true) ONLY when every component of expr
	// is statically resolvable (or, inside a '+' concatenation alongside static
	// string literals, a direct enclosing function parameter placeholder such as
	// `version + " 新功能"`). Unknown function calls, dynamic concatenations, bare
	// parameters, or identifiers with any dynamic assignment return (nil, false).
	var resolveStaticStrings func(expr ast.Expr, seen map[string]bool, params map[string]bool, allowParamPlaceholder bool) ([]string, bool)
	resolveStaticStrings = func(expr ast.Expr, seen map[string]bool, params map[string]bool, allowParamPlaceholder bool) ([]string, bool) {
		if expr == nil {
			return nil, false
		}
		switch e := expr.(type) {
		case *ast.BasicLit:
			if e.Kind == token.STRING {
				s, err := strconv.Unquote(e.Value)
				if err != nil {
					return nil, false
				}
				return []string{s}, true
			}
			return nil, false
		case *ast.ParenExpr:
			return resolveStaticStrings(e.X, seen, params, allowParamPlaceholder)
		case *ast.BinaryExpr:
			if e.Op != token.ADD {
				return nil, false
			}
			l, okL := resolveStaticStrings(e.X, seen, params, true)
			r, okR := resolveStaticStrings(e.Y, seen, params, true)
			if !okL || !okR || len(l) == 0 || len(r) == 0 {
				return nil, false
			}
			out := make([]string, 0, len(l)*len(r))
			for _, ls := range l {
				for _, rs := range r {
					out = append(out, ls+rs)
				}
			}
			return out, true
		case *ast.Ident:
			if seen[e.Name] {
				return nil, false
			}
			bindings := identBindings[e.Name]
			if len(bindings) == 0 {
				if allowParamPlaceholder && params[e.Name] {
					return []string{"%s"}, true
				}
				return nil, false
			}
			nextSeen := make(map[string]bool, len(seen)+1)
			for k, v := range seen {
				nextSeen[k] = v
			}
			nextSeen[e.Name] = true
			var out []string
			for _, rhs := range bindings {
				sub, ok := resolveStaticStrings(rhs, nextSeen, params, false)
				if !ok {
					return nil, false
				}
				out = append(out, sub...)
			}
			return out, len(out) > 0
		case *ast.CallExpr:
			// Only explicitly whitelisted fmt.Sprintf is permitted: its format
			// string MUST be static, and any string-typed or nested call format
			// arguments must also be checked/rejected if dynamically computed.
			if !isFmtSprintfCall(e.Fun) || len(e.Args) == 0 {
				return nil, false
			}
			fmtStrs, okFmt := resolveStaticStrings(e.Args[0], seen, params, false)
			if !okFmt || len(fmtStrs) == 0 {
				return nil, false
			}
			out := append([]string(nil), fmtStrs...)
			for _, arg := range e.Args[1:] {
				if sub, ok := resolveStaticStrings(arg, seen, params, false); ok {
					out = append(out, sub...)
					continue
				}
				// Plain non-string runtime parameters (e.g. count, name) are allowed
				// as fmt.Sprintf format values; reject nested calls or dynamically
				// assigned local variables that might inject unchecked localized text.
				if _, isCall := arg.(*ast.CallExpr); isCall {
					return nil, false
				}
				if id, isIdent := arg.(*ast.Ident); isIdent && len(identBindings[id.Name]) > 0 {
					return nil, false
				}
			}
			return out, true
		}
		return nil, false
	}

	addSample := func(pos token.Pos, strs []string) int {
		loc := locOf(pos)
		added := 0
		for _, s := range strs {
			if strings.TrimSpace(strings.ReplaceAll(s, "%s", "")) == "" {
				continue
			}
			samples = append(samples, zhHantSample{loc: loc, text: s})
			added++
		}
		return added
	}

	checkExpr := func(expr ast.Expr, params map[string]bool) {
		strs, ok := resolveStaticStrings(expr, map[string]bool{}, params, false)
		if !ok {
			unresolved = append(unresolved, locOf(expr.Pos()))
			return
		}
		addSample(expr.Pos(), strs)
	}

	zhHantIndexForType := func(t ast.Expr) int {
		switch tt := t.(type) {
		case *ast.StructType:
			return structZhHantFieldIndex(tt)
		case *ast.Ident:
			if idx, ok := namedStructIdx[tt.Name]; ok {
				return idx
			}
		case *ast.StarExpr:
			if id, ok := tt.X.(*ast.Ident); ok {
				if idx, ok := namedStructIdx[id.Name]; ok {
					return idx
				}
			}
			if st, ok := tt.X.(*ast.StructType); ok {
				return structZhHantFieldIndex(st)
			}
		}
		return -1
	}

	structFieldsChecked := 0
	inspectedLits := map[*ast.CompositeLit]bool{}
	inspectStructLit := func(cl *ast.CompositeLit, posIdx int, params map[string]bool) {
		if inspectedLits[cl] {
			return
		}
		inspectedLits[cl] = true
		for i, elt := range cl.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if keyID, ok := kv.Key.(*ast.Ident); ok && isZhHantFieldName(keyID.Name) {
					structFieldsChecked++
					checkExpr(kv.Value, params)
				}
			} else if posIdx >= 0 && i == posIdx {
				structFieldsChecked++
				checkExpr(elt, params)
			}
		}
	}

	type pickLangCall struct {
		call   *ast.CallExpr
		params map[string]bool
	}
	funcParamSet := func(ft *ast.FuncType) map[string]bool {
		if ft == nil || ft.Params == nil {
			return nil
		}
		m := map[string]bool{}
		for _, fl := range ft.Params.List {
			for _, n := range fl.Names {
				m[n.Name] = true
			}
		}
		return m
	}

	// Pass 2: collect struct fields, "zh-Hant" map entries, selector/map
	// assignments, and full "zh-Hant" switch case subtrees across all files
	// first so Pass 3 pickLang resolution is independent of declaration order.
	var pickLangCalls []pickLangCall
	var walkNode func(n ast.Node, params map[string]bool)
	walkNode = func(n ast.Node, params map[string]bool) {
		if n == nil {
			return
		}
		if fd, ok := n.(*ast.FuncDecl); ok {
			if fd.Recv == nil && fd.Name != nil && fd.Name.Name == "pickLang" {
				return
			}
			walkNode(fd.Body, funcParamSet(fd.Type))
			return
		}
		if fl, ok := n.(*ast.FuncLit); ok {
			merged := map[string]bool{}
			for k := range params {
				merged[k] = true
			}
			for k := range funcParamSet(fl.Type) {
				merged[k] = true
			}
			walkNode(fl.Body, merged)
			return
		}
		ast.Inspect(n, func(cur ast.Node) bool {
			if cur == nil {
				return false
			}
			if cur != n {
				if _, isFD := cur.(*ast.FuncDecl); isFD {
					walkNode(cur, params)
					return false
				}
				if _, isFL := cur.(*ast.FuncLit); isFL {
					walkNode(cur, params)
					return false
				}
			}
			switch node := cur.(type) {
			case *ast.CompositeLit:
				// Direct struct literal (named or anonymous).
				if idx := zhHantIndexForType(node.Type); idx >= 0 {
					inspectStructLit(node, idx, params)
				}
				// Slice / array / map whose element type is a struct with a zhHant field
				// (covers untyped inner composite literals like []msg{{"a", "b", "c", "d"}}).
				elemIdx := -1
				switch ct := node.Type.(type) {
				case *ast.ArrayType:
					elemIdx = zhHantIndexForType(ct.Elt)
				case *ast.MapType:
					elemIdx = zhHantIndexForType(ct.Value)
				}
				if elemIdx >= 0 {
					for _, elt := range node.Elts {
						val := elt
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							val = kv.Value
						}
						if inner, ok := val.(*ast.CompositeLit); ok && inner.Type == nil {
							inspectStructLit(inner, elemIdx, params)
						}
					}
				}
				// Keyed zhHant field inside any untyped composite literal (e.g. map/slice elements).
				if node.Type == nil && !inspectedLits[node] {
					inspectedLits[node] = true
					for _, elt := range node.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if keyID, ok := kv.Key.(*ast.Ident); ok && isZhHantFieldName(keyID.Name) {
								structFieldsChecked++
								checkExpr(kv.Value, params)
							}
						}
					}
				}
				// Map literal entries keyed by "zh-Hant".
				if _, isMap := node.Type.(*ast.MapType); isMap || node.Type == nil {
					for _, elt := range node.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						keys, okKeys := resolveStaticStrings(kv.Key, map[string]bool{}, params, false)
						if !okKeys {
							continue
						}
						for _, k := range keys {
							if k == "zh-Hant" {
								checkExpr(kv.Value, params)
								break
							}
						}
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range node.Lhs {
					if i >= len(node.Rhs) {
						continue
					}
					switch l := lhs.(type) {
					case *ast.SelectorExpr:
						if isZhHantFieldName(l.Sel.Name) {
							structFieldsChecked++
							checkExpr(node.Rhs[i], params)
						}
					case *ast.IndexExpr:
						keys, okKeys := resolveStaticStrings(l.Index, map[string]bool{}, params, false)
						if !okKeys {
							continue
						}
						for _, k := range keys {
							if k == "zh-Hant" {
								checkExpr(node.Rhs[i], params)
								break
							}
						}
					}
				}
			case *ast.CaseClause:
				isZhHantCase := false
				for _, expr := range node.List {
					keys, okKeys := resolveStaticStrings(expr, map[string]bool{}, params, false)
					if !okKeys {
						continue
					}
					for _, k := range keys {
						if k == "zh-Hant" {
							isZhHantCase = true
							break
						}
					}
				}
				if isZhHantCase {
					for _, stmt := range node.Body {
						ast.Inspect(stmt, func(cn ast.Node) bool {
							switch sNode := cn.(type) {
							case *ast.ReturnStmt:
								for _, res := range sNode.Results {
									checkExpr(res, params)
								}
							case *ast.AssignStmt:
								for _, rhs := range sNode.Rhs {
									checkExpr(rhs, params)
								}
							case *ast.ValueSpec:
								for _, val := range sNode.Values {
									checkExpr(val, params)
								}
							}
							return true
						})
					}
				}
			case *ast.CallExpr:
				if ident, ok := node.Fun.(*ast.Ident); ok && ident.Name == "pickLang" && len(node.Args) == 4 {
					pickLangCalls = append(pickLangCalls, pickLangCall{call: node, params: params})
				}
			}
			return true
		})
	}
	for _, f := range files {
		walkNode(f, nil)
	}

	// Pass 3: resolve pickLang 3rd arguments after all struct fields are collected.
	for _, pc := range pickLangCalls {
		arg := pc.call.Args[2]
		if strs, ok := resolveStaticStrings(arg, map[string]bool{}, pc.params, false); ok {
			if addSample(arg.Pos(), strs) == 0 {
				// Allow explicit empty string literal ""; reject pure placeholder-only results.
				hasNonEmptyOrEmptyLit := false
				for _, s := range strs {
					if s == "" {
						hasNonEmptyOrEmptyLit = true
						break
					}
				}
				if !hasNonEmptyOrEmptyLit {
					unresolved = append(unresolved, locOf(arg.Pos()))
				}
			}
			continue
		}
		if sel, ok := arg.(*ast.SelectorExpr); ok && isZhHantFieldName(sel.Sel.Name) && structFieldsChecked > 0 {
			continue
		}
		unresolved = append(unresolved, locOf(arg.Pos()))
	}
	return samples, unresolved
}

func TestZhHantTaiwanGlossaryGuard(t *testing.T) {
	t.Parallel()

	// 1. Audit every translation entry in zh-Hant.json.
	raw, err := fs.ReadFile(files, "zh-Hant.json")
	if err != nil {
		t.Fatalf("read zh-Hant.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse zh-Hant.json: %v", err)
	}
	var jsonSamples []zhHantSample
	for k, v := range doc {
		if strings.HasPrefix(k, "@") {
			continue
		}
		s, ok := v.(string)
		if !ok {
			t.Fatalf("zh-Hant.json key %q is not string", k)
		}
		jsonSamples = append(jsonSamples, zhHantSample{loc: "zh-Hant.json:" + k, text: s})
	}
	if len(jsonSamples) < 100 {
		t.Fatalf("expected >= 100 zh-Hant.json keys checked, got %d", len(jsonSamples))
	}
	for _, v := range findZhHantViolations(jsonSamples) {
		t.Errorf("zh-Hant glossary violation at %s: contains %q (use %s): %q", v.loc, v.term, v.want, v.text)
	}

	// 2. Audit all zh-Hant strings across locales/*.go (pickLang, struct fields, maps).
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read locales dir: %v", err)
	}
	fset := token.NewFileSet()
	var parsedFiles []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "catalog_gen.go" {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsedFiles = append(parsedFiles, f)
	}
	goSamples, unresolved := collectZhHantSamplesFromAST(fset, parsedFiles)
	if len(goSamples) < 100 {
		t.Fatalf("expected >= 100 non-empty zh-Hant strings checked across locales/*.go, got %d", len(goSamples))
	}
	for _, loc := range unresolved {
		t.Errorf("unresolved pickLang zh-Hant argument at %s (guard cannot verify)", loc)
	}
	for _, v := range findZhHantViolations(goSamples) {
		t.Errorf("zh-Hant glossary violation at %s: contains %q (use %s): %q", v.loc, v.term, v.want, v.text)
	}
}

// TestZhHantGlossaryGuardCatchesStructAndMapViolations verifies R1-6:
// The AST glossary guard catches forbidden Mainland terms hidden in keyed
// struct fields, positional struct literals, const/var indirection, and
// "zh-Hant" map literals, while ignoring Mainland terms placed in zh-Hans.
func TestZhHantGlossaryGuardCatchesStructAndMapViolations(t *testing.T) {
	t.Parallel()

	parseFixture := func(src string) ([]zhHantSample, []string) {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "fixture.go", src, 0)
		if err != nil {
			t.Fatalf("parse fixture: %v", err)
		}
		return collectZhHantSamplesFromAST(fset, []*ast.File{f})
	}

	cases := []struct {
		name     string
		src      string
		wantTerm string
	}{
		{
			name: "keyed_struct_field_via_pickLang_selector",
			src: `package locales
type probe struct { en, zhHans, zhHant, ja string }
func f() string {
	p := probe{en: "Playlist", zhHans: "播放列表", zhHant: "播放列表", ja: "プレイリスト"}
	return pickLang(p.en, p.zhHans, p.zhHant, p.ja)
}`,
			wantTerm: "播放列表",
		},
		{
			name: "positional_struct_slice_literal",
			src: `package locales
type msg struct { en, zhHans, zhHant, ja string }
var table = []msg{{"Creds", "凭据", "憑據已鎖定", "資格情報"}}
func f(i int) string { return pickLang(table[i].en, table[i].zhHans, table[i].zhHant, table[i].ja) }`,
			wantTerm: "憑據",
		},
		{
			name: "language_map_literal",
			src: `package locales
var labels = map[string]string{"en": "Debounce", "zh-Hans": "合并防抖", "zh-Hant": "合併防抖（秒）"}`,
			wantTerm: "防抖",
		},
		{
			name: "const_indirection_in_pickLang",
			src: `package locales
const badSub = "外置字幕檔案"
func f() string { return pickLang("External", "外置", badSub, "外部") }`,
			wantTerm: "外置",
		},
		{
			name: "pickLang_before_struct_literal_declaration_order",
			src: `package locales
type probe struct { en, zhHans, zhHant, ja string }
func f(p probe) string { return pickLang(p.en, p.zhHans, p.zhHant, p.ja) }
var p0 = probe{en: "Regex", zhHans: "正则", zhHant: "正則表達式", ja: "正規表現"}`,
			wantTerm: "正則",
		},
		{
			name: "selector_and_map_assignment",
			src: `package locales
func f() {
	m := map[string]string{}
	m["zh-Hant"] = "曲庫同步"
}`,
			wantTerm: "曲庫",
		},
		{
			name: "case_zhhant_assign_statement",
			src: `package locales
func f(lang string) string {
	var label string
	switch lang {
	case "zh-Hant":
		label = "播放列表"
	}
	return label
}`,
			wantTerm: "播放列表",
		},
		{
			name: "case_zhhant_nested_if_return",
			src: `package locales
func f(lang string, short bool) string {
	switch lang {
	case "zh-Hant":
		if short {
			return "播放列表"
		}
		return "播放清單"
	}
	return ""
}`,
			wantTerm: "播放列表",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			samples, unresolved := parseFixture(tc.src)
			if len(unresolved) > 0 {
				t.Fatalf("unexpected unresolved pickLang args: %v", unresolved)
			}
			if len(samples) == 0 {
				t.Fatalf("expected >= 1 extracted zh-Hant sample, got 0")
			}
			violations := findZhHantViolations(samples)
			found := false
			for _, v := range violations {
				if v.term == tc.wantTerm {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("expected guard to flag %q, got violations=%+v (samples=%+v)", tc.wantTerm, violations, samples)
			}
		})
	}

	// Dynamic unresolvable expressions in pickLang / struct fields MUST fail loud
	// via unresolved (never partially resolved or silently allowed).
	for _, tc := range []struct {
		name string
		src  string
	}{
		{
			name: "dynamic_call_no_args",
			src: `package locales
func dynamic() string { return "" }
func f() string { return pickLang("a", "b", dynamic(), "d") }`,
		},
		{
			name: "dynamic_call_with_string_arg",
			src: `package locales
func dynamicR2(k string) string { return k }
func f() string { return pickLang("a", "b", dynamicR2("key"), "d") }`,
		},
		{
			name: "concat_with_dynamic_call",
			src: `package locales
func dynR2() string { return "" }
func f() string { return pickLang("a", "b", "更新"+dynR2(), "d") }`,
		},
		{
			name: "struct_field_initialized_by_dynamic_call",
			src: `package locales
type probe struct { en, zhHans, zhHant, ja string }
func dynR2() string { return "" }
var good = probe{en: "ok", zhHans: "好", zhHant: "好", ja: "良"}
func f() string {
	v := probe{en: "a", zhHans: "b", zhHant: dynR2(), ja: "d"}
	return pickLang(v.en, v.zhHans, v.zhHant, v.ja)
}`,
		},
	} {
		t.Run("unresolved_"+tc.name, func(t *testing.T) {
			_, unresolved := parseFixture(tc.src)
			if len(unresolved) == 0 {
				t.Fatalf("expected dynamic expression %s to be rejected via unresolved, got 0 unresolved", tc.name)
			}
		})
	}

	// Clean positive fixture: Mainland terms only in zh-Hans, idiomatic zh-TW in zh-Hant.
	cleanSrc := `package locales
type msg struct { en, zhHans, zhHant, ja string }
const cleanSub = "外部字幕檔案"
var cleanMap = map[string]string{"zh-Hans": "播放列表", "zh-Hant": "播放清單"}
var cleanTable = []msg{{"Creds", "凭据", "憑證已鎖定", "資格情報"}}
func f(p msg) string {
	_ = pickLang("a", "播放列表", cleanSub, "d")
	return pickLang(p.en, p.zhHans, p.zhHant, p.ja)
}`
	cleanSamples, unresolved := parseFixture(cleanSrc)
	if len(unresolved) > 0 {
		t.Fatalf("clean fixture reported unresolved pickLang args: %v", unresolved)
	}
	if len(cleanSamples) < 3 {
		t.Fatalf("expected >= 3 extracted zh-Hant samples from clean fixture, got %d (%+v)", len(cleanSamples), cleanSamples)
	}
	if violations := findZhHantViolations(cleanSamples); len(violations) > 0 {
		t.Fatalf("clean fixture triggered false positives: %+v", violations)
	}
}
