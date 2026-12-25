# Docs

Reference documentation for the server, the web console and the command line. Every page states its
type on the line after its title, and `tools/repocheck` fails when a page is missing
here or its type here disagrees with the page.

| Type | Meaning |
| --- | --- |
| reference | Current facts. When a reference page and the code disagree, the code wins and the page is fixed. |
| runbook | Steps to perform. |
| decision | A settled trade-off; not edited afterwards, superseded by a newer decision. |
| record | A point-in-time measurement or audit, stamped with the commit it was verified at; a snapshot, not maintained. |

| Page | Type | What it covers |
| --- | --- | --- |
| [architecture.md](architecture.md) | reference | Process lifecycle, package responsibilities, API conventions (errors, events, streams), storage, output-path and hook rules |
| [AMDL 高层设计图解](design-guide.zh-Hans.html) | record | Illustrated design guide in Simplified Chinese, third edition (2026-12-16, AMDL `6a500840`). Download the standalone HTML and open it locally. |
| [upgrading-to-2.0.md](upgrading-to-2.0.md) | runbook | Every breaking change from 1.x to 2.0, with old and new shapes and the clients affected |
| [upgrade-migrations.md](upgrade-migrations.md) | runbook | Adding optional major-upgrade guides and migration tools (engineering workflow and user-facing explanation standard) |
| [cli.md](cli.md) | reference | The `amdl` command line: commands, JSON output, exit statuses, confirmation, server selection, the MCP server and the terminal interface |
| [api.md](api.md) | reference | Every endpoint with curl examples, job overrides, error codes, SSE stream semantics |
| [configuration.md](configuration.md) | reference | Config file, runtime, restart and file-only keys, restart, simulate mode |
| [download-pipeline.md](download-pipeline.md) | reference | Stages, retries, codec fallback, concurrency pools, encrypted checkpoints, lyrics, output paths |
| [alac-repair-protocol.md](alac-repair-protocol.md) | reference | Optional vendor-neutral HTTP v2 challenge-response protocol for lossless ALAC escape-frame repair |
| [processing-rules.md](processing-rules.md) | reference | Conditions, presets, JSON import, verification and artist separator migration |
| [processing-rules-ai.md](processing-rules-ai.md) | reference | Agent guide with an executable example, test cases and the [JSON Schema](processing-rules.schema.json) |
| [processing-rules-examples.md](processing-rules-examples.md) | reference | Verified copy-paste processing rule and bundle examples covering all seven processors |
| [media-compatibility.md](media-compatibility.md) | runbook | Major-upgrade checks for M4A and FLAC, external tools, library scanners and official references |
| [media-compatibility-2026-12.md](media-compatibility-2026-12.md) | record | Measured editor round trips, decode results, server imports and known compatibility limits |
| [automation.md](automation.md) | reference | Job hooks and library sync |
| [hook-recipes.md](hook-recipes.md) | reference | Verified `exec` hook recipes for MusicBrainz `RELEASETYPE`, `beets` import and `rclone` archive sync |
| [install.md](install.md) | runbook | Installing the `amdl` binary and desktop app on macOS, Linux and Windows: install scripts, Homebrew and Scoop, the in-process native engine, the background service, upgrade and uninstall |
| [deployment.md](deployment.md) | runbook | Single-container pure-Go Docker deployment (amd64 & arm64), Cloudflare WARP catalog proxy, mounts, `PUID`/`PGID`, config seeding, releases and image tags |
| [benchmarks.md](benchmarks.md) | record | Measured pure-Go pipeline, assembly kernel, memory-mode and end-to-end results |
| [hiro-benchmarks.md](hiro-benchmarks.md) | record | Hiro pure-Go in-process (`amcore-hiro-go`) multi-generation and live benchmark comparison |
| [references.md](references.md) | reference | Outside practices this repo adopted, adapted or declined, and where they landed |

New pages get a row here in the same commit. The website's build and preview steps
are in [apps/site/README.md](../apps/site/README.md). Shared vocabulary is in
[GLOSSARY.md](../GLOSSARY.md).
