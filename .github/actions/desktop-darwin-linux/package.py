"""Build RC and main macOS updates on Linux. MyGo must archive the *stapled* bundle before signing updates."""
import base64
from datetime import datetime
import json
import os
import plistlib
import re
import shutil
import subprocess
import sys
from pathlib import Path

from ulmo import convert_to_ulmo
from verify import EXT, check_bundle, check_update, require

DESKTOP = Path(__file__).resolve().parents[3] / "apps/desktop"
APPLE = ("MACOS_CERTIFICATE", "MACOS_CERTIFICATE_PASSWORD", "MACOS_SIGNING_IDENTITY",
         "APPLE_NOTARY_KEY", "APPLE_NOTARY_KEY_ID", "APPLE_NOTARY_ISSUER_ID")
RC_VERSION_RE = re.compile(r"v\d+\.\d+\.\d+-rc\.\d+")
MAIN_VERSION_RE = re.compile(r"v\d+\.\d+\.\d+-(?:rc\.\d+\.)?main\.\d+\.g([0-9a-f]{8})")


def required(name):
    value = os.environ.pop(name, "")
    if not value:
        raise SystemExit(f"Missing {name}")
    return value


def parse_main_flag():
    raw = os.environ.pop("MAIN", "false").strip().lower()
    if raw in ("", "false", "0"):
        return False
    if raw in ("true", "1"):
        return True
    raise SystemExit(f"Invalid MAIN flag: {raw!r}")


def with_build_tag(goflags, tag):
    """Merge tag into GOFLAGS's -tags= flag while preserving existing flags/tags."""
    other, tags = [], []
    for flag in (goflags or "").split():
        if flag.startswith("-tags=") or flag.startswith("--tags="):
            tags.extend(t for t in flag.split("=", 1)[1].split(",") if t)
        else:
            other.append(flag)
    if tag not in tags:
        tags.append(tag)
    other.append(f"-tags={','.join(tags)}")
    return " ".join(other)


def validate_build_date(date):
    if not re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ", date):
        raise SystemExit("Invalid build identity")
    try:
        datetime.strptime(date, "%Y-%m-%dT%H:%M:%SZ")
    except ValueError as err:
        raise SystemExit(f"Invalid build identity: {err}") from err


def sign(work, apple, target, *options):
    subprocess.run([work / "sign-notarize", target, *options], check=True,
                   env={"PATH": "/usr/bin:/bin", **apple})


def sign_app(app):
    # MyGo calls this hook on the staging directory before generating the update.
    work = Path(os.environ["AMDL_DARWIN_RC_DIR"])
    shutil.copyfile(work / "Resources/AppIcon.icns", app / "Contents/Resources/AppIcon.icns")
    apple = json.loads(Path(os.environ["AMDL_SIGNING_FD"]).read_bytes())
    sign(work, apple, app, "--entitlements", DESKTOP / "macos/entitlements.plist",
         "--entitlements", f"Contents/{EXT}:{DESKTOP}/macos/share-extension/entitlements.plist")
    if not (app / "Contents/CodeResources").stat().st_size:
        raise SystemExit("Missing app ticket")


