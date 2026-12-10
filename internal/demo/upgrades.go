package demo

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"amdl/internal/client"
)

var demoUpgradeTracks = []string{
	"01. Hotel California (24-bit/192 kHz ALAC).m4a",
	"04. Blinding Lights (Dolby Atmos).m4a",
	"02. 夜に駆ける (24-bit/48 kHz ALAC).m4a",
	"07. Bohemian Rhapsody (24-bit/96 kHz ALAC).m4a",
	"03. Bad Guy (Dolby Atmos).m4a",
	"09. Lemon (24-bit/48 kHz ALAC).m4a",
	"05. Time (24-bit/96 kHz ALAC).m4a",
	"06. Get Lucky (24-bit/88.2 kHz ALAC).m4a",
}

var demoFLACTracks = []string{
	"01. Hotel California (24-bit/192 kHz ALAC).m4a",
	"02. 夜に駆ける (24-bit/48 kHz ALAC).m4a",
	"03. Higher Power (24-bit/48 kHz ALAC).m4a",
	"07. Bohemian Rhapsody (24-bit/96 kHz ALAC).m4a",
	"09. Lemon (24-bit/48 kHz ALAC).m4a",
	"05. Time (24-bit/96 kHz ALAC).m4a",
	"06. Get Lucky (24-bit/88.2 kHz ALAC).m4a",
	"11. Coloratura (24-bit/48 kHz ALAC).m4a",
}

type demoToolState struct {
	tool       client.UpgradeTool
	scenario   string
	scanTarget int
	runTarget  int
	runBytes   int64
}

type demoUpgradeState struct {
	order []string
	tools map[string]*demoToolState
}

func defaultDemoUpgrade() *demoUpgradeState {
	now := time.Now().UTC()
	st := &demoUpgradeState{
		order: []string{client.UpgradeToolFaststartM4A, client.UpgradeToolALACToFLAC},
		tools: map[string]*demoToolState{
			client.UpgradeToolFaststartM4A: {tool: client.UpgradeTool{ID: client.UpgradeToolFaststartM4A}},
			client.UpgradeToolALACToFLAC:   {tool: client.UpgradeTool{ID: client.UpgradeToolALACToFLAC}},
		},
	}
	st.applyScenario(client.UpgradeToolFaststartM4A, "ready", now)
	st.applyScenario(client.UpgradeToolALACToFLAC, "ready", now)
	return st
}

func (u *demoUpgradeState) get(toolID string) *demoToolState {
	if u == nil {
		return nil
	}
	return u.tools[toolID]
}

func (u *demoUpgradeState) list() []client.UpgradeTool {
	out := make([]client.UpgradeTool, 0, len(u.order))
	for _, id := range u.order {
		if ts, ok := u.tools[id]; ok {
			out = append(out, ts.tool)
		}
	}
	return out
}

func demoTracksForTool(toolID string) []string {
	if toolID == client.UpgradeToolALACToFLAC {
		return demoFLACTracks
	}
	return demoUpgradeTracks
}

func demoRateForTool(toolID string) int64 {
	if toolID == client.UpgradeToolALACToFLAC {
		return 142 << 20
	}
	return 468 << 20
}

func demoScopeCountsForTool(toolID, scope string) (scanned, actionable, compliant, unsupported, oversized int, estBytes int64) {
	if toolID == client.UpgradeToolALACToFLAC {
		if scope == client.UpgradeScopeDir {
			return 1510, 642, 418, 450, 14, 386 * (1 << 30) / 10
		}
		return 1420, 588, 412, 420, 11, 342 * (1 << 30) / 10
	}
	if scope == client.UpgradeScopeDir {
		return 1510, 389, 1115, 6, 0, 221 * (1 << 30) / 10
	}
	return 1420, 312, 1108, 0, 0, 184 * (1 << 30) / 10
}

