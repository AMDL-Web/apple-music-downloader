package main

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// FilterOptions narrows which jobs/spans enter the analyzed Report.
type FilterOptions struct {
	JobIDs []string
	Last   int
	Since  time.Time
}

// Report is the top-level structured analysis output (also serialized by
// -format json and consumed by -compare).
type Report struct {
	GeneratedAt string           `json:"generated_at"`
	Source      string           `json:"source,omitempty"`
	Summary     AggregateSummary `json:"summary"`
	Jobs        []JobReport      `json:"jobs"`
	Findings    []Finding        `json:"findings,omitempty"`
	Comparison  *CompareReport   `json:"comparison,omitempty"`
}

// AggregateSummary rolls up metrics across all analyzed jobs and tracks.
type AggregateSummary struct {
	Jobs             int                `json:"jobs"`
	Tracks           int                `json:"tracks"`
	TotalBytes       int64              `json:"total_bytes"`
	MeanWallMS       float64            `json:"mean_wall_ms"`
	P50WallMS        float64            `json:"p50_wall_ms"`
	P95WallMS        float64            `json:"p95_wall_ms"`
	MeanThroughputMB float64            `json:"mean_throughput_mibs"`
	StageMeanMS      map[string]float64 `json:"stage_mean_ms,omitempty"`
	WarnCount        int                `json:"warn_count"`
}

// JobReport describes one job's timeline, job-level spans and per-track
// breakdowns.
type JobReport struct {
	JobID      string        `json:"job_id"`
	OriginNS   int64         `json:"origin_ns"`
	EndNS      int64         `json:"end_ns"`
	WallMS     float64       `json:"wall_ms"`
	TrackCount int           `json:"track_count"`
	TotalBytes int64         `json:"total_bytes"`
	JobSpans   []RelSpan     `json:"job_spans,omitempty"`
	Tracks     []TrackReport `json:"tracks,omitempty"`
	Findings   []Finding     `json:"findings,omitempty"`
}

// TrackReport describes one track within a job, with timestamps relative to
// the parent job's OriginNS.
type TrackReport struct {
	ItemID          string             `json:"item_id"`
	AdamID          string             `json:"adam_id,omitempty"`
	Title           string             `json:"title,omitempty"`
	Artist          string             `json:"artist,omitempty"`
	Album           string             `json:"album,omitempty"`
	Codec           string             `json:"codec,omitempty"`
	BitDepth        int                `json:"bit_depth,omitempty"`
	SampleRate      int                `json:"sample_rate,omitempty"`
	Bitrate         int                `json:"bitrate,omitempty"`
	Quality         string             `json:"quality,omitempty"`
	Bytes           int64              `json:"bytes,omitempty"`
	RelStartMS      float64            `json:"rel_start_ms"`
	RelEndMS        float64            `json:"rel_end_ms"`
	WallMS          float64            `json:"wall_ms"`
	ThroughputMiBS  float64            `json:"throughput_mibs,omitempty"`
	HiddenOverlapMS float64            `json:"hidden_overlap_ms,omitempty"`
	StageMS         map[string]float64 `json:"stage_ms"`
	Spans           []RelSpan          `json:"spans"`
	Timing          *TrackTiming       `json:"timing,omitempty"`
	Findings        []Finding          `json:"findings,omitempty"`
}

// RelSpan is a RawSpan normalized to milliseconds relative to its job's
// OriginNS, assigned to a visualization lane.
type RelSpan struct {
	ResolveTimings
	Stage      string  `json:"stage"`
	Lane       string  `json:"lane"`
	RelStartMS float64 `json:"rel_start_ms"`
	RelEndMS   float64 `json:"rel_end_ms"`
	DurMS      float64 `json:"dur_ms"`
	StartNS    int64   `json:"start_ns"`
	EndNS      int64   `json:"end_ns"`
	Codec      string  `json:"codec,omitempty"`
	Bytes      int64   `json:"bytes,omitempty"`
	WorkMS     float64 `json:"work_ms,omitempty"`
	WaitMS     float64 `json:"wait_ms,omitempty"`
	Tracks     int     `json:"tracks,omitempty"`
	Detail     string  `json:"detail,omitempty"`
	Err        string  `json:"err,omitempty"`
}

