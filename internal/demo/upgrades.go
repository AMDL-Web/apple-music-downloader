package demo

import (
	"encoding/json"
	"net/http"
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

type demoUpgradeState struct {
	tool       client.UpgradeTool
	scenario   string
	scanTarget int
	runTarget  int
	runBytes   int64
	failAt     int
}

func defaultDemoUpgrade() *demoUpgradeState {
	st := &demoUpgradeState{}
	st.applyScenario("ready", time.Now().UTC())
	return st
}

func (u *demoUpgradeState) applyScenario(scenario string, now time.Time) {
	u.scenario = scenario
	u.failAt = 0
	scope := client.UpgradeScopeDB
	if u.tool.Options.Scope == client.UpgradeScopeDir {
		scope = client.UpgradeScopeDir
	}
	preserve := true
	if u.tool.Options.PreserveModTime != nil {
		preserve = *u.tool.Options.PreserveModTime
	}
	t := now
	base := client.UpgradeTool{
		ID:         client.UpgradeToolFaststartM4A,
		MinVersion: "2.5.0",
		State:      client.UpgradeStateIdle,
		Options: client.UpgradeOptions{
			Scope:           scope,
			PreserveModTime: client.UpgradeBoolPtr(preserve),
		},
	}

	scanned, actionable, compliant, unsupported, estBytes := demoScopeCounts(scope)
	switch scenario {
	case "scanning":
		base.State = client.UpgradeStateScanning
		base.Progress = &client.UpgradeProgress{
			Phase:       "scanning",
			Processed:   210,
			Total:       scanned,
			BytesTotal:  estBytes / 4,
			CurrentItem: demoUpgradeTracks[0],
			StartedAt:   &t,
		}
		u.scanTarget = scanned
	case "running":
		base.State = client.UpgradeStateRunning
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:        scanned,
			Actionable:     actionable,
			Compliant:      compliant,
			Unsupported:    unsupported,
			EstimatedBytes: estBytes,
			Scope:          scope,
			CompletedAt:    &t,
		}
		done := min(118, actionable/2)
		base.Progress = &client.UpgradeProgress{
			Phase:           "running",
			Processed:       done,
			Total:           actionable,
			Migrated:        done,
			Skipped:         compliant,
			BytesDone:       estBytes * int64(done) / int64(max(1, actionable)),
			BytesTotal:      estBytes,
			CurrentItem:     demoUpgradeTracks[done%len(demoUpgradeTracks)],
			RateBytesPerSec: 468 << 20,
			StartedAt:       &t,
		}
		u.runTarget = actionable
		u.runBytes = estBytes
	case "done":
		base.State = client.UpgradeStateDone
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:        scanned,
			Actionable:     0,
			Compliant:      compliant + actionable,
			Unsupported:    unsupported,
			EstimatedBytes: 0,
			Scope:          scope,
			CompletedAt:    &t,
		}
		base.LastRun = &client.UpgradeRunSummary{
			Migrated:     actionable,
			Skipped:      compliant,
			Failed:       0,
			BytesWritten: estBytes + int64(actionable)*(16<<10),
			DurationMS:   42_300,
			CompletedAt:  &t,
		}
	case "error":
		base.State = client.UpgradeStateFailed
		base.LastError = "insufficient disk space for faststart migration: need 312 MiB, available 118 MiB"
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:        scanned,
			Actionable:     actionable - 42,
			Compliant:      compliant + 42,
			Unsupported:    unsupported,
			EstimatedBytes: estBytes * int64(actionable-42) / int64(max(1, actionable)),
			Scope:          scope,
			CompletedAt:    &t,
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
			Scanned:        scanned,
			Actionable:     0,
			Compliant:      scanned,
			Unsupported:    0,
			EstimatedBytes: 0,
			Scope:          scope,
			CompletedAt:    &t,
		}
	default: // "ready"
		base.State = client.UpgradeStateIdle
		base.Probe = &client.UpgradeProbeSummary{
			Scanned:        scanned,
			Actionable:     actionable,
			Compliant:      compliant,
			Unsupported:    unsupported,
			EstimatedBytes: estBytes,
			Scope:          scope,
			CompletedAt:    &t,
		}
	}
	u.tool = base
}

func demoScopeCounts(scope string) (scanned, actionable, compliant, unsupported int, estBytes int64) {
	if scope == client.UpgradeScopeDir {
		return 1510, 389, 1115, 6, 221 * (1 << 30) / 10
	}
	return 1420, 312, 1108, 0, 184 * (1 << 30) / 10
}

// SetUpgradeScenario switches the demo backend's upgrade simulation state so
// the interactive WASM demo can explore every upgrade flow on demand.
func (b *Backend) SetUpgradeScenario(scenario string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.upgrade == nil {
		b.upgrade = defaultDemoUpgrade()
	}
	b.upgrade.applyScenario(scenario, b.now())
}