func (u *demoUpgradeState) applyScenario(toolID, scenario string, now time.Time) {
	ts := u.tools[toolID]
	if ts == nil {
		return
	}
	ts.scenario = scenario
	scope := client.UpgradeScopeDB
	if ts.tool.Options.Scope == client.UpgradeScopeDir {
		scope = client.UpgradeScopeDir
	}
	preserve := true
	if ts.tool.Options.PreserveModTime != nil {
		preserve = *ts.tool.Options.PreserveModTime
	}
	opts := client.UpgradeOptions{
		Scope:           scope,
		PreserveModTime: client.UpgradeBoolPtr(preserve),
	}
	if toolID == client.UpgradeToolALACToFLAC {
		level := 5
		if ts.tool.Options.CompressionLevel != nil {
			level = *ts.tool.Options.CompressionLevel
		}
		refetch := true
		if ts.tool.Options.RefetchOversizedCover != nil {
			refetch = *ts.tool.Options.RefetchOversizedCover
		}
		opts.CompressionLevel = client.UpgradeIntPtr(level)
		opts.RefetchOversizedCover = client.UpgradeBoolPtr(refetch)
	}

	t := now
	base := client.UpgradeTool{
		ID:         toolID,
		MinVersion: "2.5.0",
		State:      client.UpgradeStateIdle,
		Options:    opts,
	}

	tracks := demoTracksForTool(toolID)
	rate := demoRateForTool(toolID)
	scanned, actionable, compliant, unsupported, oversized, estBytes := demoScopeCountsForTool(toolID, scope)
	switch scenario {
	case "scanning":
		base.State = client.UpgradeStateScanning
		base.Progress = &client.UpgradeProgress{
			Phase:       "scanning",
			Processed:   210,
			Total:       scanned,
			BytesTotal:  estBytes / 4,
			CurrentItem: tracks[0],
			StartedAt:   &t,
		}
		ts.scanTarget = scanned
	case "running":
		base.State = client.UpgradeStateRunning
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:         scanned,
			Actionable:      actionable,
			Compliant:       compliant,
			Unsupported:     unsupported,
			OversizedCovers: oversized,
			EstimatedBytes:  estBytes,
			Scope:           scope,
			CompletedAt:     &t,
		}
		done := min(184, actionable/2)
		base.Progress = &client.UpgradeProgress{
			Phase:           "running",
			Processed:       done,
			Total:           actionable,
			Migrated:        done,
			Skipped:         compliant + unsupported,
			BytesDone:       estBytes * int64(done) / int64(max(1, actionable)),
			BytesTotal:      estBytes,
			CurrentItem:     tracks[done%len(tracks)],
			RateBytesPerSec: rate,
			StartedAt:       &t,
		}
		ts.runTarget = actionable
		ts.runBytes = estBytes
	case "done":
		base.State = client.UpgradeStateDone
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:         scanned,
			Actionable:      0,
			Compliant:       compliant + actionable,
			Unsupported:     unsupported,
			OversizedCovers: 0,
			EstimatedBytes:  0,
			Scope:           scope,
			CompletedAt:     &t,
		}
		bytesWritten := estBytes + int64(actionable)*(16<<10)
		durMS := int64(42_300)
		if toolID == client.UpgradeToolALACToFLAC {
			bytesWritten = estBytes * 94 / 100
			durMS = 238_400
		}
		base.LastRun = &client.UpgradeRunSummary{
			Migrated:     actionable,
			Skipped:      compliant + unsupported,
			Failed:       0,
			BytesWritten: bytesWritten,
			DurationMS:   durMS,
			CompletedAt:  &t,
		}
	case "error":
		base.State = client.UpgradeStateFailed
		if toolID == client.UpgradeToolALACToFLAC {
			base.LastError = "insufficient disk space for ALAC-to-FLAC conversion: need 312 MiB, available 118 MiB"
		} else {
			base.LastError = "insufficient disk space for faststart migration: need 312 MiB, available 118 MiB"
		}
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:         scanned,
			Actionable:      actionable - 42,
			Compliant:       compliant + 42,
			Unsupported:     unsupported,
			OversizedCovers: oversized,
			EstimatedBytes:  estBytes * int64(actionable-42) / int64(max(1, actionable)),
			Scope:           scope,
			CompletedAt:     &t,
		}
		base.LastRun = &client.UpgradeRunSummary{
			Migrated:     42,
			Skipped:      compliant,
			Failed:       1,
			BytesWritten: 2_680_000_000,
			DurationMS:   6_400,
			LastError:    base.LastError,
			CompletedAt:  &t,
		}
	case "compliant":
		base.State = client.UpgradeStateIdle
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:         scanned,
			Actionable:      0,
			Compliant:       scanned,
			Unsupported:     0,
			OversizedCovers: 0,
			EstimatedBytes:  0,
			Scope:           scope,
			CompletedAt:     &t,
		}
	default: // "ready"
		base.State = client.UpgradeStateIdle
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:         scanned,
			Actionable:      actionable,
			Compliant:       compliant,
			Unsupported:     unsupported,
			OversizedCovers: oversized,
			EstimatedBytes:  estBytes,
			Scope:           scope,
			CompletedAt:     &t,
		}
	}
	ts.tool = base
}

