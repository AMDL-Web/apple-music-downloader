package limits

// Download job priority bands for shared process-wide Semaphore and RequestGate
// pools (lower numeric rank = higher priority; untagged interactive requests
// always outrank every tagged rank):
//
//	untagged                                    Interactive API / UI / playback
//	[JobFinalTrackPriorityBase, +2^32)          Final remaining track of an active job (unfinished == 1, started > 0)
//	[JobTailPriorityBase + (k-1)*2^32, +2^32)   Finishing-tail job with k unstarted tracks left (started > 0)
//	[JobNormalPriorityBase + seq]               Normal active download job ordered by monotonic claim sequence
//	BackgroundPriority                          Background library sync / metadata prefetch
const (
	jobPrioritySeqSpan int64 = 1 << 32

	// JobFinalTrackPriorityBase ranks the final remaining track of an already
	// active download job ahead of other downloads across transfer, extra Range
	// connection, decrypt, and output commit pools.
	JobFinalTrackPriorityBase int64 = 1 << 40

	// JobTailPriorityBase is the base rank for an active download job that has
	// already started transferring and has only a small tail of unstarted
	// tracks remaining.
	JobTailPriorityBase int64 = JobFinalTrackPriorityBase + jobPrioritySeqSpan

	// JobNormalPriorityBase is the base rank for normal active download jobs,
	// ordered strictly by their monotonic claim sequence so batch-submitted
	// jobs never tie on CreatedAt and user queue reordering is honored.
	JobNormalPriorityBase int64 = 1 << 50
)

func clampJobSeq(seq int64) int64 {
	if seq < 0 {
		return 0
	}
	if seq >= jobPrioritySeqSpan {
		return jobPrioritySeqSpan - 1
	}
	return seq
}

// JobNormalPriority returns the baseline pool priority for a job claimed at
// monotonic sequence claimSeq.
func JobNormalPriority(claimSeq int64) int64 {
	return JobNormalPriorityBase + clampJobSeq(claimSeq)
}

// JobTailPriority returns the finishing-tail priority for a job with unstarted
// (>= 1) tracks still waiting to acquire a download slot. Fewer unstarted
// tracks outrank more; ties break by earlier claimSeq.
func JobTailPriority(unstarted int, claimSeq int64) int64 {
	if unstarted < 1 {
		unstarted = 1
	}
	const maxTailBand = 16
	if unstarted > maxTailBand {
		unstarted = maxTailBand
	}
	return JobTailPriorityBase + int64(unstarted-1)*jobPrioritySeqSpan + clampJobSeq(claimSeq)
}

// JobFinalTrackPriority returns the highest download-job priority band for a
// job down to its single remaining unfinished track.
func JobFinalTrackPriority(claimSeq int64) int64 {
	return JobFinalTrackPriorityBase + clampJobSeq(claimSeq)
}

// JobClaimSeq extracts the monotonic claim sequence from a baseline download
// priority produced by JobNormalPriority.
func JobClaimSeq(priority int64) (int64, bool) {
	if priority < JobNormalPriorityBase || priority >= JobNormalPriorityBase+jobPrioritySeqSpan {
		return 0, false
	}
	return priority - JobNormalPriorityBase, true
}
