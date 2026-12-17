# AMDL processing rules for agents

> Type: reference

[JSON Schema](processing-rules.schema.json)

Write **one** version 1 rule (or a multi-rule bundle when a request
requires separate condition stages, using `{"version": 1, "rules": [...]}`)
for the user's request. Return the JSON on its own or in one `json` code block.
Omit IDs, positions and enable switches. Use exactly the names below. Preserve
meaningful whitespace and existing tests when revising a rule.

**Hard constraints and common pitfalls (read first)**

- **Never infer a release type from a title**: do not set `RELEASETYPE` (or any
  release/album type tag) from title suffixes like ` - EP` or ` - Single`. If
  the user asks for that, explicitly refuse that part and explain why.
- **No scripts or external lookups**: rules cannot execute commands, access the
  filesystem, or call external APIs (such as MusicBrainz or Discogs). Explain
  that external lookups belong in post-download `exec` hooks and omit impossible
  parts.
- **Every condition `value` and action `params` entry is a JSON string**: quote
  numbers and booleans (`"op": "ge", "value": "24"`, `"max_items": "3"`,
  `"case_sensitive": "false"`). Numeric operators are `gt`, `ge`, `lt`, `le`
  (never `gte`/`lte`). By contrast, integer fields inside `tests[].input` (such
  as `track_number`, `bit_depth`, `sample_rate`) are JSON integers (`1`, `24`).
- **Damaged ALAC checks**: match damaged tracks with
  `{"field": "alac_status", "op": "eq", "value": "damaged"}` (never
  `alac_broken == "true"`; `alac_broken` holds a diagnostic string such as
  `"result=damaged; frames=10"`).
- **Action syntax gotchas**: for `map`, put `"entries": {"in": "out"}` at the
  action level alongside `processor` and `params` (prefer `map` with optional
  `"case_sensitive": "false"` over chained `text_replace` regexes). For
  `extract`, `field` is the **destination** (default `"tag"` + `tag_key`) and
  `from` is the **source** field (e.g. `"field": "tag", "tag_key": "VERSION",
  "from": "album"`).
- **Strict test `input` whitelist**: test `input` rejects unknown keys (exit 2).
  Never put `release_year` in `input` (pass `release_date` instead; `release_year`
  is derived from it), and never put custom tag keys, `tags`, or `custom_tags`
  in `input`.

## Verify before handing back the rule

1. Write a positive case and a counterexample. Assert the user's expected
   output, including fields that must stay unchanged. For a path-only change,
   check that tags retain their values. For a tag-only change, assert
   `"path_changed": false`. Add an edge case when relevant.
2. Run the **exact document** with one of the read-only methods below.
   Check `verified`, `results[].differences` and, for bundles, each
   `rules[].results[].differences` entry. Fix the rule and
   rerun the same cases. Do not weaken the user's expectations to get a pass.
3. Report what you ran. Zero tests means only the syntax and semantics were
   checked. Without access to a runner, label the rule unverified and let the
   user paste it into **Settings → Processing rules → Add rule → Import JSON**.
   Pasting runs the tests before saving.
4. A check never saves a rule. Only with permission, create a new rule using
   `amdl rules set my-rule --document @rule.json --create-only` or
   `call_write` with `set_rule`, `id`, `document` and `create_only: true`.
   Read it back with `list_rules`. Confirm the target before editing an existing
   rule. A document replaces its conditions, actions and tests.
   To append a checked bundle with permission, use `amdl rules import
   --document @bundle.json` or `call_write` with `import_rules`. Repeating
   this creates additional enabled rules with fresh IDs.

**Offline CLI** — `amdl rules check --document @rule.json` or pipe the JSON
into `amdl rules check --document -`. Exit 0 means a valid document with no
failing tests, 1 means a failed assertion and 2 means invalid input. The report
goes to stdout. Check stderr for errors.

