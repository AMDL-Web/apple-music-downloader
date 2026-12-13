package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"

	"amdl/internal/upgrade"
)

type stubUpgradeTool struct {
	id string
}

func (t stubUpgradeTool) ID() string         { return t.id }
func (t stubUpgradeTool) MinVersion() string { return "2.5.0" }
func (t stubUpgradeTool) DefaultOptions() upgrade.Options {
	return upgrade.Options{Scope: upgrade.ScopeDB, PreserveModTime: upgrade.BoolPtr(true)}
}
func (t stubUpgradeTool) Probe(_ context.Context, opts upgrade.Options, _ func(upgrade.RunProgress)) (upgrade.ProbeSummary, error) {
	return upgrade.ProbeSummary{
		Scanned:        10,
		Actionable:     4,
		Compliant:      6,
		EstimatedBytes: 120 << 20,
		Scope:          opts.EffectiveScope(),
	}, nil
}
func (t stubUpgradeTool) Run(_ context.Context, _ upgrade.Options, _ func(upgrade.RunProgress)) (upgrade.RunSummary, error) {
	return upgrade.RunSummary{Migrated: 4, Skipped: 6, BytesWritten: 121 << 20}, nil
}

func TestUpgradesRoutesContract(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testUpgradesRoutesContract)
}

func testUpgradesRoutesContract(t *testing.T) {

	mgr := upgrade.NewManager(nil, nil, stubUpgradeTool{id: upgrade.ToolIDFaststartM4A})
	defer mgr.Close()
	h := newServer(t, Deps{Upgrades: mgr}).Routes()

	rec := requestJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /system/upgrades status = %d: %s", rec.Code, rec.Body.String())
	}
	var list upgradeListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 || list.Tools[0].ID != upgrade.ToolIDFaststartM4A {
		t.Fatalf("unexpected tools: %+v", list.Tools)
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+upgrade.ToolIDFaststartM4A+"/scan", `{"scope":"db"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST scan status = %d: %s", rec.Code, rec.Body.String())
	}

	synctest.Wait()
	rec = requestJSON(t, h, http.MethodGet, "/api/v1/system/upgrades", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after scan status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tools) != 1 {
		t.Fatalf("tools after scan = %+v", list.Tools)
	}
	if list.Tools[0].Probe == nil || list.Tools[0].Probe.Actionable != 4 {
		t.Fatalf("unexpected probe result: %+v", list.Tools[0].Probe)
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/"+upgrade.ToolIDFaststartM4A+"/dismiss", `{"dismissed":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST dismiss status = %d: %s", rec.Code, rec.Body.String())
	}
	var dismissed upgrade.ToolSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &dismissed); err != nil {
		t.Fatal(err)
	}
	if !dismissed.Dismissed {
		t.Fatalf("expected dismissed=true")
	}

	rec = requestJSON(t, h, http.MethodPost, "/api/v1/system/upgrades/nonexistent/scan", `{}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tool status = %d, want 404", rec.Code)
	}
}
