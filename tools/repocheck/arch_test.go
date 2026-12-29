package repocheck

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestProductPlaybackBoundaries(t *testing.T) {
	t.Parallel()
	for _, target := range []struct {
		pkg             string
		browser, player bool
	}{
		{"amdl/apps/desktop", false, true},
		{"amdl/apps/desktop", true, true},
		{"amdl/apps/amdl", false, false},
	} {
		cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", target.pkg)
		if target.browser {
			cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list: %v\n%s", err, out)
		}
		deps := strings.Fields(string(out))
		const playerPkg = "github.com/SyngUp/amcore-hiro-go/player"
		hasPlayer := slices.ContainsFunc(deps, func(dep string) bool {
			return dep == playerPkg || strings.HasPrefix(dep, playerPkg+"/")
		})
		if hasPlayer != target.player {
			t.Errorf("%s (browser=%t): want embedded player=%t", target.pkg, target.browser, target.player)
		}
		for _, pkg := range deps {
			if strings.HasSuffix(pkg, "/internal/playerinstall") || target.browser && pkg == "amdl/internal/db" ||
				strings.HasPrefix(pkg, "github.com/tetratelabs/wazero") || !target.player && strings.HasPrefix(pkg, "github.com/tphakala/go-aac") {
				t.Errorf("%s (browser=%t) imports %s", target.pkg, target.browser, pkg)
			}
		}
	}
}

// TestPackageImportBoundaries enforces the layer rules across internal/:
//   - internal/ never imports a product under apps/.
//   - Leaf packages (appleurl, hookpreset, format, ids, buildinfo, sysproc, ext4)
//     do not import other internal packages.
//   - domain, events and client keep narrow internal dependency sets.
//   - db, jobs, media and demo stay isolated from higher layers they must not
//     couple to.
func TestPackageImportBoundaries(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-f", "{{.ImportPath}}\t{{join .Imports \" \"}}", "amdl/internal/...").Output()
	if err != nil {
		t.Fatalf("go list amdl/internal/...: %v", err)
	}

	imports := map[string][]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		pkg, raw, _ := strings.Cut(line, "\t")
		imports[pkg] = strings.Fields(raw)
	}
	if len(imports) < 15 {
		t.Fatalf("found only %d internal packages; go list output looks broken", len(imports))
	}

	// 1. No internal package may import any product under apps/.
	for pkg, imps := range imports {
		for _, imp := range imps {
			if strings.HasPrefix(imp, "amdl/apps/") {
				t.Errorf("%s imports product package %s; internal/ must never import apps/", pkg, imp)
			}
		}
	}

	// 2. Allowlist rules: packages whose internal/* imports are strictly bounded.
	allowedInternal := map[string][]string{
		"amdl/internal/appleurl":   nil,
		"amdl/internal/hookpreset": nil,
		"amdl/internal/outputrule": {"amdl/internal/buildinfo", "amdl/internal/pathformat"},
		"amdl/internal/format":     nil,
		"amdl/internal/ids":        nil,
		"amdl/internal/buildinfo":  nil,
		"amdl/internal/sysproc":    nil,
		"amdl/internal/ext4":       nil,
		"amdl/internal/fontpack":   nil,
		"amdl/internal/themes":     nil,
		"amdl/internal/drm":        {"amdl/internal/appleurl", "amdl/internal/sysproc"},
		"amdl/internal/playerrpc":  nil,
		"amdl/internal/mvstream":   {"amdl/internal/playerrpc"},
		"amdl/internal/domain":     {"amdl/internal/config"},
		"amdl/internal/events":     {"amdl/internal/domain"},
		"amdl/internal/client":     {"amdl/internal/config", "amdl/internal/domain", "amdl/internal/drm", "amdl/internal/fontpack", "amdl/internal/outputrule", "amdl/internal/playerrpc", "amdl/internal/themes"},
	}
	for pkg, allow := range allowedInternal {
		imps, ok := imports[pkg]
		if !ok {
			t.Errorf("expected package %s not found in ./internal/...", pkg)
			continue
		}
		for _, imp := range imps {
			if strings.HasPrefix(imp, "amdl/internal/") && !slices.Contains(allow, imp) {
				t.Errorf("%s imports %s; allowed internal imports are %v", pkg, imp, allow)
			}
		}
	}

	// 3. Denylist rules: packages that must not depend on HTTP/higher layers.
	forbidden := map[string][]string{
		"amdl/internal/jobs":  {"net/http", "amdl/internal/api", "amdl/internal/server"},
		"amdl/internal/db":    {"amdl/internal/api", "amdl/internal/jobs", "amdl/internal/media", "amdl/internal/hooks", "amdl/internal/applemusic", "amdl/internal/wrapper", "amdl/internal/server"},
		"amdl/internal/media": {"amdl/internal/api", "amdl/internal/server"},
		"amdl/internal/demo":  {"amdl/internal/db", "amdl/internal/wrapper", "amdl/internal/applemusic", "amdl/internal/media", "amdl/internal/server"},
	}
	for pkg, deny := range forbidden {
		imps, ok := imports[pkg]
		if !ok {
			t.Errorf("expected package %s not found in ./internal/...", pkg)
			continue
		}
		for _, imp := range imps {
			if slices.Contains(deny, imp) {
				t.Errorf("%s imports forbidden package %s", pkg, imp)
			}
		}
	}
}
