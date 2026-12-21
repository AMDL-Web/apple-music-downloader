package repocheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoCPUSoftwareRasterInTests enforces the repository-wide CPU vs GPU test
// boundary: no *_test.go file anywhere in AMDL may call ui.Tester.Image() or
// ui.Tester.ImageRegion() directly (which run MyGo's CPU software rasterizer).
// Every visual/pixel test must route through apps/desktop/internal/testkit's
// hardware-only GPU renderer (failing loudly when no hardware GPU is present,
// and skipping only when headless CI explicitly sets AMDL_SKIP_GPU_TESTS=1).
func TestNoCPUSoftwareRasterInTests(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".claude", "node_modules", "vendor", "testdata":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "tools/repocheck/gpu_test_split_test.go" {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				sel, ok := v.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if (sel.Sel.Name == "Image" && len(v.Args) == 0) || sel.Sel.Name == "ImageRegion" {
					pos := fset.Position(v.Pos())
					t.Errorf("%s:%d: direct .%s() uses CPU software rasterizer; use testkit.RenderImage/RenderRegion/RenderPixel (hardware GPU only)",
						rel, pos.Line, sel.Sel.Name)
				}
			case *ast.BasicLit:
				if v.Kind == token.STRING && strings.Contains(v.Value, "AMDL_SKIP_UI_PIXEL_PROBES") {
					pos := fset.Position(v.Pos())
					t.Errorf("%s:%d: obsolete AMDL_SKIP_UI_PIXEL_PROBES; use AMDL_SKIP_GPU_TESTS", rel, pos.Line)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
