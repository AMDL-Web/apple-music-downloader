package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

func renderJSON(w io.Writer, r *Report) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func renderText(w io.Writer, r *Report) error {
	fmt.Fprintf(w, "AMDL PerfTrace (%d jobs, %d tracks, %.1f MiB",
		r.Summary.Jobs, r.Summary.Tracks, float64(r.Summary.TotalBytes)/(1024*1024))
	if r.Summary.Tracks > 0 {
		fmt.Fprintf(w, ", mean=%.1fms p50=%.1fms p95=%.1fms",
			r.Summary.MeanWallMS, r.Summary.P50WallMS, r.Summary.P95WallMS)
		if r.Summary.MeanThroughputMB > 0 {
			fmt.Fprintf(w, ", avg_cdn=%.1f MiB/s", r.Summary.MeanThroughputMB)
		}
	}
	fmt.Fprintln(w, ")")
	if r.Source != "" {
		fmt.Fprintf(w, "Source: %s\n", r.Source)
	}
	fmt.Fprintln(w)

	for _, jr := range r.Jobs {
		fmt.Fprintf(w, "=== Job %s (wall %.1fms · %d tracks · %.1f MiB) ===\n",
			jr.JobID, jr.WallMS, jr.TrackCount, float64(jr.TotalBytes)/(1024*1024))
		for _, sp := range jr.JobSpans {
			fmt.Fprintf(w, "  [job:%-17s] %7.1f -> %7.1f ms (%6.1f ms)%s\n",
				sp.Stage, sp.RelStartMS, sp.RelEndMS, sp.DurMS, formatSpanExtras(sp))
		}
		for _, tr := range jr.Tracks {
			spec := tr.Quality
			if tr.Bytes > 0 {
				if spec != "" {
					spec += " · "
				}
				spec += fmt.Sprintf("%.1f MiB", float64(tr.Bytes)/(1024*1024))
			}
			if tr.ThroughputMiBS > 0 {
				spec += fmt.Sprintf(" · %.1f MiB/s", tr.ThroughputMiBS)
			}
			fmt.Fprintf(w, "  -- %s (%s) wall=%.1fms [%.1f -> %.1fms]",
				trackDisplayLabel(&tr), spec, tr.WallMS, tr.RelStartMS, tr.RelEndMS)
			if tr.HiddenOverlapMS > 0 {
				fmt.Fprintf(w, " hidden_overlap=%.1fms", tr.HiddenOverlapMS)
			}
			fmt.Fprintln(w)
			for _, sp := range tr.Spans {
				fmt.Fprintf(w, "     %-17s %-12s %7.1f -> %7.1f ms (%6.1f ms)%s\n",
					sp.Stage, "["+sp.Lane+"]", sp.RelStartMS, sp.RelEndMS, sp.DurMS, formatSpanExtras(sp))
			}
		}
		fmt.Fprintln(w)
	}

	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "=== Diagnostics ===")
		for _, f := range r.Findings {
			prefix := "INFO"
			if f.Severity == "warn" {
				prefix = "WARN"
			}
			loc := f.JobID
			if f.Track != "" {
				loc = f.Track
			}
			fmt.Fprintf(w, "  [%s] %s (%s): %s\n", prefix, f.Code, loc, f.Message)
		}
		fmt.Fprintln(w)
	}

	if r.Comparison != nil {
		fmt.Fprintf(w, "=== Compare vs %s (%d matched tracks) ===\n",
			r.Comparison.BaselineSource, r.Comparison.MatchedTracks)
		for _, td := range r.Comparison.Tracks {
			fmt.Fprintf(w, "  %-36s %7.1fms -> %7.1fms (%+.1fms / %+.1f%%)  non-dl: %.1f -> %.1fms\n",
				truncate(td.Label, 36), td.BeforeWallMS, td.AfterWallMS, td.DeltaMS, td.DeltaPct,
				td.BeforeNonDLMS, td.AfterNonDLMS)
		}
		fmt.Fprintf(w, "  %-36s %7.1fms -> %7.1fms (%+.1fms / %+.1f%%)\n",
			"TOTAL", r.Comparison.BeforeTotalMS, r.Comparison.AfterTotalMS, r.Comparison.DeltaTotalMS, r.Comparison.DeltaTotalPct)
		if len(r.Comparison.StageDeltas) > 0 {
			fmt.Fprintln(w, "  Per-stage mean deltas:")
			for _, sd := range r.Comparison.StageDeltas {
				fmt.Fprintf(w, "    %-18s %7.1fms -> %7.1fms (%+.1fms)\n",
					sd.Stage, sd.BeforeMS, sd.AfterMS, sd.DeltaMS)
			}
		}
	}
	return nil
}

