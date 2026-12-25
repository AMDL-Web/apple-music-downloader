package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
)

func seedDamagedJobItem(t *testing.T, deps Deps, jobID, albumID, itemID, songID, path string, size int64) (domain.Job, domain.JobItem) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	dmg := &domain.ALACDamage{
		PatchedPackets:      1,
		DamagedEscapeFrames: 1,
		FrameIndices:        []int{1},
		SamplesPerFrame:     4096,
	}
	if _, err := deps.Store.AddAlbum(ctx, db.AlbumAdd{
		ID:      albumID,
		SongIDs: []string{songID},
		Source:  domain.SourceManual,
		Now:     now,
	}); err != nil {
		t.Fatalf("AddAlbum(%s): %v", albumID, err)
	}
	job := domain.Job{
		ID:             jobID,
		Input:          "https://music.apple.com/jp/album/" + albumID,
		Type:           "album",
		Storefront:     "jp",
		Title:          "Album " + albumID,
		Status:         domain.JobCompleted,
		TotalItems:     1,
		CompletedItems: 1,
		ResourceKind:   domain.ResourceAlbum,
		ResourceID:     albumID,
		CreatedAt:      now,
		UpdatedAt:      now,
		FinishedAt:     &now,
	}
	if err := deps.Store.CreateJob(ctx, job); err != nil {
		t.Fatalf("CreateJob(%s): %v", jobID, err)
	}
	item := domain.JobItem{
		ID:         itemID,
		JobID:      jobID,
		Index:      1,
		AdamID:     songID,
		Title:      "Track " + songID,
		Status:     domain.ItemCompleted,
		Codec:      "alac",
		BitDepth:   16,
		SampleRate: 44100,
		FileSize:   size,
		OutputPath: path,
		Slot:       domain.SlotMain,
		OwnerKind:  domain.ResourceAlbum,
		OwnerID:    albumID,
		ALACDamage: dmg.Clone(),
	}
	if err := deps.Store.CreateItems(ctx, []domain.JobItem{item}); err != nil {
		t.Fatalf("CreateItems(%s): %v", itemID, err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: albumID, SongID: songID, Slot: domain.SlotMain}
	if err := deps.Store.MarkFileDone(ctx, key, db.FileOutcome{
		Codec:      "alac",
		BitDepth:   16,
		SampleRate: 44100,
		FileSize:   size,
		Path:       path,
		ALACDamage: dmg.Clone(),
		Now:        now,
	}); err != nil {
		t.Fatalf("MarkFileDone(%s): %v", songID, err)
	}
	return job, item
}