// Finding flags a concrete bottleneck, exposed wait, or error discovered in
// the trace.
type Finding struct {
	Severity string  `json:"severity"` // "warn" | "info"
	Code     string  `json:"code"`
	JobID    string  `json:"job_id,omitempty"`
	ItemID   string  `json:"item_id,omitempty"`
	Track    string  `json:"track,omitempty"`
	Stage    string  `json:"stage,omitempty"`
	ImpactMS float64 `json:"impact_ms,omitempty"`
	Message  string  `json:"message"`
}

// CompareReport summarizes before-vs-after deltas against a baseline Report.
type CompareReport struct {
	BaselineSource string       `json:"baseline_source,omitempty"`
	MatchedTracks  int          `json:"matched_tracks"`
	BeforeTotalMS  float64      `json:"before_total_ms"`
	AfterTotalMS   float64      `json:"after_total_ms"`
	DeltaTotalMS   float64      `json:"delta_total_ms"`
	DeltaTotalPct  float64      `json:"delta_total_pct"`
	Tracks         []TrackDelta `json:"tracks"`
	StageDeltas    []StageDelta `json:"stage_deltas,omitempty"`
}

// TrackDelta compares one matched track between baseline and current runs.
type TrackDelta struct {
	Key           string  `json:"key"`
	Label         string  `json:"label"`
	BeforeWallMS  float64 `json:"before_wall_ms"`
	AfterWallMS   float64 `json:"after_wall_ms"`
	DeltaMS       float64 `json:"delta_ms"`
	DeltaPct      float64 `json:"delta_pct"`
	BeforeDLMS    float64 `json:"before_download_ms"`
	AfterDLMS     float64 `json:"after_download_ms"`
	BeforeNonDLMS float64 `json:"before_non_download_ms"`
	AfterNonDLMS  float64 `json:"after_non_download_ms"`
}

// StageDelta compares mean per-track duration of a stage between baseline and
// current runs.
type StageDelta struct {
	Stage    string  `json:"stage"`
	BeforeMS float64 `json:"before_ms"`
	AfterMS  float64 `json:"after_ms"`
	DeltaMS  float64 `json:"delta_ms"`
}

// analyze groups parsed spans and track timings into a structured Report.
func analyze(parsed *ParsedLog, source string, opts FilterOptions) *Report {
	jobFilter := make(map[string]bool, len(opts.JobIDs))
	for _, id := range opts.JobIDs {
		if id = strings.TrimSpace(id); id != "" {
			jobFilter[id] = true
		}
	}
	sinceNS := int64(0)
	if !opts.Since.IsZero() {
		sinceNS = opts.Since.UnixNano()
	}

	type jobBucket struct {
		id      string
		spans   []RawSpan
		timings []TrackTiming
	}
	buckets := map[string]*jobBucket{}
	getBucket := func(jobID string) *jobBucket {
		if jobID == "" {
			jobID = "unassigned"
		}
		b, ok := buckets[jobID]
		if !ok {
			b = &jobBucket{id: jobID}
			buckets[jobID] = b
		}
		return b
	}

	for _, s := range parsed.Spans {
		if sinceNS > 0 && s.EndNS > 0 && s.EndNS < sinceNS {
			continue
		}
		if len(jobFilter) > 0 && !jobFilter[s.JobID] {
			continue
		}
		b := getBucket(s.JobID)
		b.spans = append(b.spans, s)
	}
	for _, tt := range parsed.Timings {
		if sinceNS > 0 && tt.EndNS > 0 && tt.EndNS < sinceNS {
			continue
		}
		if len(jobFilter) > 0 && !jobFilter[tt.JobID] {
			continue
		}
		b := getBucket(tt.JobID)
		b.timings = append(b.timings, tt)
	}

	jobs := make([]JobReport, 0, len(buckets))
	for _, b := range buckets {
		jobs = append(jobs, buildJobReport(b.id, b.spans, b.timings))
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].OriginNS != jobs[j].OriginNS {
			return jobs[i].OriginNS < jobs[j].OriginNS
		}
		return jobs[i].JobID < jobs[j].JobID
	})
	if opts.Last > 0 && len(jobs) > opts.Last {
		jobs = jobs[len(jobs)-opts.Last:]
	}

	report := &Report{
		GeneratedAt: time.Now().UTC().Format(time.RFC3339),
		Source:      source,
		Jobs:        jobs,
	}
	populateSummary(report)
	return report
}

