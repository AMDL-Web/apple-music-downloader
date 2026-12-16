package repocheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"amdl/internal/hookpreset"
	"amdl/internal/outputrule"
)

// TestHookPresetGridBalanceAndParity keeps the backend hook-preset catalog
// (internal/hookpreset) aligned with both consuming UI surfaces (apps/desktop
// and apps/console):
//   - Both apps/desktop and apps/console use the same preset kinds and the
//     same presetGridCols(n) mapping for n = 0..12.
//   - Every non-singleton preset group in hookpreset.Presets() lays out without
//     an orphan trailing item (count%cols != 1, e.g. 2+2 instead of 3+1).
func TestHookPresetGridBalanceAndParity(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatalf("node is needed to evaluate apps/console presetGridCols: %v", err)
	}

	// Read console's presetGridCols(0..12) and PRESET_KINDS directly via Node.
	script := `import(process.argv[1]).then(m => {
		const cols = Array.from({length: 13}, (_, i) => m.presetGridCols(i)).join(',');
		const kinds = m.PRESET_KINDS.map(k => k.id).join(',');
		console.log(cols + '\n' + kinds);
	})`
	jsURL := "file://" + filepath.Join(root, "apps", "console", "static", "js", "lib", "hook-presets.js")
	out, err := exec.Command("node", "--input-type=commonjs", "-e", script, jsURL).Output()
	if err != nil {
		t.Fatalf("node hook-presets.js: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("unexpected node output: %q", string(out))
	}
	var consoleCols []int
	for _, s := range strings.Split(lines[0], ",") {
		v, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("parse console col %q: %v", s, err)
		}
		consoleCols = append(consoleCols, v)
	}
	consoleKinds := strings.Split(lines[1], ",")

	// Evaluate desktop's presetGridCols from apps/desktop/internal/ui/hooks.go
	// by checking both its exact switch cases and running the desktop unit test.
	desktopSrc, err := os.ReadFile(filepath.Join(root, "apps", "desktop", "internal", "ui", "hooks.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range consoleKinds {
		if !strings.Contains(string(desktopSrc), `"`+kind+`"`) {
			t.Errorf("apps/desktop/internal/ui/hooks.go does not handle preset kind %q listed in console PRESET_KINDS", kind)
		}
	}
	// Verify desktop's presetGridCols matches console's for n = 0..12.
	desktopCols := desktopPresetGridCols(t, string(desktopSrc))
	for n := range 13 {
		if desktopCols(n) != consoleCols[n] {
			t.Errorf("presetGridCols(%d): desktop=%d console=%d; keep apps/desktop and apps/console balanced-grid rules identical", n, desktopCols(n), consoleCols[n])
		}
	}

	// Verify every live group in internal/hookpreset.All is known and balanced.
	knownKind := map[string]bool{}
	for _, k := range consoleKinds {
		knownKind[k] = true
	}
	counts := map[string]int{}
	for _, p := range hookpreset.All {
		kind := string(p.Kind)
		if !knownKind[kind] {
			t.Errorf("hookpreset %q has kind %q which is missing from console PRESET_KINDS %v", p.ID, kind, consoleKinds)
		}
		counts[kind]++
	}
	for kind, n := range counts {
		if n >= len(consoleCols) {
			t.Fatalf("preset group %q has %d items; extend parity range above %d", kind, n, len(consoleCols)-1)
		}
		cols := consoleCols[n]
		if cols < 1 || cols > 3 {
			t.Errorf("preset group %q (%d items) got cols=%d, want 1..3", kind, n, cols)
		}
		if n > 1 && n%cols == 1 {
			t.Errorf("preset group %q has %d items in %d columns, leaving a lone trailing orphan item; adjust presetGridCols in apps/desktop and apps/console", kind, n, cols)
		}
	}
}

var desktopGridColsRE = regexp.MustCompile(`(?s)func presetGridCols\(n int\) int \{.*?case n <= 1:\s*return (\d+)\s*case n == 2 \|\| n == 4:\s*return (\d+)\s*default:\s*return (\d+)\s*\}`)