**MCP** — use `call_read` with `{"tool":"check_rule","arguments":{"document":"…"}}`.
Pass the entire JSON as a string. Discover the running server's guide URL, schema
and presets via `call_read` with `{"tool":"list_rule_catalog"}`. The server's
catalog takes precedence over a different version of this page.

**HTTP** — `POST /api/v1/rules/check` with `{"document":"…"}`. HTTP 422
identifies invalid input. HTTP 200 includes `kind`, the normalized `document` or `bundle`,
`verified` and `results`. An assertion mismatch also returns HTTP 200.
Each result gives `passed`, `actual` and a list of `field`, `expected` and
`actual` differences. The interactive `preview_rules` operation additionally
shows how a draft interacts with saved settings and other enabled rules.
Use `list_rule_samples` and `preview_rules_library` to check the impact on
library tracks without reading files. Use `export_rules` to obtain saved
documents in execution order. Keep bundle-level tests in the original file.

## Example

Strip a trailing store suffix from the album title and preserve the original
only when a suffix is present. Keep a title containing the same words in the
middle intact.

```json
{
  "version": 1,
  "name": "Clean album names and keep the original",
  "match": "any",
  "conditions": [
    {"field": "album", "op": "suffix", "value": " - Single"},
    {"field": "album", "op": "suffix", "value": " - EP"}
  ],
  "actions": [
    {"processor": "text_replace", "params": {
      "field": "album", "apply_to": "both", "match_mode": "regex",
      "pattern": "( - (Single|EP))+$", "replacement": ""
    }},
    {"processor": "set", "params": {
      "field": "tag", "tag_key": "ORIGINALALBUM", "template": "{album_raw}", "mode": "if_empty"
    }}
  ],
  "tests": [
    {
      "name": "Suffix",
      "input": {"album": "Midnight - EP", "album_artist": "A", "title": "Intro"},
      "expect": {
        "matched": true, "album_folder": "A/Midnight", "track_file": "01. Intro.m4a",
        "tags": {"ALBUM": "Midnight", "ORIGINALALBUM": "Midnight - EP"}
      }
    },
    {
      "name": "Middle of title",
      "input": {"album": "Midnight - EP (Live)"},
      "expect": {
        "matched": false, "path_changed": false,
        "tags": {"ALBUM": "Midnight - EP (Live)", "ORIGINALALBUM": null}
      }
    }
  ]
}
```

## Document and execution

- The required fields for a single rule are `version` (integer 1) and
  `actions` (1–32). Optional fields are `name` (up to 80 characters), `match`
  (`all` by default or `any`), `conditions` (0–32) and `tests` (0–32). Keep a
  single rule under 128 KiB. A multi-rule bundle uses `version`,
  `rules` (1–32 single-rule documents) and optional top-level
  `tests` (run sequentially across the combined pipeline; omit `matched` on
  bundle tests), up to 1 MiB total. Keys are case sensitive. Duplicate and
  unknown keys are errors.
- Each condition has `field`, `op`, and either a string `value` (for scalar
  comparisons) or a `values` array of 1–64 non-empty strings (for `in` and
  `not_in`). Omit both `value` and `values` for `empty` and `not_empty`. No
  conditions means always. Conditions read original values. Missing or empty
  fields match only `empty`, even for `ne` and `not_in`.
- Condition fields · `album`, `title`, `artist`, `album_artist`, `genre`, `release_year`, `release_date`, `album_id`, `artist_count`, `album_artist_count`, `is_compilation`, `album_track_count`, `content_rating`, `apple_digital_master`, `has_lyrics`, `track_number`, `track_count`, `disc_number`, `disc_count`, `genres`, `audio_traits`, `codec`, `quality`, `alac_broken`, `alac_status`, `bad_frames`, `bit_depth`, `sample_rate`, `label`, `isrc`, `upc`, `composer`
- Boolean fields · `is_compilation`, `apple_digital_master`, `has_lyrics` · record only `"true"` or empty (never
  `"false"`, because unknown cannot be distinguished from false); use
  `not_empty`, `empty`, or `eq "true"`.
