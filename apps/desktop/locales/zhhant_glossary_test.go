package locales

import (
	"encoding/json"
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
// across zh-Hant.json and all pickLang zh-Hant strings in locales/*.go so
// Mainland Chinese terms and in-app synonym drift cannot regress.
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

func checkZhHantGlossary(t *testing.T, loc, text string) {
	t.Helper()
	for _, rule := range zhHantForbiddenTerms {
		cleaned := text
		for _, ok := range rule.allowed {
			cleaned = strings.ReplaceAll(cleaned, ok, "")
		}
		if strings.Contains(cleaned, rule.term) {
			t.Errorf("zh-Hant glossary violation at %s: contains %q (use %s): %q", loc, rule.term, rule.want, text)
		}
	}
}

func collectStringLiterals(expr ast.Expr) []string {
	var out []string
	ast.Inspect(expr, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		if err == nil {
			out = append(out, s)
		}
		return true
	})
	return out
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
	jsonChecked := 0
	for k, v := range doc {
		if strings.HasPrefix(k, "@") {
			continue
		}
		s, ok := v.(string)
		if !ok {
			t.Fatalf("zh-Hant.json key %q is not string", k)
		}
		jsonChecked++
		checkZhHantGlossary(t, "zh-Hant.json:"+k, s)
	}
	if jsonChecked < 100 {
		t.Fatalf("expected >= 100 zh-Hant.json keys checked, got %d", jsonChecked)
	}

	// 2. Audit every pickLang(..., ..., zhHant, ...) literal across locales/*.go.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read locales dir: %v", err)
	}
	fset := token.NewFileSet()
	goChecked := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "catalog_gen.go" {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			ident, ok := call.Fun.(*ast.Ident)
			if !ok || ident.Name != "pickLang" || len(call.Args) != 4 {
				return true
			}
			pos := fset.Position(call.Args[2].Pos())
			lits := collectStringLiterals(call.Args[2])
			joined := strings.Join(lits, "")
			goChecked++
			checkZhHantGlossary(t, pos.Filename+":"+strconv.Itoa(pos.Line), joined)
			return true
		})
	}
	if goChecked < 100 {
		t.Fatalf("expected >= 100 pickLang zh-Hant entries checked across locales/*.go, got %d", goChecked)
	}
}
