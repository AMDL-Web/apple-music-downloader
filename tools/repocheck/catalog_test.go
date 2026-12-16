package repocheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// explicitReleaseSuffixRe catches hardcoded title-suffix literals attempting
// to infer Single/EP release types from album titles or filenames (e.g.
// " - EP", " - Single", "(EP)", "[Single]").
var explicitReleaseSuffixRe = regexp.MustCompile(`(?i)(?:^|[\s(\[])(?:[-–—]\s*)(?:ep|single)(?:[\)\]]|$)|(?i)(?:^|\s)[(\[](?:ep|single)[)\]]$`)

// regexReleaseSuffixRe catches regex patterns attempting to parse EP/Single
// suffixes out of album titles or filenames (e.g. `(?i)\s-\s(EP|Single)$`,
// `(?i)\s+-\s+(?:Single|EP)\s*$`).
var regexReleaseSuffixRe = regexp.MustCompile(`(?i)(?:\\s[*+?]?[-–—]\\s[*+?]?|\b(?:ep\|single|single\|ep)\b).*?(?:ep|single|\$)`)

// bareReleaseSuffixTokenRe catches suffix arguments passed directly to
// strings.HasSuffix / CutSuffix / TrimSuffix such as " ep", " single",
// "-ep", or "-single".
var bareReleaseSuffixTokenRe = regexp.MustCompile(`(?i)^[\s\-–—(\[]*(?:ep|single)[\)\]]*$`)

// TestNoCatalogTitleSuffixHeuristicsInInternal blocks re-introducing title or
// filename suffix heuristics (such as " - EP" / " - Single") for release-type
// classification or persisted audio metadata anywhere inside internal/.
// See PR #202, PR #405, and internal/applemusic/doc.go.
func TestNoCatalogTitleSuffixHeuristicsInInternal(t *testing.T) {
	t.Parallel()
	internalRoot := filepath.Join("..", "..", "internal")
	fset := token.NewFileSet()
	var parsedFiles int
	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return fs.SkipDir
			}
			// internal/outputrule is the sole opt-in user output-shaping package
			// (disabled by default; never used for catalog classification or DB
			// records). TestOutputRuleBoundary enforces that internal/applemusic
			// and internal/db never import it.
			if relDir, relErr := filepath.Rel(internalRoot, path); relErr == nil && filepath.ToSlash(relDir) == "outputrule" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		parsedFiles++
		rel, _ := filepath.Rel(filepath.Join("..", ".."), path)
		for _, finding := range findTitleSuffixHeuristics(fset, f) {
			t.Errorf("%s:%d: %s (authoritative Apple Music metadata only; see internal/applemusic/doc.go)", filepath.ToSlash(rel), finding.line, finding.reason)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", internalRoot, err)
	}
	if parsedFiles < 20 {
		t.Fatalf("parsed only %d Go files under internal/; AST walk looks broken", parsedFiles)
	}
}

// TestOutputRuleBoundary ensures the opt-in internal/outputrule package never
// leaks into catalog resolution (internal/applemusic) or database persistence
// (internal/db), preserving verbatim Apple Music metadata everywhere outside
// the output materialization layer.
func TestOutputRuleBoundary(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	for _, pkgDir := range []string{"applemusic", "db"} {
		root := filepath.Join("..", "..", "internal", pkgDir)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				if unq, err := strconv.Unquote(imp.Path.Value); err == nil && unq == "amdl/internal/outputrule" {
					t.Errorf("%s imports amdl/internal/outputrule; keep opt-in output rules isolated from internal/%s", filepath.ToSlash(path), pkgDir)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk internal/%s: %v", pkgDir, err)
		}
	}
}

// TestAppleMusicDocPreservesCatalogAlignmentInvariant ensures refactoring
// internal/applemusic/doc.go does not silently drop the Catalog alignment
// invariant referenced by REVIEW.md.
func TestAppleMusicDocPreservesCatalogAlignmentInvariant(t *testing.T) {
	t.Parallel()
	reviewRaw, err := os.ReadFile(filepath.Join("..", "..", "REVIEW.md"))
	if err != nil {
		t.Fatalf("read REVIEW.md: %v", err)
	}
	if !strings.Contains(string(reviewRaw), "internal/applemusic/doc.go") {
		t.Errorf("REVIEW.md no longer references internal/applemusic/doc.go")
	}

	docRaw, err := os.ReadFile(filepath.Join("..", "..", "internal", "applemusic", "doc.go"))
	if err != nil {
		t.Fatalf("read internal/applemusic/doc.go: %v", err)
	}
	doc := string(docRaw)
	for _, want := range []string{"Catalog alignment:", "title-suffix"} {
		if !strings.Contains(doc, want) {
			t.Errorf("internal/applemusic/doc.go is missing required invariant text %q", want)
		}
	}
}