- List fields · `genres`, `audio_traits` · support only `in`, `not_in`, `empty` and
  `not_empty`, using exact member equality so `"lossless"` never matches
  `"hi-res-lossless"`.
- Numeric fields · `release_year`, `artist_count`, `album_artist_count`, `album_track_count`, `track_number`, `track_count`, `disc_number`, `disc_count`, `bad_frames`, `bit_depth`, `sample_rate` · support `gt`, `ge`, `lt` and `le` (never
  `gte`/`lte`) with base-10 integer strings (e.g. `"value": "24"`, never JSON
  numbers).
- ALAC diagnostics · `alac_status` is `"damaged"` when ALAC damage was detected
  and empty otherwise; `alac_broken` holds the raw diagnostic report string
  (e.g. `"result=damaged; frames=10"`), never `"true"`. Always match damaged
  tracks with `alac_status` `eq` `"damaged"` (or `alac_broken` `not_empty`).
- Operators · `eq`, `ne`, `in`, `not_in`, `contains`, `prefix`, `suffix`, `regex`, `empty`, `not_empty`, `gt`, `ge`, `lt`, `le`
- Text comparisons are case sensitive. `gt`, `ge`, `lt` and `le` use base-10
  integers. Regexes use Go syntax, up to 256 bytes. Escape backslashes in JSON.
- Use just seven operations. `set` builds a whole value, `text_replace`
  edits matching text, `join` combines a structured list, `extract` pulls
  matched regex text from another field or tag (skipping when unmatched),
  `map` replaces exact values via an `entries` lookup table (skipping when
  unmatched), `normalize` applies Unicode NFC / width folding / whitespace
  cleanup, and `remove_tag` explicitly omits a tag. Preset names are never
  processor IDs.
- Each action has a `processor` and a string-to-string `params` object.
  Omit parameters to use the indicated defaults. Use only the keys for
  the chosen destination. In particular, omit `apply_to` for a named tag.
- With `field: "tag"`, specify `tag_key`. This edits one final tag after
  verification. `remove_tag` always runs here and needs just `tag_key`.
  All other targets edit output fields before path expansion and tag
  construction. For example, changing `album` with `apply_to: "tags"`
  affects both ALBUM and ALBUMSORT. Targeting tag ALBUM affects only ALBUM.
- Put output actions before final tag actions. Across rules, all output
  actions run first, then all tag actions. Each stage follows list order.
  Paths and tags have separate current values.
- Output actions can use only output fields in conditions and templates.
  An album folder cannot depend on track fields (`artist`, `artist_count`, `title`, `genre`, `genres`, `content_rating`, `apple_digital_master`, `has_lyrics`, `track_number`, `track_count`, `disc_number`, `disc_count`, `audio_traits`), including
  their raw forms. Use `apply_to: "tags"` for track-dependent album edits.
  Genre is a tag. Audio facts such as bit depth require tag actions.
- In a template, `{album}` reads the current album and `{album_raw}` reads
  the original. A missing variable skips the action. `{?field}` requires
  a nonempty value without inserting it. Use `{{` and `}}` for literal braces.
- Use `{album_artist|artist}` for the first nonempty value in a fixed order.
  Only an explicit final `|` allows a missing value to insert nothing, as in
  `Broken {alac_frames|}`. Every alternative must be available at the target
  stage and safe for the chosen folder, even if the first one usually exists.
- Named tag templates can read any editable text tag. `{tag:CREDITS}` sees
  previous writes and removals. `{initial:ALBUM}` reads the value after
  output actions and before any named tag edits. For example, use `join` to
  write CREDITS, then `set` another tag to `{tag:CREDITS|album_artist} [{release_year}]`.
  Managed container keys are unavailable. Disabled tags are filtered last.
