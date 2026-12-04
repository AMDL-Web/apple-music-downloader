# Apple Music API Alignment

Rules for changes touching Apple Music catalog, discovery, metadata, or media
capabilities (`internal/applemusic`, `internal/media`, and artist/album/playlist
surfaces).

## Verify native Apple behavior first

- Before designing client-side filtering, grouping, or metadata inference for any
  behavior Apple Music itself supports (such as artist shelves, release types,
  alternate editions, audio traits, or lyrics), check Apple Music API docs and
  `amp-api.music.apple.com` capabilities (`views`, `relationships`, `include`,
  `extend`, and resource `attributes`) — not just the single endpoint already
  wired in `internal/applemusic`.
- Verify assumptions against live `music.apple.com` / `amp-api` responses across
  at least 2–3 diverse samples (for example, a multi-edition Western catalog
  artist plus CJK/K-Pop releases that omit standard English suffixes).

## Avoid unverified heuristics

- Do not infer catalog semantics from title suffixes (such as ` - Single` or
  ` - EP`), regexes, or track-count rules merely because an existing endpoint
  omits a field.
- Never assert "Apple's API does not provide X" in code comments, PR
  descriptions, or issue replies unless you checked the relevant `views`,
  relationships, and attributes against live catalog behavior.
- A local heuristic or deliberate deviation from Apple's native view (for
  example, bypassing `other-versions` collapsing to preserve alternate editions)
  is acceptable only when you verified the native endpoint first and document in
  code comments and the PR body:
  1. which native endpoints/attributes were checked,
  2. why they were not used (or how they are combined), and
  3. the observed mismatch boundary from live samples.

## Honest test fixtures

- When adding support for new catalog endpoints or attributes, prefer trimmed
  live captures in `internal/applemusic/testdata/` (see
  [internal/applemusic/testdata/README.md](../../internal/applemusic/testdata/README.md))
  over invented titles that contradict Apple's live catalog.