func (b *Backend) stepUpgrade(now time.Time) {
	u := b.upgrade
	if u == nil || u.tool.Progress == nil {
		return
	}
	scope := client.UpgradeScopeDB
	if u.tool.Options.Scope == client.UpgradeScopeDir {
		scope = client.UpgradeScopeDir
	}
	scanned, actionable, compliant, unsupported, estBytes := demoScopeCounts(scope)
	p := u.tool.Progress

	switch u.tool.State {
	case client.UpgradeStateScanning:
		step := max(180, scanned/4)
		p.Processed = min(scanned, p.Processed+step)
		p.Total = scanned
		p.BytesTotal = estBytes * int64(p.Processed) / int64(max(1, scanned))
		p.CurrentItem = demoUpgradeTracks[(p.Processed/100)%len(demoUpgradeTracks)]
		if p.Processed >= scanned {
			done := now
			u.tool.State = client.UpgradeStateIdle
			u.tool.Progress = nil
			u.tool.Probe = &client.UpgradeProbeSummary{
				Scanned:        scanned,
				Actionable:     actionable,
				Compliant:      compliant,
				Unsupported:    unsupported,
				EstimatedBytes: estBytes,
				Scope:          scope,
				CompletedAt:    &done,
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
		p.CurrentItem = demoUpgradeTracks[(p.Processed/7)%len(demoUpgradeTracks)]
		p.RateBytesPerSec = int64(440+((p.Processed*13)%95)) << 20
		if p.Processed >= total {
			done := now
			dur := int64(42_300)
			if p.StartedAt != nil {
				if ms := done.Sub(*p.StartedAt).Milliseconds(); ms > 0 {
					dur = ms
				}
			}
			u.tool.State = client.UpgradeStateDone
			u.tool.Progress = nil
			u.tool.LastError = ""
			u.tool.LastRun = &client.UpgradeRunSummary{
				Migrated:     total,
				Skipped:      compliant,
				Failed:       0,
				BytesWritten: bytesTotal + int64(total)*(16<<10),
				DurationMS:   dur,
				CompletedAt:  &done,
			}
			u.tool.Probe = &client.UpgradeProbeSummary{
				Scanned:        scanned,
				Actionable:     0,
				Compliant:      compliant + total,
				Unsupported:    unsupported,
				EstimatedBytes: 0,
				Scope:          scope,
				CompletedAt:    &done,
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
		snap := b.upgrade.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, client.UpgradeList{Tools: []client.UpgradeTool{snap}})
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/scan", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tool_id") != client.UpgradeToolFaststartM4A {
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		var opts client.UpgradeOptions
		_ = json.NewDecoder(r.Body).Decode(&opts)
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		if opts.Scope != "" {
			b.upgrade.tool.Options.Scope = opts.Scope
		}
		if opts.PreserveModTime != nil {
			b.upgrade.tool.Options.PreserveModTime = opts.PreserveModTime
		}
		b.upgrade.applyScenario("scanning", b.now())
		snap := b.upgrade.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusAccepted, snap)
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/run", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tool_id") != client.UpgradeToolFaststartM4A {
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		var opts client.UpgradeOptions
		_ = json.NewDecoder(r.Body).Decode(&opts)
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		if opts.Scope != "" {
			b.upgrade.tool.Options.Scope = opts.Scope
		}
		if opts.PreserveModTime != nil {
			b.upgrade.tool.Options.PreserveModTime = opts.PreserveModTime
		}
		scope := client.UpgradeScopeDB
		if b.upgrade.tool.Options.Scope == client.UpgradeScopeDir {
			scope = client.UpgradeScopeDir
		}
		scanned, actionable, compliant, unsupported, estBytes := demoScopeCounts(scope)
		if b.upgrade.tool.Probe != nil && b.upgrade.tool.Probe.Actionable > 0 {
			actionable = b.upgrade.tool.Probe.Actionable
			estBytes = b.upgrade.tool.Probe.EstimatedBytes
		}
		now := b.now()
		b.upgrade.tool.State = client.UpgradeStateRunning
		b.upgrade.tool.LastError = ""
		b.upgrade.tool.Probe = &client.UpgradeProbeSummary{
			Scanned:        scanned,
			Actionable:     actionable,
			Compliant:      compliant,
			Unsupported:    unsupported,
			EstimatedBytes: estBytes,
			Scope:          scope,
			CompletedAt:    &now,
		}
		b.upgrade.tool.Progress = &client.UpgradeProgress{
			Phase:           "running",
			Processed:       0,
			Total:           actionable,
			Migrated:        0,
			Skipped:         compliant,
			BytesDone:       0,
			BytesTotal:      estBytes,
			CurrentItem:     demoUpgradeTracks[0],
			RateBytesPerSec: 468 << 20,
			StartedAt:       &now,
		}
		snap := b.upgrade.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusAccepted, snap)
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tool_id") != client.UpgradeToolFaststartM4A {
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
		b.mu.Lock()
		if b.upgrade == nil {
			b.upgrade = defaultDemoUpgrade()
		}
		now := b.now()
		migrated := 0
		skipped := 0
		if b.upgrade.tool.Progress != nil {
			migrated = b.upgrade.tool.Progress.Migrated
			skipped = b.upgrade.tool.Progress.Skipped
		}
		b.upgrade.tool.State = client.UpgradeStateCancelled
		b.upgrade.tool.Progress = nil
		b.upgrade.tool.LastRun = &client.UpgradeRunSummary{
			Migrated:    migrated,
			Skipped:     skipped,
			Cancelled:   true,
			CompletedAt: &now,
		}
		if b.upgrade.tool.Probe != nil && migrated > 0 {
			p := *b.upgrade.tool.Probe
			p.Actionable = max(0, p.Actionable-migrated)
			p.Compliant += migrated
			b.upgrade.tool.Probe = &p
		}
		snap := b.upgrade.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})
	m.HandleFunc("POST /api/v1/system/upgrades/{tool_id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("tool_id") != client.UpgradeToolFaststartM4A {
			writeError(w, http.StatusNotFound, "resource_not_found", "unknown upgrade tool")
			return
		}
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
		b.upgrade.tool.Dismissed = dismissed
		if dismissed {
			t := b.now()
			b.upgrade.tool.DismissedAt = &t
		} else {
			b.upgrade.tool.DismissedAt = nil
		}
		snap := b.upgrade.tool
		b.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
	})
}