- Expansions are single-pass. Templates and replacement strings are limited
  to 4096 bytes. Replacements, templates and appends that would produce
  more than 64 KiB in one field leave its previous value unchanged.
- Output template fields · `album`, `title`, `artist`, `album_artist`, `genre`, `release_year`, `release_date`, `album_id`, `artist_count`, `album_artist_count`, `is_compilation`, `album_track_count`, `content_rating`, `apple_digital_master`, `has_lyrics`, `track_number`, `track_count`, `disc_number`, `disc_count`, `genres`, `audio_traits`, `album_raw`, `title_raw`, `artist_raw`, `album_artist_raw`, `genre_raw`
- Additional tag template fields · `codec`, `quality`, `alac_broken`, `alac_status`, `bad_frames`, `bit_depth`, `sample_rate`, `label`, `isrc`, `upc`, `composer`, `alac_frames`, `alac_format`, `copyright`, `date`, `release_time`
- `join` with `field: "source"` formats each selected display field only
  when it has multiple credits. It preserves earlier explicit rewrites,
  sort names and multi-value tags. To write a separate tag from a structured
  list, use `field: "tag"`, `source` (`artist`, `album_artist`, `genres` or
  `audio_traits`) and `tag_key`. This uses the original list, including a
  single item. Never split a display string. Optional `max_items` (string `"1"`–`"64"`,
  never a JSON number) caps the joined entries; optional `overflow` appends a
  literal suffix only when items are truncated. Separators and overflow suffixes
  are at most 32 bytes without control characters. Reserved filename characters
  such as `/` are allowed only for named tags.
- `set` on a named tag can replace it (`mode: "set"`), append a distinct value
  joined with `"; "` (`mode: "append"`, e.g. `"A; B"`, never space-separated),
  or write only if empty (`mode: "if_empty"`). `text_replace` reads the current
  value. For a named tag, `on_empty: "original"` can use its value before tag
  actions if it is now empty. A missing match or empty result leaves the
  tag alone. Use `remove_tag` for explicit removal.
- Prefer `map` (with action-level `entries`, sibling of `processor` and `params`,
  and optional `params.case_sensitive: "false"`) for exact value lookup tables
  instead of repeating `text_replace` regexes.
- For a year-only DATE, use `text_replace` with `field: "tag"`,
  `tag_key: "DATE"`, `match_mode: "regex"`, `pattern: "(?s)^\\s*([0-9]{4}).*$"`
  and `replacement: "$1"`. This preserves RELEASETIME. To keep up to a month
  or day, add `(-[0-9]{2})?` or `(-[0-9]{2}){0,2}` inside the first capture.
- Tag keys are 1–64
  ASCII letters, digits, spaces, underscores or hyphens. The following
  keys and `REPLAYGAIN_` names are managed by AMDL and cannot be edited
  as text tags · `ALACBROKEN`, `ALBUMARTISTS`, `ALBUMID`, `ARTISTID`, `ARTISTS`, `COMPILATION`, `DISCNUMBER`, `DISCTOTAL`, `EXPLICIT`, `ITUNESADVISORY`, `ITUNESALBUMID`, `ITUNESARTISTID`, `ITUNESCATALOGID`, `LYRICS`, `MEDIA_TYPE`, `SONGID`, `TOTALDISCS`, `TOTALTRACKS`, `TRACKNUMBER`, `TRACKTOTAL`, `UNSYNCEDLYRICS`
