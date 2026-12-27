//go:build !js && !race

package ui

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/region"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
)

// Exercise the same scene producers as the CLI. A scene ID alone can't
// distinguish a successful interaction from a capture of the previous screen.
func TestGPUVisualDiffLocalizedJourneys(t *testing.T) {
	testkit.RequireGPU(t)
	ui.TakeTurn(t)
	for _, lang := range locales.Supported {
		t.Run(lang, func(t *testing.T) {
			t.Setenv(gpuDiffLocaleEnv, lang)
			setTestLocale(t, lang)
			ids := []string{
				"settings-rule-editor-1280", "roundtrip-rule-editor-1048-to-1280",
				"upgrade-wizard-step3-1280", "upgrade-wizard-step5-1280",
				"catalog-album-download-modal-1280", "catalog-album-replace-1280", "mv-search-preview-1280",
				"queue-clear-modal-1280", "player-spatial-tuning-popover-1280",
				"home-links-1280", "home-links-hover-1280", "album-detail-track-rest-1280", "album-detail-track-hover-1280",
				"cloud-library-upload-1280", "cloud-library-transfer-catalog-1280", "cloud-library-transfer-mixed-1280", "cloud-library-uploaded-edit-1280",
			}
			filter := parseGPUDiffSceneFilter(strings.Join(append(slices.Clone(ids), "mobile"), ","))
			s := &gpuDiffSession{t: t, scale: 1, outDir: t.TempDir(), filter: filter, seenIDs: map[string]bool{}}
			s.run("dark")
			got := make(map[string]gpuDiffSceneRecord)
			for _, r := range s.records {
				got[r.ID] = r
				if len(r.Issues) > 0 {
					t.Errorf("%s: %v", r.ID, r.Issues)
				}
			}
			for _, id := range ids {
				if _, ok := got[id]; !ok {
					t.Errorf("missing scene %s", id)
				}
			}
			for id, label := range map[string]string{
				"upgrade-wizard-step3-1280":           locales.UpgradeFaststartTitle(),
				"cloud-library-transfer-catalog-1280": locales.CloudVerdictAllCatalog("5", "JP"),
				"cloud-library-transfer-mixed-1280":   locales.CloudAlacWarning(),
				"cloud-library-uploaded-edit-1280":    locales.CloudEditTitle(),
			} {
				if !slices.Contains(got[id].Texts, label) {
					t.Errorf("%s missing %q", id, label)
				}
			}
			has := func(id, role, name string) bool {
				return slices.ContainsFunc(got[id].Access, func(n gpuDiffAccessNode) bool { return n.Role == role && (name == "" || n.Name == name) })
			}
			// Both editors use the same paired number / count inputs. A slash
			// alone has no useful meaning when the field is announced in isolation.
			for _, id := range []string{"cloud-library-upload-1280", "cloud-library-uploaded-edit-1280"} {
				for _, field := range []string{locales.CloudFieldTrack(), locales.RuleTrackCount(), locales.CloudFieldDisc(), locales.RuleDiscCount()} {
					if !has(id, "textfield", field) {
						t.Errorf("%s missing input for %q", id, field)
					}
				}
			}
			if !has("catalog-album-download-modal-1280", "dialog", "") {
				t.Errorf("catalog-album-download-modal-1280 missing dialog")
			}
			if !has("catalog-album-replace-1280", "button", locales.ActionDownloadAgain()) ||
				!slices.Contains(got["catalog-album-replace-1280"].Texts, locales.DownloadSheetOverwriteMany(2)) {
				t.Error("album replacement must identify both saved tracks before confirmation")
			}
			if !has("mv-search-preview-1280", "button", locales.ActionDownload()) ||
				has("mv-search-preview-1280", "button", locales.ActionDelete()) {
				t.Error("video preview must offer download without a job deletion action")
			}
			if !has("queue-clear-modal-1280", "alertdialog", "") {
				t.Errorf("queue-clear-modal-1280 missing alertdialog")
			}
			if !has("player-spatial-tuning-popover-1280", "slider", locales.PlayerSpatialFocus()) {
				t.Error("spatial controls missing")
			}
			const editor = "settings-rule-editor-1280"
			rt := got["roundtrip-rule-editor-1048-to-1280"]
			if rt.ParityPeer != editor || !has(editor, "textfield", locales.RuleName()) || !slices.Equal(rt.Access, got[editor].Access) {
				t.Error("custom rule editor did not survive resize")
			}
			picture := func(name string) []byte {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(s.outDir, got[name+"-1280"].PNG))
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			if !t.Failed() {
				for rest, hover := range map[string]string{"home-links": "home-links-hover", "album-detail-track-rest": "album-detail-track-hover"} {
					if bytes.Equal(picture(rest), picture(hover)) {
						t.Errorf("%s captured the resting image", hover)
					}
				}
			}
			mobileIDs := []string{
				"mobile-home-390", "mobile-nav-queue-390", "mobile-nav-library-390", "mobile-nav-settings-390",
				"player-mobile-bar-390", "mobile-player-lyric-options-390", "mobile-player-portrait-600",
				"mobile-player-mv-deck-390", "mobile-player-mv-queue-390", "mobile-player-mv-more-codecs-360",
				"mobile-recognize-idle-390", "mobile-recognize-result-390",
				"tablet-home-768", "tablet-drawer-open-768",
				"mobile-player-portrait-390", "mobile-player-lyrics-390", "mobile-player-queue-390", "mobile-player-spatial-390",
				"mobile-settings-index-390", "mobile-settings-account-390", "mobile-keyboard-inset-390",
			}
			mobileCount := 0
			for _, r := range s.records {
				if r.Group != "mobile" {
					continue
				}
				mobileCount++
				if info, err := os.Stat(filepath.Join(s.outDir, r.PNG)); err != nil || info.Size() == 0 {
					t.Errorf("mobile scene %s missing rendered PNG: %v", r.ID, err)
				}
			}
			for _, id := range mobileIDs {
				if r, ok := got[id]; !ok || r.Group != "mobile" {
					t.Errorf("missing mobile scene %s", id)
				}
			}
			if mobileCount < len(mobileIDs) {
				t.Errorf("mobile scenes captured = %d, want at least %d", mobileCount, len(mobileIDs))
			}
		})
	}
}

