# Processing rules

> Type: reference

Open **Settings → Processing rules → Add rule** in Desktop or Console.
Choose a preset to open an editable rule. Nothing changes until you choose **Add**.

| Preset | Default effect |
| --- | --- |
| Remove - Single / - EP from albums | `Midnight - Single` becomes `Midnight` in album tags and paths. This never sets a release type. |
| Multi-artist separator | Two credits such as `A & B` become `A; B` in tags and paths. A single artist with `&` in its name stays intact. |
| Keep only the year in DATE | `2026-04-12` becomes `2026` in DATE. RELEASETIME and paths stay unchanged. |
| Remove (feat. …) from filenames | `01. Midnight (feat. Luna).m4a` becomes `01. Midnight.m4a`. The full title and credits stay in the file's tags. |

The filename preset also matches `(ft. …)`, ignoring case. It only removes
a credit at the end of the title. `Midnight (feat. Luna) (Live)` stays intact.
The change is visible when the filename template includes the song title.
Saved rules are independent of the picker. Removing a preset does not disable
or change any rule you already added.

For a custom rule, add conditions, select **All** or **Any**, then add one
or more actions. With no conditions, the rule always runs. Each rule has its
own switch. **This rule** shows the draft on a sample track. **All rules**
includes the other enabled rules in order. Both views use your library path
template and disabled tags. The sample is separate from the tests in a rule.

Rules change new output files. They leave the Apple catalog, stored library
metadata and files already on disk alone. A job keeps the rules it started with.

### Paths and existing files

For a folder such as `Midnight [2026]`, use `{AlbumName} [{ReleaseYear}]`
in the library path template. This keeps the ALBUM tag as `Midnight`.
Path rules run **before** the template. Adding the year to the album field
for paths as well would give `Midnight [2026] [2026]`. Choose **Tags only**
if the template already handles the folder and you also want the year in ALBUM.

The library check looks up completed files at their recorded paths. It cannot
rebuild deleted records or locate files renamed outside AMDL. When adding an
untracked album again, skipping an existing file depends on the new target
path matching the file on disk.

When only rules change, new tracks and covers for a tracked album stay in its
existing folder. Changing the template's fixed directory names or depth can
send new tracks elsewhere. If a different album would use an occupied folder,
AMDL adds its album ID, even if the rule that originally changed the folder
has since been disabled. This check covers tracked albums and concurrent
downloads. The preview shows a possible collision name without reserving it.

### ALAC diagnostics

**Quality → File verification → Mark files with damaged source audio** controls the
`ALACBROKEN` diagnostic report on damaged tracks. No processing rule is
required. For a separate Roon marker,
create a custom rule with the condition **ALAC status** equals `damaged`.
Choose **Set value → Named tag**, enter `ROONTRACKTAG` and set the value to
`ALAC Broken`. This rule works independently of the diagnostic tag.

## Share a rule or ask an agent to write one

1. Choose **Add rule → Copy AI prompt**. Paste it into your agent and describe
   the change. The prompt links to the [GitHub guide](processing-rules-ai.md)
   and asks the agent to run its tests. Desktop and Wasm use the app language.
   Console uses your browser preferences. Supported languages are English
   (fallback), Simplified Chinese, Traditional Chinese and Japanese.
2. Choose **Import JSON** and paste the rule or a single JSON code block.
   The editor checks it immediately. An invalid field is reported with its location. A failed
   test shows the expected and actual values. Correct the JSON or send the
   difference back to the agent. A rule without tests is marked as untested.
3. Switch between **Visual** and **JSON** to review the actions. Check how
   the draft combines with other rules. Use **Add** or **Save** to write the rule.
   Saving rechecks the document and rejects failing assertions.
4. From a saved rule's menu, copy its JSON, export it to a file or duplicate
   it for editing. Sharing keeps conditions, ordered actions and tests.
   It excludes the local ID, position and enabled state. Review test inputs
   for private metadata before sharing a file.

