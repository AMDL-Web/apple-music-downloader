// Package capability is the one table of what the amdl clients can do: each
// entry names the API operations it calls (internal/api/openapi.yaml), its CLI
// command and its MCP tool, with a safety level and a summary. The CLI builds
// its commands and the MCP server its tools from this table and the embedded
// spec, so neither can drift from the API: TestEveryOperationIsExposed fails
// when an operation has no entry.
package capability

import "strings"

// Safety is how much a capability changes.
type Safety string

// Safety levels. A destructive capability asks for confirmation in a terminal
// and needs --yes elsewhere; the MCP server marks its tool destructive.
const (
	Read        Safety = "read"
	Write       Safety = "write"
	Destructive Safety = "destructive"
)

// Groups lists the domain groups MCP capabilities belong to, in display order.
var Groups = []string{"catalog", "jobs", "library", "apple", "system"}

// Capability is one thing a client can do.
type Capability struct {
	// Command is the CLI command path, such as "jobs list"; empty when the
	// capability has no command.
	Command string `json:"command,omitempty"`
	// Tool is the MCP tool name; empty when the capability has no tool.
	Tool string `json:"tool,omitempty"`
	// Group is the MCP capability domain (one of Groups); empty when Tool is empty.
	Group string `json:"group,omitempty"`
	// Ops are the operationIds it calls; the first is the one its parameters
	// and output come from. Empty for a capability that runs locally.
	Ops    []string `json:"operations,omitempty"`
	Safety Safety   `json:"safety"`
	// Args are the parameters or body fields the command takes positionally,
	// in order; the rest are flags.
	Args    []string `json:"args,omitempty"`
	Summary string   `json:"summary"`
	// ToolSummary is the MCP tool's description when Summary, worded for the
	// command line, would mislead there: it names the shape the tool returns.
	ToolSummary string `json:"tool_summary,omitempty"`
	// Examples are full command lines.
	Examples []string `json:"examples,omitempty"`
}

// ID returns the capability's identifier: its command with dots, such as
// "jobs.list", or its tool name when it has no command.
func (c Capability) ID() string {
	if c.Command == "" {
		return c.Tool
	}
	return strings.ReplaceAll(c.Command, " ", ".")
}