def build():
    is_main = parse_main_flag()
    # Never inherit an ambient update URL across build modes.
    os.environ.pop("MYGO_UPDATER_URL", None)
    arch, version = required("ARCH"), required("VERSION")
    commit, date = required("COMMIT"), required("BUILD_DATE")
    validate_build_date(date)
    updates_url = None
    if is_main:
        if arch != "arm64":
            raise SystemExit("Main macOS builds only support darwin arm64")
        match = MAIN_VERSION_RE.fullmatch(version)
        if not match:
            raise SystemExit("Expected main version vX.Y.Z-[rc.N.]main.<N>.g<8hex>")
        if not re.fullmatch(r"[0-9a-f]{40}", commit):
            raise SystemExit("Main macOS builds require a 40-char lowercase hex commit SHA")
        if not commit.startswith(match.group(1)):
            raise SystemExit(f"Commit {commit} does not match version suffix .g{match.group(1)}")
        updates_url = f"https://amdl.dev/updates/desktop/builds/{commit}"
    else:
        if arch not in ("arm64", "amd64") or not RC_VERSION_RE.fullmatch(version):
            raise SystemExit("Expected darwin arm64/amd64 and vX.Y.Z-rc.N")
        if not re.fullmatch(r"[0-9a-f]{7,40}", commit):
            raise SystemExit("Invalid build identity")
    work = Path(required("WORK")).resolve(strict=True)
    apple = {name: required(name) for name in APPLE}
    private = required("MYGO_UPDATER_PRIVATE_KEY").strip()
    raw = base64.b64decode(private, validate=True)
    public = os.environ.get("MYGO_UPDATER_PUBLIC_KEY", "").strip()
    require(len(raw) == 64 and (not public or base64.b64decode(public, validate=True) == raw[32:]),
            "MyGo key mismatch")
    team = re.search(r"\(([A-Z0-9]{10})\)$", apple["MACOS_SIGNING_IDENTITY"])
    require(team, "Missing Apple team ID")
    profile = work / "embedded.provisionprofile"
    profile.write_bytes(base64.b64decode("".join(required("MACOS_PROVISIONING_PROFILE").split()), validate=True))
    info = work / EXT / "Contents/Info.plist"
    plist = plistlib.loads(info.read_bytes())
    plist.update(CFBundleVersion=version[1:], CFBundleShortVersionString=version[1:])
    info.write_bytes(plistlib.dumps(plist))

    flags = f"-X amdl/internal/buildinfo.Version={version} -X amdl/internal/buildinfo.Commit={commit} -X amdl/internal/buildinfo.BuildDate={date}"
    # Keep Apple key material out of the environment of the compiler and MyGo.
    with os.fdopen(os.memfd_create("apple"), "wb") as stream:
        stream.write(json.dumps(apple).encode())
        stream.flush()
        env = dict(os.environ, AMDL_DARWIN_RC_DIR=str(work),
                   AMDL_SIGNING_FD=f"/proc/{os.getpid()}/fd/{stream.fileno()}",
                   DESKTOP_VERSION=version[1:],
                   GOFLAGS=with_build_tag(os.environ.get("GOFLAGS", ""), "mygo_nowebview"),
                   MYGO_LDFLAGS=flags, MYGO_UPDATER_DELTAS="0",
                   MYGO_UPDATER_PRIVATE_KEY=private, MACOS_PROVISIONING_PROFILE=str(profile),
                   MACOS_SHARE_EXTENSION=str(work / EXT))
        if updates_url is not None:
            env["MYGO_UPDATER_URL"] = updates_url
        subprocess.run(["go", "tool", "mygo", "build", "-platform", f"darwin/{arch}"],
                       cwd=DESKTOP, env=env, check=True)

    stage = DESKTOP / "build" / f"darwin-{arch}"
    app = stage / "AMDL.app"
    dmg = None
    if not is_main:
        dmg = stage / f"amdl-desktop-{version[1:]}-{arch}.dmg"
        udzo = work / "unsigned.dmg"
        layout = dict(fileName=udzo, title="AMDL", icon=app / "Contents/Resources/AppIcon.icns",
                      labelSize=14, iconSize=128, windowWidth=660, windowHeight=400,
                      background=work / "background.png", contents=[
                          dict(type="dir", path=app, x=180, y=190),
                          dict(type="link", path="/Applications", x=480, y=185)])
        subprocess.run([work / "mkdmg"], input=json.dumps(layout, default=str), text=True, check=True)
        convert_to_ulmo(udzo, dmg)
        sign(work, apple, dmg)

    require(not list(stage.glob("*.delta")), "Unexpected delta files")
    if is_main:
        require(not list(stage.glob("*.dmg")), "Unexpected DMG in main build")

    target = f"darwin-{arch}"
    archive = stage / f"amdl-desktop-{version[1:]}-{target}.tar.gz"
    manifest = stage / f"update-{target}.json"
    check_bundle(work, app, dmg, arch, version[1:], team[1])
    check_update(work, app, archive, manifest, raw[32:], target, version[1:], url_base=updates_url)
    out = DESKTOP / "out"
    if out.exists():
        shutil.rmtree(out)
    packages = (archive,) if is_main else (dmg, archive)
    for folder, files in (("packages", packages), ("manifests", (manifest,))):
        (out / folder).mkdir(parents=True, exist_ok=True)
        for file in files:
            shutil.copyfile(file, out / folder / file.name)


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "sign":
        sign_app(Path(sys.argv[2]).resolve(strict=True))
    else:
        build()
