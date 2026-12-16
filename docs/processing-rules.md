# Processing rules

> Type: reference

Open **Settings → Processing rules** in Desktop or Console. Choose a preset or
**Custom rule**. Add conditions, select **All** or **Any**, and add actions in
the order you want. With no conditions, the rule always runs. Each rule has its
own switch. The preview combines the draft with the other enabled rules using
a sample track, your library path template and your disabled tags.

Rules change new output files. They leave the Apple catalog, stored library
metadata and files already on disk alone. A job keeps the rules it started with.
Tracked albums keep their existing folders. When different album IDs would
share a folder, AMDL appends the album ID to disambiguate them. The preview
shows a possible collision name without reserving a directory.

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

1. Output actions run before names and tags are built. They can remove album
   suffixes, replace text, join structured credits or format fields with a
   template. Path and tag edits have independent values. Only album-wide
   inputs can control the album folder.
2. Tag actions run after audio verification. They can format a date, map a
   field, mark damaged ALAC, write or append a template value, or omit a
   text tag. Runtime conditions such as bit depth require tag actions. The
   original ALAC diagnostic and ReplayGain remain managed by the downloader.

The two stages each respect list order. Within a rule, put output actions
before tag actions. The same field can be edited more than once. For example,
`{album}` reads the current album title and `{album_raw}` always reads Apple's
original. Missing template inputs skip the action. For tracks with an album ID,
`{release_year}` and `{release_date}` require the album date. An individual
track date cannot rename the album. Values are expanded once.
AMDL applies disabled tags last. Rules do not run commands or access external
metadata services. Keep those integrations in [post-download hooks](../configs/hooks.example.yaml).

## API example

Send the following JSON to `PUT /api/v1/rules/album-cleanup`. The first
action retains the single-action API's `processor` and `params`. The
`actions` array holds subsequent actions. Omit a field on update to keep
its value. Send an empty array to clear conditions or additional actions.

```json
{
  "name": "Clean album names and preserve the original",
  "enabled": true,
  "match": "any",
  "conditions": [
    {"field": "album", "op": "suffix", "value": " - EP"},
    {"field": "album", "op": "suffix", "value": " - Single"}
  ],
  "processor": "strip_album_suffix",
  "params": {"suffixes": "single,ep", "apply_to": "both"},
  "actions": [
    {"processor": "write_tag", "params": {
      "tag_key": "ORIGINALALBUM", "template": "{album_raw}", "mode": "if_empty"
    }},
    {"processor": "write_tag", "params": {
      "tag_key": "DISPLAYALBUM", "template": "{album} [{release_year}]", "mode": "set"
    }}
  ]
}
```

Use `GET /api/v1/rules/catalog` for fields, operators, processors and their
parameters. A rule supports up to 32 conditions and 32 actions. To test a
draft without saving, send it under `draft_rule` to `POST /api/v1/rules/preview`
alongside sample inputs such as `album`, `artists`, `album_artists`, `bit_depth`
and `sample_rate`. Include the rule ID in the draft to preview an edit in place.
