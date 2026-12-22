package store

import (
	"math"
	"slices"
	"sort"
	"time"
	"unsafe"

	"amdl/internal/domain"
	"amdl/internal/progress"
)

// hotStatus is a compact 1-byte representation of domain.ItemStatus stored in
// the pointer-free itemHot array.
type hotStatus uint8

const (
	hotStatusUnknown hotStatus = iota
	hotStatusQueued
	hotStatusResolving
	hotStatusWaitingDownload
	hotStatusDownloading
	hotStatusWaitingDecrypt
	hotStatusDecrypting
	hotStatusRemuxing
	hotStatusTagging
	hotStatusSaving
	hotStatusCompleted
	hotStatusFailed
	hotStatusSkipped
	hotStatusUnavailable
	hotStatusCancelled
	hotStatusCount
)

// hotStatusRank mirrors internal/progress.statusRank (Saving=7 before Tagging=8).
var hotStatusRank = [hotStatusCount]int8{
	hotStatusUnknown:         -1,
	hotStatusQueued:          0,
	hotStatusResolving:       1,
	hotStatusWaitingDownload: 2,
	hotStatusDownloading:     3,
	hotStatusWaitingDecrypt:  4,
	hotStatusDecrypting:      5,
	hotStatusRemuxing:        6,
	hotStatusTagging:         8,
	hotStatusSaving:          7,
	hotStatusCompleted:       9,
	hotStatusFailed:          -1,
	hotStatusSkipped:         -1,
	hotStatusUnavailable:     -1,
	hotStatusCancelled:       -1,
}

// hotOutcomeRank mirrors internal/progress.outcomeRank (-1 for non-terminal).
var hotOutcomeRank = [hotStatusCount]int8{
	hotStatusUnknown:         -1,
	hotStatusQueued:          -1,
	hotStatusResolving:       -1,
	hotStatusWaitingDownload: -1,
	hotStatusDownloading:     -1,
	hotStatusWaitingDecrypt:  -1,
	hotStatusDecrypting:      -1,
	hotStatusRemuxing:        -1,
	hotStatusTagging:         -1,
	hotStatusSaving:          -1,
	hotStatusCompleted:       0,
	hotStatusFailed:          2,
	hotStatusSkipped:         1,
	hotStatusUnavailable:     4,
	hotStatusCancelled:       3,
}

var hotStatusToDomain = [hotStatusCount]domain.ItemStatus{
	hotStatusUnknown:         "",
	hotStatusQueued:          domain.ItemQueued,
	hotStatusResolving:       domain.ItemResolving,
	hotStatusWaitingDownload: domain.ItemWaitingDownload,
	hotStatusDownloading:     domain.ItemDownloading,
	hotStatusWaitingDecrypt:  domain.ItemWaitingDecrypt,
	hotStatusDecrypting:      domain.ItemDecrypting,
	hotStatusRemuxing:        domain.ItemRemuxing,
	hotStatusTagging:         domain.ItemTagging,
	hotStatusSaving:          domain.ItemSaving,
	hotStatusCompleted:       domain.ItemCompleted,
	hotStatusFailed:          domain.ItemFailed,
	hotStatusSkipped:         domain.ItemSkipped,
	hotStatusUnavailable:     domain.ItemUnavailable,
	hotStatusCancelled:       domain.ItemCancelled,
}

func encodeHotStatus(st domain.ItemStatus) hotStatus {
	switch st {
	case domain.ItemQueued:
		return hotStatusQueued
	case domain.ItemResolving:
		return hotStatusResolving
	case domain.ItemWaitingDownload:
		return hotStatusWaitingDownload
	case domain.ItemDownloading:
		return hotStatusDownloading
	case domain.ItemWaitingDecrypt:
		return hotStatusWaitingDecrypt
	case domain.ItemDecrypting:
		return hotStatusDecrypting
	case domain.ItemRemuxing:
		return hotStatusRemuxing
	case domain.ItemTagging:
		return hotStatusTagging
	case domain.ItemSaving:
		return hotStatusSaving
	case domain.ItemCompleted:
		return hotStatusCompleted
	case domain.ItemFailed:
		return hotStatusFailed
	case domain.ItemSkipped:
		return hotStatusSkipped
	case domain.ItemUnavailable:
		return hotStatusUnavailable
	case domain.ItemCancelled:
		return hotStatusCancelled
	default:
		return hotStatusUnknown
	}
}

