#!/usr/bin/env python3
"""Fetch one pinned official executable. Does not install or run it.

No system/PATH search, auto-update, mutable latest URL or user configuration.
Run with --all to prepare the four supported package targets.
"""
import argparse, hashlib, io, json, platform, tarfile, urllib.request, zipfile
from pathlib import Path
ROOT = Path(__file__).resolve().parents[1]
VERSION = "1.14.12"
ARCHIVES = {
    "darwin-arm64": ("tar.gz", "3adef96d98ba1801b4f6af092a43f98d72bfffd773ce5b8a1e1f3b6f055c5e82"),
    "darwin-amd64": ("tar.gz", "e98badddfa0b9fb19dd877dcf2c880cdd8c45974372abd4ef14b747643e6610b"),
    "linux-amd64": ("tar.gz", "46c37c49897680f296d2af2b142ddc02fce6f9db139ffbf51b61389f6c22be2a"),
    "windows-amd64": ("zip", "9ac21f14aa2b5e7c9f93109959403fcdbce16932af774e134c34f0ee0da89a47"),
}
LOCK = json.loads((ROOT / "scripts/engine-lock.json").read_text())
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument("--all", action="store_true")
parser.add_argument("--output", type=Path, default=ROOT / "build/engine", help="private engine directory; platform subdirectories are added")
args = parser.parse_args()
if any(part.lower().endswith(".app") for part in args.output.resolve().parts):
    raise SystemExit("Refuse to modify an application bundle; prepare the file outside .app and select it in AgentProxy")
target = {"Darwin": "darwin", "Windows": "windows", "Linux": "linux"}[platform.system()] + ("-arm64" if platform.machine().lower() in ("arm64", "aarch64") else "-amd64")
for key in ARCHIVES if args.all else [target]:
    ext, digest = ARCHIVES[key]
    name = f"sing-box-{VERSION}-{key}"
    payload = urllib.request.urlopen(f"https://github.com/SagerNet/sing-box/releases/download/v{VERSION}/{name}.{ext}", timeout=120).read()
    if hashlib.sha256(payload).hexdigest() != digest:
        raise SystemExit("Official archive checksum mismatch")
    binary = "sing-box.exe" if key.startswith("windows") else "sing-box"
    if ext == "zip":
        with zipfile.ZipFile(io.BytesIO(payload)) as archive:
            data = archive.read(name + "/" + binary)
    else:
        with tarfile.open(fileobj=io.BytesIO(payload)) as archive:
            data = archive.extractfile(name + "/" + binary).read()
    actual = hashlib.sha256(data).hexdigest()
    if actual != LOCK[key]:
        raise SystemExit("Executable checksum mismatch")
    folder = args.output.resolve() / key
    folder.mkdir(parents=True, exist_ok=True)
    dest = folder / binary
    dest.write_bytes(data)
    dest.chmod(0o700)
    print(key + ": verified " + VERSION + "; select this local file with Add engine: " + str(dest))
