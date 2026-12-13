# Downloaded music compatibility audit, December 2026

> Type: record
>
> Verified at 3c885681 on 2026-12-14 with amcore-hiro-go v1.5.2-rc.3.
> Rechecked the editor fix on top of a3d5a6f6. Intervening changes affected
> desktop builds, the UI and an API test. Both revisions include the
> [metadata layout migration](https://github.com/AMDL-Web/apple-music-downloader/pull/431)
> and [media optimizations](https://github.com/AMDL-Web/apple-music-downloader/pull/432).

**The 26 downloads decoded and imported successfully.** Small edits exposed one
AMDL regression in FLAC files saved by other editors. Reusing padding across
artwork fixed it. Different readers still disagree on some fields and on audio
trimming. See the [repeatable checks and tool links](media-compatibility.md)
for future upgrades. This is a sample-based audit, with no claim of formal
conformance certification.

## Inputs and structure

- Fresh JP downloads with codec fallback disabled. Nine ALAC tracks from
  16-bit/44.1 kHz through 24-bit/192 kHz were also downloaded directly as FLAC.
  Seven more M4As covered AAC-LC and HE-AAC in ordinary, binaural and downmix
  variants plus [legacy AAC](https://github.com/AMDL-Web/apple-music-downloader/issues/415).
  One contained Dolby Atmos over E-AC-3. The legacy check covered JP only.
- Useful JP song IDs for repeating the test include `1580904297` (96 kHz),
  `635770206` (192 kHz), `6837496451` and `6837497403` (compilation, discs 1
  and 2), `1771105935` (smaller embedded PNG, sort tags and gain off),
  `6839490087` (no art or lyrics), and `1505683706` (lossy variants and
  separate large-cover tests). Availability and metadata can change.
- All 17 M4As had `ftyp → moov → mdat`, with 16,384–27,367 bytes of `free`
  including its header immediately after `moov/udta/meta/ilst`. A table walk
  checked `stsc`, `stsz`, `stco/co64`, `stts`, media and movie time scales and
  edit lists. All 231 chunks fit. GPAC MP4Box 26.07 (`-dts -std`) agreed with
  ffprobe on every position and length across 88,522 audio packets.
  Bento4 1.6.0-641 also parsed the files. FFmpeg's cover-related “timescale
  not set” warning reproduced on its own control mux with valid audio timing.
- Native FLAC checks covered 20,473 frames, all 1,250 seek points, STREAMINFO,
  comment count, PICTURE type and dimensions and zero-filled padding. All nine
  passed libFLAC 1.5.0 with warnings treated as errors. There were 24 files with
  art and 17 with lyrics. All 17 TTML sidecars parsed. The 758 embedded line
  stamps were ordered within each song. Fifteen embedded lyrics matched their
  LRC sidecars after trimming. Two sidecars retained extra word timing.

## Editing in both directions

| Workflow on disposable copies | Result |
| --- | --- |
| [Hiro #7](https://github.com/SyngUp/Hiro/pull/7) control for the [original layout](https://github.com/AMDL-Web/apple-music-downloader/pull/344) | Shorten the three parent boxes to expose the same `free` at top level, leaving `mdat` untouched. A small edit moved audio in 34/34 trials, by 109–789 bytes with [TagLib 2.3.2](https://github.com/taglib/taglib/blob/v2.3.2/taglib/mp4/mp4tag.cpp#L299-L315) and 3,238–104,065 with [Mutagen 1.48.1](https://github.com/quodlibet/mutagen/blob/release-1.48.1/mutagen/mp4/__init__.py#L216-L236). After AMDL migration, 0/34 moved. Both editors look next to `ilst`. |
| TagLib → AMDL → Mutagen and reverse editor order on 26 files, metaflac first on 9 FLACs, rsgain first on 7 files | Before the fix, 3 TagLib and 1 rsgain sequences moved the first FLAC frame when AMDL refreshed lyrics. [TagLib can put PICTURE before the final padding](https://github.com/taglib/taglib/blob/v2.3.2/taglib/flac/flacfile.cpp#L303-L369). After the fix all 68 small edits kept audio in place. |
| Insert 128 KiB of lyrics, save with Mutagen and clear with AMDL on 7 files | All seven outgrew the reserve. Across all 75 sequences the encoded payload, decoded PCM, picture data, foreign test fields and existing `ludt`/`swre` survived. |
| Save a comment in another editor, refresh lyrics with AMDL, then reopen | All 173 retained the comment, encoded payload and decoded PCM. The subsequent AMDL edit kept the audio position in every case. |

The 173 edits used Mp3tag 3.37 under Wine, Kid3 CLI 3.10.2, Picard 3.0.2
offline file handlers, pytaglib 3.2.0, beets MediaFile 0.18 and node-taglib-sharp
6.0.3 on 26 files each, plus AtomicParsley 20240608 on 17 M4As. AtomicParsley
and node-taglib-sharp each moved all 17 M4A payloads on their own save. The
latter also changed 16 `swre` boxes. Picard set the reported color depth to zero
on eight FLAC pictures. Mp3tag mapped FLAC PUBLISHER to ORGANIZATION.

Two additional controls exercised cases that a basic field comparison missed.

- The pytaglib 3.2.0 wheel with TagLib 2.1 added 54 uppercase ReplayGain
  aliases across 14 M4As, all byte-identical to the lowercase values. AMDL
  preserved both during lyrics edits. Explicitly replacing the gain values
  left one lowercase set on all 14, with the same audio offsets, bytes and PCM.
- Three `metaflac --add-padding=11534336` calls produced a reserve larger than
  two FLAC blocks can hold. The staged writer now splits the remaining space
  across as many legal blocks as needed. The first frame stayed in place and
  `flac -t` passed.

## Decode, duration and ALAC boundaries

- FFmpeg 9.0.2 decoded all 26 files. [Apple ALAC](https://github.com/macosforge/alac/tree/c38887c)
  with libavformat for demuxing, libFLAC and FFmpeg produced identical packed
  PCM SHA-256 values for all nine lossless pairs, totaling 83,841,094 stereo
  sample frames. The first 30 seconds also matched in Chromaprint 1.6.2.
- FDK AAC decoded all seven AAC files. No live AC-3 or xHE-AAC rendition was
  available in the selection. AC-3 had synthetic mux coverage only. A
  [Fraunhofer xHE-AAC control](https://www2.iis.fraunhofer.de/AAC/xHEchID.mp4)
  gave identical FDK PCM for the original, an FFmpeg-fragmented copy and the
  AMDL-muxed and tagged copy (1,267 packets). FFmpeg decoding reported an
  unimplemented feature even on the original. Use FDK for this separate check.
- mpv 0.41.0 and GStreamer 1.28.8 reached EOF. foobar2000 2.26.3 File Integrity
  Verifier under Wine decoded 26/26, with duration differences of about 3–10 ms
  on the three HE-AAC files. VLC 3.0.24's raw PCM transcode dropped the final
  packet on all nine ALAC files. A synthetic FFmpeg mux also lost the last
  4,096 frames of 131,072 in this VLC path. This test did not measure ordinary
  speaker playback.
- MKVToolNix 102.0 identified and remuxed all 26. The 18 lossless files and
  legacy AAC retained decoded PCM. On the other seven, the MP4 start offsets
  of 2,112 or 3,072 ticks and skip information disappeared. The MKA versions
  decoded to 2,640–4,926 more frames per channel with FFmpeg despite identical
  ordered packet hashes. Check gapless playback after changing containers.

### Why compare against Apple

A separate 16-bit/44.1 kHz ALAC boundary sample reproduced the
[Rice escape problem](https://github.com/AMDL-Web/apple-music-downloader/issues/412).
FFmpeg 9.0.2 exited successfully with 12,742,568 frames, 4,096 short of Apple,
and logged an invalid zero block size of 32,769. A local build with the
[FFmpeg decoder patch](https://code.ffmpeg.org/FFmpeg/FFmpeg/pulls/25791)
and AMDL's existing FLAC path both matched Apple's 12,746,664 frames exactly.
A 293-byte Apple-encoded CAF reproduced the failure. For that control, generate
4,096 signed 16-bit stereo frames at 44.1 kHz, with `(i, i)` at zero-based
frame `i` except for `(16384, -16384)` at frame 1. Encode with Apple's
`alacconvert`. A correct decode recovers the entire input exactly.

A separate local workspace applied [amcore-hiro-go #6](https://github.com/SyngUp/amcore-hiro-go/pull/6)
at `daa287b` to the pinned SDK. Across 4,480 generated packets, the pinned SDK
had 1,120 decode failures on FFmpeg compression level 0 and 469 inspection
failures on 32-bit data (overlapping sets). The patched SDK had zero. Both
matched 210 older encoder packets. With a valid auxiliary-element tail, the
pinned inspector chose bit 151 and modified a packet during repair. The patch
found the end at bit 392 and left the file intact. These are reasons to retest
a future SDK release. AMDL's dependency was unchanged. An actually damaged
[ALAC packet](https://github.com/AMDL-Web/apple-music-downloader/issues/278)
requires a separate comparison with a known source.

## Library scans and playback

Fresh local libraries used neutral filenames under artist and album directories,
without sidecars, folder art or network lookups. All nine scans below agreed with
the embedded title, album, track and disc on **26/26** files, including disc 2,
track 1 of 23 ([#136](https://github.com/AMDL-Web/apple-music-downloader/issues/136)).
The artist test used a compilation track with four artists, one with a literal
`&` inside the name ([#130](https://github.com/AMDL-Web/apple-music-downloader/issues/130)).

| Scanner | Four artists on M4A / FLAC | Additional measurement |
| --- | --- | --- |
| Navidrome 0.65.0 | 4 / 4 | OpenSubsonic returned 17/17 lyrics. Cover art can come from the album. |
| gonic 0.23.0, default settings | 1 / 1 | Returned a combined display name. No sample rate or channel count in the tested response. |
| Lightweight Music Server 3.84.0 | 4 / 4 | Kept the embedded ampersand. |
| Jellyfin 12.4.0 | 1 / 1 | Lyrics 17/17, track art 24/24 with Image Extractor enabled and scanning complete. |
| Emby 4.10.3.0 | 1 / 4 | Embedded track images 24/24. Album image requests returned 404 in this setup. |
| Plex Media Server 1.43.6.11212, offline scanner | Combined display name | All 26 original part responses had identical SHA-256 to the input files. |
| MPD 0.24.16 | Display string checked | Played 26 files to a null sink. All 24 `readpicture` results matched the embedded bytes. |
| beets 2.15, local singleton import | 4 / 4 | Used `beet import -A -W -C -s` to avoid external matching, file changes and copies. |
| Kodi 21.3, local scan | 4 / 4 | JSON-RPC returned 26 songs. All 21 files with ReplayGain had gain data in the database. Album thumbnails also appeared on tracks without embedded art. |

With the original AMDL names, 16 folder images and 17 pairs of LRC and TTML
sidecars, Navidrome and beets again imported 26 files each. Navidrome's title,
album, artist, album artist, disc and track values were identical to the first scan.

All 78 full MP3 transcodes from Navidrome, Jellyfin and Emby decoded, each
within 0.6 seconds of the source duration. This checks availability through
a server. It does not establish lossless playback or Atmos rendering.

- **Atmos and HE-AAC.** ffprobe, MediaInfo, Jellyfin, Emby, Plex and MPD saw
  six channels for E-AC-3. Navidrome, LMS and Kodi showed two. MediaFile
  classified it as stereo AAC. Several readers reported HE-AAC's 22.05/24 kHz
  core, while the decoded output was 44.1/48 kHz.
- **Hi-Res.** The 96 and 192 kHz ALAC files and FFmpeg stream-copy controls
  each had 48 kHz in the fixed-width sample entry. The [ALAC cookie](https://github.com/macosforge/alac/blob/master/ALACMagicCookieDescription.txt),
  media time scale and decoded PCM kept the original rate. MP4Box, ExifTool
  and music-metadata displayed 48 kHz. [TagLib](https://github.com/taglib/taglib/blob/v2.3.2/taglib/mp4/mp4properties.cpp#L259-L266),
  ffprobe, MediaInfo and Kodi reported the full rate.
- **Other readers.** MediaInfo 26.10, ExifTool 13.55, Kid3, TinyTag 2.3.3,
  pytaglib, music-tag 0.4.3, music-metadata 13.5.0, node-taglib-sharp and
  Mp3tag read the basic fields. music-tag raised on a missing M4A cover
  accessor. jsmediatags 3.9.7 missed five FLAC lyrics in its shorthand view.
  MP4Box.js 2.6.0 listed all nine ALAC tracks under `tracks` but omitted
  them from `audioTracks`.

## Tag and platform edge cases

- [Catalog IDs](https://github.com/AMDL-Web/apple-music-downloader/issues/120).
  Four M4As omitted `cnID` for song IDs beyond AMDL's signed 32-bit limit.
  Paired FLACs preserved `ITUNESCATALOGID`. The 64-bit album `plID` survived.
  Forcing 6,837,497,403 into both `cnID` and `atID` on test copies preserved
  `cnID` with six editors, but TagLib and Kid3 rewrote `atID` to 1.
  [TagLib uses different integer widths](https://github.com/taglib/taglib/blob/v2.3.2/taglib/mp4/mp4itemfactory.cpp#L337-L342).
  This audit left the ID policy unchanged.
- [Optional fields and release type](https://github.com/AMDL-Web/apple-music-downloader/issues/384).
  The opt-out sample omitted sort tags, PERFORMER and gain. No release type
  was guessed from names or counts. See [the metadata policy](media-compatibility.md#interpreting-failures).
- [ReplayGain](https://github.com/AMDL-Web/apple-music-downloader/issues/385).
  Seven enabled lossless pairs matched rsgain 3.8 to 0.01 dB. Seven lossy
  tracks using Apple loudness metadata differed from rescans by up to 0.22 dB.
  In a two-song album test, downloading one song gave track and album gain
  of −9.14 dB. Adding the other updated album gain to −8.05 dB, matching
  rsgain. The completion check uses the files recorded in the quality slot.
- [Embedded artwork](https://github.com/AMDL-Web/apple-music-downloader/issues/386).
  In synthetic Windows 11 build 26200 Shell property tests, FLAC metadata was
  visible with the first audio frame at byte 4,194,305 and missing at 4,194,369.
  Padding alone reproduced the failure. A small JPEG with large pixel dimensions
  worked, as did three metadata block orders. Treat this as a reader-specific
  boundary. In a separate real [FLAC](https://github.com/AMDL-Web/apple-music-downloader/issues/360)
  test a 3,000 px original JPEG placed audio at 4,291,432. A 1,000 px embedded
  JPEG reduced that to 295,760 while retaining the standalone original and
  identical audio. Both offsets stayed fixed through subsequent small edits.
- **Windows ALAC.** Adding a 20-byte `btrt` inside a 72-byte ALAC sample entry
  on synthetic copies made Shell properties disappear. Moving it outside
  restored them. Changing the brand alone did not fix this. All nine AMDL
  entries were 72 bytes. Only synthetic controls went through Windows Shell.

Native Music on macOS, Roon, physical spatial audio output and uninterrupted
hardware playback across track changes were outside this measurement.
