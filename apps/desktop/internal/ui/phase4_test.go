package ui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// TestNoGlobalRevOrRevLocalSignals locks the Phase 4 elimination of global
// sig.rev, sig.revLocal, and SyncLocal across non-test UI source files.
func TestNoGlobalRevOrRevLocalSignals(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read ui dir: %v", err)
	}
	fset := token.NewFileSet()
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.TypeSpec:
				if node.Name.Name == "appSignals" {
					if st, ok := node.Type.(*ast.StructType); ok {
						for _, f := range st.Fields.List {
							for _, id := range f.Names {
								if id.Name == "rev" || id.Name == "revLocal" {
									pos := fset.Position(id.Pos())
									t.Errorf("%s:%d: forbidden global signal field %q on appSignals", pos.Filename, pos.Line, id.Name)
								}
							}
						}
					}
				}
			case *ast.FuncDecl:
				if node.Name.Name == "SyncLocal" {
					pos := fset.Position(node.Pos())
					t.Errorf("%s:%d: forbidden method SyncLocal", pos.Filename, pos.Line)
				}
			case *ast.SelectorExpr:
				if node.Sel.Name == "rev" || node.Sel.Name == "revLocal" {
					if x, ok := node.X.(*ast.SelectorExpr); ok && x.Sel.Name == "sig" {
						pos := fset.Position(node.Pos())
						t.Errorf("%s:%d: forbidden global signal access .sig.%s", pos.Filename, pos.Line, node.Sel.Name)
					}
				}
			}
			return true
		})
	}
}

// TestConfigSignalHandlesSliceValuesWithoutPanic verifies that per-key Config
// signals compare []any / []string / map[string]any values without panicking
// and only wake readers of the mutated key.
func TestConfigSignalHandlesSliceValuesWithoutPanic(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })
	a.Store.Config.Values = map[string]any{
		"download": map[string]any{
			"quality_priority": []any{"alac", "atmos", "aac"},
			"embed_lyrics":     true,
		},
	}
	a.Sync()

	var qualityRuns, lyricsRuns int
	var lastQuality string
	tt := ui.NewTester(func() {
		ui.Column().Children(func() {
			ui.Text(func() string {
				qualityRuns++
				lastQuality = strings.Join(strs(a.configVal("download.quality_priority")), ",")
				return lastQuality
			})
			ui.Text(func() string {
				lyricsRuns++
				if on, _ := a.configVal("download.embed_lyrics").(bool); on {
					return "on"
				}
				return "off"
			})
		})
	}, 400, 200)
	t.Cleanup(tt.Close)
	tt.Frame()

	if lastQuality != "alac,atmos,aac" {
		t.Fatalf("initial quality_priority = %q, want alac,atmos,aac", lastQuality)
	}
	q0, l0 := qualityRuns, lyricsRuns

	// Reassign an equal []any slice (new backing array): must not panic and must cut off.
	dl := a.Store.Config.Values["download"].(map[string]any)
	dl["quality_priority"] = []any{"alac", "atmos", "aac"}
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyConfig})
	tt.Frame()

	if qualityRuns != q0 || lyricsRuns != l0 {
		t.Fatalf("equal []any write woke readers: quality +%d, lyrics +%d", qualityRuns-q0, lyricsRuns-l0)
	}

	// Mutate quality_priority to a different order: wakes quality only, never lyrics.
	dl["quality_priority"] = []any{"atmos", "alac", "aac"}
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyConfig})
	tt.Frame()

	if lastQuality != "atmos,alac,aac" {
		t.Fatalf("updated quality_priority = %q, want atmos,alac,aac", lastQuality)
	}
	if qualityRuns != q0+1 {
		t.Fatalf("quality reader ran %d times on change, want 1", qualityRuns-q0)
	}
	if lyricsRuns != l0 {
		t.Fatalf("unrelated embed_lyrics reader woke %d times, want 0", lyricsRuns-l0)
	}
	assertZeroDiagnostics(t, tt, "config-slice-signal")
}