// SetUpgradeScenario switches the demo backend's upgrade simulation state so
// the interactive WASM demo can explore every upgrade flow on demand. Accepts
// either "<scenario>" (targets faststart-m4a-v1) or "<tool_id>:<scenario>".
func (b *Backend) SetUpgradeScenario(scenario string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.upgrade == nil {
		b.upgrade = defaultDemoUpgrade()
	}
	toolID := client.UpgradeToolFaststartM4A
	if id, sc, ok := strings.Cut(scenario, ":"); ok && b.upgrade.get(id) != nil {
		toolID = id
		scenario = sc
	}
	b.upgrade.applyScenario(toolID, scenario, b.now())
}

// SetUpgradeScenarioFor switches a specific upgrade tool's demo simulation state.
func (b *Backend) SetUpgradeScenarioFor(toolID, scenario string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.upgrade == nil {
		b.upgrade = defaultDemoUpgrade()
	}
	b.upgrade.applyScenario(toolID, scenario, b.now())
}

func (b *Backend) stepUpgrade(now time.Time) {
	u := b.upgrade
	if u == nil {
		return
	}
	for _, id := range u.order {
		ts := u.tools[id]
		if ts == nil || ts.tool.Progress == nil {
			continue
		}
		scope := client.UpgradeScopeDB
		if ts.tool.Options.Scope == client.UpgradeScopeDir {
			scope = client.UpgradeScopeDir
		}
		tracks := demoTracksForTool(id)
		scanned, actionable, compliant, unsupported, oversized, estBytes := demoScopeCountsForTool(id, scope)
		p := ts.tool.Progress

		switch ts.tool.State {
		case client.UpgradeStateScanning:
			step := max(180, scanned/4)
			p.Processed = min(scanned, p.Processed+step)
			p.Total = scanned
			p.BytesTotal = estBytes * int64(p.Processed) / int64(max(1, scanned))
			p.CurrentItem = tracks[(p.Processed/100)%len(tracks)]
			if p.Processed >= scanned {
				done := now
				ts.tool.State = client.UpgradeStateIdle
				ts.tool.Progress = nil
				ts.tool.Probe = &client.UpgradeProbeSummary{
					Scanned:         scanned,
					Actionable:      actionable,
					Compliant:       compliant,
					Unsupported:     unsupported,
					OversizedCovers: oversized,
					EstimatedBytes:  estBytes,
					Scope:           scope,
					CompletedAt:     &done,
				}
			}
		case client.UpgradeStateRunning:
			total := p.Total
			if total <= 0 {
				total = actionable
				p.Total = total
			}
			bytesTotal := p.BytesTotal
			if bytesTotal <= 0 {
				bytesTotal = estBytes
				p.BytesTotal = bytesTotal
			}
			step := max(14, total/14)
			p.Processed = min(total, p.Processed+step)
			p.Migrated = p.Processed
			p.BytesDone = bytesTotal * int64(p.Processed) / int64(max(1, total))
			p.CurrentItem = tracks[(p.Processed/7)%len(tracks)]
			if id == client.UpgradeToolALACToFLAC {
				p.RateBytesPerSec = int64(125+((p.Processed*11)%45)) << 20
			} else {
				p.RateBytesPerSec = int64(440+((p.Processed*13)%95)) << 20
			}
			if p.Processed >= total {
				done := now
				dur := int64(42_300)
				if p.StartedAt != nil {
					if ms := done.Sub(*p.StartedAt).Milliseconds(); ms > 0 {
						dur = ms
					}
				}
				bytesWritten := bytesTotal + int64(total)*(16<<10)
				if id == client.UpgradeToolALACToFLAC {
					bytesWritten = bytesTotal * 94 / 100
				}
				ts.tool.State = client.UpgradeStateDone
				ts.tool.Progress = nil
				ts.tool.LastError = ""
				ts.tool.LastRun = &client.UpgradeRunSummary{
					Migrated:     total,
					Skipped:      compliant + unsupported,
					Failed:       0,
					BytesWritten: bytesWritten,
					DurationMS:   dur,
					CompletedAt:  &done,
				}
				ts.tool.Probe = &client.UpgradeProbeSummary{
					Scanned:         scanned,
					Actionable:      0,
					Compliant:       compliant + total,
					Unsupported:     unsupported,
					OversizedCovers: 0,
					EstimatedBytes:  0,
					Scope:           scope,
					CompletedAt:     &done,
				}
			}
		}
	}
}