- Standard editable text tags (`TITLE`, `ARTIST`, `ALBUM`, `ALBUMARTIST`,
  `COMPOSER`, `GENRE`, `DATE`, `COPYRIGHT`, `PUBLISHER`, `TITLESORT`,
  `ARTISTSORT`, `ALBUMSORT`, `ALBUMARTISTSORT`, `COMPOSERSORT`) map to standard
  iTunes atoms in M4A and Vorbis Comments in FLAC. Every other editable tag key
  (including `ISRC`, `UPC`, `LABEL`, `RELEASETIME`, `PERFORMER`, `ORIGINALALBUM`,
  `ROONTRACKTAG`) writes a `----:com.apple.iTunes:<key>` freeform atom in M4A
  and an uppercase Vorbis Comment in FLAC. Unmodeled MP4 4CC atoms such as
  `©cmt` are not mapped from `COMMENT` and are not deleted by `remove_tag`.
- A rule has no script execution, external lookups or direct filesystem access.

## Available actions

Every value inside `params` must be a JSON string (including `"max_items": "3"`
and `"case_sensitive": "false"`). For `map`, `entries` is a sibling of
`processor` and `params`, not nested inside `params`. For `extract`, `field` is
the destination (default `"tag"` with `tag_key`) and `from` is the source field
or tag.

### `set` (target)

Assign a literal or a template result to a field or a named tag.

- `field` · `album`, `title`, `artist`, `album_artist`, `genre`, `tag` · default `"album"`
- `apply_to` · only when `field != tag` · `both`, `tags`, `paths` · default `"both"`
- `tag_key` · only when `field = tag` · required
- `template` · required
- `mode` · only when `field = tag` · `set`, `append`, `if_empty` · default `"set"`

### `text_replace` (target)

Replace matching text in one field or named tag. Regex replacement supports $1 and ${name}.

- `field` · `album`, `title`, `artist`, `album_artist`, `genre`, `tag` · default `"album"`
- `apply_to` · only when `field != tag` · `both`, `tags`, `paths` · default `"both"`
- `tag_key` · only when `field = tag` · required
- `match_mode` · `suffix`, `prefix`, `literal`, `regex` · default `"suffix"`
- `pattern` · required
- `replacement` · default `""`
- `on_empty` · only when `field = tag` · `skip`, `original` · default `"skip"`

### `join` (target)

Join structured list items in place or into a named tag. Never split a display string.

- `field` · `source`, `tag` · default `"source"`
- `targets` · only when `field = source` · comma-separated choices · `artist`, `album_artist` · default `"artist,album_artist"`
- `source` · only when `field = tag` · `artist`, `album_artist`, `genres`, `audio_traits` · default `"artist"`
- `separator` · default `"; "`
- `max_items` · default `""`
- `overflow` · default `""`
- `tag_key` · only when `field = tag` · required
- `apply_to` · only when `field = source` · `both`, `tags`, `paths` · default `"both"`

### `extract` (target)

Extract matching text from a source field or tag using a regex; skips writing when unmatched.

- `field` · `album`, `title`, `artist`, `album_artist`, `genre`, `tag` · default `"tag"`
- `apply_to` · only when `field != tag` · `both`, `tags`, `paths` · default `"both"`
- `tag_key` · only when `field = tag` · required
- `from` · required
- `pattern` · required
- `output` · default `"$1"`
- `mode` · only when `field = tag` · `set`, `append`, `if_empty` · default `"set"`

### `map` (target)

Replace exact matching values using a lookup table; unmatched values stay unchanged.

- `field` · `album`, `title`, `artist`, `album_artist`, `genre`, `tag` · default `"genre"`
- `apply_to` · only when `field != tag` · `both`, `tags`, `paths` · default `"both"`
- `tag_key` · only when `field = tag` · required
- `case_sensitive` · `true`, `false` · default `"true"`
- `mode` · only when `field = tag` · `set`, `append` · default `"set"`
- action-level `entries` · JSON object mapping non-empty input keys to non-empty output values (1–256 entries) · required

### `normalize` (target)

Apply deterministic width folding, Unicode NFC and whitespace normalization.

- `field` · `album`, `title`, `artist`, `album_artist`, `genre`, `tag` · default `"album"`
- `apply_to` · only when `field != tag` · `both`, `tags`, `paths` · default `"both"`
- `tag_key` · only when `field = tag` · required
- `ops` · comma-separated choices · `nfc`, `width`, `space` · default `"nfc,width,space"`

