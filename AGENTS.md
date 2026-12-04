# amdl

Downloads music from Apple Music: resolve a link, then download, decrypt, remux and
tag each track. Code map: [README reading map](README.md#reading-map); vocabulary:
[GLOSSARY.md](GLOSSARY.md); docs index: [docs/README.md](docs/README.md).

## Layout

- `apps/amdl`: the one binary. `amdl serve` is the backend (`internal/server#Run`,
  REST and SSE under `/api/v1`, SQLite); the other commands are the CLI client.
- `apps/console`: the web console, embedded into the server.
- `apps/desktop`: the desktop app; it embeds the server in standalone mode.
- `apps/site`: the static website.
- `internal/`: the shared Go core. It never imports a product.

## No auth, on purpose

Every endpoint is unauthenticated; access control belongs to the deployment layer
in front of it. Each install serves one user. Don't add auth or multi-user features,
and don't report missing auth in a review.

## Align with Apple Music API

Prefer native Apple Music / `amp-api` fields, relationships, and `views` over
client-side guesswork. Never assume Apple lacks a capability just because an
already-wired endpoint omits a field, and do not introduce title/suffix heuristics
without first checking official APIs and live responses
([docs/agent-rules/apple-music-api.md](docs/agent-rules/apple-music-api.md)).

## Work and commits

- Land work on `main` through a PR from a feature branch or worktree based on
  `origin/main`; never push to `main` directly or bypass branch protection.
- Commits follow Conventional Commits with DCO sign-off (`git commit -s`); keep
  the maintainer's git identity and signing enabled.
- Everything in the repository is English, except `README.zh-CN.md`,
  `apps/site/content/zh-CN.json`, `apps/desktop/locales/*.json`, and release
  notes.
- A DB schema change must preserve every existing row. Confirm impact with the
  maintainer before migrating a real DB, cutting a release, or deleting remote
  resources.

## Topic rules (read on demand)

- **Apple Music catalog, metadata & fixtures** (`internal/applemusic`, `internal/media`):
  [docs/agent-rules/apple-music-api.md](docs/agent-rules/apple-music-api.md)
- **Verification commands, PR format & merge gates**:
  [docs/agent-rules/verification.md](docs/agent-rules/verification.md)
- **UI reproduction & Before/After screenshots** (`apps/desktop`, `apps/console`, `apps/site`, and backend-driven UI catalogs such as `internal/hookpreset`):
  [docs/agent-rules/ui-verification.md](docs/agent-rules/ui-verification.md)
- **Automated PR review rules**: [REVIEW.md](REVIEW.md)