func renderMarkdown(w io.Writer, r *Report) error {
	fmt.Fprintf(w, "### AMDL PerfTrace Summary\n\n")
	fmt.Fprintf(w, "- **Jobs**: %d · **Tracks**: %d · **Total**: %.1f MiB",
		r.Summary.Jobs, r.Summary.Tracks, float64(r.Summary.TotalBytes)/(1024*1024))
	if r.Summary.Tracks > 0 {
		fmt.Fprintf(w, " · **Wall**: mean `%.1f ms` / p50 `%.1f ms` / p95 `%.1f ms`",
			r.Summary.MeanWallMS, r.Summary.P50WallMS, r.Summary.P95WallMS)
		if r.Summary.MeanThroughputMB > 0 {
			fmt.Fprintf(w, " · **Avg CDN**: `%.1f MiB/s`", r.Summary.MeanThroughputMB)
		}
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w)

	fmt.Fprintln(w, "| Track | Quality | Size | Wall | Select | CDN DL | Keys | Enrich Wait | Decrypt | Tag+Commit | Overlap Saved |")
	fmt.Fprintln(w, "| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
	for _, jr := range r.Jobs {
		for _, tr := range jr.Tracks {
			decMS := tr.StageMS["decrypt_tail"] + tr.StageMS["decrypt_mux"]
			keyMS := tr.StageMS["prepare_keys"]
			tagCommit := tr.StageMS["verify"] + tr.StageMS["tag"] + tr.StageMS["commit"]
			fmt.Fprintf(w, "| %s | %s | %.1f MiB | **%.1f ms** | %.1f ms | %.1f ms | %.1f ms | %.1f ms | %.1f ms | %.1f ms | %.1f ms |\n",
				escapeMD(trackDisplayLabel(&tr)),
				escapeMD(tr.Quality),
				float64(tr.Bytes)/(1024*1024),
				tr.WallMS,
				tr.StageMS["select_stream"],
				tr.StageMS["cdn_download"],
				keyMS,
				tr.StageMS["enrich_wait"],
				decMS,
				tagCommit,
				tr.HiddenOverlapMS,
			)
		}
	}
	fmt.Fprintln(w)

	if len(r.Findings) > 0 {
		fmt.Fprintln(w, "#### Diagnostics")
		for _, f := range r.Findings {
			icon := "ℹ️"
			if f.Severity == "warn" {
				icon = "⚠️"
			}
			loc := f.JobID
			if f.Track != "" {
				loc = f.Track
			}
			fmt.Fprintf(w, "- %s `%s` (**%s**): %s\n", icon, f.Code, escapeMD(loc), f.Message)
		}
		fmt.Fprintln(w)
	}

	if r.Comparison != nil && r.Comparison.MatchedTracks > 0 {
		fmt.Fprintf(w, "#### Before / After Comparison (`%d` matched tracks)\n\n", r.Comparison.MatchedTracks)
		fmt.Fprintln(w, "| Track | Before | After | Delta | Non-DL Before | Non-DL After |")
		fmt.Fprintln(w, "| --- | ---: | ---: | ---: | ---: | ---: |")
		for _, td := range r.Comparison.Tracks {
			fmt.Fprintf(w, "| %s | %.1f ms | %.1f ms | **%+.1f ms (%+.1f%%)** | %.1f ms | %.1f ms |\n",
				escapeMD(td.Label), td.BeforeWallMS, td.AfterWallMS, td.DeltaMS, td.DeltaPct,
				td.BeforeNonDLMS, td.AfterNonDLMS)
		}
		fmt.Fprintf(w, "| **Total** | **%.1f ms** | **%.1f ms** | **%+.1f ms (%+.1f%%)** | — | — |\n",
			r.Comparison.BeforeTotalMS, r.Comparison.AfterTotalMS, r.Comparison.DeltaTotalMS, r.Comparison.DeltaTotalPct)
		fmt.Fprintln(w)
	}
	return nil
}

// chromeTraceEvent matches the Chrome Trace Event Format (chrome://tracing and
// Perfetto UI).
type chromeTraceEvent struct {
	Name string         `json:"name"`
	Cat  string         `json:"cat,omitempty"`
	Ph   string         `json:"ph"`
	TS   int64          `json:"ts,omitempty"`
	Dur  int64          `json:"dur,omitempty"`
	PID  int            `json:"pid"`
	TID  int            `json:"tid"`
	Args map[string]any `json:"args,omitempty"`
}

func renderChromeTrace(w io.Writer, r *Report) error {
	var globalOrigin int64
	for _, jr := range r.Jobs {
		if jr.OriginNS > 0 && (globalOrigin == 0 || jr.OriginNS < globalOrigin) {
			globalOrigin = jr.OriginNS
		}
	}

	events := make([]chromeTraceEvent, 0, 128)
	for ji, jr := range r.Jobs {
		pid := ji + 1
		events = append(events, chromeTraceEvent{
			Name: "process_name", Ph: "M", PID: pid, TID: 0,
			Args: map[string]any{"name": fmt.Sprintf("Job %s", jr.JobID)},
		})
		events = append(events, chromeTraceEvent{
			Name: "thread_name", Ph: "M", PID: pid, TID: 1,
			Args: map[string]any{"name": "Job Setup & Standalone Covers"},
		})
		for _, sp := range jr.JobSpans {
			events = append(events, spanToChromeEvent(pid, 1, globalOrigin, sp))
		}

		laneOrder := []string{"audio_main", "enrichment", "drm_keys", "live_decrypt", "slot_wait", "other"}
		nextTID := 10
		for ti, tr := range jr.Tracks {
			label := trackDisplayLabel(&tr)
			tidByLane := map[string]int{}
			for _, lane := range laneOrder {
				hasLane := false
				for _, sp := range tr.Spans {
					if sp.Lane == lane {
						hasLane = true
						break
					}
				}
				if !hasLane {
					continue
				}
				tid := nextTID
				nextTID++
				tidByLane[lane] = tid
				events = append(events, chromeTraceEvent{
					Name: "thread_name", Ph: "M", PID: pid, TID: tid,
					Args: map[string]any{"name": fmt.Sprintf("#%d %s [%s]", ti+1, label, lane)},
				})
			}
			for _, sp := range tr.Spans {
				tid := tidByLane[sp.Lane]
				if tid == 0 {
					tid = nextTID
					nextTID++
					tidByLane[sp.Lane] = tid
				}
				events = append(events, spanToChromeEvent(pid, tid, globalOrigin, sp))
			}
		}
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"displayTimeUnit": "ms",
		"traceEvents":     events,
	})
}