// Bit masks for the 5 strictly binary {0, 1} pipeline stages in itemHot.stageBits.
const (
	hotStageResolve uint8 = 1 << iota
	hotStageRemux
	hotStageVerify
	hotStageTag
	hotStageSave
)

// Bit masks for JobWork membership in itemHot.workFlags.
const (
	hotWorkActive uint8 = 1 << iota
	hotWorkDone
	hotWorkBacklog
)

// itemHot is a 64-byte (single cache-line), pointer-free projection of
// domain.JobItem used for O(1) incremental aggregation and cache-friendly
// terminal sorting. Zero pointer fields ensure Go's GC never scans []itemHot.
type itemHot struct {
	stageDownload  float64
	stageDecrypt   float64
	fraction       float64
	completedBytes int64
	transferred    int64
	finishSec      int64
	finishNsec     int32
	index          int32
	status         hotStatus
	stageBits      uint8
	workFlags      uint8
}

// hotFinishKey is a 24-byte pointer-free sort key for rebuilding Album.Runs
// over terminal items without copying domain.JobItem values.
type hotFinishKey struct {
	finishSec  int64
	finishNsec int32
	index      int32
	status     hotStatus
	outcome    uint8
}

func compareHotFinishKey(a, b hotFinishKey) int {
	if a.finishSec != b.finishSec {
		if a.finishSec < b.finishSec {
			return -1
		}
		return 1
	}
	if a.finishNsec != b.finishNsec {
		if a.finishNsec < b.finishNsec {
			return -1
		}
		return 1
	}
	if a.outcome != b.outcome {
		if a.outcome < b.outcome {
			return -1
		}
		return 1
	}
	if a.index != b.index {
		if a.index < b.index {
			return -1
		}
		return 1
	}
	return 0
}

// compSum implements Neumaier compensated summation so O(1) incremental +/-
// updates keep full IEEE-754 precision without drifting across long runs.
type compSum struct {
	sum  float64
	comp float64
}

func (c *compSum) add(x float64) {
	if x == 0 {
		return
	}
	t := c.sum + x
	if math.Abs(c.sum) >= math.Abs(x) {
		c.comp += (c.sum - t) + x
	} else {
		c.comp += (x - t) + c.sum
	}
	c.sum = t
}

func (c compSum) value() float64 {
	return max(0.0, c.sum+c.comp)
}

// recalibrateEvery resets any residual compensation state by resumming the
// contiguous pointer-free []itemHot slice once every 4096 incremental updates.
const recalibrateEvery = 4096

// hotAgg maintains O(1) incremental running aggregates synchronized with Job.hot.
type hotAgg struct {
	statusCounts   [hotStatusCount]int
	stageDone      [5]int // exact integer counts: Resolve, Remux, Verify, Tag, Save
	stageDownload  compSum
	stageDecrypt   compSum
	fractionSum    compSum
	workActive     int
	workCompleted  int
	workBacklog    int
	workDownload   compSum
	activeIndexXOR int
	completedBytes int64
	transferred    int64
	deltaOps       uint32
}

func clamp01(v float64) float64 {
	if v > 0 {
		return min(1, v)
	}
	return 0
}

