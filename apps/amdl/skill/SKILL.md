---
name: amdl
description: Download music from Apple Music with the amdl command line or the amdl MCP server - search the catalog, start and follow downloads, check jobs, Apple Music accounts and the local backend. Use when asked to find, download or check Apple Music albums, songs, playlists or artists with amdl, when an amdl command exits non-zero, or when setting amdl up for an agent.
---

# amdl

One amdl server, two ways in:

- **MCP tools** (`search_tools`, `call_read`, `call_write`, `call_destructive`) when this client has the amdl MCP server: use them in a conversation. `search_tools` discovers all 39 capabilities and their input schemas; invoke each capability through its safety tier (`call_read`, `call_write`, or `call_destructive`).
- **The `amdl` command** otherwise, and in shells, scripts and CI. `amdl cli search "<task>"` finds the command for a task; `amdl schema <command>` shows its flags, request and exit codes (`--view full` adds the body and output schemas).

## Download

Find music with search_catalog (or list_artist_albums for an artist hit), pass the hits' url values to start_download, then follow each job_id with wait_for_job, calling it again while it answers done=false.

On the command line:

1. `amdl search "<terms>" --types albums,songs`, then `amdl artists albums <artist_id>` for an artist hit; `amdl albums get <album_id>` lists an album's songs and `amdl playlists get <playlist_id>` a playlist's (the `tracks` key), each with a `url` that downloads it alone; `amdl lookup <url>` previews a pasted link.
2. `amdl download <url>...` starts jobs. A link already queued or running is rejected with `duplicate_active` and the `existing_job_id` to follow. A link whose every track is downloaded answers `already_downloaded` and queues nothing; `amdl library reset <kind> <id> --what audio` downloads it again, and `--codec` is ignored: `amdl library download <kind> <id> --codec <codec>` adds another quality as a second file. A song or artist link answers `pending` with no `job_id`: it is read into records first, and `amdl library pending list` shows it until then.
3. `amdl jobs wait <job_id> --timeout 30m` follows one; `amdl download <url> --wait` does both. Files land on the server's disk.

## Output

- stdout is the result as JSON, the API's own response, and nothing else. `--fields a,b` keeps those keys (`search` and `lookup` hits carry an artwork color palette; `--fields id,name,url` cuts it).
- stderr has progress notes and, on failure, `{"error":{"code","message","hint","details"}}`. The exit status is the class of failure; `error.code` is the exact cause, `error.hint` the next command.

## Before you change anything

- `--dry-run` prints the request and sends nothing.
- A destructive command (delete, logout, reset) stops with exit 10 unless it has `--yes`. Ask the user before you add `--yes`.
- Do not route around a refusal. Exit 10, exit 6 and an Apple Music account that is not signed in are the user's to resolve.

## Exit codes

| Code | Meaning | What to do |
| --- | --- | --- |
| 0 | Done | |
| 1 | Internal error | Report `error.message` |
| 2 | Bad input | Fix the arguments: `amdl schema <command>` |
| 3 | Not found | Check the id |
| 4 | Conflict, such as a login already pending | Wait, or finish what is pending |
| 5 | Server, Apple Music session or a local tool unavailable | `amdl doctor`, then follow its hints |
| 6 | Apple refused the sign-in | Tell the user; see below |
| 7 | The job failed or was cancelled | `amdl jobs get <job_id>` shows each track's error; follow `error.hint`: `amdl jobs retry <job_id>`, or `amdl library resume <kind> <id>` when the record was paused. A link the catalog does not have fails again on a retry |
| 8 | The wait timed out; the job goes on | Wait again |
| 10 | Needs confirmation | Ask the user; add `--yes` only if they agree |
| 130 | Interrupted | |

## Apple ID and sign-in

Apple Music provisioning, sign-in, and FairPlay decryption run natively in pure Go inside the `amdl` backend (`amcore-hiro-go`), with zero external wrapper or QEMU required.

Signing in to Apple is done by a person, never by an agent: do not ask for, type, read or store an Apple ID password or two-step code.

When get_status (or `amdl doctor`) says no Apple Music account is signed in, tell the user to run `amdl wrapper login` in their own terminal, which asks for the password and any two-step code without echoing them, or to sign in directly in the web console's Account page or the Desktop app.

With several Apple IDs signed in, `amdl accounts` (tool `list_accounts`) lists them; the Apple library commands and tools take `--account` (an id, an Apple ID or a region) and use the default account without it.

On a machine with no server running yet, run `amdl service install` to install and start the local background service, then sign in with `amdl wrapper login` (or in the web console / Desktop app).

## Setup and diagnosis

- `amdl doctor` checks the server and its Apple Music session status; every failure carries a hint, and a `simulate` entry says the server writes no files.
- The server is `--server`, else `AMDL_URL`, else the current context (`amdl context list`), else this machine's backend.
- `amdl cli setup` prints the MCP configuration for Claude Code, Codex and other clients, and this skill.
