# REVIEW.md

- Prioritize user-observable behavior regressions, weakened or rewritten existing test expectations without stated product intent, concurrency/race bugs, destructive DB migrations, unannounced output-path changes, duplicated/forked `amcore-hiro-go` protocol/media/lyrics/playback/queue state machines inside AMDL (check `AGENTS.md`), and unverified Apple Music catalog or persisted audio-tag heuristics/fabricated defaults (see `internal/applemusic/doc.go`).
- Do not report missing auth (single-user, intentionally unauthenticated), anything CI already enforces, generated/historical files, untouched pre-existing issues, style/naming nits, or speculative micro-edge-cases requiring contrived timing or non-normal call sequences.
- Trace changed behavior through shared callers. Compare with the base and flag unintended effects on other screens, platforms or states. For a fix, check that its regression test triggers the broken path and fails on the observable outcome before the fix.
- Cite `file:line`, group same-class defects, skip already-posted findings, keep re-reviews scoped to prior blockers without inventing new edge-case probes, and start with the actionable count.
