# Verification and PR Workflow

Detailed verification commands, PR conventions, and merge gates referenced from
[AGENTS.md](../../AGENTS.md). Test layers and golden files are in
[CONTRIBUTING.md](../../CONTRIBUTING.md#tests).

## Verification matrix

Run what the change touches, and state what you could not verify and why.

| Change | Run |
| --- | --- |
| Any Go code | the package's tests, then `make verify` |
| Concurrency (jobs, media pools, events, SSE) | `make race` |
| Desktop UI (`apps/desktop`) | `go run ./apps/desktop -headless -size <WxH> -scale <S> -data <tmp> -wrapper <addr> -theme dark\|light -shots <dir> [-submit <url>]` (or `-demo` if no wrapper is reachable) |
| Web console | `make console-e2e` |
| Backend-driven UI catalogs (`internal/hookpreset`, settings options/domains) | Render and inspect every consuming `apps/desktop` and `apps/console` view (including empty states and dialogs) per [ui-verification.md](ui-verification.md) |
| Docs | `go test ./tools/repocheck/` |
| Scripts, hooks, release tooling | `make node-test` |
| Decryption, wrapper guest, upgrades | `make temaridiff`, `make guestboot`, `make upgradecheck` |
| Dockerfile, dependencies | `make docker`, `make vuln` |

## Pull requests and merges

- Follow [.github/pull_request_template.md](../../.github/pull_request_template.md)
  for every PR description: lead with a concise Before -> After summary of
  behavior changes, summarize touched files in the `Key Changes` table, list
  only genuinely affected contract/risk items (no empty checkbox lists), state
  verified/unverified checks and 1–3 review focus points, and attach rendered
  screenshots (in the PR body or a PR comment) whenever a change touches
  user-visible UI (`apps/console`, `apps/desktop`, `apps/site`, or backend
  catalogs rendered dynamically by them such as `internal/hookpreset`).
- Merge PRs only after `DCO`, `Build and test`, and automated review threads are
  resolved, passing `--match-head-commit` to avoid racing a new push.
- Mark temporary or experimental PRs with the `do-not-merge` label.