type suffixHeuristicFinding struct {
	line   int
	reason string
}

func findTitleSuffixHeuristics(fset *token.FileSet, f *ast.File) []suffixHeuristicFinding {
	var findings []suffixHeuristicFinding
	seen := map[int]bool{}
	report := func(pos token.Pos, reason string) {
		line := fset.Position(pos).Line
		if seen[line] {
			return
		}
		seen[line] = true
		findings = append(findings, suffixHeuristicFinding{line: line, reason: reason})
	}

	// 1. Scan all string literals for explicit "- EP" / "- Single" / "(EP)"
	// patterns, including regex patterns.
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if explicitReleaseSuffixRe.MatchString(val) || regexReleaseSuffixRe.MatchString(val) {
			report(lit.Pos(), fmt.Sprintf("disallowed title-suffix heuristic literal %q", val))
		}
		return true
	})

	// 2. Scan function bodies for strings.HasSuffix / CutSuffix / TrimSuffix
	// calls matching EP/Single directly or via separator concatenation
	// (e.g. strings.CutSuffix(title, " - "+k) alongside "EP"/"Single").
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		funcHasReleaseToken := bodyHasReleaseKindLiteral(fd.Body)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch sel.Sel.Name {
			case "HasSuffix", "CutSuffix", "TrimSuffix":
			default:
				return true
			}
			suffixArg := call.Args[1]
			if lit, ok := suffixArg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if val, err := strconv.Unquote(lit.Value); err == nil && bareReleaseSuffixTokenRe.MatchString(val) {
					report(call.Pos(), fmt.Sprintf("disallowed %s release-type suffix check %q", sel.Sel.Name, val))
					return true
				}
			}
			if funcHasReleaseToken && exprContainsDashSeparator(suffixArg) {
				report(call.Pos(), fmt.Sprintf("disallowed %s separator-joined release-type suffix heuristic", sel.Sel.Name))
			}
			return true
		})
	}
	return findings
}

func bodyHasReleaseKindLiteral(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		switch strings.ToLower(strings.TrimSpace(val)) {
		case "ep", "single":
			found = true
			return false
		}
		return true
	})
	return found
}

func exprContainsDashSeparator(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		if strings.Contains(val, " - ") || strings.TrimSpace(val) == "-" {
			found = true
			return false
		}
		return true
	})
	return found
}

func TestCatalogTitleSuffixHeuristicDetector(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		src      string
		wantHits bool
	}{
		{
			name: "pr405_explicit_suffix",
			src: `package p
import "strings"
func classify(name string) string {
	if strings.HasSuffix(name, " - EP") { return "EP" }
	if strings.HasSuffix(name, " - Single") { return "Single" }
	return "Album"
}`,
			wantHits: true,
		},
		{
			name: "concatenated_dash_suffix",
			src: `package p
import "strings"
func albumKind(title string) string {
	for _, k := range []string{"Single", "EP"} {
		if _, ok := strings.CutSuffix(title, " - "+k); ok { return k }
	}
	return "Album"
}`,
			wantHits: true,
		},
		{
			name: "bare_lowercase_ep_suffix",
			src: `package p
import "strings"
func isEP(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), " ep")
}`,
			wantHits: true,
		},
		{
			name: "regex_suffix_heuristic",
			src: `package p
import "regexp"
var re = regexp.MustCompile("(?i)\\s-\\s(EP|Single)$")
`,
			wantHits: true,
		},
		{
			name: "allowed_authoritative_mapping_and_file_ext",
			src: `package p
import "strings"
func mapOfficial(albumType, filename string) string {
	if strings.HasSuffix(filename, ".m4a") {
		switch albumType {
		case "ep": return "EP"
		case "single": return "Single"
		}
	}
	return ""
}`,
			wantHits: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, tc.name+".go", tc.src, 0)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			hits := findTitleSuffixHeuristics(fset, f)
			if tc.wantHits && len(hits) == 0 {
				t.Fatalf("expected heuristic finding, got none")
			}
			if !tc.wantHits && len(hits) > 0 {
				t.Fatalf("expected no finding, got %+v", hits)
			}
		})
	}
}