func buildJobReport(jobID string, spans []RawSpan, timings []TrackTiming) JobReport {
	var originNS, endNS int64
	consider := func(s, e int64) {
		if s > 0 && (originNS == 0 || s < originNS) {
			originNS = s
		}
		if e > endNS {
			endNS = e
		}
	}
	for _, s := range spans {
		// Use pending_resolve.AddedNS as the earliest submit origin when it is
		// within 60 seconds of resolve start (avoids skewing paused/recovered
		// historical pending adds).
		if s.Stage == "pending_resolve" && s.AddedNS > 0 && s.StartNS > s.AddedNS && s.StartNS-s.AddedNS < int64(60*time.Second) {
			consider(s.AddedNS, s.EndNS)
		}
		// Skip huge historical job_queue_wait (e.g. recovered or paused jobs)
		// from pulling the visual origin hours backward.
		if s.Stage == "job_queue_wait" && s.EndNS-s.StartNS > int64(60*time.Second) {
			consider(s.EndNS, s.EndNS)
			continue
		}
		consider(s.StartNS, s.EndNS)
	}
	for _, tt := range timings {
		sNS, eNS := timingBounds(tt)
		consider(sNS, eNS)
	}

	toRel := func(s RawSpan) RelSpan {
		relStart := round3(float64(s.StartNS-originNS) / 1e6)
		relEnd := round3(float64(s.EndNS-originNS) / 1e6)
		dur := s.DurMS
		if dur == 0 && s.EndNS > s.StartNS {
			dur = round3(float64(s.EndNS-s.StartNS) / 1e6)
		}
		return RelSpan{
			ResolveTimings: s.ResolveTimings,
			Stage:          s.Stage,
			Lane:           laneForStage(s.Stage),
			RelStartMS:     relStart,
			RelEndMS:       relEnd,
			DurMS:          round3(dur),
			StartNS:        s.StartNS,
			EndNS:          s.EndNS,
			Codec:          s.Codec,
			Bytes:          s.Bytes,
			WorkMS:         round3(s.WorkMS),
			WaitMS:         round3(s.WaitMS),
			Tracks:         s.Tracks,
			Detail:         s.Detail,
			Err:            s.Err,
		}
	}

	var jobSpans []RelSpan
	trackSpans := map[string][]RawSpan{}
	trackOrder := map[string]int64{}
	trackTimings := map[string]*TrackTiming{}

	for i := range timings {
		tt := timings[i]
		key := trackKey(tt.ItemID, tt.AdamID)
		if key != "" {
			cp := tt
			trackTimings[key] = &cp
			sNS, _ := timingBounds(tt)
			if cur, exists := trackOrder[key]; !exists || (sNS > 0 && (cur == 0 || sNS < cur)) {
				trackOrder[key] = sNS
			}
		}
	}

	for _, s := range spans {
		if s.ItemID == "" {
			jobSpans = append(jobSpans, toRel(s))
			continue
		}
		key := trackKey(s.ItemID, s.AdamID)
		trackSpans[key] = append(trackSpans[key], s)
		if s.StartNS > 0 && (trackOrder[key] == 0 || s.StartNS < trackOrder[key]) {
			trackOrder[key] = s.StartNS
		}
	}

	sortRelSpans(jobSpans)

	keys := make([]string, 0, len(trackOrder))
	for k := range trackOrder {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if trackOrder[keys[i]] != trackOrder[keys[j]] {
			return trackOrder[keys[i]] < trackOrder[keys[j]]
		}
		return keys[i] < keys[j]
	})

	tracks := make([]TrackReport, 0, len(keys))
	var totalBytes int64
	for _, k := range keys {
		tr := buildTrackReport(jobID, trackSpans[k], trackTimings[k], originNS, toRel)
		totalBytes += tr.Bytes
		tracks = append(tracks, tr)
	}

	jr := JobReport{
		JobID:      jobID,
		OriginNS:   originNS,
		EndNS:      endNS,
		WallMS:     round3(float64(endNS-originNS) / 1e6),
		TrackCount: len(tracks),
		TotalBytes: totalBytes,
		JobSpans:   jobSpans,
		Tracks:     tracks,
	}
	jr.Findings = detectJobFindings(&jr)
	return jr
}