func spanToChromeEvent(pid, tid int, globalOrigin int64, sp RelSpan) chromeTraceEvent {
	tsUS := int64(0)
	if sp.StartNS > globalOrigin {
		tsUS = (sp.StartNS - globalOrigin) / 1000
	}
	durUS := int64(sp.DurMS * 1000)
	if sp.EndNS > sp.StartNS {
		durUS = (sp.EndNS - sp.StartNS) / 1000
	}
	if durUS < 1 {
		durUS = 1
	}
	args := map[string]any{"dur_ms": sp.DurMS}
	if sp.Codec != "" {
		args["codec"] = sp.Codec
	}
	if sp.Bytes > 0 {
		args["bytes"] = sp.Bytes
	}
	if sp.WorkMS > 0 {
		args["work_ms"] = sp.WorkMS
	}
	if sp.WaitMS > 0 {
		args["wait_ms"] = sp.WaitMS
	}
	if sp.Detail != "" {
		args["detail"] = sp.Detail
	}
	if sp.Err != "" {
		args["err"] = sp.Err
	}
	return chromeTraceEvent{
		Name: sp.Stage,
		Cat:  sp.Lane,
		Ph:   "X",
		TS:   tsUS,
		Dur:  durUS,
		PID:  pid,
		TID:  tid,
		Args: args,
	}
}

func renderHTML(w io.Writer, r *Report) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// Escape "<" so embedded JSON cannot prematurely terminate <script>.
	safeJSON := bytes.ReplaceAll(raw, []byte("<"), []byte(`\u003c`))
	out := strings.Replace(htmlReportTemplate, "__PERFTRACE_REPORT_JSON__", string(safeJSON), 1)
	_, err = io.WriteString(w, out)
	return err
}