// TestStatusBoardCardsUpdateIndependently verifies that mutating a single
// backend status metric updates only its own card without rebuilding sibling
// status cards.
func TestStatusBoardCardsUpdateIndependently(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })
	a.GoSettings("")
	a.Store.WatchServer()
	a.Store.WatchConfig()
	run(func() bool { return !a.Store.Server.Read.IsZero() && a.Store.Config.Values != nil })

	tt := ui.NewTester(a.View, 1280, 800)
	t.Cleanup(tt.Close)
	tt.SetReduceMotion(true)
	settleTester(tt)

	// Ensure logsCard is in active mode with at least one error, and workersCard
	// has active history so steady-state updates retain all bar elements.
	sv := &a.Store.Server
	if sv.Errors == nil {
		sv.Errors = &store.ErrorLogs{}
	}
	sv.Errors.Off = false
	sv.Errors.Times = []time.Time{time.Now().Add(-2 * time.Hour)}
	sv.Errors.Last = "initial error"
	if sv.System != nil {
		sv.Active = []int{1, 1, 2, 1}
		sv.System.Jobs.Active = 1
		sv.System.Jobs.Workers = 4
	}
	if sv.Hooks == nil {
		sv.Hooks = &client.Hooks{Enabled: true}
	}
	if len(sv.Hooks.Entries) == 0 {
		sv.Hooks.Entries = []client.HookEntry{{Name: "discord-test", Type: "webhook", Enabled: true}}
	}
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer | store.DirtyHooks})
	settleTester(tt)

	// 1. Mutate only Server.Errors (new hour bucket) -> only logsCard updates, Made == 0.
	b0 := tt.Stats()
	sv.Errors.Times = append(sv.Errors.Times, time.Now())
	sv.Errors.Last = "isolated-error-sentinel"
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer})
	tt.Frame()
	dErr := statsDelta(b0, tt.Stats())
	wantErrFoot := locales.SettingsLogsLastError("isolated-error-sentinel")
	if !tt.HasText(wantErrFoot) {
		t.Fatalf("logsCard did not render updated error text %q in %q", wantErrFoot, tt.Texts())
	}
	if dErr.Made != 0 {
		t.Errorf("Server.Errors update rebuilt %d elements (want 0; sibling cards must stay retained)", dErr.Made)
	}
	if dErr.Bindings > 25 {
		t.Errorf("Server.Errors update woke %d bindings (want <= 25)", dErr.Bindings)
	}

	// 2. Mutate only Server.Active / Jobs.Active -> only workersCard updates, Made == 0.
	if sv.System != nil {
		b1 := tt.Stats()
		sv.System.Jobs.Active = 3
		sv.Active = append(sv.Active, 3)
		a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer})
		tt.Frame()
		dWork := statsDelta(b1, tt.Stats())
		if dWork.Made != 0 {
			t.Errorf("Server.Active update rebuilt %d elements (want 0)", dWork.Made)
		}
		if dWork.Bindings > 35 {
			t.Errorf("Server.Active update woke %d bindings (want <= 35)", dWork.Bindings)
		}
	}

	// 3. Mutate only download.quality_priority -> only downloadedCard codec chip +
	// Quality orderfield update (no status board card teardown).
	dl, ok := a.Store.Config.Values["download"].(map[string]any)
	if !ok {
		dl = map[string]any{}
		a.Store.Config.Values["download"] = dl
	}
	dl["quality_priority"] = []any{"atmos", "alac"}
	b2 := tt.Stats()
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyConfig})
	tt.Frame()
	dCfg := statsDelta(b2, tt.Stats())
	wantChip := locales.StatusCodecFirst(codecName("atmos"))
	if !tt.HasText(wantChip) {
		t.Errorf("downloadedCard did not update codec chip to %q", wantChip)
	}
	if dCfg.Made > 4 {
		t.Errorf("quality_priority update rebuilt %d elements (want <= 4 for single chip)", dCfg.Made)
	}

	// 4. Toggle existing hook via DirtyHooks -> hooksCard updates in place (Made == 0).
	sv.Hooks.Entries[0].Enabled = !sv.Hooks.Entries[0].Enabled
	sv.Hooks.Enabled = !sv.Hooks.Enabled
	b3 := tt.Stats()
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyHooks})
	tt.Frame()
	dHook := statsDelta(b3, tt.Stats())
	if dHook.Made != 0 {
		t.Errorf("DirtyHooks toggle rebuilt %d elements (want 0)", dHook.Made)
	}
	if dHook.Bindings > 25 {
		t.Errorf("DirtyHooks toggle woke %d bindings (want <= 25)", dHook.Bindings)
	}

	assertZeroDiagnostics(t, tt, "status-board-independent")
}

// TestLocaleSwitchRebuildsQueueStrings locks the approved i18n-rebuild-policy
// (keep window rebuild on locale switch): switching en -> zh-Hans -> en on a
// populated Queue clears a.texts and re-renders headings, tabs, hero actions,
// and ForStore rows cleanly without stale localized strings.
func TestLocaleSwitchRebuildsQueueStrings(t *testing.T) {
	ui.TakeTurn(t)

	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded })
	a.Go(ScreenQueue)

	tt := stillTester(a.View, 1280, 800)
	t.Cleanup(func() { tt.SetLocale("") })

	// Start in English and populate a.texts cache.
	tt.SetLocale("en")
	tt.Frame()
	if !tt.HasText("Queue") || !tt.HasText("Details") {
		t.Fatalf("en Queue missing expected strings: %q", tt.Texts())
	}

	// Switch to Simplified Chinese WITHOUT manually calling ClearTextCache:
	// View's syncTextsLocale() must invalidate cached strings and rebuild cleanly.
	tt.SetLocale("zh-Hans")
	tt.Frame()
	if !tt.HasText("队列") || !tt.HasText("详情") {
		t.Fatalf("zh-Hans Queue missing expected strings: %q", tt.Texts())
	}
	if tt.HasText("Details") {
		t.Errorf("zh-Hans Queue still shows stale English string 'Details': %q", tt.Texts())
	}
	if a.textsLocale != "zh-Hans" {
		t.Errorf("a.textsLocale = %q, want zh-Hans", a.textsLocale)
	}

	// Round-trip back to English.
	tt.SetLocale("en")
	tt.Frame()
	if !tt.HasText("Queue") || !tt.HasText("Details") {
		t.Fatalf("restored en Queue missing expected strings: %q", tt.Texts())
	}
	if tt.HasText("详情") {
		t.Errorf("restored en Queue still shows stale zh-Hans string '详情': %q", tt.Texts())
	}
	if a.textsLocale != "en" {
		t.Errorf("a.textsLocale = %q, want en", a.textsLocale)
	}
}