func buildTrackReport(jobID string, rawSpans []RawSpan, tt *TrackTiming, originNS int64, toRel func(RawSpan) RelSpan) TrackReport {
	tr := TrackReport{
		StageMS: map[string]float64{},
		Timing:  tt,
	}
	if tt != nil {
		tr.ItemID = tt.ItemID
		tr.AdamID = tt.AdamID
		tr.Title = tt.Title
		tr.Artist = tt.Artist
		tr.Album = tt.Album
		tr.Codec = tt.Codec
		tr.BitDepth = tt.BitDepth
		tr.SampleRate = tt.SampleRate
		tr.Bitrate = tt.Bitrate
		tr.Bytes = tt.Bytes
	}

	var firstNS, lastNS int64
	if tt != nil {
		firstNS, lastNS = timingBounds(*tt)
	}

	var cdnBytes int64
	relSpans := make([]RelSpan, 0, len(rawSpans))
	for _, s := range rawSpans {
		if tr.ItemID == "" && s.ItemID != "" {
			tr.ItemID = s.ItemID
		}
		if tr.AdamID == "" && s.AdamID != "" {
			tr.AdamID = s.AdamID
		}
		if tr.Codec == "" && s.Codec != "" {
			tr.Codec = s.Codec
		}
		if s.Stage == "cdn_download" && s.Bytes > 0 {
			cdnBytes += s.Bytes
		}
		if s.Stage == "commit" && s.Bytes > 0 {
			tr.Bytes = s.Bytes
		} else if tr.Bytes == 0 && s.Bytes > 0 && s.Stage == "cdn_download" {
			tr.Bytes = s.Bytes
		}
		if s.StartNS > 0 && (firstNS == 0 || s.StartNS < firstNS) {
			firstNS = s.StartNS
		}
		if s.EndNS > lastNS {
			lastNS = s.EndNS
		}
		rs := toRel(s)
		relSpans = append(relSpans, rs)
		tr.StageMS[s.Stage] = round3(tr.StageMS[s.Stage] + rs.DurMS)
	}
	// Populate coarse per-stage totals from legacy "track timings" logs that
	// predate perf span instrumentation so -compare still works on them.
	if len(relSpans) == 0 && tt != nil {
		addLegacy := func(stage string, ms int64) {
			if ms > 0 {
				tr.StageMS[stage] = float64(ms)
			}
		}
		addLegacy("track_resolve", tt.ResolveMS)
		addLegacy("select_stream", tt.SelectMS)
		if tt.CDNDownloadMS != nil {
			addLegacy("wait_inflight", tt.WaitInFlightMS)
			addLegacy("wait_download", tt.WaitDownloadMS)
			addLegacy("cdn_download", *tt.CDNDownloadMS)
		} else {
			addLegacy("cdn_download", tt.DownloadMS)
		}
		addLegacy("prepare_keys", tt.KeyWaitMS)
		addLegacy("enrich_wait", tt.EnrichWaitMS)
		addLegacy("decrypt_mux", tt.DecryptMS)
		addLegacy("verify", tt.VerifyMS)
		addLegacy("tag", tt.TagMS)
		addLegacy("commit", tt.CommitMS)
	}
	sortRelSpans(relSpans)
	tr.Spans = relSpans
	tr.Quality = formatQuality(tr.Codec, tr.BitDepth, tr.SampleRate, tr.Bitrate)

	if firstNS > 0 {
		tr.RelStartMS = round3(float64(firstNS-originNS) / 1e6)
	}
	if lastNS > 0 {
		tr.RelEndMS = round3(float64(lastNS-originNS) / 1e6)
	}
	if lastNS > firstNS {
		tr.WallMS = round3(float64(lastNS-firstNS) / 1e6)
	} else if tt != nil && tt.TotalMS > 0 {
		tr.WallMS = float64(tt.TotalMS)
	}

	// Compute CDN throughput strictly from bytes actually transferred during
	// cdn_download attempts so resumed checkpoints never inflate throughput
	// with bytes that were already on disk.
	if dlMS := tr.StageMS["cdn_download"]; dlMS > 0 && cdnBytes > 0 {
		mib := float64(cdnBytes) / (1024 * 1024)
		tr.ThroughputMiBS = round2(mib / (dlMS / 1000.0))
	}

	if hidden := computeHiddenOverlapMS(relSpans, tr.StageMS); hidden > 0 {
		tr.HiddenOverlapMS = round3(hidden)
	}

	tr.Findings = detectTrackFindings(jobID, &tr)
	return tr
}

