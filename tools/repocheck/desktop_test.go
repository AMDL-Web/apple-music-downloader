package repocheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Structural AST gate for apps/desktop transition coverage: ensures every
// navigation flight source prefix used in apps/desktop/internal/ui is listed
// in transitionGateCoveredPrefixes of transition_gate_test.go.

var flightPrefixPattern = regexp.MustCompile(`^[a-z]+:$`)

// TestDesktopOpeningFromSourcesCoveredByTransitionGate scans every non-test
// file in apps/desktop/internal/ui for flight source prefixes ("hero:",
// "hit:", "lib:", "now:", "row:", "song:", "wall:", etc.) used with
// openingFrom/flySource/from constructors and ensures every prefix is listed
// in transitionGateCoveredPrefixes of transition_gate_test.go.
func TestDesktopOpeningFromSourcesCoveredByTransitionGate(t *testing.T) {
	t.Parallel()
	uiDir := filepath.Join("..", "..", "apps", "desktop", "internal", "ui")
	entries, err := os.ReadDir(uiDir)
	if err != nil {
		t.Fatalf("read %s: %v", uiDir, err)
	}

	found := map[string]string{}
	fset := token.NewFileSet()
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(uiDir, name)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var callee string
			switch fn := call.Fun.(type) {
			case *ast.SelectorExpr:
				callee = fn.Sel.Name
			case *ast.Ident:
				callee = fn.Name
			}
			switch callee {
			case "openingFrom", "flySource", "flySourceCover", "flySourceCoverShown", "flySourceCard", "flySourceText", "flySourceBadge":
				for _, arg := range call.Args {
					collectFlightPrefixes(arg, name, found)
				}
			}
			return true
		})
		// Also inspect dedicated *From helper functions (heroFrom, appleFrom, hitFrom, recordFrom).
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !strings.HasSuffix(fd.Name.Name, "From") || fd.Name.Name == "growsFrom" || fd.Name.Name == "partsFrom" || fd.Name.Name == "openingFrom" {
				continue
			}
			collectFlightPrefixes(fd.Body, name, found)
		}
	}
	if len(found) == 0 {
		t.Fatal("found no flight source prefixes in apps/desktop/internal/ui; AST scan is broken")
	}

	gatePath := filepath.Join(uiDir, "transition_gate_test.go")
	gateFile, err := parser.ParseFile(fset, gatePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", gatePath, err)
	}
	covered := map[string]bool{}
	ast.Inspect(gateFile, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, id := range vs.Names {
			if id.Name != "transitionGateCoveredPrefixes" || i >= len(vs.Values) {
				continue
			}
			cl, ok := vs.Values[i].(*ast.CompositeLit)
			if !ok {
				continue
			}
			for _, elt := range cl.Elts {
				if lit, ok := elt.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if v, err := strconv.Unquote(lit.Value); err == nil {
						covered[v] = true
					}
				}
			}
		}
		return true
	})
	if len(covered) == 0 {
		t.Fatalf("transitionGateCoveredPrefixes missing or empty in %s", gatePath)
	}

	var prefixes []string
	for p := range found {
		prefixes = append(prefixes, p)
	}
	sort.Strings(prefixes)
	for _, p := range prefixes {
		if !covered[p] {
			t.Errorf("flight source prefix %q (in apps/desktop/internal/ui/%s) is not covered by transitionGateCoveredPrefixes in transition_gate_test.go", p, found[p])
		}
	}
}

func collectFlightPrefixes(node ast.Node, file string, out map[string]string) {
	ast.Inspect(node, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if flightPrefixPattern.MatchString(v) {
			if _, exists := out[v]; !exists {
				out[v] = file
			}
		}
		return true
	})
}

// TestDesktopDialogsAndBlurBandingGate is a lightweight zero-render CI gate
// preventing two recurring 8-bit wallpaper banding regressions:
//  1. Opening modal dialogs directly via ui.Dialog / ui.DialogBase / ui.DialogFor
//     / ui.Sheet instead of App.dialogBase (which attaches float wallpaperGlass
//     compositing to the 45% scrim and translucent panel).
//  2. Calling BackdropBlur in desktop UI code (runs on an 8-bit intermediate FBO
//     and collapses slow dark wallpaper gradients into visible Mach bands).
func TestDesktopDialogsAndBlurBandingGate(t *testing.T) {
	t.Parallel()
	uiDir := filepath.Join("..", "..", "apps", "desktop", "internal", "ui")
	entries, err := os.ReadDir(uiDir)
	if err != nil {
		t.Fatalf("read %s: %v", uiDir, err)
	}

	fset := token.NewFileSet()
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(uiDir, name)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pos := fset.Position(call.Pos())
			if sel.Sel.Name == "BackdropBlur" {
				t.Errorf("%s:%d calls BackdropBlur (8-bit FBO causes wallpaper Mach banding; use wallpaperBlur16Shader or wallpaperGlass)", name, pos.Line)
			}
			if name != "scroll.go" {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "ui" {
					switch sel.Sel.Name {
					case "Dialog", "DialogBase", "DialogFor", "Sheet":
						t.Errorf("%s:%d calls ui.%s directly; use a.dialogBase so modal scrims and panels composite in float over wallpaper themes", name, pos.Line, sel.Sel.Name)
					}
				}
			}
			return true
		})
	}
}
