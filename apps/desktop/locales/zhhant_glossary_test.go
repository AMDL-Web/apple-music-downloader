package locales

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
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

type fallbackImporter struct {
	base types.Importer
}

func (im fallbackImporter) Import(path string) (*types.Package, error) {
	if pkg, err := im.base.Import(path); err == nil {
		return pkg, nil
	}
	// Stub non-stdlib third-party packages (e.g. mygo/i18n, amdl/internal/*) so
	// go/types still resolves every lexical scope, named type, struct field, and
	// stdlib call across locales/*.go without external module loading overhead.
	name := path
	if idx := strings.LastIndex(path, "/"); idx >= 0 {
		name = path[idx+1:]
	}
	return types.NewPackage(path, name), nil
}

func isStringBasicType(t types.Type) bool {
	if t == nil {
		return false
	}
	b, ok := t.Underlying().(*types.Basic)
	return ok && (b.Info()&types.IsString != 0)
}

func isFmtSprintfCall(fun ast.Expr, info *types.Info) bool {
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok || sel.Sel == nil || sel.Sel.Name != "Sprintf" {
		return false
	}
	if obj := info.ObjectOf(sel.Sel); obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "fmt" {
		return true
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "fmt"
}

// collectZhHantSamplesFromAST uses go/types + go/ast to extract and verify all
// zh-Hant strings across Go files with exact lexical scoping (types.Object) and
// underlying type inspection (types.Underlying):
//   - pickLang(en, zhHans, zhHant, ja) 3rd argument (only provably static
//     strings, static concatenations with optional read-only function param
//     placeholders, whitelisted fmt.Sprintf with static/read-only/non-string
//     args, and statically initialized zhHant struct fields)
//   - keyed and positional struct literals (named or anonymous) with zhHant fields
//   - map literals and index assignments for any map[string]T (including named
//     map types) keyed by "zh-Hant"
//   - selector single and multi-value assignments targeting zhHant fields
//   - full CaseClause.Body subtrees of case "zh-Hant": (excluding pickLang itself)
//
// Any dynamic, multi-value-assigned, or partially unresolvable expression in
// any of the above positions is recorded in unresolved so refactors cannot
// silently blind the guard.
func collectZhHantSamplesFromAST(fset *token.FileSet, files []*ast.File) (samples []zhHantSample, unresolved []string) {
	// Ensure pickLang is declared in synthetic single-file test fixtures so
	// go/types resolves call arguments and lexical scopes cleanly.
	typeFiles := append([]*ast.File(nil), files...)
	hasPickLangDecl := false
	for _, f := range files {
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name != nil && fd.Name.Name == "pickLang" {
				hasPickLangDecl = true
				break
			}
		}
	}
	if !hasPickLangDecl {
		stub, err := parser.ParseFile(fset, "_picklang_stub.go", "package locales\nfunc pickLang(en, zhHans, zhHant, ja string) string { return zhHant }\n", 0)
		if err == nil {
			typeFiles = append(typeFiles, stub)
		}
	}

	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	conf := types.Config{
		Importer:                 fallbackImporter{base: importer.Default()},
		Error:                    func(error) {},
		DisableUnusedImportCheck: true,
	}
	_, _ = conf.Check("locales", fset, typeFiles, info)

	// Pass 1: collect exact per-types.Object bindings, dynamic/multi-value writes,
	// and function parameter objects across all files (excluding pickLang itself).
	objBindings := map[types.Object][]ast.Expr{}
	objDynamicWrite := map[types.Object]bool{}
	fieldDynamicWrite := map[types.Object]bool{}
	paramObjs := map[types.Object]bool{}

	recordFuncParams := func(ft *ast.FuncType) {
		if ft == nil || ft.Params == nil {
			return
		}
		for _, fl := range ft.Params.List {
			for _, n := range fl.Names {
				if obj := info.ObjectOf(n); obj != nil {
					paramObjs[obj] = true
				}
			}
		}
	}

	locOf := func(pos token.Pos) string {
		p := fset.Position(pos)
		return fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)
	}

	markDynamicTarget := func(lhs ast.Expr) {
		switch l := lhs.(type) {
		case *ast.Ident:
			if l.Name != "_" {
				if obj := info.ObjectOf(l); obj != nil {
					objDynamicWrite[obj] = true
				}
			}
		case *ast.SelectorExpr:
			if isZhHantFieldName(l.Sel.Name) {
				if fobj := info.ObjectOf(l.Sel); fobj != nil {
					fieldDynamicWrite[fobj] = true
				}
				unresolved = append(unresolved, locOf(l.Pos()))
			}
		case *ast.IndexExpr:
			if tv, ok := info.Types[l.Index]; ok && tv.Value != nil && tv.Value.Kind() == constant.String && constant.StringVal(tv.Value) == "zh-Hant" {
				unresolved = append(unresolved, locOf(l.Pos()))
			} else if lit, ok := l.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && s == "zh-Hant" {
					unresolved = append(unresolved, locOf(l.Pos()))
				}
			}
		}
	}

	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.FuncDecl:
				if node.Recv == nil && node.Name != nil && node.Name.Name == "pickLang" {
					return false
				}
				recordFuncParams(node.Type)
			case *ast.FuncLit:
				recordFuncParams(node.Type)
			case *ast.ValueSpec:
				for i, name := range node.Names {
					if name.Name == "_" {
						continue
					}
					obj := info.ObjectOf(name)
					if obj == nil {
						continue
					}
					if len(node.Values) == len(node.Names) {
						objBindings[obj] = append(objBindings[obj], node.Values[i])
					} else if len(node.Values) > 0 {
						objDynamicWrite[obj] = true
					}
				}
			case *ast.AssignStmt:
				// Compound assignments (e.g. s += "表", v.zhHant += "表") and
				// multi-value assignments (e.g. _, v.zhHant = pair()) always
				// mark targets as dynamically written so they fail loud.
				isPlainAssign := node.Tok == token.ASSIGN || node.Tok == token.DEFINE
				if isPlainAssign && len(node.Lhs) == len(node.Rhs) {
					for i, lhs := range node.Lhs {
						if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
							if obj := info.ObjectOf(id); obj != nil {
								objBindings[obj] = append(objBindings[obj], node.Rhs[i])
							}
						}
					}
				} else {
					for _, lhs := range node.Lhs {
						markDynamicTarget(lhs)
					}
				}
			case *ast.RangeStmt:
				// Range overwrites (e.g. for _, s = range ...) always mark the
				// target variable or field as dynamically written.
				if node.Key != nil {
					markDynamicTarget(node.Key)
				}
				if node.Value != nil {
					markDynamicTarget(node.Value)
				}
			}
			return true
		})
	}

	isReadOnlyParam := func(obj types.Object) bool {
		return obj != nil && paramObjs[obj] && len(objBindings[obj]) == 0 && !objDynamicWrite[obj]
	}

	// resolveStaticStrings succeeds (ok=true) ONLY when every component of expr
	// is provably static (or, inside a '+' concatenation alongside static string
	// literals, an unmodified enclosing function parameter placeholder such as
	// `version + " 新功能"`). Unknown function calls, dynamic concatenations,
	// bare parameters, multi-value-assigned locals, or dynamic fmt.Sprintf args
	// return (nil, false).
	var resolveStaticStrings func(expr ast.Expr, seen map[types.Object]bool, allowParamPlaceholder bool) ([]string, bool)
	resolveStaticStrings = func(expr ast.Expr, seen map[types.Object]bool, allowParamPlaceholder bool) ([]string, bool) {
		if expr == nil {
			return nil, false
		}
		if tv, ok := info.Types[expr]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
			return []string{constant.StringVal(tv.Value)}, true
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
			return resolveStaticStrings(e.X, seen, allowParamPlaceholder)
		case *ast.BinaryExpr:
			if e.Op != token.ADD {
				return nil, false
			}
			l, okL := resolveStaticStrings(e.X, seen, true)
			r, okR := resolveStaticStrings(e.Y, seen, true)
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
			obj := info.ObjectOf(e)
			if obj == nil || seen[obj] || objDynamicWrite[obj] {
				return nil, false
			}
			if cObj, ok := obj.(*types.Const); ok && cObj.Val() != nil && cObj.Val().Kind() == constant.String {
				return []string{constant.StringVal(cObj.Val())}, true
			}
			bindings := objBindings[obj]
			if len(bindings) == 0 {
				if allowParamPlaceholder && isReadOnlyParam(obj) {
					return []string{"%s"}, true
				}
				return nil, false
			}
			nextSeen := make(map[types.Object]bool, len(seen)+1)
			for k, v := range seen {
				nextSeen[k] = v
			}
			nextSeen[obj] = true
			var out []string
			for _, rhs := range bindings {
				sub, ok := resolveStaticStrings(rhs, nextSeen, false)
				if !ok {
					return nil, false
				}
				out = append(out, sub...)
			}
			return out, len(out) > 0
		case *ast.CallExpr:
			// Only explicitly whitelisted fmt.Sprintf is permitted: its format
			// string MUST be static, and every format argument MUST be either:
			//   (a) fully statically resolvable,
			//   (b) a read-only enclosing function parameter, or
			//   (c) a provably non-string basic scalar type (e.g. int/float/bool).
			// We also evaluate real fmt.Sprintf over the static combinations so
			// terms split across format+args (e.g. fmt.Sprintf("播放列%s", "表"))
			// are assembled and caught by the glossary.
			if !isFmtSprintfCall(e.Fun, info) || len(e.Args) == 0 {
				return nil, false
			}
			fmtStrs, okFmt := resolveStaticStrings(e.Args[0], seen, false)
			if !okFmt || len(fmtStrs) == 0 {
				return nil, false
			}
			placeholderForType := func(t types.Type) any {
				if t != nil {
					if b, okB := t.Underlying().(*types.Basic); okB {
						switch {
						case b.Info()&types.IsBoolean != 0:
							return false
						case b.Info()&types.IsInteger != 0:
							return 0
						case b.Info()&types.IsFloat != 0:
							return 0.0
						}
					}
				}
				return "<param>"
			}
			argChoices := make([][]any, 0, len(e.Args)-1)
			var extraStatic []string
			for _, arg := range e.Args[1:] {
				if sub, ok := resolveStaticStrings(arg, seen, false); ok && len(sub) > 0 {
					choices := make([]any, 0, len(sub))
					for _, s := range sub {
						choices = append(choices, s)
						extraStatic = append(extraStatic, s)
					}
					argChoices = append(argChoices, choices)
					continue
				}
				if id, ok := arg.(*ast.Ident); ok && isReadOnlyParam(info.ObjectOf(id)) {
					argChoices = append(argChoices, []any{placeholderForType(info.TypeOf(arg))})
					continue
				}
				// Allow non-string basic runtime values (like int counts), rejecting
				// any unresolved string, interface, or invalid expression.
				if tv, ok := info.Types[arg]; ok && tv.Type != nil && !isStringBasicType(tv.Type) {
					if b, okB := tv.Type.Underlying().(*types.Basic); okB && b.Kind() != types.Invalid {
						argChoices = append(argChoices, []any{placeholderForType(tv.Type)})
						continue
					}
				}
				return nil, false
			}
			// Expand cartesian product (bounded to avoid blowup) and format via
			// real fmt.Sprintf so cross-boundary forbidden terms are detected.
			combos := [][]any{{}}
			for _, choices := range argChoices {
				next := make([][]any, 0, min(64, len(combos)*len(choices)))
				for _, prefix := range combos {
					for _, c := range choices {
						if len(next) >= 64 {
							break
						}
						row := append(append([]any(nil), prefix...), c)
						next = append(next, row)
					}
				}
				combos = next
			}
			out := make([]string, 0, len(fmtStrs)*len(combos)+len(extraStatic))
			for _, fs := range fmtStrs {
				for _, vals := range combos {
					out = append(out, fmt.Sprintf(fs, vals...))
				}
			}
			out = append(out, extraStatic...)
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

	checkExpr := func(expr ast.Expr) {
		strs, ok := resolveStaticStrings(expr, map[types.Object]bool{}, false)
		if !ok {
			unresolved = append(unresolved, locOf(expr.Pos()))
			return
		}
		addSample(expr.Pos(), strs)
	}

	structZhHantField := func(st *types.Struct) (int, types.Object) {
		if st == nil {
			return -1, nil
		}
		for i := range st.NumFields() {
			f := st.Field(i)
			if isZhHantFieldName(f.Name()) {
				return i, f
			}
		}
		return -1, nil
	}

	fieldCheckedCount := map[types.Object]int{}
	inspectedLits := map[*ast.CompositeLit]bool{}

	// Pass 2: collect struct fields, map["zh-Hant"] entries (including named map
	// types via Underlying()), selector/map assignments, and full case "zh-Hant"
	// subtrees across all files before Pass 3 resolves pickLang call sites.
	var pickLangCalls []*ast.CallExpr
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			if fd, ok := n.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name != nil && fd.Name.Name == "pickLang" {
				return false
			}
			switch node := n.(type) {
			case *ast.CompositeLit:
				if inspectedLits[node] {
					return true
				}
				inspectedLits[node] = true
				tv := info.Types[node]
				var underlying types.Type
				if tv.Type != nil {
					underlying = tv.Type.Underlying()
				}
				switch u := underlying.(type) {
				case *types.Struct:
					posIdx, fobj := structZhHantField(u)
					if posIdx >= 0 {
						for i, elt := range node.Elts {
							if kv, ok := elt.(*ast.KeyValueExpr); ok {
								if keyID, ok := kv.Key.(*ast.Ident); ok && isZhHantFieldName(keyID.Name) {
									if fobj != nil {
										fieldCheckedCount[fobj]++
									}
									checkExpr(kv.Value)
								}
							} else if i == posIdx {
								if fobj != nil {
									fieldCheckedCount[fobj]++
								}
								checkExpr(elt)
							}
						}
					}
				case *types.Map:
					for _, elt := range node.Elts {
						kv, ok := elt.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						keys, okKeys := resolveStaticStrings(kv.Key, map[types.Object]bool{}, false)
						if !okKeys {
							continue
						}
						for _, k := range keys {
							if k == "zh-Hant" {
								checkExpr(kv.Value)
								break
							}
						}
					}
				}
			case *ast.AssignStmt:
				isPlainAssign := node.Tok == token.ASSIGN || node.Tok == token.DEFINE
				if isPlainAssign && len(node.Lhs) == len(node.Rhs) {
					for i, lhs := range node.Lhs {
						switch l := lhs.(type) {
						case *ast.SelectorExpr:
							if isZhHantFieldName(l.Sel.Name) {
								if fobj := info.ObjectOf(l.Sel); fobj != nil {
									fieldCheckedCount[fobj]++
								}
								checkExpr(node.Rhs[i])
							}
						case *ast.IndexExpr:
							keys, okKeys := resolveStaticStrings(l.Index, map[types.Object]bool{}, false)
							if !okKeys {
								continue
							}
							for _, k := range keys {
								if k == "zh-Hant" {
									checkExpr(node.Rhs[i])
									break
								}
							}
						}
					}
				} else {
					for _, lhs := range node.Lhs {
						if l, ok := lhs.(*ast.IndexExpr); ok {
							if keys, okKeys := resolveStaticStrings(l.Index, map[types.Object]bool{}, false); okKeys {
								for _, k := range keys {
									if k == "zh-Hant" {
										unresolved = append(unresolved, locOf(l.Pos()))
										break
									}
								}
							}
						}
					}
				}
			case *ast.CaseClause:
				isZhHantCase := false
				for _, expr := range node.List {
					keys, okKeys := resolveStaticStrings(expr, map[types.Object]bool{}, false)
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
									checkExpr(res)
								}
							case *ast.AssignStmt:
								if sNode.Tok != token.ASSIGN && sNode.Tok != token.DEFINE {
									unresolved = append(unresolved, locOf(sNode.Pos()))
									return true
								}
								for _, rhs := range sNode.Rhs {
									checkExpr(rhs)
								}
							case *ast.RangeStmt:
								unresolved = append(unresolved, locOf(sNode.Pos()))
							case *ast.ValueSpec:
								for _, val := range sNode.Values {
									checkExpr(val)
								}
							}
							return true
						})
					}
				}
			case *ast.CallExpr:
				if ident, ok := node.Fun.(*ast.Ident); ok && ident.Name == "pickLang" && len(node.Args) == 4 {
					pickLangCalls = append(pickLangCalls, node)
				}
			}
			return true
		})
	}

	// Pass 3: resolve pickLang 3rd arguments after all struct fields are collected.
	for _, call := range pickLangCalls {
		arg := call.Args[2]
		if strs, ok := resolveStaticStrings(arg, map[types.Object]bool{}, false); ok {
			if addSample(arg.Pos(), strs) == 0 {
				hasEmptyLit := false
				for _, s := range strs {
					if s == "" {
						hasEmptyLit = true
						break
					}
				}
				if !hasEmptyLit {
					unresolved = append(unresolved, locOf(arg.Pos()))
				}
			}
			continue
		}
		if sel, ok := arg.(*ast.SelectorExpr); ok && isZhHantFieldName(sel.Sel.Name) {
			fobj := info.ObjectOf(sel.Sel)
			if fobj != nil && fieldCheckedCount[fobj] > 0 && !fieldDynamicWrite[fobj] {
				continue
			}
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
		{
			name: "named_map_type_zhhant_literal",
			src: `package locales
type langMap map[string]string
var labels = langMap{"en": "Playlist", "zh-Hans": "播放列表", "zh-Hant": "播放列表"}`,
			wantTerm: "播放列表",
		},
		{
			name: "fmt_sprintf_split_forbidden_term",
			src: `package locales
import "fmt"
func f() string { return pickLang("Playlist", "播放列表", fmt.Sprintf("播放列%s", "表"), "プレイリスト") }`,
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
		{
			name: "fmt_sprintf_dynamic_concat_arg",
			src: `package locales
import "fmt"
func dyn() string { return "" }
func f() string { return pickLang("a", "b", fmt.Sprintf("更新%s", "播放"+dyn()), "d") }`,
		},
		{
			name: "param_same_name_as_other_func_local",
			src: `package locales
func unrelated() {
	label := "播放清單"
	_ = label
}
func f(label string) string {
	return pickLang("a", "b", label, "d")
}`,
		},
		{
			name: "multi_value_assign_to_struct_zhhant_field",
			src: `package locales
type probe struct { en, zhHans, zhHant, ja string }
func pair() (int, string) { return 0, "" }
var clean = probe{en: "ok", zhHans: "好", zhHant: "好", ja: "良"}
func f() string {
	var v probe
	_, v.zhHant = pair()
	return pickLang(v.en, v.zhHans, v.zhHant, v.ja)
}`,
		},
		{
			name: "compound_add_assign_var",
			src: `package locales
func f() string {
	s := "播放列"
	s += "表"
	return pickLang("a", "b", s, "d")
}`,
		},
		{
			name: "range_overwrite_var",
			src: `package locales
func f() string {
	s := "播放清單"
	for _, s = range []string{"播放列表"} {
	}
	return pickLang("a", "b", s, "d")
}`,
		},
		{
			name: "compound_add_assign_struct_field",
			src: `package locales
type probe struct { en, zhHans, zhHant, ja string }
func f() string {
	v := probe{en: "a", zhHans: "b", zhHant: "播放列", ja: "d"}
	v.zhHant += "表"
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