func detectTrackFindings(jobID string, tr *TrackReport) []Finding {
	label := trackDisplayLabel(tr)
	var findings []Finding
	add := func(sev, code, stage string, impact float64, msg string) {
		findings = append(findings, Finding{
			Severity: sev,
			Code:     code,
			JobID:    jobID,
			ItemID:   tr.ItemID,
			Track:    label,
			Stage:    stage,
			ImpactMS: round3(impact),
			Message:  msg,
		})
	}

	if v := tr.StageMS["enrich_wait"]; v > 25 {
		add("warn", "exposed_enrich_wait", "enrich_wait", v,
			fmt.Sprintf("cover/lyrics enrichment exposed %.1fms tail wait after decrypt+verify", v))
	}
	if v := tr.StageMS["prepare_keys"]; v > 25 {
		add("warn", "exposed_key_wait", "prepare_keys", v,
			fmt.Sprintf("DRM key acquisition blocked decryption for %.1fms", v))
	}
	if v := tr.StageMS["decrypt_tail"]; v > 50 {
		add("warn", "exposed_decrypt_tail", "decrypt_tail", v,
			fmt.Sprintf("live decrypt finished %.1fms after CDN download", v))
	}
	if v := tr.StageMS["decrypt_mux"]; v > 50 {
		add("info", "non_overlapped_decrypt", "decrypt_mux", v,
			fmt.Sprintf("non-overlapped decrypt+mux took %.1fms on critical path", v))
	}
	for _, waitStage := range []string{"wait_inflight", "wait_download", "wait_decrypt"} {
		if v := tr.StageMS[waitStage]; v > 25 {
			add("info", "slot_contention", waitStage, v,
				fmt.Sprintf("waited %.1fms on concurrency semaphore (%s)", v, waitStage))
		}
	}
	if v := tr.StageMS["track_resolve"]; v > 50 {
		add("warn", "per_track_metadata", "track_resolve", v,
			fmt.Sprintf("per-track metadata fetch took %.1fms on critical path", v))
	}
	if v := tr.StageMS["select_stream"]; v > 400 {
		add("info", "slow_stream_select", "select_stream", v,
			fmt.Sprintf("stream selection (/m3u8 or manifest) took %.1fms", v))
	}
	if v := tr.StageMS["alac_repair"]; v > 0 {
		add("warn", "alac_repair_triggered", "alac_repair", v,
			fmt.Sprintf("malformed ALAC packet repair ran (%.1fms)", v))
	}
	for _, sp := range tr.Spans {
		if sp.Err != "" {
			add("warn", "span_error", sp.Stage, sp.DurMS,
				fmt.Sprintf("stage %s failed: %s", sp.Stage, sp.Err))
		}
	}
	return findings
}

func detectJobFindings(jr *JobReport) []Finding {
	var findings []Finding
	var lastTrackEnd float64
	for _, tr := range jr.Tracks {
		if tr.RelEndMS > lastTrackEnd {
			lastTrackEnd = tr.RelEndMS
		}
		findings = append(findings, tr.Findings...)
	}
	for _, sp := range jr.JobSpans {
		if sp.Err != "" {
			findings = append(findings, Finding{
				Severity: "warn",
				Code:     "span_error",
				JobID:    jr.JobID,
				Stage:    sp.Stage,
				ImpactMS: sp.DurMS,
				Message:  fmt.Sprintf("job stage %s failed: %s", sp.Stage, sp.Err),
			})
		}
		if strings.HasPrefix(sp.Stage, "save_") && lastTrackEnd > 0 && sp.RelEndMS > lastTrackEnd+25 {
			over := sp.RelEndMS - lastTrackEnd
			findings = append(findings, Finding{
				Severity: "warn",
				Code:     "cover_outlasted_tracks",
				JobID:    jr.JobID,
				Stage:    sp.Stage,
				ImpactMS: round3(over),
				Message:  fmt.Sprintf("background %s finished %.1fms after the last track", sp.Stage, over),
			})
		}
	}
	return findings
}

