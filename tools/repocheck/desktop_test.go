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

// Structural AST gates for apps/desktop transitions and backdrop animations.
// These checks prevent regressions where a new navigation source bypasses the
// mid-flight transition pixel gate, a backdrop switches keys / bypasses
// AnimateColor during a flight, or album-page swap fades gate on raw
// fly.moving instead of pageCanSwapFade().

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

// TestDesktopBackdropKeepsSingleStableKeyAndFlightEase enforces that
// widgets.Backdrop.Show keeps a single stable "backdrop" host key (never
// swapping to a separate "mixed" key) and calls AnimateColor unconditionally
// (not gated behind `if b.From == nil`), so palettes arriving mid-flight ease
// smoothly and continue across the flight-to-rest boundary.
func TestDesktopBackdropKeepsSingleStableKeyAndFlightEase(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "..", "apps", "desktop", "internal", "widgets", "backdrop.go")
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}

	var showFn *ast.FuncDecl
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if ok && fd.Name.Name == "ShowBackdrop" && fd.Body != nil {
			showFn = fd
			break
		}
	}
	if showFn == nil {
		t.Fatalf("ShowBackdrop not found in %s", path)
	}

	hasBackdropKey := false
	hasMixedKey := false
	unconditionalAnimateColor := 0
	guardedAnimateColor := 0

	var walk func(n ast.Node, insideFromNil bool)
	walk = func(n ast.Node, insideFromNil bool) {
		if n == nil {
			return
		}
		switch x := n.(type) {
		case *ast.IfStmt:
			isFromNil := isBackdropFromNilCond(x.Cond)
			walk(x.Init, insideFromNil)
			walk(x.Cond, insideFromNil)
			walk(x.Body, insideFromNil || isFromNil)
			walk(x.Else, insideFromNil)
			return
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Key":
					if len(x.Args) == 1 {
						if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							v, _ := strconv.Unquote(lit.Value)
							if v == "backdrop" {
								hasBackdropKey = true
							}
							if v == "mixed" {
								hasMixedKey = true
							}
						}
					}
				case "AnimateColor", "NewAnimatedColor", "AnimateColorTo":
					if insideFromNil {
						guardedAnimateColor++
					} else {
						unconditionalAnimateColor++
					}
				}
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if v, _ := strconv.Unquote(x.Value); v == "mixed" {
					hasMixedKey = true
				}
			}
		}
		ast.Inspect(n, func(child ast.Node) bool {
			if child == n || child == nil {
				return true
			}
			walk(child, insideFromNil)
			return false
		})
	}
	walk(showFn.Body, false)

	if !hasBackdropKey {
		t.Errorf("%s: Backdrop.Show must build a stable c.Key(\"backdrop\") host", path)
	}
	if hasMixedKey {
		t.Errorf("%s: Backdrop.Show must not switch to a separate \"mixed\" key during flights (loses AnimateColor state across flight->rest)", path)
	}
	if unconditionalAnimateColor < 2 || guardedAnimateColor > 0 {
		t.Errorf("%s: Backdrop.Show must call AnimateColor unconditionally for light and deep (got unconditional=%d guardedByFromNil=%d)", path, unconditionalAnimateColor, guardedAnimateColor)
	}
}

func isBackdropFromNilCond(expr ast.Expr) bool {
	be, ok := expr.(*ast.BinaryExpr)
	if !ok || be.Op != token.EQL {
		return false
	}
	isFrom := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "From"
	}
	isNil := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "nil"
	}
	return (isFrom(be.X) && isNil(be.Y)) || (isNil(be.X) && isFrom(be.Y))
}

// TestDesktopAlbumSwapFadesDoNotGateOnRawFlyMoving enforces that album-page
// fade transitions (restFadeTransition, qualityTag, and any helper using
// fadeSwapMotion/swapMotion) gate via pageCanSwapFade() rather than raw
// fly.moving, preventing SearchReady fades from being disabled during the
// opening grow spring tail.
func TestDesktopAlbumSwapFadesDoNotGateOnRawFlyMoving(t *testing.T) {
	t.Parallel()
	uiDir := filepath.Join("..", "..", "apps", "desktop", "internal", "ui")
	files := []string{"hero.go", "album.go", "page.go"}
	fset := token.NewFileSet()
	checkedFns := 0

	for _, name := range files {
		path := filepath.Join(uiDir, name)
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Name.Name == "pageCanSwapFade" {
				continue
			}
			usesSwapFade := fd.Name.Name == "restFadeTransition" || fd.Name.Name == "qualityTag"
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "fadeSwapMotion" || id.Name == "swapMotion") {
					usesSwapFade = true
				}
				return true
			})
			if !usesSwapFade {
				continue
			}
			checkedFns++
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "moving" {
					return true
				}
				pos := fset.Position(sel.Pos())
				t.Errorf("%s:%d: %s gates swap fade directly on .moving; use a.pageCanSwapFade() so mid-flight SearchReady updates still fade", name, pos.Line, fd.Name.Name)
				return true
			})
		}
	}
	if checkedFns < 2 {
		t.Fatalf("expected to check at least restFadeTransition and qualityTag, checked %d functions", checkedFns)
	}
}