// All is every capability, in the order help lists them.
var All = []Capability{
	{Command: "search", Tool: "search_catalog", Group: "catalog", Ops: []string{"searchCatalog"}, Safety: Read, Args: []string{"term"},
		Summary:  "Search the Apple Music catalog for songs, albums, playlists and artists",
		Examples: []string{`amdl search "igor tyler" --types albums --limit 3`}},
	{Command: "artists albums", Tool: "list_artist_albums", Group: "catalog", Ops: []string{"listArtistAlbums"}, Safety: Read, Args: []string{"artist_id"},
		Summary:  "List an artist's albums, one page at a time",
		Examples: []string{"amdl artists albums 420368335 --limit 50"}},
	{Command: "albums get", Tool: "get_album", Group: "catalog", Ops: []string{"getAlbum"}, Safety: Read, Args: []string{"album_id"},
		Summary:  "Show an album's metadata, its record (how much amdl downloaded), and its tracks (the tracks key) in disc and track order, each with its state and a link that downloads it alone",
		Examples: []string{"amdl albums get 1783644603 --storefront cn"}},
	{Command: "playlists get", Tool: "get_playlist", Group: "catalog", Ops: []string{"getPlaylist"}, Safety: Read, Args: []string{"playlist_id"},
		Summary:  "Show a playlist's metadata, its record, and its tracks (the tracks key) in the playlist's order, each with its state and a link that downloads it alone",
		Examples: []string{"amdl playlists get pl.f4d106fed2bd41149aaacabb233eb5eb --storefront cn"}},
	{Command: "lookup", Tool: "lookup_link", Group: "catalog", Ops: []string{"lookupLink"}, Safety: Read, Args: []string{"url"},
		Summary:  "Preview an Apple Music link (title, artist, cover, track count, and the record that holds it) without downloading",
		Examples: []string{"amdl lookup https://music.apple.com/us/album/igor/1463409338"}},
	{Command: "quality", Tool: "probe_quality", Group: "catalog", Ops: []string{"queryQuality"}, Safety: Read, Args: []string{"url"},
		Summary:  "Show the codecs and audio quality each track of a link can be downloaded in",
		Examples: []string{"amdl quality https://music.apple.com/us/album/igor/1463409338"}},
	{Command: "download", Tool: "start_download", Group: "jobs", Ops: []string{"createDownload", "streamDownloadEvents"}, Safety: Write, Args: []string{"urls"},
		Summary:     "Download songs, albums, playlists, stations or artists by link; --wait blocks until their jobs are done (a pending link has no job yet)",
		ToolSummary: "Add songs, albums, playlists, stations or artists by link and answer at once with {accepted: [{url, status, job_id, resource, hint}], rejected: [{url, status, code, message, existing_job_id}]}; status accepted carries the record's queued run as job_id, pending means the link is read into records first (no job yet), already_downloaded means the record has every track (download_resource with codec adds another quality, reset_resource downloads the files again); for an artist link include picks an Apple Music shelf: all (default, primary shelves excluding appears_on), albums, singles, live, compilations, appears_on or raw; follow each job_id with wait_for_job",
		Examples: []string{
			"amdl download https://music.apple.com/us/album/igor/1463409338 --wait --timeout 20m",
			"amdl download https://music.apple.com/us/artist/x/123 --include albums",
			"amdl search igor --types albums | jq -r '.albums.items[].url' | amdl download -",
		}},
	{Command: "jobs list", Tool: "list_jobs", Group: "jobs", Ops: []string{"listDownloads"}, Safety: Read,
		Summary:     "List download jobs, filtered by status, type or text",
		ToolSummary: "List download jobs as compact rows, filtered by status, type or text: {jobs, total, offset, status_counts}; a row's resource {kind, id} names the record it downloads for (list_library and list_library_playlists list the records); get_job shows one job in full",
		Examples:    []string{"amdl jobs list --status failed --fields id,title,error"}},
	{Command: "jobs get", Tool: "get_job", Group: "jobs", Ops: []string{"getDownload"}, Safety: Read, Args: []string{"job_id"},
		Summary:     "Show one job with its tracks, album progress and each finished track's output path (where the files are)",
		ToolSummary: "Show one job with its album_progress (total tracks; finished, every track that ended, cancelled ones included; done, those with a file; failed; percent) and one short entry per track; detail=full returns every field the API has",
		Examples:    []string{"amdl jobs get job_8f3c... --view full"}},
	{Command: "jobs watch", Ops: []string{"streamDownloadEvents", "streamDownloadsFeed"}, Safety: Read, Args: []string{"job_id"},
		Summary:  "Stream a job's events, or every job's milestones without an id, as NDJSON",
		Examples: []string{"amdl jobs watch job_8f3c... --types item_completed,item_failed"}},
	{Command: "jobs wait", Tool: "wait_for_job", Group: "jobs", Ops: []string{"getDownload", "streamDownloadEvents"}, Safety: Read, Args: []string{"job_id"},
		Summary:     "Wait until a job finishes and print it; the exit status says how it ended",
		ToolSummary: "Wait until a job finishes or timeout_s passes, then answer {done, job}; while done is false the job is still running, so call again",
		Examples:    []string{"amdl jobs wait job_8f3c... --timeout 10m"}},
	{Command: "jobs cancel", Tool: "cancel_job", Group: "jobs", Ops: []string{"cancelDownload"}, Safety: Write, Args: []string{"job_id"},
		Summary:     "Cancel a queued or running job; for a record's run this pauses the record (library resume continues it), and finished tracks stay",
		ToolSummary: "Cancel a queued or running job; for a record's run this pauses the record (resume_resource continues it), and finished tracks stay"},
	{Command: "jobs retry", Tool: "retry_job", Group: "jobs", Ops: []string{"retryDownload"}, Safety: Write, Args: []string{"job_id"},
		Summary: "Download a failed or cancelled job's record again as a new job: its failed, given-up and missing tracks; done tracks stay done. Answers already_downloaded or waiting (no job yet) when it queues nothing"},
	{Command: "jobs move", Tool: "move_job", Group: "jobs", Ops: []string{"moveDownload"}, Safety: Write, Args: []string{"job_id"},
		Summary:     "Change which queued job starts next: put it before or after another queued job, or first or last",
		ToolSummary: "Move a queued job in the run order (set exactly one of before, after, to) and answer {job} with its new queue_order; list the queue in run order with list_jobs sorted by queue_order",
		Examples:    []string{"amdl jobs move job_8f3c... --to first", "amdl jobs move job_8f3c... --before job_2b71..."}},
	{Command: "jobs delete", Tool: "delete_job", Group: "jobs", Ops: []string{"deleteDownload"}, Safety: Destructive, Args: []string{"job_id"},
		Summary:     "Delete a finished job as the apps do: a record's run deletes its record and the record's other runs (library delete), a station's run only itself; files stay",
		ToolSummary: "Delete a finished job as the apps do: a record's run deletes its record and the record's other runs (as delete_resource), a station's run only itself; files stay; answers {status, deleted: record or job, resource?}"},
	{Command: "jobs clear-queue", Tool: "clear_queue", Group: "jobs", Ops: []string{"clearQueue"}, Safety: Destructive,
		Summary:     "Clear the active download queue: stops queued runs (and running ones with --include-running), drops waiting pending adds, removes unstarted records, and pauses partially downloaded ones; files stay",
		ToolSummary: "Clear the active download queue: stops queued runs (and running ones when include_running is true), drops waiting pending adds (unless include_pending is false), removes unstarted records, and pauses partially downloaded ones; files stay; answers {cancelled_runs, paused_records, removed_records, removed_pending, skipped_running}",
		Examples:    []string{"amdl jobs clear-queue --yes", "amdl jobs clear-queue --include-running --yes"}},
	{Command: "jobs clear", Tool: "clear_downloads", Group: "jobs", Ops: []string{"clearDownloads"}, Safety: Destructive,
		Summary:     "Clear finished, failed, or all non-active download records and runs from amdl; active runs are skipped and files on disk stay",
		ToolSummary: "Clear non-active download history for scope (completed, failed or all): removes matching records (writing tombstones for library sync), terminal record-less runs, and (for failed/all) failed pending adds; skips active runs; files stay; answers {removed_records, removed_runs, removed_pending, skipped_active}",
		Examples:    []string{"amdl jobs clear --scope completed --yes", "amdl jobs clear --scope failed --yes", "amdl jobs clear --scope all --yes"}},
	{Command: "library list", Tool: "list_library", Group: "library", Ops: []string{"listLibraryAlbums"}, Safety: Read,
		Summary:     "List the album records amdl keeps, filtered by state, flag, source or text: what is downloaded, never read from the disk",
		ToolSummary: "List album records: {items: [{id, name, artist_name, state, tracks_done, tracks_wanted, tracks_failed, tracks_given_up, tracks_missing, paused, active_job_id, ...}], total}; get_resource shows one with its tracks",
		Examples:    []string{"amdl library list --state partial", "amdl library list --flag given_up,missing --fields id,name,state"}},
	{Command: "library playlists", Tool: "list_library_playlists", Group: "library", Ops: []string{"listLibraryPlaylists"}, Safety: Read,
		Summary:     "List the playlist records amdl keeps, filtered like library list",
		ToolSummary: "List playlist records, filtered like list_library: {items: [{id, name, curator_name, state, tracks_done, tracks_wanted, paused, active_job_id, ...}], total}; get_library_playlist shows one with its songs"},
	{Command: "library music-videos", Tool: "list_library_music_videos", Group: "library", Ops: []string{"listLibraryMusicVideos"}, Safety: Read,
		Summary:     "List the music-video records amdl keeps, filtered like library list",
		ToolSummary: "List music-video records, filtered like list_library: {items: [{id, name, artist_name, state, tracks_done, tracks_wanted, paused, active_job_id, ...}], total}; get_library_music_video shows one with its file slot"},
	{Command: "library get", Tool: "get_resource", Group: "library", Ops: []string{"getLibraryAlbum"}, Safety: Read, Args: []string{"id"},
		Summary:     "Show an album record with its tracks and each one's quality slots (state, codec, path, failures)",
		ToolSummary: "Show one album record (not a playlist or music video: get_library_playlist and get_library_music_video read those): its rollup, sources, last check and tracks, each with files [{slot, audio_state, codec, path, failures, next_attempt_at, last_error}]",
		Examples:    []string{"amdl library get 1463409338"}},
	{Command: "library playlist", Tool: "get_library_playlist", Group: "library", Ops: []string{"getLibraryPlaylist"}, Safety: Read, Args: []string{"id"},
		Summary:     "Show a playlist record with its songs and each one's quality slots",
		ToolSummary: "Show one playlist record (pl. id): its rollup, sources and songs by position, each with files [{slot, audio_state, codec, path, failures, next_attempt_at, last_error}]"},
	{Command: "library music-video", Tool: "get_library_music_video", Group: "library", Ops: []string{"getLibraryMusicVideo"}, Safety: Read, Args: []string{"id"},
		Summary:     "Show a music-video record with its file slot",
		ToolSummary: "Show one music-video record: its rollup, sources, last check and file slot [{slot, audio_state, codec, quality_label, path, failures, next_attempt_at, last_error}]"},
	{Command: "library summary", Tool: "get_library_summary", Group: "library", Ops: []string{"getLibrarySummary"}, Safety: Read,
		Summary:     "Count the records per state and flag, the pending adds, and show the last disk check",
		ToolSummary: "Count the album, playlist and music-video records per state (none, partial, complete) and flag, the pending adds, and the running or last disk check: {albums, playlists, music_videos, pending, check}"},
	{Command: "library add", Ops: []string{"addToLibrary"}, Safety: Write,
		Summary:  "Add links to the library with a codec order, a start-now or an artist's Apple Music shelf (--include all, albums, singles, live, compilations, appears_on or raw); download does the same with --wait",
		Examples: []string{`amdl library add --urls https://music.apple.com/us/artist/x/123 --include albums`}},
	{Command: "library download", Tool: "download_resource", Group: "library", Ops: []string{"downloadLibraryRecord"}, Safety: Write, Args: []string{"kind", "id"},
		Summary:     "Download a record now (--now puts it first), or another quality of its downloaded tracks (--codec)",
		ToolSummary: "Download a record (kind albums, playlists or music-videos, id) now; with codec, add that quality as another file of each downloaded track (songs picks the tracks); now moves the run to the front; resumes a paused record; answers {status: queued, job} (follow job.id with wait_for_job), or {status: already_downloaded} or {status: waiting} when it queues nothing",
		Examples:    []string{"amdl library download albums 1463409338 --now", "amdl library download albums 1463409338 --codec ec3"}},
	{Command: "library reset", Tool: "reset_resource", Group: "library", Ops: []string{"resetLibraryRecord"}, Safety: Destructive, Args: []string{"kind", "id"},
		Summary:     "Download a record's files (audio), lyrics or covers again; a done file is replaced once the new copy is complete",
		ToolSummary: "Reset one record: what is all, audio, lyrics or covers; audio takes slot, songs, codecs (with slot main) and states (missing downloads the missing files again); answers {slots, job}",
		Examples:    []string{"amdl library reset albums 1463409338 --what audio --states missing", "amdl library reset albums 1463409338 --what lyrics"}},
	{Command: "library reset-all", Ops: []string{"resetLibrary"}, Safety: Destructive,
		Summary:  "Reset every record a filter selects, skipping those with an active run",
		Examples: []string{`amdl library reset-all --what audio --filter '{"flag":["missing"]}'`}},
	{Command: "library pause", Tool: "pause_resource", Group: "library", Ops: []string{"pauseLibraryRecord"}, Safety: Write, Args: []string{"kind", "id"},
		Summary:     "Pause a record: its run stops and none starts until library resume; partial downloads resume",
		ToolSummary: "Pause a record (kind albums, playlists or music-videos, id): its queued or running run ends cancelled with the error paused, and none starts until resume_resource; finished tracks stay and partial downloads continue on resume; answers the record"},
	{Command: "library resume", Tool: "resume_resource", Group: "library", Ops: []string{"resumeLibraryRecord"}, Safety: Write, Args: []string{"kind", "id"},
		Summary:     "Resume a paused record",
		ToolSummary: "Resume a paused record (kind albums, playlists or music-videos, id): the scheduler then queues a new run when it needs one, so find its job_id in the answer's active_job_id or with list_jobs (q = the id); answers the record"},
	{Command: "library delete", Tool: "delete_resource", Group: "library", Ops: []string{"deleteLibraryRecord"}, Safety: Destructive, Args: []string{"kind", "id"},
		Summary: "Remove a record and its runs from amdl; its files stay, and the library monitor does not add it back"},
	{Command: "library check", Tool: "check_library", Group: "library", Ops: []string{"startLibraryCheck"}, Safety: Write,
		Summary:     "Check that the stored files of the library, or of one record, are still on disk and mark the missing ones; it runs in the background, and --wait follows it to the end",
		ToolSummary: "Start a disk check of the library, or of one record (kind albums, playlists or music-videos, id): it marks the done files it does not find missing and marks nothing when more than half are gone unless force; answers {check}; read the result with get_library_check, then reset_resource with states [missing] to download them again",
		Examples:    []string{"amdl library check --wait", "amdl library check --kind albums --id 1463409338 --wait"}},
	{Command: "library check-status", Tool: "get_library_check", Group: "library", Ops: []string{"getLibraryCheck"}, Safety: Read,
		Summary:     "Show the running or last disk check",
		ToolSummary: "Show the running or last disk check as {check}, null before the first: it is finished once finished_at is set, and aborted_reason says why it marked nothing; call again while it runs"},
	{Command: "library pending list", Tool: "list_library_pending", Group: "library", Ops: []string{"listLibraryPending"}, Safety: Read,
		Summary: "List adds waiting for a catalog read (songs without their album, artists), and the ones that failed"},
	{Command: "library pending retry", Tool: "retry_library_pending", Group: "library", Ops: []string{"retryLibraryPending"}, Safety: Write, Args: []string{"pending_id"},
		Summary: "Read a failed pending add again"},
	{Command: "library pending delete", Tool: "delete_library_pending", Group: "library", Ops: []string{"deleteLibraryPending"}, Safety: Destructive, Args: []string{"pending_id"},
		Summary: "Drop a pending add"},
	{Command: "library sync get", Tool: "get_library_sync", Group: "library", Ops: []string{"getLibrarySyncStatus"}, Safety: Read,
		Summary: "Show the Apple Music library watcher's status: the master switch and one entry per account"},
	{Command: "library sync reset", Tool: "reset_library_sync", Group: "library", Ops: []string{"resetLibrarySyncAnchor"}, Safety: Destructive,
		Summary:     "Forget an account's library watcher anchor (--account an id, Apple ID or region; the default account without it); the next pass re-anchors and submits nothing",
		ToolSummary: "Forget an account's library watcher anchor (account: an id from list_accounts, or a region; omit for the default account); the next pass re-anchors without submitting historical albums",
		Examples:    []string{"amdl library sync reset --account jp"}},
	{Command: "apple-library list", Tool: "list_apple_library", Group: "apple", Ops: []string{"listAppleLibrary"}, Safety: Read, Args: []string{"kind"},
		Summary:     "List the albums, songs, playlists or artists in your Apple Music account library, from the local copy",
		ToolSummary: "List one kind (albums, songs, playlists or artists) of an Apple Music account's library from amdl's local copy: {kind, items: [{id, catalog_id, url, name, artist_name, ...}], total, offset, synced_at}; account (an id from list_accounts, or a region) picks the account, the default without it; submit an item's url to start_download",
		Examples: []string{
			"amdl apple-library list albums --sort name --limit 20",
			"amdl apple-library list songs --q reol --account jp",
		}},
	{Command: "apple-library tracks", Tool: "list_apple_library_playlist_tracks", Group: "apple", Ops: []string{"listAppleLibraryPlaylistTracks"}, Safety: Read, Args: []string{"playlist_id"},
		Summary:  "List a playlist's tracks from an account's Apple Music library (--account; the default account without it), each with a link that downloads it",
		Examples: []string{"amdl apple-library tracks p.omUlzXO1KA"}},
	{Command: "apple-library sync", Tool: "sync_apple_library", Group: "apple", Ops: []string{"syncAppleLibrary"}, Safety: Write,
		Summary:  "Refresh the local copy of an account's Apple Music library now (--account; the default account without it; full by default); downloads are not touched",
		Examples: []string{"amdl apple-library sync --mode incremental", "amdl apple-library sync --account jp"}},
	{Command: "apple-library download", Tool: "download_apple_library", Group: "apple", Ops: []string{"downloadAppleLibrary"}, Safety: Write, Args: []string{"kind"},
		Summary:     "Queue downloads for all eligible cached Apple Music library items of one kind (albums, songs or playlists), skipping already downloaded, active and unavailable items (--preview returns counts without queueing)",
		ToolSummary: "Queue downloads for all eligible cached Apple Music library items of one kind (albums, songs or playlists), skipping already downloaded, active and unavailable items; set preview=true to inspect counts without queueing; account (an id from list_accounts, or a region) picks the account, the default without it",
		Examples:    []string{"amdl apple-library download albums --preview", "amdl apple-library download songs --q reol --account jp"}},
	{Command: "apple-library status", Tool: "get_apple_library_status", Group: "apple", Ops: []string{"getAppleLibraryStatus"}, Safety: Read,
		Summary:     "Show, for each account, whether its Apple Music library can be read, the last sync and the cached counts",
		ToolSummary: "Show the Apple library sync schedule and, per account (the default first), whether its library can be read, the sync under way, the last sync and the cached counts: {sync_interval_minutes, full_sync_hours, accounts: [{account_id, name, region, default, enabled, available, reason, state, counts, ...}]}"},
	{Command: "logs list", Tool: "get_logs", Group: "system", Ops: []string{"listLogs"}, Safety: Read,
		Summary:  "Read buffered log entries, filtered by level, job, request or text",
		Examples: []string{"amdl logs list --job-id job_8f3c... --level error --limit 20"}},
	{Command: "logs tail", Ops: []string{"streamLogs"}, Safety: Read,
		Summary: "Stream log entries as NDJSON"},
	{Command: "logs export", Ops: []string{"exportLogs"}, Safety: Read,
		Summary:  "Export sanitized diagnostic bundle (.zip) or filtered logs (.jsonl / .log) from the flight recorder",
		Examples: []string{"amdl logs export -o amdl-diagnostics.zip", "amdl logs export --format text --level warn,error -o errors.log"}},
	{Command: "system get", Tool: "get_status", Group: "system", Ops: []string{"getSystem", "getHealth", "getWrapperStatus", "listAccounts", "getLibrarySyncStatus"}, Safety: Read,
		Summary:     "Show the server's version, queue, pools and free space",
		ToolSummary: "Show whether the server is up and ready to download: {system (version, queue, pools, free space), health, wrapper (signed in or not), accounts (as list_accounts), library_sync (per account)}; a section that fails carries its error"},
	{Command: "system health", Ops: []string{"getHealth"}, Safety: Read,
		Summary: "Check that the server and its database answer"},
	{Command: "system stats", Tool: "get_stats", Group: "system", Ops: []string{"getStats"}, Safety: Read,
		Summary: "Show download activity per day, codec and hook"},
	{Command: "system storage-probe", Ops: []string{"probeStorage"}, Safety: Write,
		Summary:  "Benchmark downloads_dir and temp_dir sequential read/write speeds (writes temporary files; pass --refresh to bypass the cache)",
		Examples: []string{"amdl system storage-probe", "amdl system storage-probe --refresh"}},
	{Command: "system test-network", Ops: []string{"testNetworkConfig"}, Safety: Read, Args: []string{"target"},
		Summary:  "Probe connectivity for catalog_proxy, media_cdn_ip or remote_wrapper (defaults to saved config without exposing credentials; pass --value to test a candidate or --token-stdin for a remote wrapper token)",
		Examples: []string{"amdl system test-network catalog_proxy", "amdl system test-network media_cdn_ip --value 17.253.144.10", "amdl system test-network remote_wrapper"}},
	{Command: "system restart", Ops: []string{"restartSystem"}, Safety: Write,
		Summary: "Stop the server and start it again in place, applying the config keys saved for a restart"},
	{Command: "hooks list", Tool: "list_hooks", Group: "system", Ops: []string{"listHooks"}, Safety: Read,
		Summary: "List the configured job hooks"},
	{Command: "hooks switch", Tool: "set_hooks_enabled", Group: "system", Ops: []string{"setHooksEnabled"}, Safety: Write,
		Summary:  "Turn every hook on or off",
		Examples: []string{"amdl hooks switch --enabled=false"}},
	{Command: "hooks presets", Tool: "list_hook_presets", Group: "system", Ops: []string{"listHookPresets"}, Safety: Read,
		Summary: "List the services a webhook can be built for, with the fields each asks for"},
	{Command: "hooks set", Tool: "set_hook", Group: "system", Ops: []string{"updateHook"}, Safety: Write, Args: []string{"name"},
		Summary:  "Create or change a webhook hook, from a preset or a request; omitted fields keep their values, and command hooks are edited in hooks.yaml",
		Examples: []string{`amdl hooks set ntfy --preset ntfy --values '{"topic":"amdl-downloads"}'`, `amdl hooks set jellyfin --events job_finished --url http://jellyfin.local:8096/Library/Refresh --headers '{"Authorization":"MediaBrowser Token=\"KEY\""}'`}},
	{Command: "hooks test", Tool: "test_hook", Group: "system", Ops: []string{"testHook"}, Safety: Write, Args: []string{"name"},
		Summary: "Send a webhook hook once with a sample payload and say whether its endpoint took it"},
	{Command: "hooks delete", Tool: "delete_hook", Group: "system", Ops: []string{"deleteHook"}, Safety: Destructive, Args: []string{"name"},
		Summary: "Delete a webhook hook"},
	{Command: "rules list", Tool: "list_rules", Group: "system", Ops: []string{"listRules"}, Safety: Read,
		Summary: "List configured processing rules in execution order"},
	{Command: "rules catalog", Tool: "list_rule_catalog", Group: "system", Ops: []string{"listRuleCatalog"}, Safety: Read,
		Summary: "List rule presets, actions, fields, JSON schema and the agent guide URL"},
	{Command: "rules guide", Safety: Read,
		Summary: "Print the bundled processing rules guide as Markdown offline"},
	{Command: "rules samples", Tool: "list_rule_samples", Group: "system", Ops: []string{"listRuleSamples"}, Safety: Read,
		Summary: "List recent library tracks for rule previews without reading files"},
	{Command: "rules preview-library", Tool: "preview_rules_library", Group: "system", Ops: []string{"previewRulesLibrary"}, Safety: Read,
		Summary: "Preview saved rules or a draft against library tracks without modifying files"},
	{Command: "rules export", Tool: "export_rules", Group: "system", Ops: []string{"exportRules"}, Safety: Read,
		Summary: "Export ordered processing rules as a portable bundle"},
	{Command: "rules import", Tool: "import_rules", Group: "system", Ops: []string{"importRules"}, Safety: Write,
		Summary:  "Check and append a rule or bundle with new IDs, enabling each imported rule",
		Examples: []string{"amdl rules import --document @bundle.json"}},
	{Command: "rules check", Tool: "check_rule", Group: "system", Ops: []string{"checkRule"}, Safety: Read,
		Summary:     "Validate a rule or bundle and run its tests offline without saving",
		ToolSummary: "Validate a rule or bundle and run its tests in isolation without saving. Check verified and results[].differences. No tests means unverified.",
		Examples:    []string{"amdl rules check --document @rule.json", "amdl rules check --document -"}},
	{Command: "rules set", Tool: "set_rule", Group: "system", Ops: []string{"updateRule"}, Safety: Write, Args: []string{"id"},
		Summary: "Save a checked rule document or update a rule's conditions, ordered actions and tests",
		Examples: []string{
			`amdl rules set credits --document @rule.json --create-only`,
			`amdl rules set credits --conditions '[{"field":"artist_count","op":"gt","value":"1"}]' --actions '[{"processor":"join","params":{"separator":"; ","targets":"artist","apply_to":"tags"}},{"processor":"set","params":{"field":"tag","tag_key":"ORIGINALARTIST","template":"{artist_raw}"}}]'`,
		}},
	{Command: "rules reorder", Tool: "reorder_rules", Group: "system", Ops: []string{"reorderRules"}, Safety: Write,
		Summary:  "Update the execution order of all configured processing rules",
		Examples: []string{`amdl rules reorder --ids strip-album-suffix,year-only`}},
	{Command: "rules preview", Tool: "preview_rules", Group: "system", Ops: []string{"previewRules"}, Safety: Read,
		Summary: "Preview a draft alone or with active rules using the current path and tag settings"},
	{Command: "rules delete", Tool: "delete_rule", Group: "system", Ops: []string{"deleteRule"}, Safety: Destructive, Args: []string{"id"},
		Summary: "Delete a processing rule"},
	{Command: "config get", Tool: "get_config", Group: "system", Ops: []string{"getConfig"}, Safety: Read, Args: []string{"keys"},
		Summary:  "Show the runtime config, or the dotted keys given",
		Examples: []string{"amdl config get download.quality_priority logging.level"}},
	{Command: "config set", Tool: "set_config", Group: "system", Ops: []string{"updateConfig"}, Safety: Write, Args: []string{"changes"},
		Summary:     "Change config keys (key=value, values in YAML); restart keys apply after amdl system restart",
		ToolSummary: "Change config keys: changes maps dotted keys to their new values and the answer is {config: those keys' new values, persisted, pending_restart: keys saved for the next start}",
		Examples:    []string{"amdl config set logging.level=debug download.quality_priority=[alac,aac]"}},
	{Command: "config reload", Ops: []string{"reloadConfig"}, Safety: Write,
		Summary: "Re-read config.yaml on the server and apply its runtime keys"},
	{Command: "accounts", Tool: "list_accounts", Group: "system", Ops: []string{"listAccounts"}, Safety: Read,
		Summary:     "List the Apple Music accounts: id, Apple ID, region, whether it is the default, its state and its library switches",
		ToolSummary: "List the Apple Music accounts, the default first: {accounts: [{id, name (Apple ID), region, position, default, enabled, library_sync, apple_library, state (active or missing), ...}]}; an account's id (or region) is the account argument of the Apple library tools and update_account",
		Examples:    []string{"amdl accounts"}},
	{Command: "accounts set", Tool: "update_account", Group: "system", Ops: []string{"updateAccount"}, Safety: Write, Args: []string{"account_id"},
		Summary:     "Turn an account's library sync or Apple library on or off, or make it the default (account_id: an id, Apple ID or region)",
		ToolSummary: "Change an account (account_id: an id from list_accounts, or a region when one active account serves it): enabled is the master switch for the account; library_sync and apple_library switch its library monitor and Apple library cache; position moves it in the list, 0 makes it the default; answers the account",
		Examples:    []string{"amdl accounts set jp --library-sync on --apple-library on", "amdl accounts set 6f1c3a --default"}},
	{Command: "accounts delete", Tool: "delete_account", Group: "system", Ops: []string{"deleteAccount"}, Safety: Destructive, Args: []string{"account_id"},
		Summary:     "Sign an account out and drop its switches, library sync anchor and Apple library cache; downloaded files and records stay",
		ToolSummary: "Delete an account (account_id: an id from list_accounts, or a region when one active account serves it): signs it out and drops its row, library sync anchor, Apple library cache and stored token; files and records stay; answers {deleted, logged_out}",
		Examples:    []string{"amdl accounts delete jp --yes"}},
	{Command: "accounts subscription", Ops: []string{"getAccountSubscription"}, Safety: Read, Args: []string{"account_id"},
		Summary:  "Check an Apple Music account's subscription status (account_id: an id, Apple ID or region)",
		Examples: []string{"amdl accounts subscription jp"}},
	{Command: "accounts devices list", Ops: []string{"listAccountDevices"}, Safety: Read, Args: []string{"account_id"},
		Summary:  "List Apple ID device slots bound to an account (up to 10; useful when resolving 3058 device-limit errors)",
		Examples: []string{"amdl accounts devices list jp"}},
	{Command: "accounts devices remove", Ops: []string{"removeAccountDevice"}, Safety: Destructive, Args: []string{"account_id", "guid"},
		Summary:  "Unbind a remote device slot by GUID (Apple enforces a 90-day re-association cooldown on unbound devices)",
		Examples: []string{"amdl accounts devices remove jp <guid> --yes"}},
	{Command: "wrapper status", Ops: []string{"getWrapperStatus"}, Safety: Read,
		Summary: "Show Apple Music session readiness, signed-in storefronts and optional remote wrapper status"},
	{Command: "wrapper login", Ops: []string{"loginWrapper"}, Safety: Write,
		Summary:  "Sign in to an Apple ID; a terminal asks for the password and any two-step code without echoing them, a pipe needs --password-stdin",
		Examples: []string{"amdl wrapper login --username me@example.com", "printf '%s\\n' \"$PASSWORD\" | amdl wrapper login --username me@example.com --password-stdin"}},
	{Command: "wrapper 2fa", Ops: []string{"submitWrapperTwoStepCode"}, Safety: Write, Args: []string{"login_id"},
		Summary:  "Submit the two-step code of a login that answered needs_2fa before it expires; the code is asked for in a terminal, else read from stdin",
		Examples: []string{"amdl wrapper 2fa login_1", "printf '%s\\n' \"$CODE\" | amdl wrapper 2fa login_1"}},
	{Command: "wrapper logout", Ops: []string{"logoutWrapper"}, Safety: Destructive,
		Summary: "Sign an account out, by --username (Apple ID) or --account-id (an id, Apple ID or region); amdl keeps its row and switches, accounts delete drops them too"},

	{Command: "migrate list", Tool: "list_migrations", Group: "system", Ops: []string{"listUpgrades"}, Safety: Read,
		Summary:  "List major-upgrade migration tools (such as faststart-m4a-v1 and alac-to-flac-v1) and their scan/run status",
		Examples: []string{"amdl migrate list"}},
	{Command: "migrate scan", Tool: "scan_migration", Group: "system", Ops: []string{"scanUpgrade"}, Safety: Read, Args: []string{"tool_id"},
		Summary:     "Run a read-only header scan for an upgrade migration tool without modifying files; --wait blocks until finished",
		ToolSummary: "Start a read-only header scan for an upgrade migration tool (such as faststart-m4a-v1 or alac-to-flac-v1) without modifying files; poll list_migrations for progress and results",
		Examples:    []string{"amdl migrate scan faststart-m4a-v1 --scope db --wait", "amdl migrate scan alac-to-flac-v1 --scope db --wait"}},
	{Command: "migrate run", Tool: "run_migration", Group: "system", Ops: []string{"runUpgrade"}, Safety: Write, Args: []string{"tool_id"},
		Summary:     "Start an optional upgrade migration tool (such as Faststart M4A remuxing or ALAC-to-FLAC conversion); --wait blocks until finished",
		ToolSummary: "Start an optional upgrade migration tool (such as faststart-m4a-v1 or alac-to-flac-v1) that rewrites or converts audio files on disk; run scan_migration first and poll list_migrations for progress",
		Examples:    []string{"amdl migrate run faststart-m4a-v1 --scope db --preserve-mtime --wait", "amdl migrate run alac-to-flac-v1 --scope db --cover-mode all_jpeg --preserve-mtime --wait"}},
	{Command: "migrate cancel", Tool: "cancel_migration", Group: "system", Ops: []string{"cancelUpgrade"}, Safety: Write, Args: []string{"tool_id"},
		Summary: "Cancel an active upgrade scan or migration run cleanly"},
	{Command: "migrate dismiss", Tool: "dismiss_migration", Group: "system", Ops: []string{"dismissUpgrade"}, Safety: Write, Args: []string{"tool_id"},
		Summary: "Mark an upgrade migration guide dismissed (does not prevent running it later)"},

	{Command: "cli search", Safety: Read, Args: []string{"task"},
		Summary:  "Find the commands for a task, offline; start here",
		Examples: []string{`amdl cli search "retry the failed downloads"`}},
	{Command: "cli commands", Safety: Read, Summary: "List every command and MCP tool with its safety level"},
	{Command: "cli setup", Safety: Read, Summary: "Print the snippets that connect a coding agent to amdl: MCP config and an AGENTS.md note",
		Examples: []string{"amdl cli setup --server nas"}},
	{Command: "schema", Safety: Read, Args: []string{"command"},
		Summary:  "Show a command's flags, API request and exit codes; --view full adds parameter descriptions and the body and output schemas",
		Examples: []string{"amdl schema jobs list"}},
	{Command: "context list", Safety: Read, Summary: "List the saved servers and which one is current"},
	{Command: "context add", Safety: Write, Args: []string{"name", "url"}, Summary: "Save a server under a name and make it current",
		Examples: []string{"amdl context add nas http://192.168.3.5:18570"}},
	{Command: "context use", Safety: Write, Args: []string{"name"}, Summary: "Make a saved server current"},
	{Command: "context remove", Safety: Write, Args: []string{"name"}, Summary: "Forget a saved server"},
	{Command: "doctor", Safety: Read,
		Summary:  "Check what downloading needs: a reachable server, Apple Music session readiness, and storage layout",
		Examples: []string{"amdl doctor", "amdl doctor --server embedded"}},
	{Command: "version", Ops: []string{"getSystem"}, Safety: Read, Summary: "Show this client's and the server's versions"},
	{Command: "serve", Safety: Write, Summary: "Run the amdl backend and web console in this process"},
	{Command: "service install", Safety: Write,
		Summary:  "Run the local backend as a background service that starts at login: launchd, systemd --user, or a logon task on Windows (pass --listen for a fixed or LAN address)",
		Examples: []string{"amdl service install", "amdl service install --listen 0.0.0.0:18080"}},
	{Command: "service uninstall", Safety: Write, Summary: "Remove the background service; the local data stays"},
	{Command: "service start", Safety: Write, Summary: "Start the background service now"},
	{Command: "service stop", Safety: Write, Summary: "Stop the background service until the next login (on Windows, until service start)"},
	{Command: "service status", Safety: Read, Summary: "Show the background service and the local backend: PID, version, URL and log file"},
	{Command: "tui", Safety: Write, Summary: "Open the interactive terminal interface (what amdl alone opens in a terminal)"},
	{Command: "mcp", Safety: Write, Summary: "Serve the amdl tools to an MCP client over stdio",
		Examples: []string{"claude mcp add amdl -- amdl mcp --server nas"}},
}