// Listing exercises the actual routes without requiring a graphics device.
// A newly translated label must not make a tab or action disappear.
func TestGPUDiffInventory(t *testing.T) {
	ui.TakeTurn(t)
	var canonical []string
	for _, lang := range locales.Supported {
		t.Run(lang, func(t *testing.T) {
			t.Setenv(gpuDiffLocaleEnv, lang)
			setTestLocale(t, lang)
			s := &gpuDiffSession{t: t, scale: 1, listing: true, seenIDs: map[string]bool{}}
			s.run("dark")
			var ids []string
			for _, r := range s.records {
				ids = append(ids, r.ID)
				if len(r.Issues) > 0 {
					t.Errorf("%s (%s): unexpected issues: %+v", r.ID, lang, r.Issues)
				}
			}
			slices.Sort(ids)
			if len(ids) == 0 {
				t.Fatal("inventory is empty")
			}
			if canonical == nil {
				canonical = ids
			} else if !slices.Equal(ids, canonical) {
				for _, id := range canonical {
					if !s.seenIDs[id] {
						t.Errorf("missing %s", id)
					}
				}
				for _, id := range ids {
					if !slices.Contains(canonical, id) {
						t.Errorf("unexpected %s", id)
					}
				}
			}
		})
	}
}

func TestGPUDiffFilteredInventory(t *testing.T) {
	ui.TakeTurn(t)
	const id = "roundtrip-rule-editor-1048-to-1280"
	filter := parseGPUDiffSceneFilter(id + "-light,not-a-scene")
	s := &gpuDiffSession{t: t, scale: 1, listing: true, seenIDs: map[string]bool{}, filter: filter, themeSuffix: "-light"}
	s.run("light")
	if len(s.records) != 2 || !s.seenIDs[id+"-light"] || !s.seenIDs["settings-rule-editor-1280-light"] {
		t.Errorf("unexpected roundtrip or missing comparison: %v", s.seenIDs)
	}
	if missing := unmatchedGPUDiffFilters(filter, s.records); !slices.Equal(missing, []string{"not-a-scene"}) {
		t.Errorf("unmatched selectors: %v", missing)
	}
}

func TestGPUDiffSessionLocaleCleanup(t *testing.T) {
	ui.TakeTurn(t)
	t.Run("gpu-diff-session-cleans-tester-override", func(t *testing.T) {
		t.Setenv(gpuDiffLocaleEnv, "ja")
		s := &gpuDiffSession{t: t, scale: 1, listing: true, filter: parseGPUDiffSceneFilter("home-idle-1280"), seenIDs: map[string]bool{}}
		s.run("dark")
		if got := locales.Current(); got != "ja" {
			t.Fatalf("inside gpuDiffSession locales.Current() = %q, want ja", got)
		}
	})
	t.Run("subsequent-test-after-gpu-diff-session", func(t *testing.T) {
		t.Setenv("MYGO_LOCALE", "zh-Hans")
		if got := locales.Current(); got != "zh-Hans" {
			t.Fatalf("leaked locale override after gpuDiffSession cleanup: got %q, want zh-Hans", got)
		}
		if got := region.Name("jp"); got == "Japan" || got == "" {
			t.Fatalf("zh-Hans region.Name(jp) = %q, want localized Chinese name", got)
		}
	})
}