func (b *Backend) upgradeRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/system/upgrades", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		tools := b.upgrade.list()
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, client.UpgradeList{Tools: tools})
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/scan", func(w http.ResponseWriter, r *http.Request) {
		toolID := r.PathValue("tool_id")
		var opts client.UpgradeOptions
		_ = json.NewDecoder(r.Body).Decode(&opts)
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		ts := b.upgrade.get(toolID)
		if ts == nil {
			b.mu.Unlock()
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		applyDemoOptions(&ts.tool.Options, opts)
		b.upgrade.applyScenario(toolID, "scanning", b.now())
		snap := ts.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusAccepted, snap)
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/run", func(w http.ResponseWriter, r *http.Request) {
		toolID := r.PathValue("tool_id")
		var opts client.UpgradeOptions
		_ = json.NewDecoder(r.Body).Decode(&opts)
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		ts := b.upgrade.get(toolID)
		if ts == nil {
			b.mu.Unlock()
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		applyDemoOptions(&ts.tool.Options, opts)
		scope := client.UpgradeScopeDB
		if ts.tool.Options.Scope == client.UpgradeScopeDir {
			scope = client.UpgradeScopeDir
		}
		scanned, actionable, compliant, unsupported, oversized, estBytes := demoScopeCountsForTool(toolID, scope)
		if ts.tool.Probe != nil && ts.tool.Probe.Actionable > 0 {
			actionable = ts.tool.Probe.Actionable
			estBytes = ts.tool.Probe.EstimatedBytes
			oversized = ts.tool.Probe.OversizedCovers
		}
		tracks := demoTracksForTool(toolID)
		now := b.now()
		ts.tool.State = client.UpgradeStateRunning
		ts.tool.LastError = ""
		ts.tool.Probe = &client.UpgradeProbeSummary{
			Scanned:         scanned,
			Actionable:      actionable,
			Compliant:       compliant,
			Unsupported:     unsupported,
			OversizedCovers: oversized,
			EstimatedBytes:  estBytes,
			Scope:           scope,
			CompletedAt:     &now,
		}
		ts.tool.Progress = &client.UpgradeProgress{
			Phase:           "running",
			Processed:       0,
			Total:           actionable,
			Migrated:        0,
			Skipped:         compliant + unsupported,
			BytesDone:       0,
			BytesTotal:      estBytes,
			CurrentItem:     tracks[0],
			RateBytesPerSec: demoRateForTool(toolID),
			StartedAt:       &now,
		}
		snap := ts.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusAccepted, snap)
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		toolID := r.PathValue("tool_id")
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		ts := b.upgrade.get(toolID)
		if ts == nil {
			b.mu.Unlock()
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		now := b.now()
		migrated := 0
		skipped := 0
		if ts.tool.Progress != nil {
			migrated = ts.tool.Progress.Migrated
			skipped = ts.tool.Progress.Skipped
		}
		ts.tool.State = client.UpgradeStateCancelled
		ts.tool.Progress = nil
		ts.tool.LastRun = &client.UpgradeRunSummary{
			Migrated:    migrated,
			Skipped:     skipped,
			Cancelled:   true,
			CompletedAt: &now,
		}
		if ts.tool.Probe != nil && migrated > 0 {
			p := *ts.tool.Probe
			p.Actionable = max(0, p.Actionable-migrated)
			p.Compliant += migrated
			ts.tool.Probe = &p
		}
		snap := ts.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		toolID := r.PathValue("tool_id")
		var body struct {
			Dismissed *bool `json:"dismissed"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		dismissed := true
		if body.Dismissed != nil {
			dismissed = *body.Dismissed
		}
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		ts := b.upgrade.get(toolID)
		if ts == nil {
			b.mu.Unlock()
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		ts.tool.Dismissed = dismissed
		if dismissed {
			t := b.now()
			ts.tool.DismissedAt = &t
		} else {
			ts.tool.DismissedAt = nil
		}
		snap := ts.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})
}

func applyDemoOptions(dst *client.UpgradeOptions, opts client.UpgradeOptions) {
	if opts.Scope != "" {
		dst.Scope = opts.Scope
	}
	if opts.PreserveModTime != nil {
		dst.PreserveModTime = opts.PreserveModTime
	}
	if opts.CompressionLevel != nil {
		dst.CompressionLevel = opts.CompressionLevel
	}
	if opts.RefetchOversizedCover != nil {
		dst.RefetchOversizedCover = opts.RefetchOversizedCover
	}
}