func formatSpanExtras(sp RelSpan) string {
	var parts []string
	if sp.Codec != "" {
		parts = append(parts, "codec="+sp.Codec)
	}
	if sp.Bytes > 0 {
		parts = append(parts, fmt.Sprintf("%.1fMiB", float64(sp.Bytes)/(1024*1024)))
	}
	if sp.WorkMS > 0 {
		parts = append(parts, fmt.Sprintf("work=%.1fms", sp.WorkMS))
	}
	if sp.WaitMS > 0 {
		parts = append(parts, fmt.Sprintf("wait=%.1fms", sp.WaitMS))
	}
	if sp.Detail != "" {
		parts = append(parts, sp.Detail)
	}
	if sp.Err != "" {
		parts = append(parts, "ERR="+sp.Err)
	}
	if len(parts) == 0 {
		return ""
	}
	return "  (" + strings.Join(parts, ", ") + ")"
}

func escapeMD(s string) string {
	return strings.ReplaceAll(s, "|", `\|`)
}

func truncate(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen-1]) + "…"
}

const htmlReportTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>AMDL PerfTrace Gantt</title>
<style>
  :root {
    --bg: #0f1117;
    --card: #161922;
    --track: #1e2330;
    --border: #2a3042;
    --fg: #e7ebf3;
    --muted: #8b95ad;
    --c-setup: #e06c75;
    --c-select: #14b8a6;
    --c-dl: #2563eb;
    --c-cover: #eab308;
    --c-artist: #d97706;
    --c-key: #a855f7;
    --c-lyrics: #818cf8;
    --c-dec: #65a30d;
    --c-wait: #f97316;
    --c-err: #ef4444;
    --font-sans: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif;
    --font-mono: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
  }
  @media (prefers-color-scheme: light) {
    :root {
      --bg: #f8fafc;
      --card: #ffffff;
      --track: #f1f5f9;
      --border: #e2e8f0;
      --fg: #0f172a;
      --muted: #64748b;
    }
  }
  * { box-sizing: border-box; margin: 0; padding: 0; }
  body {
    background: var(--bg);
    color: var(--fg);
    font-family: var(--font-sans);
    font-size: 13px;
    line-height: 1.45;
    padding: 20px;
  }
  .container { max-width: 1120px; margin: 0 auto; display: flex; flex-direction: column; gap: 16px; }
  .header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: baseline; gap: 8px; }
  .header h1 { font-size: 18px; font-weight: 700; }
  .header .sub { font-family: var(--font-mono); font-size: 11.5px; color: var(--muted); }
  .kpis { display: grid; grid-template-columns: repeat(auto-fit, minmax(150px, 1fr)); gap: 10px; }
  .kpi {
    background: var(--card); border: 1px solid var(--border); border-radius: 8px; padding: 10px 12px;
  }
  .kpi .k { font-size: 11px; color: var(--muted); }
  .kpi .v { font-family: var(--font-mono); font-size: 16px; font-weight: 700; margin-top: 2px; }
  .card {
    background: var(--card); border: 1px solid var(--border); border-radius: 10px; padding: 16px;
  }
  .card-title { font-size: 14px; font-weight: 600; margin-bottom: 10px; display: flex; justify-content: space-between; gap: 8px; }
  .legend { display: flex; flex-wrap: wrap; gap: 6px 14px; font-size: 11.5px; color: var(--muted); }
  .legend-item { display: inline-flex; align-items: center; gap: 5px; }
  .swatch { width: 10px; height: 10px; border-radius: 2px; flex-shrink: 0; }
  .track-section { border-top: 1px solid var(--border); padding-top: 12px; margin-top: 12px; }
  .track-section:first-of-type { border-top: none; padding-top: 0; margin-top: 0; }
  .track-hdr { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: baseline; gap: 8px; margin-bottom: 6px; }
  .track-name { font-weight: 600; font-size: 13px; }
  .track-spec { color: var(--muted); font-size: 11.5px; font-weight: 400; }
  .track-wall { font-family: var(--font-mono); font-weight: 600; font-size: 12.5px; }
  .lanes { display: flex; flex-direction: column; gap: 4px; }
  .lane { display: grid; grid-template-columns: 148px 1fr; align-items: center; gap: 10px; }
  .lane-label { font-size: 11.5px; color: var(--muted); text-align: right; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .lane-label.main { color: var(--fg); font-weight: 600; }
  .timeline { position: relative; height: 22px; background: var(--track); border-radius: 4px; overflow: hidden; }
  .tick-line { position: absolute; top: 0; bottom: 0; width: 1px; background: var(--border); opacity: 0.65; pointer-events: none; }
  .bar {
    position: absolute; top: 2px; height: 18px; border-radius: 3px;
    display: flex; align-items: center; justify-content: center;
    font-family: var(--font-mono); font-size: 10px; font-weight: 600; color: #fff;
    white-space: nowrap; overflow: hidden; padding: 0 4px; cursor: default;
    min-width: 3px;
  }
  .bar:hover { filter: brightness(1.15); outline: 1px solid var(--fg); z-index: 4; }
  .c-setup  { background: var(--c-setup); }
  .c-select { background: var(--c-select); }
  .c-dl     { background: var(--c-dl); }
  .c-cover  { background: var(--c-cover); color: #111; }
  .c-artist { background: var(--c-artist); }
  .c-key    { background: var(--c-key); }
  .c-lyrics { background: var(--c-lyrics); }
  .c-wait   { background: var(--c-wait); }
  .c-err    { background: var(--c-err); }
  .c-dec {
    background: repeating-linear-gradient(-45deg, #4d7c0f, #4d7c0f 5px, #65a30d 5px, #65a30d 10px);
    text-shadow: 0 1px 2px rgba(0,0,0,0.45);
  }
  .c-tail   { background: #65a30d; }
  .axis-row { display: grid; grid-template-columns: 148px 1fr; gap: 10px; margin-top: 4px; }
  .axis { position: relative; height: 16px; font-family: var(--font-mono); font-size: 10px; color: var(--muted); border-top: 1px dashed var(--border); }
  .axis-tick { position: absolute; top: 2px; transform: translateX(-50%); white-space: nowrap; }
  .axis-tick.first { transform: none; }
  .findings { display: flex; flex-direction: column; gap: 6px; font-size: 12px; }
  .finding { padding: 6px 10px; border-radius: 6px; border: 1px solid var(--border); background: var(--track); }
  .finding.warn { border-color: #f59e0b; }
  .finding code { font-family: var(--font-mono); font-size: 11px; }
  table { width: 100%; border-collapse: collapse; font-size: 12px; font-family: var(--font-mono); }
  th, td { padding: 6px 8px; border-bottom: 1px solid var(--border); text-align: right; }
  th:first-child, td:first-child { text-align: left; font-family: var(--font-sans); }
  .neg { color: #22c55e; }
  .pos { color: #ef4444; }
  #tooltip {
    position: fixed; display: none; pointer-events: none; z-index: 9999;
    background: #0b0d12; color: #f8fafc; border: 1px solid #334155; border-radius: 6px;
    padding: 8px 10px; font-family: var(--font-mono); font-size: 11px; line-height: 1.5;
    box-shadow: 0 8px 24px rgba(0,0,0,0.35); max-width: 360px;
  }
</style>
</head>
<body>
<div class="container" id="app"></div>
<div id="tooltip"></div>
<script>
const REPORT = __PERFTRACE_REPORT_JSON__;

const LANE_LABELS = {
  job_setup: "Job / Resolve",
  audio_main: "Audio Main",
  standalone_cover: "Standalone Covers",
  enrichment: "Cover & Lyrics",
  drm_keys: "DRM Keys",
  live_decrypt: "Live Decrypt + Mux",
  slot_wait: "Slot Waits",
  other: "Other"
};

function stageClass(sp) {
  if (sp.err) return "c-err";
  switch (sp.stage) {
    case "pending_resolve": case "job_queue_wait": case "record_resolve":
    case "collection_resolve": case "plan_run": case "prefetch_metadata": case "track_resolve":
      return "c-setup";
    case "select_stream": return "c-select";
    case "cdn_download": return "c-dl";
    case "save_album_cover": case "save_playlist_cover": case "save_motion_cover": case "prefetch_cover": return "c-cover";
    case "save_artist_cover": return "c-artist";
    case "prefetch_keys": case "prepare_keys": return "c-key";
    case "enrich_cover": case "enrich_lyrics": case "enrich_wait": return "c-lyrics";
    case "live_decrypt_mux": return "c-dec";
    case "wait_inflight": case "wait_download": case "wait_decrypt": return "c-wait";
    default: return "c-tail";
  }
}

function fmtMS(ms) {
  if (ms >= 1000) return (ms / 1000).toFixed(2) + " s";
  return ms.toFixed(1) + " ms";
}

function niceAxis(maxMS) {
  const target = Math.max(maxMS * 1.06, 10);
  const rawStep = target / 5;
  const pow = Math.pow(10, Math.floor(Math.log10(rawStep)));
  let step = pow;
  if (rawStep / pow > 5) step = 10 * pow;
  else if (rawStep / pow > 2) step = 5 * pow;
  else if (rawStep / pow > 1) step = 2 * pow;
  const ticks = [];
  for (let v = 0; v <= target; v += step) ticks.push(Math.round(v * 1000) / 1000);
  return { max: Math.max(target, ticks[ticks.length - 1] || target), ticks };
}

function esc(s) {
  return String(s == null ? "" : s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}

const tip = document.getElementById("tooltip");
function showTip(ev, html) {
  tip.innerHTML = html;
  tip.style.display = "block";
  const x = Math.min(ev.clientX + 12, window.innerWidth - tip.offsetWidth - 12);
  const y = Math.min(ev.clientY + 14, window.innerHeight - tip.offsetHeight - 12);
  tip.style.left = Math.max(8, x) + "px";
  tip.style.top = Math.max(8, y) + "px";
}
function hideTip() { tip.style.display = "none"; }

function spanTooltip(sp) {
  const lines = [
    "<b>" + esc(sp.stage) + "</b> [" + esc(sp.lane) + "]",
    sp.rel_start_ms.toFixed(1) + " → " + sp.rel_end_ms.toFixed(1) + " ms (" + sp.dur_ms.toFixed(2) + " ms)"
  ];
  if (sp.codec) lines.push("codec: " + esc(sp.codec));
  if (sp.bytes) lines.push("size: " + (sp.bytes / (1024 * 1024)).toFixed(2) + " MiB");
  if (sp.work_ms) lines.push("active work: " + sp.work_ms.toFixed(2) + " ms");
  if (sp.wait_ms) lines.push("io/permit wait: " + sp.wait_ms.toFixed(2) + " ms");
  if (sp.detail) lines.push("detail: " + esc(sp.detail));
  if (sp.err) lines.push("<span style='color:#f87171'>error: " + esc(sp.err) + "</span>");
  return lines.join("<br>");
}

function buildTimeline(spans, axis) {
  const tl = document.createElement("div");
  tl.className = "timeline";
  for (const t of axis.ticks) {
    if (t <= 0 || t >= axis.max) continue;
    const line = document.createElement("div");
    line.className = "tick-line";
    line.style.left = ((t / axis.max) * 100).toFixed(2) + "%";
    tl.appendChild(line);
  }
  for (const sp of spans) {
    const leftPct = Math.max(0, (sp.rel_start_ms / axis.max) * 100);
    const widthPct = Math.max(((sp.rel_end_ms - sp.rel_start_ms) / axis.max) * 100, 0.45);
    const bar = document.createElement("div");
    bar.className = "bar " + stageClass(sp);
    bar.style.left = leftPct.toFixed(2) + "%";
    bar.style.width = Math.min(widthPct, 100 - leftPct).toFixed(2) + "%";
    if (widthPct > 14) {
      bar.textContent = sp.stage + " " + fmtMS(sp.dur_ms);
    } else if (widthPct > 5.5) {
      bar.textContent = Math.round(sp.dur_ms) + "ms";
    }
    const html = spanTooltip(sp);
    bar.addEventListener("mousemove", ev => showTip(ev, html));
    bar.addEventListener("mouseleave", hideTip);
    tl.appendChild(bar);
  }
  return tl;
}

function buildAxis(axis) {
  const row = document.createElement("div");
  row.className = "axis-row";
  row.appendChild(document.createElement("div"));
  const ax = document.createElement("div");
  ax.className = "axis";
  axis.ticks.forEach((v, i) => {
    const el = document.createElement("span");
    el.className = "axis-tick" + (i === 0 ? " first" : "");
    el.style.left = ((v / axis.max) * 100).toFixed(2) + "%";
    el.textContent = axis.max >= 2000 ? (v / 1000).toFixed(v % 1000 === 0 ? 0 : 1) + " s" : v + " ms";
    ax.appendChild(el);
  });
  row.appendChild(ax);
  return row;
}

const app = document.getElementById("app");
const hdr = document.createElement("div");
hdr.className = "header";
hdr.innerHTML = "<h1>AMDL PerfTrace Parallel Gantt</h1><span class='sub'>" + esc(REPORT.source || "") + " · " + esc(REPORT.generated_at) + "</span>";
app.appendChild(hdr);

const s = REPORT.summary;
const kpis = document.createElement("div");
kpis.className = "kpis";
const kpiData = [
  ["Jobs / Tracks", s.jobs + " / " + s.tracks],
  ["Total Volume", (s.total_bytes / (1024 * 1024)).toFixed(1) + " MiB"],
  ["Track Wall (mean / p50)", fmtMS(s.mean_wall_ms) + " / " + fmtMS(s.p50_wall_ms)],
  ["Avg CDN Throughput", s.mean_throughput_mibs ? s.mean_throughput_mibs.toFixed(1) + " MiB/s" : "—"],
  ["Warnings", String(s.warn_count || 0)]
];
for (const [k, v] of kpiData) {
  const d = document.createElement("div");
  d.className = "kpi";
  d.innerHTML = "<div class='k'>" + esc(k) + "</div><div class='v'>" + esc(v) + "</div>";
  kpis.appendChild(d);
}
app.appendChild(kpis);

const legendCard = document.createElement("div");
legendCard.className = "card";
legendCard.innerHTML = '<div class="legend">' +
  '<span class="legend-item"><span class="swatch c-setup"></span>Resolve / Setup</span>' +
  '<span class="legend-item"><span class="swatch c-select"></span>Select Stream (/m3u8)</span>' +
  '<span class="legend-item"><span class="swatch c-dl"></span>CDN Download</span>' +
  '<span class="legend-item"><span class="swatch c-cover"></span>cover.jpg</span>' +
  '<span class="legend-item"><span class="swatch c-artist"></span>artist.jpg</span>' +
  '<span class="legend-item"><span class="swatch c-key"></span>DRM Keys</span>' +
  '<span class="legend-item"><span class="swatch c-lyrics"></span>Enrich (Cover/Lyrics)</span>' +
  '<span class="legend-item"><span class="swatch c-dec"></span>Live Decrypt + Mux</span>' +
  '<span class="legend-item"><span class="swatch c-wait"></span>Slot Wait</span>' +
  '</div>';
app.appendChild(legendCard);

if (REPORT.comparison && REPORT.comparison.tracks && REPORT.comparison.tracks.length) {
  const c = REPORT.comparison;
  const cc = document.createElement("div");
  cc.className = "card";
  let rows = c.tracks.map(t => {
    const cls = t.delta_ms <= 0 ? "neg" : "pos";
    return "<tr><td>" + esc(t.label) + "</td><td>" + fmtMS(t.before_wall_ms) + "</td><td>" + fmtMS(t.after_wall_ms) +
      "</td><td class='" + cls + "'>" + (t.delta_ms >= 0 ? "+" : "") + t.delta_ms.toFixed(1) + " ms (" +
      (t.delta_pct >= 0 ? "+" : "") + t.delta_pct.toFixed(1) + "%)</td><td>" + fmtMS(t.before_non_download_ms) +
      " → " + fmtMS(t.after_non_download_ms) + "</td></tr>";
  }).join("");
  const tCls = c.delta_total_ms <= 0 ? "neg" : "pos";
  cc.innerHTML = "<div class='card-title'><span>Before / After Comparison</span><span class='" + tCls + "'>" +
    (c.delta_total_ms >= 0 ? "+" : "") + c.delta_total_ms.toFixed(1) + " ms (" +
    (c.delta_total_pct >= 0 ? "+" : "") + c.delta_total_pct.toFixed(1) + "%)</span></div>" +
    "<table><thead><tr><th>Track</th><th>Before</th><th>After</th><th>Delta</th><th>Non-DL Overhead</th></tr></thead><tbody>" +
    rows + "</tbody></table>";
  app.appendChild(cc);
}

if (REPORT.findings && REPORT.findings.length) {
  const fc = document.createElement("div");
  fc.className = "card";
  fc.innerHTML = "<div class='card-title'><span>Diagnostics (" + REPORT.findings.length + ")</span></div>";
  const list = document.createElement("div");
  list.className = "findings";
  for (const f of REPORT.findings) {
    const item = document.createElement("div");
    item.className = "finding " + esc(f.severity);
    item.innerHTML = "<code>" + esc(f.code) + "</code> · <b>" + esc(f.track || f.job_id) + "</b> — " + esc(f.message);
    list.appendChild(item);
  }
  fc.appendChild(list);
  app.appendChild(fc);
}

for (const job of (REPORT.jobs || [])) {
  const card = document.createElement("div");
  card.className = "card";
  const jobHdr = document.createElement("div");
  jobHdr.className = "card-title";
  jobHdr.innerHTML = "<span>Job " + esc(job.job_id) + " <span class='track-spec'>(" + job.track_count + " tracks · " +
    (job.total_bytes / (1024 * 1024)).toFixed(1) + " MiB)</span></span><span class='track-wall'>" + fmtMS(job.wall_ms) + "</span>";
  card.appendChild(jobHdr);

  const jobAxis = niceAxis(job.wall_ms);

  // Multi-track concurrency overview
  if (job.tracks && job.tracks.length > 1) {
    const ov = document.createElement("div");
    ov.className = "track-section";
    ov.innerHTML = "<div class='track-hdr'><span class='track-name'>Multi-Track Concurrency Overview</span></div>";
    const lanes = document.createElement("div");
    lanes.className = "lanes";
    if (job.job_spans && job.job_spans.length) {
      const l = document.createElement("div");
      l.className = "lane";
      l.innerHTML = "<div class='lane-label'>Job Setup & Covers</div>";
      l.appendChild(buildTimeline(job.job_spans, jobAxis));
      lanes.appendChild(l);
    }
    job.tracks.forEach((tr, idx) => {
      const l = document.createElement("div");
      l.className = "lane";
      const name = tr.title ? ("#" + (idx + 1) + " " + tr.title) : ("#" + (idx + 1) + " " + (tr.adam_id || tr.item_id));
      l.innerHTML = "<div class='lane-label main' title='" + esc(name) + "'>" + esc(name) + "</div>";
      l.appendChild(buildTimeline(tr.spans.filter(sp => sp.lane === "audio_main" || sp.lane === "slot_wait"), jobAxis));
      lanes.appendChild(l);
    });
    ov.appendChild(lanes);
    ov.appendChild(buildAxis(jobAxis));
    card.appendChild(ov);
  }

  // Detailed per-track parallel swimlanes
  for (const tr of (job.tracks || [])) {
    const sec = document.createElement("div");
    sec.className = "track-section";
    const title = (tr.artist && tr.title) ? (tr.artist + " — " + tr.title) : (tr.title || tr.adam_id || tr.item_id);
    const specs = [tr.quality, tr.bytes ? (tr.bytes / (1024 * 1024)).toFixed(1) + " MiB" : "", tr.throughput_mibs ? tr.throughput_mibs.toFixed(1) + " MiB/s" : ""].filter(Boolean).join(" · ");
    sec.innerHTML = "<div class='track-hdr'><span class='track-name'>" + esc(title) + " <span class='track-spec'>(" + esc(specs) + ")</span></span>" +
      "<span class='track-wall'>" + fmtMS(job.track_count === 1 ? job.wall_ms : tr.wall_ms) + "</span></div>";

    const byLane = {};
    const addSpan = sp => { (byLane[sp.lane] = byLane[sp.lane] || []).push(sp); };
    if (job.track_count === 1) {
      for (const sp of (job.job_spans || [])) {
        if (sp.lane === "job_setup") addSpan({ ...sp, lane: "audio_main" });
        else addSpan(sp);
      }
    }
    for (const sp of (tr.spans || [])) addSpan(sp);

    const laneOrder = ["audio_main", "standalone_cover", "enrichment", "drm_keys", "live_decrypt", "slot_wait", "other"];
    const lanesEl = document.createElement("div");
    lanesEl.className = "lanes";
    for (const laneKey of laneOrder) {
      if (!byLane[laneKey] || !byLane[laneKey].length) continue;
      const l = document.createElement("div");
      l.className = "lane";
      l.innerHTML = "<div class='lane-label" + (laneKey === "audio_main" ? " main" : "") + "'>" + esc(LANE_LABELS[laneKey] || laneKey) + "</div>";
      l.appendChild(buildTimeline(byLane[laneKey], jobAxis));
      lanesEl.appendChild(l);
    }
    sec.appendChild(lanesEl);
    sec.appendChild(buildAxis(jobAxis));
    card.appendChild(sec);
  }
  app.appendChild(card);
}
</script>
</body>
</html>
`
