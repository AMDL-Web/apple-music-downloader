# Processing rule examples

> Type: reference

Ready-to-import processing rules and multi-rule bundles for common Apple Music library workflows (Roon, Navidrome, Plexamp, foobar2000, DAPs, and car stereos). Every JSON document below is verified offline with `amdl rules check` and covers all seven built-in processors (`set`, `text_replace`, `join`, `extract`, `map`, `normalize`, and `remove_tag`).

Paste any block directly into **Settings → Processing rules → Add rule → Import JSON**, or pass it to `amdl rules check --document @rule.json`. For field names, syntax constraints, and agent authoring instructions, see [processing-rules-ai.md](processing-rules-ai.md) and [processing-rules.schema.json](processing-rules.schema.json).

| # | Scenario | Shape | Processors |
| --- | --- | --- | --- |
| 1 | [Unify compilations under `Various Artists`](#1-unify-compilations-under-various-artists) | Single rule | `set` |
| 2 | [Tag Hi-Res and Dolby Atmos tracks for Roon](#2-tag-hi-res-and-dolby-atmos-tracks-for-roon) | Bundle | `set` (`append`) |
| 3 | [Append `[Dolby Atmos]` / `[Hi-Res]` badges to `ALBUM` tags only](#3-append-dolby-atmos--hi-res-badges-to-album-tags-only) | Bundle | `set` (`{tag:ALBUM\|album}`) |
| 4 | [Semicolon multi-artist tags with truncated folder/file paths](#4-semicolon-multi-artist-tags-with-truncated-folderfile-paths) | Single rule | `join` |
| 5 | [Normalize genres and clean full-width album/title text](#5-normalize-genres-and-clean-full-width-albumtitle-text) | Single rule | `map`, `normalize` |
| 6 | [Extract trailing edition parentheses into `VERSION`](#6-extract-trailing-edition-parentheses-into-version) | Single rule | `extract` |
| 7 | [Flag damaged ALAC tracks and remove `COPYRIGHT`](#7-flag-damaged-alac-tracks-and-remove-copyright) | Bundle | `set`, `remove_tag` |
| 8 | [Append `[YYYY]` to `ALBUM` tags without changing paths](#8-append-yyyy-to-album-tags-without-changing-paths) | Single rule | `set` |
| 9 | [Shorten `DATE` to `YYYY-MM` and backfill `PUBLISHER`](#9-shorten-date-to-yyyy-mm-and-backfill-publisher) | Single rule | `text_replace`, `set` |
| 10 | [Map `content_rating` (`explicit` / `clean`) into `CONTENTGROUP`](#10-map-content_rating-explicit--clean-into-contentgroup) | Bundle | `set` |

---

## 1. Unify compilations under `Various Artists`

Prevents soundtracks and multi-artist compilations from splitting across separate artist folders in Navidrome, Plexamp, or portable players, while keeping Apple's original album artist in `ORIGINALALBUMARTIST`.

```json
{
  "version": 1,
  "name": "Set Various Artists for compilations and preserve original album artist",
  "match": "all",
  "conditions": [
    { "field": "is_compilation", "op": "eq", "value": "true" }
  ],
  "actions": [
    {
      "processor": "set",
      "params": {
        "field": "album_artist",
        "apply_to": "both",
        "template": "Various Artists"
      }
    },
    {
      "processor": "set",
      "params": {
        "field": "tag",
        "tag_key": "ORIGINALALBUMARTIST",
        "template": "{album_artist_raw}",
        "mode": "if_empty"
      }
    }
  ],
  "tests": [
    {
      "name": "Compilation sets Various Artists and preserves original",
      "input": {
        "is_compilation": true,
        "album_artist": "Original Artist",
        "album": "Compilation Album",
        "title": "Track 1",
        "track_number": 1,
        "artist": "Track Artist"
      },
      "expect": {
        "matched": true,
        "path_changed": true,
        "album_folder": "Various Artists/Compilation Album",
        "track_file": "01. Track 1.m4a",
        "tags": {
          "ALBUMARTIST": "Various Artists",
          "ORIGINALALBUMARTIST": "Original Artist"
        }
      }
    },
    {
      "name": "Non-compilation stays unchanged",
      "input": {
        "is_compilation": false,
        "album_artist": "Original Artist",
        "album": "Regular Album",
        "title": "Track 1",
        "track_number": 1,
        "artist": "Track Artist"
      },
      "expect": {
        "matched": false,
        "path_changed": false,
        "tags": {
          "ALBUMARTIST": "Original Artist",
          "ORIGINALALBUMARTIST": null
        }
      }
    }
  ]
}
```

---

## 2. Tag Hi-Res and Dolby Atmos tracks for Roon

Appends `Hi-Res` (for `hi-res-lossless` or `bit_depth >= 24`) and/or `Dolby Atmos` (for `atmos`) to `ROONTRACKTAG` without changing paths. Standard 16-bit lossless tracks stay untagged.

```json
{
  "version": 1,
  "rules": [
    {
      "version": 1,
      "name": "Add Hi-Res tag for hi-res lossless or bit_depth >= 24",
      "match": "any",
      "conditions": [
        { "field": "audio_traits", "op": "in", "values": ["hi-res-lossless"] },
        { "field": "bit_depth", "op": "ge", "value": "24" }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "ROONTRACKTAG",
            "mode": "append",
            "template": "Hi-Res"
          }
        }
      ]
    },
    {
      "version": 1,
      "name": "Add Dolby Atmos tag for atmos tracks",
      "match": "all",
      "conditions": [
        { "field": "audio_traits", "op": "in", "values": ["atmos"] }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "ROONTRACKTAG",
            "mode": "append",
            "template": "Dolby Atmos"
          }
        }
      ]
    }
  ],
  "tests": [
    {
      "name": "Hi-Res lossless track",
      "input": {
        "audio_traits": ["hi-res-lossless"],
        "bit_depth": 24,
        "artist": "Test Artist",
        "album_artist": "Test Artist",
        "title": "Hi-Res Track",
        "album": "Test Album",
        "track_number": 1,
        "track_count": 1
      },
      "expect": { "path_changed": false, "tags": { "ROONTRACKTAG": "Hi-Res" } }
    },
    {
      "name": "24-bit lossless track without hi-res-lossless trait",
      "input": {
        "audio_traits": ["lossless"],
        "bit_depth": 24,
        "artist": "Test Artist",
        "album_artist": "Test Artist",
        "title": "24bit Lossless Track",
        "album": "Test Album",
        "track_number": 1,
        "track_count": 1
      },
      "expect": { "path_changed": false, "tags": { "ROONTRACKTAG": "Hi-Res" } }
    },
    {
      "name": "Atmos track",
      "input": {
        "audio_traits": ["atmos"],
        "bit_depth": 16,
        "artist": "Test Artist",
        "album_artist": "Test Artist",
        "title": "Atmos Track",
        "album": "Test Album",
        "track_number": 1,
        "track_count": 1
      },
      "expect": { "path_changed": false, "tags": { "ROONTRACKTAG": "Dolby Atmos" } }
    },
    {
      "name": "Regular 16-bit lossless track",
      "input": {
        "audio_traits": ["lossless"],
        "bit_depth": 16,
        "artist": "Test Artist",
        "album_artist": "Test Artist",
        "title": "Lossless Track",
        "album": "Test Album",
        "track_number": 1,
        "track_count": 1
      },
      "expect": { "path_changed": false, "tags": { "ROONTRACKTAG": null } }
    }
  ]
}
```

---

## 3. Append `[Dolby Atmos]` / `[Hi-Res]` badges to `ALBUM` tags only

Distinguishes multiple editions of the same album inside players like Navidrome or Plexamp by appending audio-trait badges to the `ALBUM` tag only, while keeping `ALBUMSORT` and folder paths untouched.

```json
{
  "version": 1,
  "rules": [
    {
      "version": 1,
      "name": "Append Dolby Atmos suffix to ALBUM tag",
      "conditions": [
        { "field": "audio_traits", "op": "in", "values": ["atmos"] }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "ALBUM",
            "template": "{tag:ALBUM|album} [Dolby Atmos]"
          }
        }
      ]
    },
    {
      "version": 1,
      "name": "Append Hi-Res suffix to ALBUM tag",
      "conditions": [
        { "field": "audio_traits", "op": "in", "values": ["hi-res-lossless"] }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "ALBUM",
            "template": "{tag:ALBUM|album} [Hi-Res]"
          }
        }
      ]
    }
  ],
  "tests": [
    {
      "name": "Atmos track appends badge without touching ALBUMSORT or path",
      "input": { "album": "Test Album", "audio_traits": ["atmos"] },
      "expect": {
        "path_changed": false,
        "tags": {
          "ALBUM": "Test Album [Dolby Atmos]",
          "ALBUMSORT": "Test Album"
        }
      }
    },
    {
      "name": "Hi-Res track appends badge without touching ALBUMSORT or path",
      "input": { "album": "Test Album", "audio_traits": ["hi-res-lossless"] },
      "expect": {
        "path_changed": false,
        "tags": {
          "ALBUM": "Test Album [Hi-Res]",
          "ALBUMSORT": "Test Album"
        }
      }
    },
    {
      "name": "Standard lossless track stays unchanged",
      "input": { "album": "Test Album", "audio_traits": ["lossless"] },
      "expect": {
        "path_changed": false,
        "tags": {
          "ALBUM": "Test Album",
          "ALBUMSORT": "Test Album"
        }
      }
    }
  ]
}
```

---

## 4. Semicolon multi-artist tags with truncated folder/file paths

Uses `"; "` in `ARTIST` and `ALBUMARTIST` tags for multi-artist players (such as Navidrome and foobar2000), while capping path artist lists to 2 credits with `" et al"` to prevent overly long directory and file names. A single artist containing `&` (like `Simon & Garfunkel`) stays untouched.

```json
{
  "version": 1,
  "name": "Semicolon multi-artist tags and 2-artist truncated paths",
  "actions": [
    {
      "processor": "join",
      "params": {
        "field": "source",
        "targets": "artist,album_artist",
        "apply_to": "paths",
        "separator": ", ",
        "max_items": "2",
        "overflow": " et al"
      }
    },
    {
      "processor": "join",
      "params": {
        "field": "source",
        "targets": "artist,album_artist",
        "apply_to": "tags",
        "separator": "; "
      }
    }
  ],
  "tests": [
    {
      "name": "3 artists: tags use semicolons, paths cap at 2 + et al",
      "input": {
        "artists": ["Artist A", "Artist B", "Artist C"],
        "album_artists": ["Artist A", "Artist B", "Artist C"],
        "artist": "Artist A, Artist B & Artist C",
        "album_artist": "Artist A, Artist B & Artist C",
        "album": "Test Album",
        "title": "Test Song",
        "track_number": 1,
        "library_path_format": "{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}"
      },
      "expect": {
        "matched": true,
        "path_changed": true,
        "album_folder": "Artist A, Artist B et al/Test Album",
        "track_file": "01. Artist A, Artist B et al - Test Song.m4a",
        "tags": {
          "ARTIST": "Artist A; Artist B; Artist C",
          "ALBUMARTIST": "Artist A; Artist B; Artist C"
        }
      }
    },
    {
      "name": "Single artist with ampersand stays untouched",
      "input": {
        "artists": ["Simon & Garfunkel"],
        "album_artists": ["Simon & Garfunkel"],
        "artist": "Simon & Garfunkel",
        "album_artist": "Simon & Garfunkel",
        "album": "Test Album",
        "title": "Test Song",
        "track_number": 1,
        "library_path_format": "{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}"
      },
      "expect": {
        "matched": true,
        "path_changed": false,
        "album_folder": "Simon & Garfunkel/Test Album",
        "track_file": "01. Simon & Garfunkel - Test Song.m4a",
        "tags": {
          "ARTIST": "Simon & Garfunkel",
          "ALBUMARTIST": "Simon & Garfunkel"
        }
      }
    }
  ]
}
```

---

## 5. Normalize genres and clean full-width album/title text

Maps localized or variant genre names (case-insensitively) via `map` and applies Unicode NFC, full-width-to-half-width folding, and whitespace cleanup to album and track titles in both tags and paths.

```json
{
  "version": 1,
  "name": "Unify genre and normalize album/title",
  "actions": [
    {
      "processor": "map",
      "entries": {
        "日语流行": "J-Pop",
        "J-POP": "J-Pop",
        "Japanese Pop": "J-Pop",
        "国语流行": "C-Pop",
        "华语流行": "C-Pop",
        "Mandopop": "C-Pop",
        "动漫": "Anime",
        "Anime Music": "Anime",
        "原声带": "OST",
        "Soundtrack": "OST"
      },
      "params": {
        "field": "genre",
        "apply_to": "both",
        "case_sensitive": "false"
      }
    },
    {
      "processor": "normalize",
      "params": { "field": "album", "apply_to": "both", "ops": "nfc,width,space" }
    },
    {
      "processor": "normalize",
      "params": { "field": "title", "apply_to": "both", "ops": "nfc,width,space" }
    }
  ],
  "tests": [
    {
      "name": "Mapped genre + full-width album and title",
      "input": {
        "album": "ＡＢＣ　ＤＥＦ",
        "title": "Ｈｅｌｌｏ　Ｗｏｒｌｄ",
        "genre": "日语流行",
        "artist": "A",
        "album_artist": "A"
      },
      "expect": {
        "matched": true,
        "album_folder": "A/ABC DEF",
        "track_file": "01. Hello World.m4a",
        "tags": {
          "GENRE": "J-Pop",
          "ALBUM": "ABC DEF",
          "TITLE": "Hello World"
        }
      }
    },
    {
      "name": "Unmapped genre and clean titles stay unchanged",
      "input": {
        "album": "Normal Album",
        "title": "Normal Title",
        "genre": "Rock",
        "artist": "A",
        "album_artist": "A"
      },
      "expect": {
        "matched": true,
        "path_changed": false,
        "tags": {
          "GENRE": "Rock",
          "ALBUM": "Normal Album",
          "TITLE": "Normal Title"
        }
      }
    },
    {
      "name": "Case-insensitive genre match + collapsed spaces",
      "input": {
        "album": "ＡＢＣ   ＤＥＦ",
        "title": "Ｈｅｌｌｏ    Ｗｏｒｌｄ",
        "genre": "j-pop",
        "artist": "A",
        "album_artist": "A"
      },
      "expect": {
        "matched": true,
        "album_folder": "A/ABC DEF",
        "track_file": "01. Hello World.m4a",
        "tags": {
          "GENRE": "J-Pop",
          "ALBUM": "ABC DEF",
          "TITLE": "Hello World"
        }
      }
    }
  ]
}
```

---

## 6. Extract trailing edition parentheses into `VERSION`

Extracts trailing parenthetical edition notes (such as `(Deluxe Edition)` or `(2024 Remaster)`) from the album name into a `VERSION` tag without altering the album title or file paths.

```json
{
  "version": 1,
  "name": "Extract trailing-parenthesis version into VERSION tag",
  "match": "all",
  "conditions": [
    { "field": "album", "op": "regex", "value": "\\([^)]+\\)$" }
  ],
  "actions": [
    {
      "processor": "extract",
      "params": {
        "field": "tag",
        "tag_key": "VERSION",
        "from": "album",
        "pattern": "\\(([^)]+)\\)$",
        "output": "$1",
        "mode": "if_empty"
      }
    }
  ],
  "tests": [
    {
      "name": "Deluxe Edition suffix",
      "input": {
        "album": "Midnight (Deluxe Edition)",
        "album_artist": "A",
        "title": "Intro"
      },
      "expect": {
        "matched": true,
        "path_changed": false,
        "tags": {
          "ALBUM": "Midnight (Deluxe Edition)",
          "VERSION": "Deluxe Edition"
        }
      }
    },
    {
      "name": "No version parentheses",
      "input": {
        "album": "Midnight",
        "album_artist": "A",
        "title": "Intro"
      },
      "expect": {
        "matched": false,
        "path_changed": false,
        "tags": { "VERSION": null }
      }
    }
  ]
}
```

---

## 7. Flag damaged ALAC tracks and remove `COPYRIGHT`

Uses a two-rule bundle so damaged ALAC tracks (`alac_status == "damaged"`) receive `ALAC Broken` in `ROONTRACKTAG`, while `COPYRIGHT` is removed unconditionally from all tracks without changing paths.

```json
{
  "version": 1,
  "rules": [
    {
      "version": 1,
      "name": "Flag damaged ALAC tracks in ROONTRACKTAG",
      "conditions": [
        { "field": "alac_status", "op": "eq", "value": "damaged" }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "ROONTRACKTAG",
            "template": "ALAC Broken",
            "mode": "append"
          }
        }
      ]
    },
    {
      "version": 1,
      "name": "Remove COPYRIGHT tag from all tracks",
      "actions": [
        {
          "processor": "remove_tag",
          "params": { "tag_key": "COPYRIGHT" }
        }
      ]
    }
  ],
  "tests": [
    {
      "name": "Damaged ALAC gets ROONTRACKTAG and loses COPYRIGHT",
      "input": {
        "album": "Test Album",
        "album_artist": "Test Artist",
        "artist": "Test Artist",
        "title": "Track One",
        "track_number": 1,
        "song_number": 1,
        "codec": "alac",
        "alac_broken": "result=damaged; frames=10",
        "copyright": "℗ 2020 Test Label"
      },
      "expect": {
        "path_changed": false,
        "album_folder": "Test Artist/Test Album",
        "track_file": "01. Track One.m4a",
        "tags": {
          "ALBUM": "Test Album",
          "TITLE": "Track One",
          "ARTIST": "Test Artist",
          "ROONTRACKTAG": "ALAC Broken",
          "COPYRIGHT": null
        }
      }
    },
    {
      "name": "Clean ALAC keeps no ROONTRACKTAG and loses COPYRIGHT",
      "input": {
        "album": "Test Album",
        "album_artist": "Test Artist",
        "artist": "Test Artist",
        "title": "Track Two",
        "track_number": 2,
        "song_number": 2,
        "codec": "alac",
        "copyright": "℗ 2020 Test Label"
      },
      "expect": {
        "path_changed": false,
        "album_folder": "Test Artist/Test Album",
        "track_file": "02. Track Two.m4a",
        "tags": {
          "ALBUM": "Test Album",
          "TITLE": "Track Two",
          "ARTIST": "Test Artist",
          "ROONTRACKTAG": null,
          "COPYRIGHT": null
        }
      }
    }
  ]
}
```

---

## 8. Append `[YYYY]` to `ALBUM` tags without changing paths

Adds the release year to the `ALBUM` tag only when a release year exists and the album name does not already end in brackets, leaving folder names untouched.

```json
{
  "version": 1,
  "name": "Append release year to album tag only",
  "match": "all",
  "conditions": [
    { "field": "release_year", "op": "not_empty" },
    { "field": "album", "op": "regex", "value": "^[^\\]]*$" }
  ],
  "actions": [
    {
      "processor": "set",
      "params": {
        "field": "tag",
        "tag_key": "ALBUM",
        "template": "{album_raw} [{release_year}]"
      }
    }
  ],
  "tests": [
    {
      "name": "Append year",
      "input": {
        "album": "Midnight",
        "release_date": "2026-01-01",
        "album_artist": "A",
        "title": "Intro",
        "track_number": 1
      },
      "expect": {
        "matched": true,
        "path_changed": false,
        "tags": { "ALBUM": "Midnight [2026]" }
      }
    },
    {
      "name": "Keep album with [year]",
      "input": {
        "album": "Midnight [2025]",
        "release_date": "2026-01-01",
        "album_artist": "A",
        "title": "Intro",
        "track_number": 1
      },
      "expect": {
        "matched": false,
        "path_changed": false,
        "tags": { "ALBUM": "Midnight [2025]" }
      }
    },
    {
      "name": "No release year",
      "input": {
        "album": "Midnight",
        "album_artist": "A",
        "title": "Intro",
        "track_number": 1
      },
      "expect": {
        "matched": false,
        "path_changed": false,
        "tags": { "ALBUM": "Midnight" }
      }
    }
  ]
}
```

---

## 9. Shorten `DATE` to `YYYY-MM` and backfill `PUBLISHER`

Trims `DATE` to `YYYY-MM` while keeping the full timestamp in `RELEASETIME`, and fills an empty `PUBLISHER` tag from the record label without changing paths.

```json
{
  "version": 1,
  "name": "Shorten DATE to YYYY-MM and fill empty PUBLISHER from label",
  "actions": [
    {
      "processor": "text_replace",
      "params": {
        "field": "tag",
        "tag_key": "DATE",
        "match_mode": "regex",
        "pattern": "(?s)^\\s*([0-9]{4}-[0-9]{2}).*$",
        "replacement": "$1"
      }
    },
    {
      "processor": "set",
      "params": {
        "field": "tag",
        "tag_key": "PUBLISHER",
        "template": "{label}",
        "mode": "if_empty"
      }
    }
  ],
  "tests": [
    {
      "name": "Shorten DATE, preserve RELEASETIME, fill PUBLISHER, keep path",
      "input": {
        "album": "Signal Fire",
        "album_artist": "The Example",
        "artist": "The Example",
        "title": "First Light",
        "track_number": 1,
        "release_date": "2024-05-17",
        "track_release_date": "2024-05-17T07:00:00Z",
        "record_label": "Northwind Records"
      },
      "expect": {
        "path_changed": false,
        "tags": {
          "DATE": "2024-05",
          "RELEASETIME": "2024-05-17T07:00:00Z",
          "PUBLISHER": "Northwind Records"
        }
      }
    },
    {
      "name": "DATE still shortened when label is absent; PUBLISHER stays absent",
      "input": {
        "album": "No Label",
        "album_artist": "The Example",
        "artist": "The Example",
        "title": "Third",
        "track_number": 3,
        "release_date": "2022-01-09",
        "track_release_date": "2022-01-09T00:00:00Z"
      },
      "expect": {
        "path_changed": false,
        "tags": {
          "DATE": "2022-01",
          "RELEASETIME": "2022-01-09T00:00:00Z",
          "PUBLISHER": null
        }
      }
    }
  ]
}
```

---

## 10. Map `content_rating` (`explicit` / `clean`) into `CONTENTGROUP`

Mirrors Apple's `content_rating` metadata into a plain text `CONTENTGROUP` tag for players, DAPs, or car stereos that do not display `ITUNESADVISORY`.

```json
{
  "version": 1,
  "rules": [
    {
      "version": 1,
      "name": "Explicit rating to CONTENTGROUP",
      "conditions": [
        { "field": "content_rating", "op": "eq", "value": "explicit" }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "CONTENTGROUP",
            "template": "Explicit"
          }
        }
      ]
    },
    {
      "version": 1,
      "name": "Clean rating to CONTENTGROUP",
      "conditions": [
        { "field": "content_rating", "op": "eq", "value": "clean" }
      ],
      "actions": [
        {
          "processor": "set",
          "params": {
            "field": "tag",
            "tag_key": "CONTENTGROUP",
            "template": "Clean"
          }
        }
      ]
    }
  ],
  "tests": [
    {
      "name": "Explicit track gets Explicit CONTENTGROUP",
      "input": {
        "album": "Album",
        "album_artist": "Artist",
        "title": "Song",
        "content_rating": "explicit"
      },
      "expect": { "path_changed": false, "tags": { "CONTENTGROUP": "Explicit" } }
    },
    {
      "name": "Clean track gets Clean CONTENTGROUP",
      "input": {
        "album": "Album",
        "album_artist": "Artist",
        "title": "Song",
        "content_rating": "clean"
      },
      "expect": { "path_changed": false, "tags": { "CONTENTGROUP": "Clean" } }
    },
    {
      "name": "Track without content_rating is untouched",
      "input": {
        "album": "Album",
        "album_artist": "Artist",
        "title": "Song"
      },
      "expect": { "path_changed": false, "tags": { "CONTENTGROUP": null } }
    }
  ]
}
```
