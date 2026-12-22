package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"amdl/configs"
)

// classOf puts a key it does not name in the file class, so a new key that
// nobody classified shows up here instead of silently becoming uneditable.
func TestFileClassIsTheTwoInstallKeys(t *testing.T) {
	t.Parallel()
	var file []string
	for _, field := range configFields() {
		if classOf(field.key) == classFile {
			file = append(file, field.key)
		}
	}
	if want := []string{"server.listen", "database.path"}; !reflect.DeepEqual(file, want) {
		t.Fatalf("file-class keys = %v, want %v", file, want)
	}
}

func TestRuntimeLockedChangesNamesOnlyFileKeys(t *testing.T) {
	t.Parallel()
	base := Default()
	if got := RuntimeLockedChanges(base, base); len(got) != 0 {
		t.Fatalf("no-op change reported locked fields: %v", got)
	}
	updated := base
	updated.Download.QualityPriority = []string{"aac"}
	updated.Catalog.DefaultStorefront = "jp"
	updated.Logging.Console = false
	updated.Catalog.Language = "en-US"
	updated.Download.MaxRunningJobs = 5
	if got := RuntimeLockedChanges(base, updated); len(got) != 0 {
		t.Fatalf("runtime and restart changes reported as locked: %v", got)
	}
	updated = base
	updated.Server.Listen = "0.0.0.0:9999"
	updated.Database.Path = "/db"
	want := []string{"server.listen", "database.path"}
	if got := RuntimeLockedChanges(base, updated); !reflect.DeepEqual(got, want) {
		t.Fatalf("locked changes = %v, want %v", got, want)
	}
}