func projectItemHot(it *domain.JobItem) itemHot {
	st := encodeHotStatus(it.Status)
	p := it.Progress

	var stageBits uint8
	var stageDownload, stageDecrypt, fraction float64

	if st == hotStatusCompleted || st == hotStatusSkipped || st == hotStatusUnavailable {
		stageBits = hotStageResolve | hotStageRemux | hotStageVerify | hotStageTag | hotStageSave
		stageDownload = 1
		stageDecrypt = 1
		fraction = 1
	} else {
		rank := hotStatusRank[st]
		if p.Resolved || rank >= 2 { // ItemWaitingDownload
			stageBits |= hotStageResolve
		}
		if rank >= 4 { // ItemWaitingDecrypt
			stageDownload = 1
		} else {
			stageDownload = clamp01(p.Download)
		}
		if rank >= 6 { // ItemRemuxing
			stageDecrypt = 1
		} else {
			stageDecrypt = clamp01(p.Decrypt)
		}
		if p.Remuxed || rank >= 7 { // ItemSaving
			stageBits |= hotStageRemux
		}
		if p.Verified || rank >= 8 { // ItemTagging
			stageBits |= hotStageVerify
		}
		if p.Tagged || rank >= 9 { // ItemCompleted
			stageBits |= hotStageTag
		}
		if p.Saved || rank >= 9 { // ItemCompleted
			stageBits |= hotStageSave
		}

		if p.Saved {
			fraction = 1
		} else {
			f := 0.0
			if p.Resolved {
				f += progress.OverallWeights[progress.StageResolve]
			}
			f += progress.OverallWeights[progress.StageDownload] * clamp01(p.Download)
			f += progress.OverallWeights[progress.StageDecrypt] * clamp01(p.Decrypt)
			if p.Remuxed {
				f += progress.OverallWeights[progress.StageRemux]
			}
			if p.Verified {
				f += progress.OverallWeights[progress.StageVerify]
			}
			if p.Tagged {
				f += progress.OverallWeights[progress.StageTag]
			}
			fraction = clamp01(f)
		}
	}

	var workFlags uint8
	if st != hotStatusSkipped && st != hotStatusUnavailable && st != hotStatusFailed && st != hotStatusCancelled {
		workFlags |= hotWorkActive
		if st == hotStatusCompleted || p.Saved {
			workFlags |= hotWorkDone
		} else if stageDownload >= 1 {
			workFlags |= hotWorkBacklog
		}
	}

	var completedBytes, transferred int64
	if st == hotStatusCompleted {
		completedBytes = it.FileSize
		transferred = it.FileSize
	} else {
		transferred = p.DownloadBytes
	}

	var finishSec int64
	var finishNsec int32
	if it.UpdatedAt.IsZero() {
		finishSec = math.MaxInt32
	} else {
		finishSec = it.UpdatedAt.Unix()
		finishNsec = int32(it.UpdatedAt.Nanosecond())
	}

	return itemHot{
		stageDownload:  stageDownload,
		stageDecrypt:   stageDecrypt,
		fraction:       fraction,
		completedBytes: completedBytes,
		transferred:    transferred,
		finishSec:      finishSec,
		finishNsec:     finishNsec,
		index:          int32(it.Index),
		status:         st,
		stageBits:      stageBits,
		workFlags:      workFlags,
	}
}

func (h itemHot) stages() progress.Stages {
	var s progress.Stages
	if h.stageBits&hotStageResolve != 0 {
		s[progress.StageResolve] = 1
	}
	s[progress.StageDownload] = h.stageDownload
	s[progress.StageDecrypt] = h.stageDecrypt
	if h.stageBits&hotStageRemux != 0 {
		s[progress.StageRemux] = 1
	}
	if h.stageBits&hotStageVerify != 0 {
		s[progress.StageVerify] = 1
	}
	if h.stageBits&hotStageTag != 0 {
		s[progress.StageTag] = 1
	}
	if h.stageBits&hotStageSave != 0 {
		s[progress.StageSave] = 1
	}
	return s
}

func (h itemHot) singleTrackProgress() float64 {
	if h.workFlags&hotWorkDone != 0 {
		return 1
	}
	s := h.stages()
	postResolveWeight := 1 - progress.OverallWeights[progress.StageResolve]
	if postResolveWeight <= 0 {
		return s.Weighted()
	}
	sum := 0.0
	for st := progress.StageDownload; st < progress.StageCount; st++ {
		sum += progress.OverallWeights[st] * s[st]
	}
	return clamp01(sum / postResolveWeight)
}

func (a *hotAgg) add(idx int, h itemHot) {
	a.statusCounts[h.status]++
	if bits := h.stageBits; bits != 0 {
		if bits&hotStageResolve != 0 {
			a.stageDone[0]++
		}
		if bits&hotStageRemux != 0 {
			a.stageDone[1]++
		}
		if bits&hotStageVerify != 0 {
			a.stageDone[2]++
		}
		if bits&hotStageTag != 0 {
			a.stageDone[3]++
		}
		if bits&hotStageSave != 0 {
			a.stageDone[4]++
		}
	}
	a.stageDownload.add(h.stageDownload)
	a.stageDecrypt.add(h.stageDecrypt)
	a.fractionSum.add(h.fraction)
	if h.workFlags&hotWorkActive != 0 {
		a.workActive++
		a.activeIndexXOR ^= idx
		if h.workFlags&hotWorkDone != 0 {
			a.workCompleted++
			a.workDownload.add(1)
		} else {
			a.workDownload.add(h.stageDownload)
			if h.workFlags&hotWorkBacklog != 0 {
				a.workBacklog++
			}
		}
	}
	a.completedBytes += h.completedBytes
	a.transferred += h.transferred
}