// TestExecHookJSONL_Held_DamagedClearRefused verifies that AMDL refuses to clear
// alac_damage when the file on disk still fails ALAC integrity verification.
func TestExecHookJSONL_Held_DamagedClearRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh helper script")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	deps := fillDeps(t, Deps{})

	damagedBytes := makeAcceptanceALACMP4(t, true)
	trackPath := filepath.Join(root, "still_broken.m4a")
	if err := os.WriteFile(trackPath, damagedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(root, "lie_hook.sh")
	script := `#!/bin/sh
cat >/dev/null
printf '{"type":"result","summary":"claimed clear","file_updates":[{"item_id":"item_broken","reprobe":true,"alac_damage":"clear"}]}\n'
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := hooks.ParseConfig([]byte(fmt.Sprintf(`
enabled: true
entries:
  - name: "liar-repair"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    command: %q
`, scriptPath)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	d := hooks.NewDispatcher(cfg, deps.Manager.Event, quietLogger)
	deps.Manager.SetHooks(d)

	job, item := seedDamagedJobItem(t, deps, "job_lie_1", "alb_lie", "item_broken", "song_lie", trackPath, int64(len(damagedBytes)))
	d.DispatchRun("job_finished", job, []domain.JobItem{item}, hooks.RunContext{
		Resource: &hooks.ResourcePayload{Kind: "album", ID: "alb_lie"},
	})
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	gotFile, err := deps.Store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_lie", SongID: "song_lie", Slot: domain.SlotMain})
	if err != nil {
		t.Fatal(err)
	}
	if gotFile.ALACDamage == nil {
		t.Fatal("AMDL cleared files.alac_damage even though disk file still fails ALAC verification!")
	}
	items, err := deps.Store.ListItems(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].ALACDamage == nil {
		t.Fatalf("AMDL cleared run_items.alac_damage for still-corrupt file: %+v", items)
	}
	evs, _ := deps.Store.ListEventsAfterLimit(ctx, job.ID, 0, 200)
	var sawWarn bool
	for _, ev := range evs {
		if string(ev.Type) == "hook_notice" && strings.Contains(string(ev.Payload), `"warn"`) {
			sawWarn = true
		}
	}
	if !sawWarn {
		t.Fatalf("expected a warn hook_notice explaining refused alac_damage clear, got events: %+v", evs)
	}
}

// TestExecHookJSONL_Held_NonZeroExitDoesNotApplyUpdates verifies that a hook
// emitting a valid result line and then exiting non-zero records hook_failed
// and NEVER applies file_updates or clears alac_damage.
func TestExecHookJSONL_Held_NonZeroExitDoesNotApplyUpdates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh helper script")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	deps := fillDeps(t, Deps{})

	cleanBytes := makeAcceptanceALACMP4(t, false)
	trackPath := filepath.Join(root, "track.m4a")
	if err := os.WriteFile(trackPath, cleanBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(root, "fail_after_result.sh")
	script := `#!/bin/sh
cat >/dev/null
printf '{"type":"result","summary":"should not apply","file_updates":[{"item_id":"item_fail","reprobe":true,"alac_damage":"clear"}]}\n'
echo "boom" >&2
exit 1
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := hooks.ParseConfig([]byte(fmt.Sprintf(`
enabled: true
entries:
  - name: "fail-hook"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    command: %q
`, scriptPath)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	d := hooks.NewDispatcher(cfg, deps.Manager.Event, quietLogger)
	deps.Manager.SetHooks(d)

	job, item := seedDamagedJobItem(t, deps, "job_fail_1", "alb_fail", "item_fail", "song_fail", trackPath, 99)
	d.DispatchRun("job_finished", job, []domain.JobItem{item}, hooks.RunContext{
		Resource: &hooks.ResourcePayload{Kind: "album", ID: "alb_fail"},
	})
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	gotFile, err := deps.Store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_fail", SongID: "song_fail", Slot: domain.SlotMain})
	if err != nil {
		t.Fatal(err)
	}
	if gotFile.ALACDamage == nil {
		t.Fatal("non-zero exit hook unexpectedly cleared alac_damage")
	}
	if gotFile.FileSize != 99 {
		t.Fatalf("non-zero exit hook mutated file_size to %d, want untouched 99", gotFile.FileSize)
	}
}

// TestExecHookJSONL_Held_ScopeIsolationAndReprobeTruth verifies:
//   - hook cannot update an item_id belonging to another job
//   - fake audio specs (bit_depth/sample_rate/file_size) in JSON are ignored in favor of disk reprobe
//   - moving to a new existing path updates output_path, while a non-existent path is rejected
func TestExecHookJSONL_Held_ScopeIsolationAndReprobeTruth(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh helper script")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	deps := fillDeps(t, Deps{})

	cleanBytes := makeAcceptanceALACMP4(t, false)
	ownOrig := filepath.Join(root, "own_orig.m4a")
	ownMoved := filepath.Join(root, "own_moved.m4a")
	otherPath := filepath.Join(root, "other.m4a")
	if err := os.WriteFile(ownOrig, cleanBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(otherPath, cleanBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(root, "scope_hook.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
mv %q %q
printf '{"type":"result","summary":"scope test","file_updates":[{"item_id":"item_other","reprobe":true,"alac_damage":"clear"},{"item_id":"item_own","path":%q,"reprobe":true,"alac_damage":"clear","bit_depth":99,"sample_rate":999999,"file_size":1}]}\n'
`, ownOrig, ownMoved, ownMoved)
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg, err := hooks.ParseConfig([]byte(fmt.Sprintf(`
enabled: true
entries:
  - name: "scope-hook"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    command: %q
`, scriptPath)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	d := hooks.NewDispatcher(cfg, deps.Manager.Event, quietLogger)
	deps.Manager.SetHooks(d)

	jobOwn, itemOwn := seedDamagedJobItem(t, deps, "job_own", "alb_own", "item_own", "song_own", ownOrig, 10)
	_, _ = seedDamagedJobItem(t, deps, "job_other", "alb_other", "item_other", "song_other", otherPath, 20)

	d.DispatchRun("job_finished", jobOwn, []domain.JobItem{itemOwn}, hooks.RunContext{
		Resource: &hooks.ResourcePayload{Kind: "album", ID: "alb_own"},
	})
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	// Other job's file MUST remain completely untouched.
	otherFile, err := deps.Store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_other", SongID: "song_other", Slot: domain.SlotMain})
	if err != nil {
		t.Fatal(err)
	}
	if otherFile.ALACDamage == nil || otherFile.FileSize != 20 {
		t.Fatalf("cross-job item was mutated: %+v", otherFile)
	}

	// Own job's file MUST reflect moved path + real disk-probed values (NOT fake 99/999999/1).
	ownFile, err := deps.Store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_own", SongID: "song_own", Slot: domain.SlotMain})
	if err != nil {
		t.Fatal(err)
	}
	if ownFile.ALACDamage != nil {
		t.Fatalf("ownFile ALACDamage not cleared: %+v", ownFile.ALACDamage)
	}
	if ownFile.Path != ownMoved {
		t.Fatalf("ownFile.Path = %q, want %q", ownFile.Path, ownMoved)
	}
	if ownFile.FileSize != int64(len(cleanBytes)) || ownFile.BitDepth != 16 || ownFile.SampleRate != 44100 {
		t.Fatalf("ownFile probed specs wrong (size=%d bits=%d rate=%d), want (%d, 16, 44100)", ownFile.FileSize, ownFile.BitDepth, ownFile.SampleRate, len(cleanBytes))
	}
}

// TestExecHookJSONL_Held_TwoConcurrentActiveRuns verifies that two concurrent
// exec hooks both appear in GET /api/v1/hooks active_runs and both disappear
// cleanly upon completion.
func TestExecHookJSONL_Held_TwoConcurrentActiveRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX sh helper script")
	}
	t.Parallel()

	ctx := context.Background()
	root := t.TempDir()
	deps := fillDeps(t, Deps{})

	readyA := filepath.Join(root, "a.ready")
	readyB := filepath.Join(root, "b.ready")
	goFile := filepath.Join(root, "go")

	makeScript := func(name, ready, msg string) string {
		p := filepath.Join(root, name+".sh")
		s := fmt.Sprintf(`#!/bin/sh
cat >/dev/null
printf '{"type":"progress","current":1,"total":3,"message":%q}\n'
touch %q
i=0
while [ ! -f %q ] && [ "$i" -lt 250 ]; do
  sleep 0.02
  i=$((i+1))
done
printf '{"type":"result","summary":%q}\n'
`, msg, ready, goFile, name+" done")
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	sA := makeScript("hook-a", readyA, "step A")
	sB := makeScript("hook-b", readyB, "step B")

	cfg, err := hooks.ParseConfig([]byte(fmt.Sprintf(`
enabled: true
entries:
  - name: "hook-a"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    command: %q
  - name: "hook-b"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    command: %q
`, sA, sB)))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	d := hooks.NewDispatcher(cfg, deps.Manager.Event, quietLogger)
	ed := hooks.NewEditor(testDBHooksStore{s: deps.Store}, cfg.Entries, d)
	deps.Hooks = ed
	deps.Manager.SetHooks(d)
	h := newServer(t, deps).Routes()

	now := time.Now().UTC().Truncate(time.Second)
	job := domain.Job{ID: "job_conc_1", Type: "album", Status: domain.JobCompleted, CompletedItems: 1, CreatedAt: now, UpdatedAt: now, FinishedAt: &now}
	_ = deps.Store.CreateJob(ctx, job)
	d.Dispatch("job_finished", job, nil)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, errA := os.Stat(readyA)
		_, errB := os.Stat(readyB)
		if errA == nil && errB == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	var sawBoth bool
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rec := requestJSON(t, h, http.MethodGet, "/api/v1/hooks", "")
		var listing struct {
			ActiveRuns []struct {
				Hook string `json:"hook"`
			} `json:"active_runs"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &listing)
		if len(listing.ActiveRuns) == 2 {
			sawBoth = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := os.WriteFile(goFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := d.Wait(waitCtx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !sawBoth {
		t.Fatal("expected 2 concurrent active_runs in GET /api/v1/hooks")
	}
	recAfter := requestJSON(t, h, http.MethodGet, "/api/v1/hooks", "")
	var after struct {
		ActiveRuns []any `json:"active_runs"`
	}
	_ = json.Unmarshal(recAfter.Body.Bytes(), &after)
	if len(after.ActiveRuns) != 0 {
		t.Fatalf("active_runs not empty after both completed: %s", recAfter.Body.String())
	}
}