func populateSummary(report *Report) {
	var (
		walls       []float64
		throughputs []float64
		stageSums   = map[string]float64{}
		stageCounts = map[string]int{}
		totalBytes  int64
		trackCount  int
	)
	for _, jr := range report.Jobs {
		totalBytes += jr.TotalBytes
		for _, f := range jr.Findings {
			report.Findings = append(report.Findings, f)
			if f.Severity == "warn" {
				report.Summary.WarnCount++
			}
		}
		for _, tr := range jr.Tracks {
			trackCount++
			if tr.WallMS > 0 {
				walls = append(walls, tr.WallMS)
			}
			if tr.ThroughputMiBS > 0 {
				throughputs = append(throughputs, tr.ThroughputMiBS)
			}
			for st, ms := range tr.StageMS {
				stageSums[st] += ms
				stageCounts[st]++
			}
		}
	}
	report.Summary.Jobs = len(report.Jobs)
	report.Summary.Tracks = trackCount
	report.Summary.TotalBytes = totalBytes
	if len(walls) > 0 {
		slices.Sort(walls)
		report.Summary.MeanWallMS = round3(mean(walls))
		report.Summary.P50WallMS = round3(percentile(walls, 0.50))
		report.Summary.P95WallMS = round3(percentile(walls, 0.95))
	}
	if len(throughputs) > 0 {
		report.Summary.MeanThroughputMB = round2(mean(throughputs))
	}
	if len(stageSums) > 0 {
		report.Summary.StageMeanMS = make(map[string]float64, len(stageSums))
		for st, sum := range stageSums {
			report.Summary.StageMeanMS[st] = round3(sum / float64(stageCounts[st]))
		}
	}
}