func (a *hotAgg) sub(idx int, h itemHot) {
	a.statusCounts[h.status]--
	if bits := h.stageBits; bits != 0 {
		if bits&hotStageResolve != 0 {
			a.stageDone[0]--
		}
		if bits&hotStageRemux != 0 {
			a.stageDone[1]--
		}
		if bits&hotStageVerify != 0 {
			a.stageDone[2]--
		}
		if bits&hotStageTag != 0 {
			a.stageDone[3]--
		}
		if bits&hotStageSave != 0 {
			a.stageDone[4]--
		}
	}
	a.stageDownload.add(-h.stageDownload)
	a.stageDecrypt.add(-h.stageDecrypt)
	a.fractionSum.add(-h.fraction)
	if h.workFlags&hotWorkActive != 0 {
		a.workActive--
		a.activeIndexXOR ^= idx
		if h.workFlags&hotWorkDone != 0 {
			a.workCompleted--
			a.workDownload.add(-1)
		} else {
			a.workDownload.add(-h.stageDownload)
			if h.workFlags&hotWorkBacklog != 0 {
				a.workBacklog--
			}
		}
	}
	a.completedBytes -= h.completedBytes
	a.transferred -= h.transferred
}

func (a *hotAgg) replace(idx int, oldH, newH itemHot) {
	if oldH.status == newH.status && oldH.stageBits == newH.stageBits && oldH.workFlags == newH.workFlags {
		if oldH.stageDownload != newH.stageDownload {
			a.stageDownload.add(-oldH.stageDownload)
			a.stageDownload.add(newH.stageDownload)
			if newH.workFlags&hotWorkActive != 0 && newH.workFlags&hotWorkDone == 0 {
				a.workDownload.add(-oldH.stageDownload)
				a.workDownload.add(newH.stageDownload)
			}
		}
		if oldH.stageDecrypt != newH.stageDecrypt {
			a.stageDecrypt.add(-oldH.stageDecrypt)
			a.stageDecrypt.add(newH.stageDecrypt)
		}
		if oldH.fraction != newH.fraction {
			a.fractionSum.add(-oldH.fraction)
			a.fractionSum.add(newH.fraction)
		}
		a.completedBytes += newH.completedBytes - oldH.completedBytes
		a.transferred += newH.transferred - oldH.transferred
		a.deltaOps++
		return
	}
	a.sub(idx, oldH)
	a.add(idx, newH)
	a.deltaOps++
}

func (a *hotAgg) litCount() int {
	return a.statusCounts[hotStatusCompleted] +
		a.statusCounts[hotStatusSkipped] +
		a.statusCounts[hotStatusFailed] +
		a.statusCounts[hotStatusCancelled] +
		a.statusCounts[hotStatusUnavailable]
}

func (a *hotAgg) onDiskCount() int {
	return a.statusCounts[hotStatusCompleted] + a.statusCounts[hotStatusSkipped]
}

func sliceDataPtr(items []domain.JobItem) *domain.JobItem {
	if len(items) == 0 {
		return nil
	}
	return unsafe.SliceData(items)
}

func (j *Job) hotOK() bool {
	return j.hotValid && len(j.hot) == len(j.Items) && j.hotItemsPtr == sliceDataPtr(j.Items)
}

func (j *Job) invalidateHot() {
	j.hotValid = false
	j.albumOK = false
}

func (j *Job) ensureHotSynced() {
	if !j.hotOK() {
		j.rebuildHot()
	}
}