### `remove_tag` (tags)

Explicitly omit a text tag from the file.

- `tag_key` · required

## Test cases

Every test has an optional `name`, an `input` object and an `expect` object.
Each case runs independently with only this rule enabled. No catalog, saved
rules, interactive demo track or local preferences are read.

**Input fields**

- string · `alac_broken`, `album`, `album_artist`, `album_id`, `artist`, `artist_id`, `codec`, `composer`, `content_rating`, `copyright`, `genre`, `isrc`, `library_path_format`, `quality`, `record_label`, `release_date`, `song_id`, `title`, `track_release_date`, `upc`
- integer · `album_track_count`, `bit_depth`, `disc_count`, `disc_number`, `sample_rate`, `song_number`, `track_count`, `track_number`
- boolean · `apple_digital_master`, `has_lyrics`, `is_compilation`
- array of strings · `album_artists`, `artists`, `audio_traits`, `disabled_tags`, `genres`

- `input` uses a strict decoder: any key not listed above is a syntax error
  (exit 2).
  - Do **not** pass `release_year` in `input` — pass `release_date` (e.g.
    `"2026-04-12"`), which automatically populates `release_year`, `release_date`,
    and `DATE`. Keep using `release_year` / `{release_year}` in the rule itself.
  - Do **not** pass arbitrary tag names, `tags`, or `custom_tags` in `input`
    (such as `ROONTRACKTAG`, `VERSION`, or `PUBLISHER`). Custom tags start empty
    in a single-rule test; to verify `mode: "append"` (joined with `"; "`) or
    `mode: "if_empty"`, chain two actions/rules in a bundle test or note that
    preserving a pre-existing custom tag is guaranteed structurally.
- Provide `artist` and `album_artist` for exact source display strings,
  `artists` and `album_artists` for the structured credits. Supply both kinds
  to verify a join. DATE uses `release_date` (album) and falls back to
  `track_release_date`. RELEASETIME uses only `track_release_date` and is
  absent if omitted. For a damaged-ALAC example, set `alac_broken` to a
  diagnostic string such as `"result=damaged; frames=10"` (which sets
  `alac_status` to `"damaged"`), never `"true"`. For a clean example, omit
  `alac_broken`.
- The relative library template defaults to `{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}` with song and disc
  positions starting at 1. Supply `library_path_format` to test a different
  template using **PascalCase** placeholders (never lowercase rule fields like
  `{album_artist}` or `{artist}`): folder segments must include `{AlbumName}` or
  `{AlbumId}` and may use only `{AlbumArtist}`, `{PrimaryAlbumArtist}`,
  `{AlbumName}`, `{AlbumId}`, `{ReleaseDate}`, and `{ReleaseYear}`; the
  filename segment may also use `{ArtistName}` (never `{Artist}`),
  `{SongNumber:02d}`, `{TrackNumber:02d}`, `{DiscNumber}`, `{SongName}`,
  `{Codec}`, and `{Quality}` (e.g.
  `{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}`). Path
  sanitization trims trailing dots (`.`) and spaces from each segment (for
  example, `" et al."` at the end of a folder segment becomes `" et al"`). The
  default extension is `.m4a`, or `.flac` for codec `flac`. `disabled_tags`
  filters the result last. Use an `album_id` when checking a hypothetical
  collision. No directory is reserved.

**Expected output**

Specify at least one of `matched` (whether the conditions pass), `path_changed`
(booleans), `album_folder`, `track_file`, `collision_folder` (exact strings),
or `tags` (a nonempty object). Only specified tags are compared. Use string
values for text and `null` for absence. Assertions cover the rule engine's
text tags and relative library paths. A passing test cannot establish that an
actual file was downloaded, that a folder is occupied or how a player will
interpret tags.