// compareReports computes before/after deltas for tracks present in both
// baseline and current reports.
func compareReports(baseline, current *Report) *CompareReport {
	baseByKey := map[string]TrackReport{}
	baseJobWall := map[string]float64{}
	for _, jr := range baseline.Jobs {
		for _, tr := range jr.Tracks {
			k := matchTrackKey(&tr)
			if k == "" {
				continue
			}
			if _, exists := baseByKey[k]; !exists {
				baseByKey[k] = tr
				if jr.TrackCount == 1 && jr.WallMS > tr.WallMS {
					baseJobWall[k] = jr.WallMS
				}
			}
		}
	}

	cmp := &CompareReport{BaselineSource: baseline.Source}
	stageBefore := map[string][]float64{}
	stageAfter := map[string][]float64{}

	for _, jr := range current.Jobs {
		for _, tr := range jr.Tracks {
			k := matchTrackKey(&tr)
			base, ok := baseByKey[k]
			if !ok {
				continue
			}
			beforeWall := base.WallMS
			if jw := baseJobWall[k]; jw > beforeWall {
				beforeWall = jw
			}
			afterWall := tr.WallMS
			if jr.TrackCount == 1 && jr.WallMS > afterWall {
				afterWall = jr.WallMS
			}
			delta := afterWall - beforeWall
			pct := 0.0
			if beforeWall > 0 {
				pct = (delta / beforeWall) * 100.0
			}
			bDL := base.StageMS["cdn_download"]
			aDL := tr.StageMS["cdn_download"]
			cmp.Tracks = append(cmp.Tracks, TrackDelta{
				Key:           k,
				Label:         trackDisplayLabel(&tr),
				BeforeWallMS:  round3(beforeWall),
				AfterWallMS:   round3(afterWall),
				DeltaMS:       round3(delta),
				DeltaPct:      round2(pct),
				BeforeDLMS:    round3(bDL),
				AfterDLMS:     round3(aDL),
				BeforeNonDLMS: round3(max(beforeWall-bDL, 0)),
				AfterNonDLMS:  round3(max(afterWall-aDL, 0)),
			})
			cmp.BeforeTotalMS += beforeWall
			cmp.AfterTotalMS += afterWall
			cmp.MatchedTracks++
			seenStages := map[string]bool{}
			for st, v := range base.StageMS {
				stageBefore[st] = append(stageBefore[st], v)
				seenStages[st] = true
			}
			for st, v := range tr.StageMS {
				stageAfter[st] = append(stageAfter[st], v)
				seenStages[st] = true
			}
			for st := range seenStages {
				if _, ok := base.StageMS[st]; !ok {
					stageBefore[st] = append(stageBefore[st], 0)
				}
				if _, ok := tr.StageMS[st]; !ok {
					stageAfter[st] = append(stageAfter[st], 0)
				}
			}
		}
	}
	cmp.BeforeTotalMS = round3(cmp.BeforeTotalMS)
	cmp.AfterTotalMS = round3(cmp.AfterTotalMS)
	cmp.DeltaTotalMS = round3(cmp.AfterTotalMS - cmp.BeforeTotalMS)
	if cmp.BeforeTotalMS > 0 {
		cmp.DeltaTotalPct = round2((cmp.DeltaTotalMS / cmp.BeforeTotalMS) * 100.0)
	}

	stages := make([]string, 0, len(stageBefore))
	for st := range stageBefore {
		stages = append(stages, st)
	}
	sort.Strings(stages)
	for _, st := range stages {
		bm := mean(stageBefore[st])
		am := mean(stageAfter[st])
		if math.Abs(am-bm) < 0.05 && bm < 0.05 && am < 0.05 {
			continue
		}
		cmp.StageDeltas = append(cmp.StageDeltas, StageDelta{
			Stage:    st,
			BeforeMS: round3(bm),
			AfterMS:  round3(am),
			DeltaMS:  round3(am - bm),
		})
	}
	return cmp
}

func laneForStage(stage string) string {
	switch stage {
	case "pending_resolve", "job_queue_wait", "record_resolve", "collection_resolve", "plan_run", "prefetch_metadata":
		return "job_setup"
	case "save_album_cover", "save_artist_cover", "save_playlist_cover", "save_motion_cover", "prefetch_cover":
		return "standalone_cover"
	case "track_resolve", "select_stream", "cdn_download", "decrypt_tail", "decrypt_mux", "verify", "alac_repair", "enrich_wait", "tag", "commit":
		return "audio_main"
	case "enrich_cover", "enrich_lyrics", "prefetch_albums":
		return "enrichment"
	case "prefetch_keys", "prepare_keys":
		return "drm_keys"
	case "live_decrypt_mux":
		return "live_decrypt"
	case "wait_inflight", "wait_download", "wait_decrypt":
		return "slot_wait"
	default:
		return "other"
	}
}

func trackKey(itemID, adamID string) string {
	if itemID != "" {
		return itemID
	}
	return adamID
}

func matchTrackKey(tr *TrackReport) string {
	if tr.AdamID != "" {
		return "adam:" + tr.AdamID
	}
	if tr.Title != "" {
		return "title:" + tr.Artist + " - " + tr.Title
	}
	return tr.ItemID
}

func trackDisplayLabel(tr *TrackReport) string {
	switch {
	case tr.Artist != "" && tr.Title != "":
		return tr.Artist + " — " + tr.Title
	case tr.Title != "":
		return tr.Title
	case tr.AdamID != "":
		return "adam:" + tr.AdamID
	default:
		return tr.ItemID
	}
}

func formatQuality(codec string, bitDepth, sampleRate, bitrate int) string {
	upper := strings.ToUpper(codec)
	switch {
	case bitDepth > 0 && sampleRate > 0:
		khz := float64(sampleRate) / 1000.0
		if khz == math.Trunc(khz) {
			return fmt.Sprintf("%s %d-bit/%.0f kHz", upper, bitDepth, khz)
		}
		return fmt.Sprintf("%s %d-bit/%.1f kHz", upper, bitDepth, khz)
	case codec == "ec3":
		return "Dolby Atmos E-AC-3"
	case bitrate > 0:
		return fmt.Sprintf("%s %d kbps", upper, bitrate/1000)
	default:
		return upper
	}
}

