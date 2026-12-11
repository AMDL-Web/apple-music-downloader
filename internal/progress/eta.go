package progress

import (
	"math"
	"time"

	"amdl/internal/domain"
)

// Shared ETA estimator parameters. apps/console/static/js/lib/speed.js mirrors
// the exact same values; TestETAConstantsMatchConsole in tools/repocheck keeps
// both sides in step.
const (
	// RateWindow is how far back rolling-window samples reach.
	RateWindow = 30 * time.Second
	// RateMinWindow is the shortest elapsed span needed before reporting an ETA.
	RateMinWindow = 3 * time.Second
	// RateSampleGap coalesces bursts of sub-second progress events into one
	// trailing bucket while always preserving the oldest anchor sample.
	RateSampleGap = 500 * time.Millisecond
	// RateMinCompletions is the fewest newly completed tracks required inside
	// the completion window before trusting post-download throughput.
	RateMinCompletions = 2
	// RateMinBacklog is the fewest downloaded-but-uncompleted tracks required
	// to treat post-download (key fetch / decrypt / finalize) as an active
	// bottleneck while other tracks are still downloading.
	RateMinBacklog = 2
	// RateSummaryMinCompleted is the fewest completed tracks required in
	// summary-only mode (when per-track items are unavailable) before an
	// inferred backlog may engage post-download throughput while downloads are
	// still in flight.
	RateSummaryMinCompleted = 4
)

const (
	workEpsilon = 1e-6
	// summaryRoundingSlack exceeds the maximum 0.0005 upward error from the
	// API's 3-decimal rounding of job.Progress (internal/api/downloads.go), so
	// pure Resolve progress never spills into a tiny phantom download fraction.
	summaryRoundingSlack = 0.00051
)

// Work summarizes a running job's ETA-relevant work in track-equivalents,
// excluding already-on-disk, unavailable, failed, and cancelled tracks so
// instant skips and permanent failures do not distort remaining-time estimates.
type Work struct {
	// Active is the number of tracks that belong to this run's actual work
	// (completed + still in flight or queued).
	Active int
	// DownloadDone is the cumulative download fraction across Active tracks in
	// [0, Active]. It excludes the instantaneous Resolve flag so catalog lookup
	// completion does not inflate early download speed.
	DownloadDone float64
	// Completed is the number of Active tracks that have completed.
	Completed int
	// Backlog is the number of Active tracks that have finished downloading
	// (download >= 1 or status past downloading) and are still waiting for
	// keys, decrypting, remuxing, saving, or tagging.
	Backlog int
	// SingleProgress is the unclamped post-resolve stage progress in [0, 1]
	// used when Active == 1, where track-completion throughput does not apply.
	SingleProgress float64
	// Summary reports that Work was inferred from scalar job counters and
	// job.Progress without per-track items (as on the overview feed).
	Summary bool
}

// itemDownloadFraction returns one active track's download progress in [0, 1],
// counting any track past the downloading stage (waiting_decrypt onward) as 1.
func itemDownloadFraction(it domain.JobItem) float64 {
	if it.Status == domain.ItemCompleted || it.Progress.Saved {
		return 1
	}
	if rank, ok := statusRank[it.Status]; ok && rank >= statusRank[domain.ItemWaitingDecrypt] {
		return 1
	}
	return clamp01(it.Progress.Download)
}

// singleTrackProgress returns one active track's unclamped progress in [0, 1]
// over the post-resolve stages (Download..Save), using OverallWeights so
// initial Resolve completion does not create a synthetic jump at the start of a
// slow download.
func singleTrackProgress(it domain.JobItem) float64 {
	if it.Status == domain.ItemCompleted || it.Progress.Saved {
		return 1
	}
	s := ItemStages(it)
	postResolveWeight := 1 - OverallWeights[StageResolve]
	if postResolveWeight <= 0 {
		return s.Weighted()
	}
	sum := 0.0
	for st := StageDownload; st < StageCount; st++ {
		sum += OverallWeights[st] * s[st]
	}
	return clamp01(sum / postResolveWeight)
}

// JobWork builds a job's Work snapshot from its per-track items when available,
// or infers it from the scalar job counters and job.Progress (overview feed).
func JobWork(j domain.Job, items []domain.JobItem) Work {
	if len(items) == 0 {
		return jobWorkFromSummary(j)
	}
	var w Work
	var onlyActive domain.JobItem
	var haveOnlyActive bool
	for _, it := range items {
		switch it.Status {
		case domain.ItemSkipped, domain.ItemUnavailable, domain.ItemFailed, domain.ItemCancelled:
			continue
		}
		w.Active++
		if w.Active == 1 {
			onlyActive = it
			haveOnlyActive = true
		} else {
			haveOnlyActive = false
		}
		if it.Status == domain.ItemCompleted || it.Progress.Saved {
			w.Completed++
			w.DownloadDone += 1
			continue
		}
		dl := itemDownloadFraction(it)
		w.DownloadDone += dl
		if dl >= 1 {
			w.Backlog++
		}
	}
	if unlisted := j.TotalItems - len(items); unlisted > 0 {
		w.Active += unlisted
		haveOnlyActive = false
	}
	if w.Active == 1 && haveOnlyActive {
		w.SingleProgress = singleTrackProgress(onlyActive)
	}
	return w
}