func TestMutableViewHasRuntimeAndRestartKeys(t *testing.T) {
	t.Parallel()
	view, err := MutableView(Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := view["server"]; ok {
		t.Fatalf("view has the server section: %v", view["server"])
	}
	if _, ok := view["database"]; ok {
		t.Fatal("view has the database section")
	}
	if _, ok := view["tools"]; ok {
		t.Fatal("view has the tools section")
	}
	wrapperView, ok := view["wrapper"].(map[string]any)
	if !ok || wrapperView["address"] != "" || wrapperView["enabled"] != true || len(wrapperView) != 4 {
		t.Fatalf("wrapper section = %v", view["wrapper"])
	}
	download, _ := view["download"].(map[string]any)
	if download["max_running_jobs"] != Default().Download.MaxRunningJobs || download["check_integrity"] != true {
		t.Fatalf("download section = %v", view["download"])
	}
	catalog, _ := view["catalog"].(map[string]any)
	if catalog["default_storefront"] != "cn" || catalog["language"] != "" || catalog["proxy"] != "" || catalog["content_rating_preference"] != "both" || len(catalog) != 8 {
		t.Fatalf("catalog section = %v", view["catalog"])
	}
	logging, _ := view["logging"].(map[string]any)
	if len(logging) != 4 {
		t.Fatalf("logging section = %v", view["logging"])
	}
}

// The reported gap: a restart key saved through the API is written to the
// file, stays out of the running snapshot, is reported as pending, and is
// what the next start loads.
func TestStoreSavesRestartKeysForTheNextStart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFullConfig(t, path, Default())
	live, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	store := NewFileStore(live, path)
	saved, err := store.UpdateAndSave(func(current Config) (Config, error) {
		current.Catalog.Language = "en-US"
		current.Download.MaxRunningJobs = 5
		current.Catalog.DefaultStorefront = "jp"
		return current, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := store.Get(); got.Catalog.Language != live.Catalog.Language || got.Download.MaxRunningJobs != live.Download.MaxRunningJobs {
		t.Fatalf("restart keys became live: %q, %d", got.Catalog.Language, got.Download.MaxRunningJobs)
	}
	if got := store.Get().Catalog.DefaultStorefront; got != "jp" {
		t.Fatalf("default_storefront = %q, want jp at once", got)
	}
	want := []string{"catalog.language", "download.max_running_jobs"}
	if got := store.PendingRestart(saved); !reflect.DeepEqual(got, want) {
		t.Fatalf("PendingRestart(saved) = %v, want %v", got, want)
	}
	if got := store.PendingRestart(store.Saved()); !reflect.DeepEqual(got, want) {
		t.Fatalf("PendingRestart(Saved()) = %v, want %v", got, want)
	}
	// A second save merges onto the saved values instead of the running ones.
	saved, err = store.UpdateAndSave(func(current Config) (Config, error) {
		current.Logging.BufferSize = 100
		return current, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.Catalog.Language != "en-US" {
		t.Fatalf("second save reverted catalog.language to %q", saved.Catalog.Language)
	}
	next, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if next.Catalog.Language != "en-US" || next.Download.MaxRunningJobs != 5 || next.Logging.BufferSize != 100 {
		t.Fatalf("next start loads %q, %d, %d", next.Catalog.Language, next.Download.MaxRunningJobs, next.Logging.BufferSize)
	}
	if got := NewFileStore(next, path); len(got.PendingRestart(got.Saved())) != 0 {
		t.Fatalf("after a restart pending = %v", got.PendingRestart(got.Saved()))
	}
}

// A hand edit of a file-only key is pending too; a runtime hand edit is not
// (it applies on reload).
func TestSavedReportsHandEditsWaitingForARestart(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	live := Default()
	edited := live
	edited.Server.Listen = "0.0.0.0:18080"
	edited.Download.CoverFormat = "png"
	writeFullConfig(t, path, edited)
	store := NewFileStore(live, path)
	saved := store.Saved()
	if saved.Download.CoverFormat != live.Download.CoverFormat {
		t.Fatalf("Saved took the runtime hand edit %q", saved.Download.CoverFormat)
	}
	if got := store.PendingRestart(saved); !slices.Equal(got, []string{"server.listen"}) {
		t.Fatalf("pending = %v, want server.listen", got)
	}
	if err := os.WriteFile(path, []byte("download: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := store.PendingRestart(store.Saved()); len(got) != 0 {
		t.Fatalf("an unreadable file reported pending %v", got)
	}
}

func TestEnsureFileWritesSeedsIntoTheExample(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	seeds := []Seed{{"server.listen", ":18080"}, {"catalog.language", "en-US"}}
	b, err := EnsureFile(path, configs.Example, seeds...)
	if err != nil || !b.Created {
		t.Fatalf("EnsureFile = %+v, %v", b, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	example := string(configs.Example)
	if strings.Count(string(raw), "\n") != strings.Count(example, "\n") || !strings.Contains(string(raw), `  listen: ":18080"`) {
		t.Fatalf("seeded file changed more than the seeded lines:\n%s", raw)
	}
	if !strings.HasPrefix(string(raw), "# AMDL configuration reference.") {
		t.Fatal("seeded file lost the example's comments")
	}
	cfg, err := Load(path)
	if err != nil || cfg.Server.Listen != ":18080" || cfg.Catalog.Language != "en-US" {
		t.Fatalf("seeded config = %q %q, %v", cfg.Server.Listen, cfg.Catalog.Language, err)
	}
	// The file exists now: a seed no longer applies, and a differing one is
	// reported.
	b, err = EnsureFile(path, configs.Example, Seed{"server.listen", ":18080"}, Seed{"catalog.language", "ja-JP"})
	if err != nil || b.Created || len(b.Repaired) != 0 || len(b.Kept) != 1 || b.Kept[0].Key != "catalog.language" {
		t.Fatalf("second EnsureFile = %+v, %v", b, err)
	}
	if after, _ := os.ReadFile(path); string(after) != string(raw) {
		t.Fatal("an existing file was rewritten")
	}

	// CRLF line endings (as checked out on Windows) must seed in place without
	// duplicating sections.
	crlfPath := filepath.Join(t.TempDir(), "config-crlf.yaml")
	crlfExample := []byte(strings.ReplaceAll(string(configs.Example), "\n", "\r\n"))
	if _, err := EnsureFile(crlfPath, crlfExample, Seed{"server.listen", ":18080"}, Seed{"simulate.enabled", "true"}); err != nil {
		t.Fatalf("EnsureFile(CRLF): %v", err)
	}
	cfgCRLF, err := Load(crlfPath)
	if err != nil || cfgCRLF.Server.Listen != ":18080" || !cfgCRLF.Simulate.Enabled {
		t.Fatalf("EnsureFile(CRLF) loaded = (%q, %v), err = %v", cfgCRLF.Server.Listen, cfgCRLF.Simulate.Enabled, err)
	}
}

// An install from before 2.0's container image kept server.listen on
// loopback and listened on :18080 only through AMDL_SERVER_LISTEN; a
// server.listen seed rewrites it once, keeping the file's other lines.
func TestEnsureFileRepairsLoopbackListen(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"example layout": "# kept\nserver:\n  # kept too\n  listen: \"127.0.0.1:18080\"\nlogging:\n  level: \"debug\"\n",
		"managed layout": "# Managed\nserver:\n    listen: localhost:18080\nlogging:\n    level: debug\n",
		"no server key":  "logging:\n  level: \"debug\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, body)
			b, err := EnsureFile(path, configs.Example, Seed{"server.listen", ":18080"})
			if err != nil || b.Created || len(b.Repaired) != 1 || b.Repaired[0].Seed != ":18080" {
				t.Fatalf("EnsureFile = %+v, %v", b, err)
			}
			cfg, err := Load(path)
			if err != nil || cfg.Server.Listen != ":18080" || cfg.Logging.Level != "debug" {
				t.Fatalf("repaired config = %q %q, %v", cfg.Server.Listen, cfg.Logging.Level, err)
			}
			raw, _ := os.ReadFile(path)
			if strings.HasPrefix(body, "#") && !strings.HasPrefix(string(raw), body[:strings.Index(body, "\n")]) {
				t.Fatalf("repair dropped the comments:\n%s", raw)
			}
			again, err := EnsureFile(path, configs.Example, Seed{"server.listen", ":18080"})
			if err != nil || len(again.Repaired) != 0 || len(again.Kept) != 0 {
				t.Fatalf("second start = %+v, %v; want nothing to do", again, err)
			}
		})
	}
	// A listen address that is not loopback is the operator's choice.
	path := writeConfig(t, "server:\n  listen: \"0.0.0.0:9000\"\n")
	b, err := EnsureFile(path, configs.Example, Seed{"server.listen", ":18080"})
	if err != nil || len(b.Repaired) != 0 || len(b.Kept) != 1 {
		t.Fatalf("EnsureFile = %+v, %v; want the address kept and reported", b, err)
	}
}

func TestParseSeed(t *testing.T) {
	t.Parallel()
	if s, err := ParseSeed("catalog.language=en-US"); err != nil || s != (Seed{"catalog.language", "en-US"}) {
		t.Fatalf("ParseSeed = %+v, %v", s, err)
	}
	for _, bad := range []string{"nokey", "=x", "server.port=1", "download.quality_priority=[alac]"} {
		if _, err := ParseSeed(bad); err == nil {
			t.Errorf("ParseSeed(%q) accepted it", bad)
		}
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if _, err := EnsureFile(path, configs.Example, Seed{"download.max_running_jobs", "99"}); err == nil {
		t.Fatal("a seed that does not validate created a file")
	}
}

// A missing key goes in at the indent of its section's own keys, even when
// the section ends in a list item or a nested map, which sit deeper.
func TestSetLeafInsertsAtTheSectionsOwnIndent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ in, leaf, want string }{
		"last line is a list item": {
			"download:\n  quality_priority:\n    - alac\n    - aac\nlogging:\n  level: debug\n",
			"max_running_jobs",
			"download:\n  max_running_jobs: 3\n  quality_priority:\n    - alac\n    - aac\nlogging:\n  level: debug\n",
		},
		"last line is a nested map": {
			"extra:\n  first: 1\n  nested:\n      deep: 2\nnext:\n  a: 1\n",
			"leaf",
			"extra:\n  leaf: 3\n  first: 1\n  nested:\n      deep: 2\nnext:\n  a: 1\n",
		},
		"four-space section": {
			"extra:\n    first: 1\n    list:\n      - x\n",
			"leaf",
			"extra:\n    leaf: 3\n    first: 1\n    list:\n      - x\n",
		},
		"nested key of the same name is not the leaf": {
			"extra:\n  nested:\n    leaf: 9\n",
			"leaf",
			"extra:\n  leaf: 3\n  nested:\n    leaf: 9\n",
		},
		"existing leaf is replaced after a nested map": {
			"extra:\n  nested:\n      deep: 2\n  leaf: 1\nnext:\n  a: 1\n",
			"leaf",
			"extra:\n  nested:\n      deep: 2\n  leaf: 3\nnext:\n  a: 1\n",
		},
		"empty section": {"extra:\nnext:\n  a: 1\n", "leaf", "extra:\n  leaf: 3\nnext:\n  a: 1\n"},
	} {
		t.Run(name, func(t *testing.T) {
			section := "extra"
			if strings.HasPrefix(tc.in, "download:") {
				section = "download"
			}
			got := strings.Join(setLeaf(strings.Split(tc.in, "\n"), section, tc.leaf, "3"), "\n")
			if got != tc.want {
				t.Fatalf("setLeaf =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// EnsureFile seeds a key into a section whose last line is a list item and
// still gets a file that loads.
func TestEnsureFileSeedsIntoASectionEndingInAList(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.yaml")
	example := []byte("download:\n  quality_priority:\n    - alac\n    - aac\n")
	if _, err := EnsureFile(path, example, Seed{"download.max_running_jobs", "3"}); err != nil {
		t.Fatalf("EnsureFile: %v", err)
	}
	cfg, err := Load(path)
	if err != nil || cfg.Download.MaxRunningJobs != 3 || len(cfg.Download.QualityPriority) != 2 {
		t.Fatalf("seeded config = %+v, %v", cfg.Download, err)
	}
}