func sortRelSpans(spans []RelSpan) {
	sort.Slice(spans, func(i, j int) bool {
		if spans[i].RelStartMS != spans[j].RelStartMS {
			return spans[i].RelStartMS < spans[j].RelStartMS
		}
		if spans[i].RelEndMS != spans[j].RelEndMS {
			return spans[i].RelEndMS < spans[j].RelEndMS
		}
		return spans[i].Stage < spans[j].Stage
	})
}

func mean(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	var sum float64
	for _, v := range vals {
		sum += v
	}
	return sum / float64(len(vals))
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	idx := p * float64(len(sorted)-1)
	lo := int(math.Floor(idx))
	hi := int(math.Ceil(idx))
	if lo == hi {
		return sorted[lo]
	}
	frac := idx - float64(lo)
	return sorted[lo]*(1-frac) + sorted[hi]*frac
}

func timingBounds(tt TrackTiming) (startNS, endNS int64) {
	if tt.StartNS > 0 || tt.EndNS > 0 {
		return tt.StartNS, tt.EndNS
	}
	if !tt.Time.IsZero() {
		endNS = tt.Time.UnixNano()
		if tt.TotalMS > 0 {
			startNS = endNS - tt.TotalMS*1e6
		} else {
			startNS = endNS
		}
	}
	return startNS, endNS
}

type timeInterval struct {
	start float64
	end   float64
}

func mergeIntervals(in []timeInterval) []timeInterval {
	if len(in) == 0 {
		return nil
	}
	sorted := make([]timeInterval, 0, len(in))
	for _, iv := range in {
		if iv.end > iv.start {
			sorted = append(sorted, iv)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].start != sorted[j].start {
			return sorted[i].start < sorted[j].start
		}
		return sorted[i].end < sorted[j].end
	})
	merged := []timeInterval{sorted[0]}
	for _, iv := range sorted[1:] {
		last := &merged[len(merged)-1]
		if iv.start <= last.end {
			if iv.end > last.end {
				last.end = iv.end
			}
		} else {
			merged = append(merged, iv)
		}
	}
	return merged
}

func unionMinusWaitMS(work, waits []timeInterval) float64 {
	mWork := mergeIntervals(work)
	if len(mWork) == 0 {
		return 0
	}
	mWaits := mergeIntervals(waits)
	var total, exposed float64
	for _, w := range mWork {
		total += w.end - w.start
		for _, wt := range mWaits {
			lo := max(w.start, wt.start)
			hi := min(w.end, wt.end)
			if hi > lo {
				exposed += hi - lo
			}
		}
	}
	return max(total-exposed, 0)
}

// computeHiddenOverlapMS estimates background work hidden behind independent
// foreground stages without crediting exposed join waits (enrich_wait,
// prepare_keys, decrypt_tail) or double-counting concurrent cover/lyrics spans.
func computeHiddenOverlapMS(spans []RelSpan, stageMS map[string]float64) float64 {
	var (
		enrichWork, enrichWaits []timeInterval
		keyWork, keyWaits       []timeInterval
		liveWorkMS              float64
	)
	for _, sp := range spans {
		iv := timeInterval{start: sp.RelStartMS, end: sp.RelEndMS}
		switch sp.Stage {
		case "enrich_cover", "enrich_lyrics":
			enrichWork = append(enrichWork, iv)
		case "enrich_wait":
			enrichWaits = append(enrichWaits, iv)
		case "prefetch_keys":
			keyWork = append(keyWork, iv)
		case "prepare_keys":
			keyWaits = append(keyWaits, iv)
		case "live_decrypt_mux":
			liveWorkMS += sp.WorkMS
		}
	}
	hiddenEnrich := unionMinusWaitMS(enrichWork, enrichWaits)
	hiddenKeys := unionMinusWaitMS(keyWork, keyWaits)
	hiddenDecrypt := max(liveWorkMS-stageMS["decrypt_tail"], 0)
	return hiddenEnrich + hiddenKeys + hiddenDecrypt
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }
