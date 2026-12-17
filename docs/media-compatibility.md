# Checking downloaded music with third-party tools

> Type: runbook

Run this check before a major upgrade and whenever the muxer, tagger, lyrics,
ReplayGain, FLAC encoder or media SDK changes. Use the [last measured results](media-compatibility-2026-12.md)
to pick regression cases. AMDL itself needs none of the tools below.

## Quick check

Use a development machine with Go, Make, Python 3 (or `uv`), FFmpeg including ffprobe, and
the FLAC command-line tools including metaflac. If `python3` does not already
have `mutagen` and `pytaglib` installed, `make media-interop` automatically
runs them in an isolated `uv` environment when `uv` is on `PATH`; otherwise a
disposable virtual environment keeps the two editor bindings out of the system
installation.

```sh
envdir="$(mktemp -d)"
python3 -m venv "$envdir"
. "$envdir/bin/activate"
python3 -m pip install mutagen pytaglib
make media-interop
```

The target fails if a required tool is missing. It generates a stereo ALAC
track, tags it through AMDL, converts the same audio to FLAC and compares
decoded PCM. The synthetic tags include Unicode, an artist name containing
`&`, a second artist, a compilation, a second disc, a content rating, a
publisher, a 64-bit album ID and embedded artwork. The test also runs the
metaflac round trip and checks a 33 MiB reserve spanning three FLAC blocks.

For a release candidate, put **fresh AMDL outputs** in a dedicated directory.
Point the test at its absolute path. It walks subdirectories, ignores symlinks
and sidecars, and edits one temporary copy at a time. Allow space for a staging
copy as well. Use a small representative set so the Go test timeout and free
space are predictable. The verbose log can include filenames and tags.

```sh
AMDL_MEDIA_SAMPLES="/absolute/path/to/audit-samples" make media-interop
```

Each copy goes through TagLib → AMDL lyrics → Mutagen → AMDL lyrics.
Both libraries read the result. Checkpoints compare the audio start and SHA-256
of the whole encoded payload. The test reopens the file after each external
save to check lyrics before they are replaced. It compares both readers'
tag values, image bytes, decoded PCM and FLAC integrity. The M4A input check expects AMDL's
faststart layout with a reserve immediately after `ilst`. Older layouts, arbitrary
third-party files, deliberately exhausted reserves and edits that need more space
belong in the separate controls below. On very short files TagLib may trim excess
padding on save. The target reports the first editor that moves audio. Check the
tool's padding policy before attributing the move to AMDL. Use the separate FDK
probe for xHE-AAC on FFmpeg builds without a compatible decoder.

## Release checks

1. Record the AMDL and SDK revisions, OS, decoder and scanner versions, download
   settings, requested codec and **actual** codec. Disable codec fallback for
   measurement. Report unavailable variants separately. Keep real music, account
   state, artwork, lyrics and private logs outside the repository.
2. Download the same lossless tracks as M4A and FLAC. Include CD quality, 24-bit
   Hi-Res, a short last packet, AAC-LC, HE-AAC, spatial stereo and E-AC-3.
   Include AC-3 and xHE-AAC when available. Test a multi-disc compilation, multiple
   artists with punctuation, a large numeric ID, a large original cover, a smaller
   embedded cover, omitted optional tags, and both line and word timing.
3. Run the quick check. Inspect at least one file per codec with the independent
   probes below. Verify final samples and seeks near both ends. For ALAC compare
   decoded sample counts **and values** against Apple's reference decoder or a
   known PCM source. Use the same sample width, endianness and channel order.
   Run the same comparison on the paired FLAC. A fingerprint or successful exit
   alone cannot detect a missing final packet.
4. On copies, compare a legacy M4A with top-level `free` against the result of
   [AMDL's faststart migration](upgrade-migrations.md). Check chunk offsets and
   the payload after the same small edit in each editor. For FLAC also test
   `VORBIS_COMMENT → PICTURE → PADDING`. Force one edit larger than the reserve,
   then clear the lyrics. Growth can move audio. It must preserve the encoded
   bytes, unknown fields and valid seek positions.
5. Scan a fresh library with external lookup disabled. Use neutral filenames,
   no sidecars and no folder art in the first pass. Compare track and album
   artist lists, album grouping, disc and track totals, compilation, lyrics,
   images and gain. Repeat with sidecars and normal folder layout. Check both
   direct playback and server transcoding. Distinguish an embedded stream in
   the scanner from an image actually returned to the client.
6. In the change or release record, give each tested workflow a version, sample
   count, result and reproducible exception. Keep untested platforms explicit.
   Investigate unexpected audio changes, invalid offsets, unreadable tags and
   failed decodes before shipping. Re-run failures on the original input and a
   control mux before attributing them to the writer.

## Two offline scanner examples

Use an absolute path to a dedicated sample directory. To compare multiple
encodings of the same track, let beets keep duplicates. A fresh configuration
avoids running any existing plugins or writing to the regular library.

```sh
library="/absolute/path/to/audit-samples"
(
  export BEETSDIR="$(mktemp -d)"
  printf '%s\n' 'plugins: []' 'import:' '  duplicate_action: keep' '  resume: no' >"$BEETSDIR/config.yaml"
  beet import -A -W -C -s "$library"
  beet ls -f '$disc $track $albumartist - $title ($artists)'
)
```

For Navidrome on Linux, run an isolated scan with the music mounted read-only.
Stop with Ctrl-C after `Scan completed`, then inspect the disposable database.
The column names here are for 0.65.0. Check them again when updating the image.

```sh
dbdir="$(mktemp -d)"
docker run --rm --network none --user "$(id -u):$(id -g)" \
  -v "$library:/music:ro" -v "$dbdir:/data" \
  -e ND_SCANNER_SCANONSTARTUP=true -e ND_SCANNER_SCHEDULE=0 \
  -e ND_ENABLEINSIGHTSCOLLECTOR=false -e ND_ENABLEEXTERNALSERVICES=false \
  deluan/navidrome:0.65.0
```

```sh
sqlite3 -readonly -header "$dbdir/navidrome.db" \
  "SELECT disc_number, track_number, title, album, artist,
          json_array_length(participants, '$.artist') AS artists, has_cover_art,
          lyrics <> '' AND lyrics <> '[]' AS has_lyrics
   FROM media_file ORDER BY album, disc_number, track_number;"
```

## Tool directory

| Layer | Tools and primary documentation | What to check |
| --- | --- | --- |
| Structure | [Bento4](https://www.bento4.com/documentation/), [MP4Box](https://wiki.gpac.io/MP4Box/MP4Box/), [MKVToolNix](https://mkvtoolnix.download/doc/mkvmerge.html), [MediaInfo](https://mediaarea.net/MediaInfo), [ExifTool](https://exiftool.org/TagNames/QuickTime.html) | Inspect box boundaries, time scales, edit lists, IDs, artwork and the codec configuration. |
| Decode | [FFmpeg](https://ffmpeg.org/ffmpeg.html), [ffprobe](https://ffmpeg.org/ffprobe.html), [Apple ALAC](https://macosforge.github.io/alac/), [FLAC](https://xiph.org/flac/documentation_tools_flac.html), [FDK AAC](https://github.com/mstorsjo/fdk-aac), [Fraunhofer xHE-AAC samples](https://www2.iis.fraunhofer.de/AAC/xhe-aac.html) | Compare PCM and exact sample counts. Separate priming and end padding from a damaged packet. |
| Tag libraries | [TagLib](https://taglib.org/api/), [pytaglib](https://github.com/supermihi/pytaglib), [Mutagen MP4](https://mutagen.readthedocs.io/en/latest/api/mp4.html), [Mutagen FLAC](https://mutagen.readthedocs.io/en/latest/api/flac.html), [metaflac](https://xiph.org/flac/documentation_tools_metaflac.html) | Verify tag growth, duplicate keys, multiple values, foreign fields and picture bytes in both directions. |
| Library editors | [Picard mappings](https://picard-docs.musicbrainz.org/en/latest/appendices/tag_mapping.html), [Mp3tag mappings](https://docs.mp3tag.de/mapping/), [Kid3](https://kid3.kde.org/), [AtomicParsley](https://github.com/wez/atomicparsley), [beets](https://beets.readthedocs.io/en/stable/reference/cli.html), [MediaFile](https://github.com/beetbox/mediafile) | Add a comment, save, refresh lyrics in AMDL and reopen. Check field mappings as well as artwork and audio. |
| Gain and matching | [rsgain](https://github.com/complexlogic/rsgain), [Chromaprint](https://acoustid.org/chromaprint) | Run a read-only scan, test album completion, then retag a copy. Use fingerprints as a matching check only. |
| Self-hosted servers | [Navidrome](https://www.navidrome.org/docs/usage/library/tagging/), [gonic](https://github.com/sentriz/gonic), [LMS](https://github.com/epoupon/lms), [OpenSubsonic](https://opensubsonic.github.io/docs/) | Verify separate artist identities, exact disc and track, gain, the cover endpoint, synchronized lyrics and streamed output. |
| Media centers | [Jellyfin](https://jellyfin.org/docs/general/server/media/music/), [Emby](https://emby.media/support/articles/Music-Naming.html), [Plex](https://support.plex.tv/articles/200381093-identifying-music-media-using-embedded-metadata/) | Enable embedded image extraction and prefer local tags. Check the item and its parent album independently. |
| Players | [MPD](https://mpd.readthedocs.io/en/stable/protocol.html), [foobar2000 verifier](https://www.foobar2000.org/components/view/foo_verifier), [mpv](https://mpv.io/manual/stable/), [VLC](https://www.videolan.org/vlc/), [GStreamer](https://gstreamer.freedesktop.org/documentation/tools/gst-launch.html) | Decode through EOF. Compare a short final packet, gapless transitions, seeking and displayed duration. |
| Application readers | [music-metadata](https://github.com/Borewit/music-metadata), [MP4Box.js](https://github.com/gpac/mp4box.js), [node-taglib-sharp](https://github.com/benrr101/node-taglib-sharp), [jsmediatags](https://github.com/aadsm/jsmediatags), [TinyTag](https://github.com/tinytag/tinytag), [music-tag](https://github.com/KristoforMaynard/music-tag) | Compare stream classification and tag accessors. Test missing artwork and a compound artist name. |
| Native clients | [Windows properties](https://learn.microsoft.com/en-us/windows/win32/properties/props-system-music-albumartist), [Music on Mac](https://support.apple.com/guide/music/mus3081/mac), [Kodi](https://kodi.wiki/view/Music_tagging), [Roon](https://help.roonlabs.com/portal/en/kb/articles/file-tag-best-practice) | Check shell properties and a fresh local import, including album grouping and cover display. Record the OS build and scanner preferences. |

### Useful probes

```sh
mp4dump --verbosity 1 track.m4a
ffprobe -v error -show_streams -show_format -of json track.m4a
ffprobe -v error -select_streams a:0 -show_packets -show_entries packet=pos,size,pts,duration track.m4a
metaflac --list --block-type=STREAMINFO,SEEKTABLE,PADDING track.flac
flac --warnings-as-errors -t track.flac
for file in track.m4a track.flac; do
  ffmpeg -nostdin -v error -xerror -abort_on empty_output -err_detect explode -i "$file" \
    -map 0:a:0 -c:a pcm_s32le -f hash -hash sha256 -
done
rsgain custom -s s -O track.flac
```

## Interpreting failures

- [ISO BMFF](https://www.iso.org/standard/85596.html) and Apple's
  [QuickTime atom documentation](https://developer.apple.com/documentation/quicktime-file-format/atoms)
  describe structure. Check all chunk ranges against `mdat`, sample counts against
  `stsz` and `stts`, and the movie timeline against
  [AAC priming and edits](https://developer.apple.com/documentation/quicktime-file-format/appendix_g_audio_priming_handling_encoder_delay_in_aac).
  An iTunes field mapping or a particular [free-space placement](https://developer.apple.com/documentation/quicktime-file-format/free_space_atom)
  is an editor interoperability choice. A valid file can still be expensive to edit.
- [RFC 9639 §8](https://www.rfc-editor.org/rfc/rfc9639.html#section-8) specifies
  native FLAC metadata. Verify a single initial STREAMINFO, no duplicate comment
  blocks, zero-filled padding, native PICTURE blocks and seek points relative to
  the first audio frame. Preserve opaque APPLICATION blocks during edits.
- Full-size folder art and smaller embedded JPEGs can coexist. Try
  `download.embed_cover_size: "1000x1000"` with `download.embed_cover_format: "jpg"`
  when a shell or scanner cannot read a large header. Check actual bytes as well
  as pixel dimensions.
- Compare the player with Apple's structured fields before changing a tag.
  [Apple's album attributes](https://developer.apple.com/documentation/applemusicapi/albums/attributes-data.dictionary)
  do not make `isSingle` a general release type. Keep enrichment such as
  MusicBrainz `RELEASETYPE` in [user-defined hooks](../configs/hooks.example.yaml).
