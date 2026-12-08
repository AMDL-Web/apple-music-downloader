package progress

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/domain"
)

type etaVectorFile struct {
	Version int         `json:"version"`
	Vectors []etaVector `json:"vectors"`
}

type etaVector struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Steps       []etaVectorStep `json:"steps"`
}

type etaVectorStep struct {
	AtMS       int64            `json:"at_ms"`
	EvalAtMS   *int64           `json:"eval_at_ms"`
	SkipAdd    bool             `json:"skip_add"`
	Job        etaVectorJob     `json:"job"`
	ItemGroups []etaVectorGroup `json:"item_groups"`
	ExpectMS   float64          `json:"expect_ms"`
}

type etaVectorJob struct {
	Status         string   `json:"status"`
	TotalItems     int      `json:"total_items"`
	CompletedItems int      `json:"completed_items"`
	SkippedItems   int      `json:"skipped_items"`
	FailedItems    int      `json:"failed_items"`
	CancelledItems int      `json:"cancelled_items"`
	Progress       *float64 `json:"progress"`
}

type etaVectorGroup struct {
	Count    int     `json:"count"`
	Status   string  `json:"status"`
	Resolved bool    `json:"resolved"`
	Download float64 `json:"download"`
	Decrypt  float64 `json:"decrypt"`
	Remuxed  bool    `json:"remuxed"`
	Verified bool    `json:"verified"`
	Tagged   bool    `json:"tagged"`
	Saved    bool    `json:"saved"`
}

func expandVectorItems(groups []etaVectorGroup) []domain.JobItem {
	if len(groups) == 0 {
		return nil
	}
	var out []domain.JobItem
	idx := 1
	for _, g := range groups {
		for range g.Count {
			out = append(out, domain.JobItem{
				Index:  idx,
				Status: domain.ItemStatus(g.Status),
				Progress: domain.ItemProgress{
					Resolved: g.Resolved,
					Download: g.Download,
					Decrypt:  g.Decrypt,
					Remuxed:  g.Remuxed,
					Verified: g.Verified,
					Tagged:   g.Tagged,
					Saved:    g.Saved,
				},
			})
			idx++
		}
	}
	return out
}

// TestETASharedVectors runs the shared golden trajectory fixtures in
// testdata/eta_vectors.json that apps/console/jstest/speed.test.mjs also runs,
// ensuring Go (Desktop/CLI/TUI) and JS (Web Console) produce identical ETAs.
func TestETASharedVectors(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "eta_vectors.json"))
	if err != nil {
		t.Fatalf("read eta_vectors.json: %v", err)
	}
	var file etaVectorFile
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("parse eta_vectors.json: %v", err)
	}
	if len(file.Vectors) < 5 {
		t.Fatalf("expected at least 5 shared vectors, got %d", len(file.Vectors))
	}
	base := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	for _, vec := range file.Vectors {
		t.Run(vec.Name, func(t *testing.T) {
			t.Parallel()
			var r Rate
			for i, step := range vec.Steps {
				at := base.Add(time.Duration(step.AtMS) * time.Millisecond)
				if !step.SkipAdd {
					j := domain.Job{
						Status:         domain.JobStatus(step.Job.Status),
						TotalItems:     step.Job.TotalItems,
						CompletedItems: step.Job.CompletedItems,
						SkippedItems:   step.Job.SkippedItems,
						FailedItems:    step.Job.FailedItems,
						CancelledItems: step.Job.CancelledItems,
						Progress:       step.Job.Progress,
					}
					r.AddWork(at, JobWork(j, expandVectorItems(step.ItemGroups)))
				}
				evalAt := at
				if step.EvalAtMS != nil {
					evalAt = base.Add(time.Duration(*step.EvalAtMS) * time.Millisecond)
				}
				gotMS := float64(r.RemainingAt(evalAt)) / float64(time.Millisecond)
				if math.Abs(gotMS-step.ExpectMS) > 2.0 {
					t.Errorf("step %d (at=%dms eval=%dms): remaining = %.1fms, want %.1fms (±2ms)",
						i, step.AtMS, evalAt.Sub(base).Milliseconds(), gotMS, step.ExpectMS)
				}
			}
		})
	}
}