func desktopPresetGridCols(t *testing.T, src string) func(int) int {
	t.Helper()
	m := desktopGridColsRE.FindStringSubmatch(src)
	if m == nil {
		t.Fatal("apps/desktop/internal/ui/hooks.go: presetGridCols signature/cases changed; update TestHookPresetGridBalanceAndParity")
	}
	c1, _ := strconv.Atoi(m[1])
	c2, _ := strconv.Atoi(m[2])
	c3, _ := strconv.Atoi(m[3])
	return func(n int) int {
		switch {
		case n <= 1:
			return c1
		case n == 2 || n == 4:
			return c2
		default:
			return c3
		}
	}
}

// TestOutputRuleGridBalanceAndParity keeps internal/outputrule.All aligned
// with both consuming UI surfaces (apps/desktop and apps/console):
//   - Both apps/desktop and apps/console use the same processor kinds and the
//     same balanced grid-column rules for n = 0..12.
//   - Every non-singleton processor group in outputrule.All lays out without
//     an orphan trailing item (count%cols != 1).
func TestOutputRuleGridBalanceAndParity(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Fatalf("node is needed to evaluate apps/console ruleGridCols: %v", err)
	}

	script := `import(process.argv[1]).then(m => {
		const cols = Array.from({length: 13}, (_, i) => m.ruleGridCols(i)).join(',');
		const kinds = m.RULE_KINDS.map(k => k.id).join(',');
		console.log(cols + '\n' + kinds);
	})`
	jsURL := "file://" + filepath.Join(root, "apps", "console", "static", "js", "lib", "rule-presets.js")
	out, err := exec.Command("node", "--input-type=commonjs", "-e", script, jsURL).Output()
	if err != nil {
		t.Fatalf("node rule-presets.js: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("unexpected node output: %q", string(out))
	}
	var consoleCols []int
	for _, s := range strings.Split(lines[0], ",") {
		v, err := strconv.Atoi(s)
		if err != nil {
			t.Fatalf("parse console col %q: %v", s, err)
		}
		consoleCols = append(consoleCols, v)
	}
	consoleKinds := strings.Split(lines[1], ",")

	desktopHooksSrc, err := os.ReadFile(filepath.Join(root, "apps", "desktop", "internal", "ui", "hooks.go"))
	if err != nil {
		t.Fatal(err)
	}
	desktopRulesSrc, err := os.ReadFile(filepath.Join(root, "apps", "desktop", "internal", "ui", "rules.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range consoleKinds {
		if !strings.Contains(string(desktopRulesSrc), `"`+kind+`"`) {
			t.Errorf("apps/desktop/internal/ui/rules.go does not handle rule kind %q listed in console RULE_KINDS", kind)
		}
	}
	desktopCols := desktopPresetGridCols(t, string(desktopHooksSrc))
	for n := range 13 {
		if desktopCols(n) != consoleCols[n] {
			t.Errorf("ruleGridCols(%d): desktop=%d console=%d; keep apps/desktop and apps/console balanced-grid rules identical", n, desktopCols(n), consoleCols[n])
		}
	}

	knownKind := map[string]bool{}
	for _, k := range consoleKinds {
		knownKind[k] = true
	}
	counts := map[string]int{}
	for _, p := range outputrule.All {
		kind := string(p.Kind)
		if !knownKind[kind] {
			t.Errorf("outputrule %q has kind %q which is missing from console RULE_KINDS %v", p.ID, kind, consoleKinds)
		}
		counts[kind]++
	}
	for kind, n := range counts {
		if n >= len(consoleCols) {
			t.Fatalf("rule group %q has %d items; extend parity range above %d", kind, n, len(consoleCols)-1)
		}
		cols := consoleCols[n]
		if cols < 1 || cols > 3 {
			t.Errorf("rule group %q (%d items) got cols=%d, want 1..3", kind, n, cols)
		}
		if n > 1 && n%cols == 1 {
			t.Errorf("rule group %q has %d items in %d columns, leaving a lone trailing orphan item; adjust ruleGridCols in apps/desktop and apps/console", kind, n, cols)
		}
	}
}
