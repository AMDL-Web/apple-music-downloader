# Processing rules

> Type: reference

Open **Settings → Processing rules** in Desktop or Console. To clean up an
album name, choose **Strip album suffix**. The preset opens as an editable
**Text replace** action that removes trailing ` - EP` and ` - Single` from
the album field. Choose tags, paths or both. It never assigns a release type.

For a custom rule, add conditions, select **All** or **Any**, then add one
or more actions. With no conditions, the rule always runs. Each rule has its
own switch. **This rule** shows the draft on a sample track. **All rules**
includes the other enabled rules in order. Both views use your library path
template and disabled tags. The sample is separate from the tests in a rule.

Rules change new output files. They leave the Apple catalog, stored library
metadata and files already on disk alone. A job keeps the rules it started with.
Tracked albums keep their existing folders. When different album IDs would
share a folder, AMDL appends the album ID to disambiguate them. The preview
shows a possible collision name without reserving a directory.

## Share a rule or ask an agent to write one

1. Open **Add rule → Import JSON**. The AI menu lets you copy either the
   [GitHub guide](processing-rules-ai.md) link or the full instructions for
   an agent without web access. Describe what should change and what should
   stay the same. Ask for a matching example and a counterexample.
2. Paste the resulting JSON or a single JSON code block. The editor checks
   it immediately. An invalid field is reported with its location. A failed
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
a working example. Use the [JSON Schema](processing-rules.schema.json) for
editor hints. Use [`amdl rules check`](cli.md#checking-processing-rules) for
offline validation and executable assertions. Each test runs only the
document against its own input. To check a particular local layout, include
`library_path_format` and `disabled_tags` in that input. No user settings
or interactive preview defaults are injected.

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
Add a second **Multi-artist separator** action, select **Paths only**, and
enter the folder separator. Choose track artists, album artists or both for
each action. Disable the rule to restore Apple's display strings on new output.

## Conditions, actions and templates

Conditions read the original input. Text comparisons are case-sensitive and
include literal whitespace. Prefix, suffix, contains, equality, inequality,
regular expression, empty and nonempty checks are available. Greater and less
than compare integers. Missing values match only the empty check.

1. Output actions run before names and tags are built. They replace text
   (`text_replace`), join credits (`artist_separator`) or format fields
   (`template`). Path and tag edits have independent values. Only album-wide
   inputs can control the album folder.
2. Tag actions run after audio verification. They format a date
   (`format_date_tag`), set or append text (`write_tag`) or omit a tag
   (`remove_tag`). For example, the damaged ALAC preset combines a condition
   with `write_tag` to add a player-specific label. The original diagnostic
   and ReplayGain remain managed by the downloader. Runtime conditions
   such as bit depth require tag actions.

The two stages each respect list order. Within a rule, put output actions
before tag actions. The same field can be edited more than once. For example,
`{album}` reads the current album title and `{album_raw}` always reads Apple's
original. Missing template inputs skip the action. For tracks with an album ID,
`{release_year}` and `{release_date}` require the album date. An individual
track date cannot rename the album. Values are expanded once.
AMDL applies disabled tags last. Rules do not run commands or access external
metadata services. Keep those integrations in [post-download hooks](../configs/hooks.example.yaml).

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