The [agent guide](processing-rules-ai.md) lists all field names and includes
a working example; see [processing-rules-examples.md](processing-rules-examples.md)
for additional verified single-rule and multi-rule bundle recipes. Use the
[JSON Schema](processing-rules.schema.json) for editor hints. Use [`amdl rules check`](cli.md#checking-processing-rules) for
offline validation and executable assertions. Each test runs only the
document against its own input. To check a particular local layout, include
`library_path_format` and `disabled_tags` in that input. No user settings
or interactive preview defaults are injected.

## Check a bundle and preview library tracks

A version 1 bundle contains `rules` in execution order and optional `tests`
for the combined output. Each entry in `rules` is a complete version 1
document with its own optional tests. A chain test can check tags or paths.
Only a single-rule test can assert `matched`.

```sh
amdl rules guide
amdl rules samples --limit 5
amdl rules preview-library --limit 20
amdl rules export > bundle.json
amdl rules check --document @bundle.json
```

Use `--album-id` to narrow either library command. A preview with no draft
counts every selected track as matched. Add `--draft-rule` to measure its
conditions, and `--isolated` to exclude saved rules. The change count covers
any path or tag difference. The server uses catalog and primary audio
records from SQLite. It skips missing audio properties and never reads or
edits files. Disc totals are omitted when tracks are withheld.

Check supports 1–32 rules up to 1 MiB in total. Export includes every saved
rule, even disabled ones, and can yield an empty list or exceed these import
limits. Review the bundle before running `amdl rules import --document
@bundle.json`. Import enables every appended rule with a fresh ID. It runs
chain tests once and saves the tests belonging to each rule. Keep the source
bundle to rerun the chain tests later.

## Upgrading a multi-artist separator

On startup a nonempty legacy `download.artist_separator` becomes one enabled
**Multi-artist separator** rule. It applies to both track and album credits in
both tags and paths. An empty setting creates no rule. If the ID is taken, AMDL
picks a free one. An existing rule is never overwritten.

For example, an old value of `"; "` keeps the space after the semicolon.
With two structured credits, `Calvin Harris & Disciples` still displays as
`Calvin Harris; Disciples`. A single credit such as `Simon & Garfunkel` stays
unchanged. The primary artist, sort fields, performer and multi-value tags
retain their original values. If an earlier action explicitly rewrites a
credit, the separator leaves that edit intact. Other credits can still be joined.

The importer reads the effective setting once, including YAML and environment
overrides. It saves the rule, retires the database setting and records the
import together. Remove the obsolete override from your deployment after the
upgrade. Editing or deleting the new rule takes precedence across restarts.
Use the rules editor or API for future changes.

To use different separators, edit the migrated action to apply to **Tags only**.
Add a second **Join list** action, select **Paths only**, and
enter the folder separator. Choose track artists, album artists or both for
each action. Disable the rule to restore Apple's display strings on new output.

## Conditions, actions and templates

Conditions read the original input. Text comparisons are case-sensitive and
include literal whitespace. Prefix, suffix, contains, equality, inequality,
regular expression, empty and nonempty checks are available. Greater and less
than compare integers. Missing values match only the empty check.

Each preset opens as an ordinary rule. The editor and JSON use the same
four operations.

| Operation | Use it to | Example |
| --- | --- | --- |
| Set value (`set`) | Assign a literal or build a value from fields | Keep the original album name in ORIGINALALBUM |
| Text replace (`text_replace`) | Change just the matching text | Strip album suffixes or keep only the year in DATE |
| Join list (`join`) | Combine structured entries with a separator | Change the display of multi-artist credits |
| Remove tag (`remove_tag`) | Omit a specific text tag from a new file | Remove a tag only when the rule matches |

The destination determines when the operation runs.

1. **Output fields** feed the path template, the initial tags or both.
   Only album-wide inputs can control album folders. Formatting an album
   for tags also updates ALBUMSORT. In-place joins keep sort names intact.
2. **Named tags** run after audio verification and affect only one key.
   Choose **Named tag** and enter ALBUM to change it independently of
   ALBUMSORT. Set value supports replace, append and fill-if-empty. Join list
   can also write a structured credit list to a separate tag such as CREDITS.
   Runtime conditions like bit depth require named tags. AMDL still owns
   diagnostics and ReplayGain.

The two stages each respect list order. Within a rule, put output actions
before tag actions. The same field can be edited more than once. For example,
`{album}` reads the current album title and `{album_raw}` always reads Apple's
original. Missing template inputs skip the action. For tracks with an album ID,
`{release_year}` and `{release_date}` require the album date. An individual
track date cannot rename the album. Values are expanded once.

To reuse a result, join the track artists into CREDITS and set another tag to
`{tag:CREDITS|album_artist} [{release_year}]`. The template tries CREDITS
first, then the album artist. A missing year skips the entire write. Use
`{initial:ALBUM}` for the album title after output edits but before named
tag changes. These tag references are available only in a named tag template.

AMDL applies disabled tags last. Standard editable text tags (`TITLE`, `ARTIST`,
`ALBUM`, `ALBUMARTIST`, `COMPOSER`, `GENRE`, `DATE`, `COPYRIGHT`, `PUBLISHER`,
and the five `*SORT` keys) map to native iTunes atoms in M4A and Vorbis Comments
in FLAC; all other editable tag keys write `----:com.apple.iTunes:<key>`
freeform atoms in M4A and uppercase Vorbis Comments in FLAC. Rules do not run
commands or access external metadata services. Keep those integrations in
[post-download hooks](../configs/hooks.example.yaml).

## API example

The [rules API](api.md#processing-rules) accepts the same document as a
string. With the [example](processing-rules-ai.md#example) in `rule.json`,
check it without saving, then explicitly create a new rule if desired.

```sh
api=http://127.0.0.1:18080/api/v1/rules
jq -Rs '{document: .}' rule.json | curl -fsS --json @- "$api/check"
```

```sh
jq -Rs '{document: ., create_only: true}' rule.json | curl -fsS -X PUT --json @- "$api/album-cleanup"
```

To patch a saved rule, send just the changed fields, for example
`{"enabled":false}`. The `actions` array contains every action, including
the first. Omit arrays to retain their values or pass `[]` to clear
`conditions` or `tests`. Each rule must retain at least one action.
Passing a full `document` replaces the rule content, including tests,
while retaining the existing ID, order and activation.