func (j *Job) rebuildHot() {
	n := len(j.Items)
	j.hotAgg = hotAgg{}
	j.albumOK = false
	j.runsDirty = true
	j.indexDirty = false
	j.hotValid = true
	if n == 0 {
		j.hot = j.hot[:0]
		if j.itemIdx != nil {
			clear(j.itemIdx)
		}
		j.hotItemsPtr = nil
		return
	}
	if cap(j.hot) >= n {
		j.hot = j.hot[:n]
	} else {
		j.hot = make([]itemHot, n)
	}
	if j.itemIdx == nil {
		j.itemIdx = make(map[string]int, n)
	} else {
		clear(j.itemIdx)
	}
	for i := range j.Items {
		it := &j.Items[i]
		h := projectItemHot(it)
		j.hot[i] = h
		if _, exists := j.itemIdx[it.ID]; !exists {
			j.itemIdx[it.ID] = i
		}
		j.hotAgg.add(i, h)
	}
	j.hotItemsPtr = sliceDataPtr(j.Items)
}

func (j *Job) recalibrateFloats() {
	var stageDownload, stageDecrypt, fractionSum, workDownload compSum
	for i := range j.hot {
		h := &j.hot[i]
		stageDownload.add(h.stageDownload)
		stageDecrypt.add(h.stageDecrypt)
		fractionSum.add(h.fraction)
		if h.workFlags&hotWorkActive != 0 {
			if h.workFlags&hotWorkDone != 0 {
				workDownload.add(1)
			} else {
				workDownload.add(h.stageDownload)
			}
		}
	}
	j.hotAgg.stageDownload = stageDownload
	j.hotAgg.stageDecrypt = stageDecrypt
	j.hotAgg.fractionSum = fractionSum
	j.hotAgg.workDownload = workDownload
	j.hotAgg.deltaOps = 0
}

// applyItemHot updates j.Items and j.hot in O(1) for known item IDs, falling
// back to stable insertion + hot rebuild only for out-of-order new items.
func (j *Job) applyItemHot(it domain.JobItem) (added, metaChanged bool) {
	j.ensureHotSynced()
	if idx, ok := j.itemIdx[it.ID]; ok {
		metaChanged = itemMetaChanged(j.Items[idx], it)
		oldH := j.hot[idx]
		j.Items[idx] = it
		newH := projectItemHot(&j.Items[idx])
		j.hot[idx] = newH
		j.hotAgg.replace(idx, oldH, newH)
		if j.hotAgg.deltaOps >= recalibrateEvery {
			j.recalibrateFloats()
		}
		if oldH.index != newH.index {
			j.indexDirty = true
		}
		if hotOutcomeRank[oldH.status] >= 0 || hotOutcomeRank[newH.status] >= 0 {
			if oldH.status != newH.status ||
				oldH.finishSec != newH.finishSec ||
				oldH.finishNsec != newH.finishNsec ||
				oldH.index != newH.index {
				j.runsDirty = true
			}
		}
		return false, metaChanged
	}

	prevLen := len(j.Items)
	inOrder := !j.indexDirty && (prevLen == 0 || j.Items[prevLen-1].Index <= it.Index)
	j.Items = append(j.Items, it)
	if inOrder {
		newH := projectItemHot(&j.Items[prevLen])
		j.hot = append(j.hot, newH)
		if j.itemIdx == nil {
			j.itemIdx = make(map[string]int, 8)
		}
		j.itemIdx[it.ID] = prevLen
		j.hotAgg.add(prevLen, newH)
		j.hotItemsPtr = sliceDataPtr(j.Items)
		j.runsDirty = true
		return true, true
	}

	sort.SliceStable(j.Items, func(a, b int) bool { return j.Items[a].Index < j.Items[b].Index })
	j.rebuildHot()
	return true, true
}

func (j *Job) exactFractionSum() float64 {
	sum := 0.0
	for i := range j.hot {
		sum += j.hot[i].fraction
	}
	return sum
}

func nearPercentHalf(overall float64) bool {
	v := overall * 100
	frac := v - math.Floor(v)
	return math.Abs(frac-0.5) < 1e-9
}

func (j *Job) overallFromHot() float64 {
	n := len(j.hot)
	mean := 0.0
	if n > 0 {
		mean = j.hotAgg.fractionSum.value() / float64(n)
		if nearPercentHalf(mean) {
			mean = j.exactFractionSum() / float64(n)
		}
	}
	working := n-j.hotAgg.litCount() > 0
	switch {
	case j.Status == domain.JobCompleted:
		return 1
	case working:
		return min(mean, 0.99)
	}
	return mean
}