func jobWorkFromSummary(j domain.Job) Work {
	total := max(j.TotalItems, 0)
	skipped := max(j.SkippedItems, 0)
	failed := max(j.FailedItems, 0)
	cancelled := max(j.CancelledItems, 0)
	completed := max(j.CompletedItems, 0)
	active := max(total-skipped-failed-cancelled, 0)
	done := min(completed, active)
	w := Work{
		Active:       active,
		DownloadDone: float64(done),
		Completed:    done,
		Summary:      true,
	}
	if active == 0 {
		return w
	}
	if j.Progress == nil {
		if active == 1 && done >= 1 {
			w.SingleProgress = 1
		}
		return w
	}
	p := clamp01(*j.Progress)
	nonDone := active - done
	slack := summaryRoundingSlack * float64(total)
	if active == 1 {
		if done >= 1 {
			w.SingleProgress = 1
			w.DownloadDone = 1
			return w
		}
		inFlight := clamp01(p*float64(total) - float64(skipped) - float64(failed+cancelled) - slack)
		postResolveWeight := 1 - OverallWeights[StageResolve]
		if postResolveWeight > 0 {
			w.SingleProgress = clamp01((inFlight - OverallWeights[StageResolve]) / postResolveWeight)
		} else {
			w.SingleProgress = inFlight
		}
		w.DownloadDone = w.SingleProgress
		return w
	}
	if nonDone <= 0 {
		w.DownloadDone = float64(active)
		return w
	}
	// Subtract the maximum possible contribution of failed/cancelled tracks
	// (each keeps its stopped ItemFraction in job.Progress), the 3-decimal API
	// rounding slack, and any Resolve weight of remaining tracks so neither
	// failed-track residue nor catalog resolution fabricates download
	// throughput. Do not short-circuit p >= 0.99: on 99/100 tracks completed,
	// p hits 0.99 even while the last track has barely started downloading.
	inFlightWeighted := p*float64(total) - float64(skipped) - float64(done) - float64(failed+cancelled) - slack
	dlWeighted := inFlightWeighted - float64(nonDone)*OverallWeights[StageResolve]
	dlAhead := 0.0
	if OverallWeights[StageDownload] > 0 && dlWeighted > 0 {
		dlAhead = min(float64(nonDone), dlWeighted/OverallWeights[StageDownload])
	}
	w.DownloadDone = float64(done) + dlAhead
	w.Backlog = int(math.Floor(dlAhead))
	return w
}

type rateMode uint8

const (
	rateNone rateMode = iota
	rateScalar
	rateWork
)

type sample struct {
	at  time.Time
	val float64
}

type windowRate struct {
	samples []sample
}

func (w *windowRate) reset() {
	w.samples = w.samples[:0]
}

func (w *windowRate) add(at time.Time, val float64) {
	n := len(w.samples)
	if n > 0 {
		last := w.samples[n-1]
		if at.Before(last.at) {
			return
		}
		if val < last.val-1e-9 {
			w.samples = w.samples[:0]
			n = 0
		} else if n >= 2 && at.Sub(w.samples[n-2].at) < RateSampleGap {
			w.samples[n-1] = sample{at: at, val: val}
			w.trim(at)
			return
		}
	}
	w.samples = append(w.samples, sample{at: at, val: val})
	w.trim(at)
}

func (w *windowRate) trim(at time.Time) {
	cut := 0
	for cut < len(w.samples)-2 && at.Sub(w.samples[cut+1].at) > RateWindow {
		cut++
	}
	if cut > 0 {
		w.samples = w.samples[cut:]
	}
}

// rateAt returns dv/dt in units per second over the rolling window, stretching
// the window to now while stalled and returning 0 once the stall exceeds
// RateWindow or when elapsed time / progress delta is too small.
func (w *windowRate) rateAt(now time.Time, minDelta float64) float64 {
	if len(w.samples) < 2 {
		return 0
	}
	last := w.samples[len(w.samples)-1]
	end := last.at
	if now.After(end) {
		if now.Sub(last.at) > RateWindow {
			return 0
		}
		end = now
	}
	cut := 0
	for cut < len(w.samples)-2 && end.Sub(w.samples[cut+1].at) > RateWindow {
		cut++
	}
	first := w.samples[cut]
	dt := end.Sub(first.at)
	dv := last.val - first.val
	if dt < RateMinWindow || dv < minDelta || dv <= 0 {
		return 0
	}
	return dv / dt.Seconds()
}

