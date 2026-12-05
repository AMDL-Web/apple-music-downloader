# REVIEW.md

Review guidance for automated PR reviewers (Devin Review, Codex, etc.). Repository
rules live in [AGENTS.md](AGENTS.md); this file defines what to flag, what to skip,
and how to report findings.

## What counts as a defect

- Contract breakage: `internal/api/openapi.yaml` drift, undocumented config keys in
  `configs/config.example.yaml`, DB migrations that drop or corrupt existing rows, or
  unannounced output-path changes that force existing libraries to re-download.
- Concurrency bugs, data races, leaked goroutines or file handles, and broken
  cancellation/error propagation in the download pipeline, SSE streams, or wrapper host.
- Behavior or documentation that disagrees with the changed code.
- Real functional bugs that break normal usage for the intent of this PR.
- Unverified Apple Music heuristics: inferring catalog semantics (such as release
  classification, artist shelves, editions, or media traits) via title suffixes,
  regexes, or client-side guesswork—or claiming "Apple's API does not provide X"
  based only on a single already-wired endpoint—without checking native `amp-api` /
  Apple Music API `views`, relationships, or attributes (see
  [docs/agent-rules/apple-music-api.md](docs/agent-rules/apple-music-api.md)). Do not
  flag documented, live-verified trade-offs where the PR explains why a native view
  or field was deliberately not used.
- Desktop containers with `restFadeTransition` and dynamic `c.Key(...)`: check every state transition and flag cases where two states that both render real content use different keys (causing unmount flicker), where a flight/rest boundary switches `c.Key(...)` and drops an in-progress `AnimateColor`/scroll state, or where raw `.moving` disables async content fades during an opening spring tail instead of gating only initial layout (`!ready`) and exit (`out`) (see [docs/agent-rules/ui-verification.md](docs/agent-rules/ui-verification.md)).
- Backend-driven UI regressions: changes to backend catalogs or schemas rendered dynamically by `apps/desktop` or `apps/console` (e.g. `internal/hookpreset`, settings options, status domains) that introduce orphan grid rows (such as `3+1` instead of `2+2`), layout clipping, or desktop/console parity drift without verifying the rendered surfaces (see [docs/agent-rules/ui-verification.md](docs/agent-rules/ui-verification.md)).

## Do not report

- Anything CI already enforces: `gofmt`, `go vet`, `staticcheck`, unit/integration/race
  tests, `govulncheck`, `tools/repocheck` (links, anchors, `path#Symbol` pointers,
  OpenAPI parity, console CSS token checks), and `make node-test`.
- Missing authentication or multi-user access control: single-user, unauthenticated
  endpoints are intentional ([AGENTS.md](AGENTS.md#no-auth-on-purpose)).
- Generated or historical files: `.github/release-notes/`, golden files updated on
  purpose, lock files, and `docs/` pages marked `> Type: record`.
- Pre-existing issues in code untouched by the PR: mention only as non-blocking notes.
- Speculative edge cases or defensive hardening triggered only by rare inputs,
  hypothetical races, or external service quirks: combine into one optional note, never
  blocking severity.

## How to report

- Cite file path and line numbers as evidence; do not guess behavior from names.
- Group same-class defects in one comment listing every affected location in the PR so
  the author can fix them in one pass.
- Do not repeat findings already posted on this PR; on re-reviews, inspect only the new
  diff since the previous review.
- Keep style or naming suggestions to at most three non-blocking items.
- Start the summary with the number of actionable findings; if none, say so directly.