func (j *Job) overallProgressFromHot() float64 {
	if j.hasAllItems() {
		return j.overallFromHot()
	}
	if j.Status == domain.JobCompleted {
		return 1
	}
	if j.TotalItems <= 0 {
		return 0
	}
	var p float64
	if j.Job.Progress != nil {
		p = min(1, max(0, *j.Job.Progress))
	} else {
		p = min(1, float64(j.CompletedItems+j.SkippedItems)/float64(j.TotalItems))
	}
	if len(j.hot) > 0 {
		cand := min(1, j.hotAgg.fractionSum.value()/float64(j.TotalItems))
		if nearPercentHalf(cand) {
			cand = min(1, j.exactFractionSum()/float64(j.TotalItems))
		}
		p = max(p, cand)
	}
	if j.Status == domain.JobRunning {
		return min(p, 0.99)
	}
	return p
}

func (j *Job) stagesFromHot() progress.Stages {
	var s progress.Stages
	total := max(j.TotalItems, len(j.hot))
	if total == 0 {
		if j.Status == domain.JobCompleted {
			return progress.Stages{1, 1, 1, 1, 1, 1, 1}
		}
		return s
	}
	if len(j.hot) == 0 {
		done := float64(j.CompletedItems+j.SkippedItems) / float64(total)
		for i := range s {
			s[i] = done
		}
		return s
	}
	ft := float64(total)
	s[progress.StageResolve] = float64(j.hotAgg.stageDone[0]) / ft
	s[progress.StageDownload] = j.hotAgg.stageDownload.value() / ft
	s[progress.StageDecrypt] = j.hotAgg.stageDecrypt.value() / ft
	s[progress.StageRemux] = float64(j.hotAgg.stageDone[1]) / ft
	s[progress.StageVerify] = float64(j.hotAgg.stageDone[2]) / ft
	s[progress.StageTag] = float64(j.hotAgg.stageDone[3]) / ft
	s[progress.StageSave] = float64(j.hotAgg.stageDone[4]) / ft
	return s
}

func (j *Job) phaseFromHot() Phase {
	switch j.Status {
	case domain.JobQueued:
		return PhaseQueued
	case domain.JobCompleted:
		return PhaseDone
	case domain.JobFailed:
		return PhaseFailed
	case domain.JobCancelled:
		return PhaseCancelled
	}
	if j.TotalItems == 0 {
		return PhaseResolving
	}
	sc := &j.hotAgg.statusCounts
	down := sc[hotStatusWaitingDownload] + sc[hotStatusDownloading]
	dec := sc[hotStatusWaitingDecrypt] + sc[hotStatusDecrypting]
	fin := sc[hotStatusRemuxing] + sc[hotStatusTagging] + sc[hotStatusSaving]
	switch {
	case down == 0 && dec == 0 && fin > 0:
		return PhaseFinishing
	case dec > down:
		return PhaseDecrypting
	}
	return PhaseDownloading
}

func (j *Job) workFromHot() progress.Work {
	if len(j.hot) == 0 {
		return progress.JobWork(j.Job, nil)
	}
	w := progress.Work{
		Active:       j.hotAgg.workActive,
		DownloadDone: j.hotAgg.workDownload.value(),
		Completed:    j.hotAgg.workCompleted,
		Backlog:      j.hotAgg.workBacklog,
	}
	haveOnlyActive := w.Active == 1
	if unlisted := j.TotalItems - len(j.hot); unlisted > 0 {
		w.Active += unlisted
		haveOnlyActive = false
	}
	if w.Active == 1 && haveOnlyActive {
		if idx := j.hotAgg.activeIndexXOR; idx >= 0 && idx < len(j.hot) && j.hot[idx].workFlags&hotWorkActive != 0 {
			w.SingleProgress = j.hot[idx].singleTrackProgress()
		}
	}
	return w
}