// Rate estimates the time left for a running job. On multi-track jobs fed via
// AddWork, it tracks download progress and track-completion throughput on two
// independent rolling windows and takes the slower bottleneck bound, gated by
// post-download backlog so slow parallel downloads do not spike when the first
// track finishes. Direct scalar progress callers can still use Add. The zero
// value is ready to use.
type Rate struct {
	mode       rateMode
	scalar     windowRate
	lastScalar float64
	dl         windowRate
	fin        windowRate
	single     windowRate
	lastWork   Work
	lastAt     time.Time
}

// Add records a scalar overall progress in [0, 1] at a moment, dropping samples
// older than RateWindow while keeping the oldest sample inside it as the base.
// Progress that went back (a retry) starts over.
func (r *Rate) Add(at time.Time, progress float64) {
	if r.mode != rateScalar {
		r.mode = rateScalar
		r.scalar.reset()
	}
	if !r.lastAt.IsZero() && at.Before(r.lastAt) {
		return
	}
	r.scalar.add(at, progress)
	r.lastScalar = progress
	r.lastAt = at
}

// AddWork records a job's dual-axis Work snapshot at a moment.
func (r *Rate) AddWork(at time.Time, w Work) {
	if r.mode != rateWork {
		r.mode = rateWork
		r.dl.reset()
		r.fin.reset()
		r.single.reset()
		r.lastWork = Work{}
	} else if !r.lastAt.IsZero() && at.Before(r.lastAt) {
		return
	}
	prev := r.lastWork
	r.lastWork = w
	r.lastAt = at

	if w.Active <= 0 {
		r.dl.reset()
		r.fin.reset()
		r.single.reset()
		return
	}
	if w.Active == 1 {
		if prev.Active != 1 || prev.Summary != w.Summary {
			r.single.reset()
		}
		r.single.add(at, w.SingleProgress)
		return
	}
	// Switching between summary inference and exact per-item download totals
	// changes the download axis definition; reset only the download window and
	// keep completion samples, which measure exact completed tracks in both.
	if prev.Active <= 1 || prev.Summary != w.Summary {
		r.dl.reset()
	}
	r.dl.add(at, w.DownloadDone)

	// Start the completion window only once the first track actually finishes
	// so cold-start latency (initial metadata/cover/key warmup before track #1
	// completes) never depresses post-download throughput.
	if w.Completed >= 1 {
		r.fin.add(at, float64(w.Completed))
	}
}

// Remaining returns the estimated time left as of the most recent sample, or 0
// when there is not enough to go on.
func (r *Rate) Remaining() time.Duration {
	return r.RemainingAt(r.lastAt)
}

// RemainingAt returns the estimated time left evaluated at now, aging the
// window smoothly if no new progress has arrived since the last sample and
// clearing to 0 once stalled past RateWindow.
func (r *Rate) RemainingAt(now time.Time) time.Duration {
	switch r.mode {
	case rateScalar:
		if r.lastScalar >= 1 {
			return 0
		}
		rate := r.scalar.rateAt(now, 0)
		if rate <= 0 {
			return 0
		}
		return durationFromSeconds((1 - r.lastScalar) / rate)
	case rateWork:
		w := r.lastWork
		if w.Active <= 0 || w.Completed >= w.Active {
			return 0
		}
		if w.Active == 1 {
			if w.SingleProgress >= 1 {
				return 0
			}
			rate := r.single.rateAt(now, 0)
			if rate <= 0 {
				return 0
			}
			return durationFromSeconds((1 - w.SingleProgress) / rate)
		}
		dlRem := max(0.0, float64(w.Active)-w.DownloadDone)
		finRem := float64(w.Active - w.Completed)

		dlSec := 0.0
		if dlRem > workEpsilon {
			if rate := r.dl.rateAt(now, 0); rate > 0 {
				dlSec = dlRem / rate
			}
		}

		finSec := 0.0
		var finGated bool
		if w.Summary {
			finGated = dlRem <= workEpsilon || (w.Backlog >= RateMinBacklog && w.Completed >= RateSummaryMinCompleted)
		} else {
			finGated = dlRem <= workEpsilon || w.Backlog >= RateMinBacklog
		}
		if finGated {
			minComp := float64(RateMinCompletions)
			if dlRem <= workEpsilon && w.Active <= RateMinCompletions+1 {
				minComp = 1
			}
			if rate := r.fin.rateAt(now, minComp); rate > 0 {
				finSec = finRem / rate
			}
		}
		return durationFromSeconds(max(dlSec, finSec))
	default:
		return 0
	}
}

func durationFromSeconds(sec float64) time.Duration {
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return 0
	}
	return time.Duration(sec * float64(time.Second))
}
