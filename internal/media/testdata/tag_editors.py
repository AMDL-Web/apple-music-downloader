"""Helper for TestThirdPartyTagEditors. The Go test supplies a disposable copy."""

import hashlib
import json
import subprocess
import sys

import taglib
from mutagen import File
from mutagen.flac import FLAC
from mutagen.mp4 import Atoms, MP4FreeForm


def require(condition, message):
    if not condition:
        raise ValueError(message)


def check_download(path, audio):
    probe = subprocess.check_output([
        "ffprobe", "-v", "error", "-select_streams", "a", "-show_entries",
        "stream=codec_name,sample_rate,channels", "-of", "json", path,
    ])
    streams = json.loads(probe)["streams"]
    require(len(streams) == 1, "expected a single audio stream")
    stream = streams[0]
    require(stream.get("codec_name") and int(stream["sample_rate"]) > 0
            and stream["channels"] > 0, "invalid audio stream")
    if isinstance(audio, FLAC):
        blocks = [block.code for block in audio.metadata_blocks]
        require(blocks[0] == 0 and blocks.count(0) == blocks.count(4) == 1,
                "expected one initial STREAMINFO and one VORBIS_COMMENT")
        return

    with open(path, "rb") as file:
        atoms = Atoms(file)
        require([a.name for a in atoms.atoms] == [b"ftyp", b"moov", b"mdat"],
                "expected a faststart AMDL file")
        meta = atoms[b"moov", b"udta", b"meta"]
        names = [child.name for child in meta.children]
        require(names.index(b"free") == names.index(b"ilst") + 1,
                "tag padding must immediately follow ilst inside meta")


def run(path, stage, lyrics, *flags):
    require(stage in ("taglib", "mutagen", "verify"), "unknown test step")
    audio = File(path)
    flac = isinstance(audio, FLAC)
    prefix = "" if flac else "----:com.apple.iTunes:"
    lyric_key = "lyrics" if flac else "©lyr"
    original_lyrics = list(audio.get(lyric_key, []))
    pictures = [pic.data for pic in audio.pictures] if flac else audio.get("covr", [])
    with taglib.File(path) as reader:
        tags = reader.tags
        # TagLib's generic properties omit fields such as rtng and ©pub.
        # Snapshot Mutagen's native fields too, including binary freeform tags.
        keep = {k: v for k, v in tags.items() if k not in ("LYRICS", "AMDLTAGLIB", "AMDLMUTAGEN")}
        exclude = {lyric_key, "amdltaglib", "amdlmutagen"} if flac else {
            lyric_key, "covr", prefix + "AMDLTAGLIB", prefix + "AMDLMUTAGEN",
        }
        native = {k: audio[k] for k in audio.keys() if k not in exclude}
        art = [hashlib.sha256(p).hexdigest() for p in pictures]

        if stage == "taglib":
            check_download(path, audio)
            if "--fixture" in flags:
                require(tags.get("TITLE") == ["音楽 — Café"], "title encoding")
                require(tags.get("ARTISTS") == ["A & B", "C"], "artist grouping")
                require(tags.get("TRACKNUMBER") == (["7"] if flac else ["7/12"]), "track")
                require(tags.get("DISCNUMBER") == (["2"] if flac else ["2/3"]), "disc")
                require(tags.get("COMPILATION") == ["1"], "compilation flag")
                require(original_lyrics == ["[00:00.00]A"], "initial lyrics")
                if flac:
                    require(tags.get("TRACKTOTAL") == ["12"] and tags.get("DISCTOTAL") == ["3"],
                            "track and disc totals")
                    require(any(v.startswith("result=damaged;") for v in tags.get("ALACBROKEN", [])),
                            "missing FLAC ALACBROKEN")
                else:
                    require(native["plID"] == [4294967297] and native["cnID"] == [1234567]
                            and native["atID"] == [7654321], "Apple catalog IDs")
                    require(native["rtng"] == [1] and native["©pub"] == ["Example Label"],
                            "rating and publisher")
                    require(any(bytes(v).startswith(b"result=damaged;") for v in native.get(prefix + "AlacBroken", [])),
                            "missing M4A AlacBroken")
                require(len(pictures) == 1, "missing cover")
            tags["AMDLTAGLIB"] = ["TagLib α"]
            require(not reader.save(), "TagLib rejected a field")
        else:
            require(tags.get("LYRICS") == [lyrics], "TagLib could not read AMDL lyrics")
            require(original_lyrics == [lyrics], "Mutagen could not read AMDL lyrics")
            marker = "TagLib α" if flac else "TagLib α".encode()
            require(audio.get(prefix + "AMDLTAGLIB") == [marker], "lost TagLib field")
            if stage == "verify":
                require(tags.get("AMDLMUTAGEN") == ["Mutagen β"], "lost Mutagen field")

    if stage == "mutagen":
        marker = "Mutagen β" if flac else MP4FreeForm("Mutagen β".encode())
        audio[prefix + "AMDLMUTAGEN"] = [marker]
        audio.save()
    if stage != "verify":
        # The next AMDL edit replaces the lyrics, so check the saved file now.
        saved = File(path)
        require(saved.get(lyric_key, []) == original_lyrics, f"{stage} changed lyrics")
        if stage == "taglib" and not flac:
            # pytaglib can add uppercase copies of non-uppercase iTunes freeform
            # fields (the four lowercase ReplayGain tags, camelCase AlacBroken,
            # and Apple's native Classic iTunSMPB / iTunNORM gapless/loudness atoms).
            # Keep both spellings in all subsequent comparisons when values match.
            for raw_key in (
                "replaygain_track_gain",
                "replaygain_track_peak",
                "replaygain_album_gain",
                "replaygain_album_peak",
                "AlacBroken",
                "iTunSMPB",
                "iTunNORM",
            ):
                orig = prefix + raw_key
                upper = prefix + raw_key.upper()
                if orig in native and upper not in native and upper in saved:
                    require(saved[upper] == native[orig], f"conflicting {upper}")
                    native[upper] = saved[upper]
    print(json.dumps([keep, native, art], sort_keys=True, default=bytes.hex))


if __name__ == "__main__":
    run(*sys.argv[1:])