// NotExposed lists the operations no capability calls, with the reason.
var NotExposed = map[string]string{
	"getMediaCDNOptimize":    "interactive Settings UI polling endpoint for the inline media CDN edge optimizer",
	"startMediaCDNOptimize":  "interactive Settings UI action for discovering and benchmarking media CDN edges",
	"cancelMediaCDNOptimize": "interactive Settings UI cancel helper paired with startMediaCDNOptimize",

	// A media-user-token is a credential: a command would leave it in shell
	// history and a tool in the model's context. The console's account
	// settings set it; accounts lists where each account's comes from.
	"setAccountToken":         "takes a media-user-token, which belongs in the console, not shell history or a model's context",
	"getAccountToken":         "accounts already says where each token comes from; this serves the console before any account is listed",
	"clearAccountToken":       "pairs with setAccountToken, which is console-only",
	"getWASMConsoleStatus":    "serves the browser console switcher banner and Settings card; not a CLI or MCP workflow",
	"installWASMConsole":      "triggers browser-initiated on-demand download of the Beta WASM console bundle; not a CLI or MCP workflow",
	"getFontPackStatus":       "serves the /wasm/ Appearance font setting row; not a CLI or MCP workflow",
	"installFontPack":         "triggers browser-initiated on-demand download of the same-origin WOFF2 UI font pack; not a CLI or MCP workflow",
	"uninstallFontPack":       "removes the server-cached same-origin WOFF2 UI font pack from Settings; not a CLI or MCP workflow",
	"resolvePlayerTrack":      "resolves a track into a local audio token or direct Apple CDN manifest + FairPlay keys for remote/Wasm playback; not a CLI or MCP workflow",
	"resolvePlayerVideo":      "resolves a music video into a direct Apple CDN Classic stream + FairPlay Classic keys or preview URL for remote/Wasm playback; not a CLI or MCP workflow",
	"getPlayerStreams":        "lists playable online audio renditions for the in-player quality picker in remote/Wasm playback; not a CLI or MCP workflow",
	"streamPlayerAudio":       "streams local downloaded audio bytes for remote/Wasm playback; not a CLI or MCP workflow",
	"proxyPlayerAudio":        "optional fallback proxy for allowlisted Apple CDN media URLs when direct client fetch fails; not a CLI or MCP workflow",
	"getPlayerLyrics":         "loads parsed timed lyrics for remote/Wasm playback; not a CLI or MCP workflow",
	"getPlayerSongCredits":    "resolves clickable artist/album links in remote/Wasm playback; not a CLI or MCP workflow",
	"getPlayerSongMotion":     "resolves animated cover video URLs for remote/Wasm playback; not a CLI or MCP workflow",
	"recordPlayerActivity":    "reports opt-in listening history events from remote/Wasm playback; not a CLI or MCP workflow",
	"revokePlayerActivity":    "revokes queued listening history reports when the user opts out; not a CLI or MCP workflow",
	"listThemes":              "syncs Desktop/WASM custom themes and active theme selection; not a CLI or MCP workflow",
	"putTheme":                "saves a Desktop/WASM custom theme from the interactive Theme Studio; not a CLI or MCP workflow",
	"deleteTheme":             "deletes a Desktop/WASM custom theme from the interactive Theme Studio; not a CLI or MCP workflow",
	"setActiveTheme":          "updates the active Desktop/WASM theme selection across clients; not a CLI or MCP workflow",
	"uploadThemeAsset":        "uploads a custom wallpaper image asset for Desktop/WASM themes; not a CLI or MCP workflow",
	"getThemeAsset":           "serves an uploaded custom wallpaper image asset to Desktop/WASM clients; not a CLI or MCP workflow",
	"listDRMCredentials":      "serves the interactive Music Video Settings DRM key pool and capability state; not a CLI or MCP workflow",
	"importDRMCredential":     "uploads binary PlayReady/Widevine private key material (.prd/.wvd), which belongs in Settings rather than shell history or a model's context",
	"reorderDRMCredentials":   "interactive Settings drag-and-drop key priority reorder paired with importDRMCredential",
	"verifyAllDRMCredentials": "interactive Settings action to verify imported DRM credentials against Apple Music",
	"verifyDRMCredential":     "interactive Settings action to verify a single DRM credential against Apple Music",
	"deleteDRMCredential":     "removes an imported DRM credential from the interactive Settings key pool",
}

// Find returns the capability with a command or tool name.
func Find(name string) (Capability, bool) {
	for _, c := range All {
		if c.Command == name || c.Tool == name || c.ID() == name {
			return c, true
		}
	}
	return Capability{}, false
}