func (j *Job) updateAlbumFromHot(overall float64) {
	total := len(j.hot)
	if total == 0 {
		j.album = progress.Album{Percent: int(math.Round(overall * 100))}
		j.albumOK = true
		j.runsDirty = false
		j.cachedStatus = j.Status
		return
	}
	if total == 1 {
		lit := j.hotAgg.litCount()
		st := j.Items[0].Status
		share := overall
		if lit == 1 {
			share = 1
		}
		var runs []progress.Run
		done := 0.0
		if share > 0 {
			if j.albumOK && !j.runsDirty && len(j.album.Runs) == 1 &&
				j.album.Runs[0].Status == st && j.album.Runs[0].Share == share {
				runs = j.album.Runs
			} else {
				runs = []progress.Run{{Status: st, Share: share}}
			}
			done = min(1, share)
		}
		j.album = progress.Album{
			Total:   1,
			Lit:     lit,
			OnDisk:  j.hotAgg.onDiskCount(),
			Failed:  j.hotAgg.statusCounts[hotStatusFailed],
			Runs:    runs,
			Done:    done,
			Live:    done,
			Percent: int(math.Round(overall * 100)),
		}
		j.albumOK = true
		j.runsDirty = false
		j.cachedStatus = j.Status
		return
	}

	if !j.runsDirty && j.albumOK && j.album.Total == total {
		j.album.Percent = int(math.Round(overall * 100))
		j.album.Live = max(j.album.Done, overall)
		j.cachedStatus = j.Status
		return
	}

	lit := j.hotAgg.litCount()
	if cap(j.finScratch) < lit {
		j.finScratch = make([]hotFinishKey, 0, lit)
	} else {
		j.finScratch = j.finScratch[:0]
	}
	if lit > 0 {
		for i := range j.hot {
			h := &j.hot[i]
			if r := hotOutcomeRank[h.status]; r >= 0 {
				j.finScratch = append(j.finScratch, hotFinishKey{
					finishSec:  h.finishSec,
					finishNsec: h.finishNsec,
					index:      h.index,
					status:     h.status,
					outcome:    uint8(r),
				})
			}
		}
		slices.SortFunc(j.finScratch, compareHotFinishKey)
	}

	var runs []progress.Run
	if len(j.finScratch) > 0 {
		step := 1 / float64(total)
		runs = make([]progress.Run, 0, 4)
		for i := range j.finScratch {
			st := hotStatusToDomain[j.finScratch[i].status]
			if n := len(runs); n > 0 && runs[n-1].Status == st {
				runs[n-1].Share += step
			} else {
				runs = append(runs, progress.Run{Status: st, Share: step})
			}
		}
	}
	done := 0.0
	for _, r := range runs {
		if r.Share > 0 {
			done += r.Share
		}
	}
	done = min(1, done)
	ticks := 0
	if total >= 2 && total <= progress.TickMax {
		ticks = total
	}
	j.album = progress.Album{
		Total:   total,
		Lit:     len(j.finScratch),
		OnDisk:  j.hotAgg.onDiskCount(),
		Failed:  j.hotAgg.statusCounts[hotStatusFailed],
		Runs:    runs,
		Done:    done,
		Live:    max(done, overall),
		Percent: int(math.Round(overall * 100)),
		Ticks:   ticks,
	}
	j.albumOK = true
	j.runsDirty = false
	j.cachedStatus = j.Status
}

// finishRecompute refreshes all derived fields of j in O(1) from j.hotAgg,
// rebuilding Album.Runs lazily only when terminal items changed.
func (j *Job) finishRecompute(now time.Time) {
	j.finishRecomputeWithRate(now, true)
}

func (j *Job) finishRecomputeBatch(now time.Time) {
	j.finishRecomputeWithRate(now, false)
}

func (j *Job) finishRecomputeWithRate(now time.Time, recordWork bool) {
	if j.hotAgg.deltaOps >= recalibrateEvery {
		j.recalibrateFloats()
	}
	if len(j.hot) > 0 && len(j.hot) >= j.TotalItems {
		sc := &j.hotAgg.statusCounts
		j.CompletedItems = sc[hotStatusCompleted]
		j.SkippedItems = sc[hotStatusSkipped] + sc[hotStatusUnavailable]
		j.FailedItems = sc[hotStatusFailed]
		j.CancelledItems = sc[hotStatusCancelled]
	}
	overall := j.overallFromHot()
	j.updateAlbumFromHot(overall)
	j.Stages = j.stagesFromHot()
	if j.hasAllItems() {
		j.Progress = overall
	} else {
		j.Progress = j.overallProgressFromHot()
	}
	if j.Status == domain.JobRunning {
		if recordWork {
			j.rate.AddWork(now, j.workFromHot())
		}
		j.Remaining = j.rate.RemainingAt(now)
	} else {
		j.rate, j.Remaining = progress.Rate{}, 0
	}
}
