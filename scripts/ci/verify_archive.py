#!/usr/bin/env python3
"""Validate and unpack the delivered bytes before any CI runtime probe."""
import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import platform
import plistlib
import re
import shutil
import stat
import sys
import tarfile
import zipfile

from smoke_support import ROOT, SmokeFailure, finish


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def safe_path(name):
    path = PurePosixPath(name)
    if not name or path.is_absolute() or any(p in ("", ".", "..") for p in name.rstrip("/").split("/")) or "\\" in name or ":" in name:
        raise SmokeFailure("archive-path")
    return path


def forbidden(path):
    name = path.name.lower().removeprefix("._")
    return (name in {"state.json", "auth.json", "credentials.json", "core.sock", "core.lock"}
            or name == ".env" or name.startswith(".env.")
            or Path(name).suffix in {".dpapi", ".command", ".pdb", ".pem", ".key"})


def validate_paths(entries, destination, name, *, case_sensitive=False, allow_macos_metadata=False):
    payload = set()
    directories = set()
    for member, is_file in entries:
        path = safe_path(member)
        if path.parts[0] == name:
            payload.add(path)
            parents = {parent for parent in path.parents if parent.parts and parent.parts[0] == name}
            payload.update(parents)
            directories.update(parents)
            if not is_file:
                directories.add(path)
    seen = set()
    targets = []
    for member, is_file in entries:
        path = safe_path(member)
        key = str(path) if case_sensitive else str(path).casefold()
        if key in seen:
            raise SmokeFailure("duplicate-entry")
        seen.add(key)
        if forbidden(path):
            raise SmokeFailure("forbidden-entry")
        if path.parts[0] == "__MACOSX":
            if not allow_macos_metadata:
                raise SmokeFailure("archive-metadata")
            if len(path.parts) == 1 and not is_file:
                targets.append(None)
                continue
            counterpart = PurePosixPath(*path.parts[1:])
            if is_file:
                if not path.name.startswith("._") or len(path.name) == 2:
                    raise SmokeFailure("archive-metadata")
                counterpart = counterpart.with_name(path.name[2:])
            if counterpart not in payload or not is_file and counterpart not in directories:
                raise SmokeFailure("archive-path")
            targets.append(None)
            continue
        if path.parts[0] != name:
            raise SmokeFailure("archive-root")
        targets.append(destination.joinpath(*path.parts))
    return targets


def validate_provenance(data):
    # Only the observed ditto v2 AppleDouble envelope is discarded: zero FinderInfo,
    # one com.apple.provenance xattr (11 opaque bytes), and an empty resource fork.
    # Unknown attributes, forks, headers or trailing bytes fail closed, never silently disappear.
    prefix = bytes.fromhex("00051607000200004d6163204f53205820202020202020200002"
                           "00000009000000320000007100000002000000a300000000") + b"\0" * 34 + bytes.fromhex(
                               "4154545200000000000000a3000000980000000b"
                               "00000000000000000000000000000001000000980000000b000015"
                           ) + b"com.apple.provenance\0"
    if len(data) != 163 or data[:152] != prefix:
        raise SmokeFailure("archive-metadata")


def unpack(archive, destination, name, *, case_sensitive=False, allow_macos_metadata=False):

    if archive.suffix == ".zip":
        with zipfile.ZipFile(archive) as source:
            members = source.infolist()
            # Validate every entry before writing any file; never follow archive links.
            for member in members:
                mode = member.external_attr >> 16
                if stat.S_ISLNK(mode) or stat.S_IFMT(mode) not in (0, stat.S_IFREG, stat.S_IFDIR):
                    raise SmokeFailure("archive-link")
            targets = validate_paths([(member.filename, not member.is_dir()) for member in members],
                                     destination, name, case_sensitive=case_sensitive,
                                     allow_macos_metadata=allow_macos_metadata)
            for member, target in zip(members, targets):
                if target is None:
                    if member.is_dir():
                        if member.file_size != 0:
                            raise SmokeFailure("archive-metadata")
                    else:
                        if member.file_size != 163:
                            raise SmokeFailure("archive-metadata")
                        validate_provenance(source.read(member))
            for member, target in zip(members, targets):
                if target is None:
                    continue
                if member.is_dir():
                    target.mkdir(parents=True, exist_ok=True)
                else:
                    target.parent.mkdir(parents=True, exist_ok=True)
                    with source.open(member) as content, target.open("xb") as output:
                        shutil.copyfileobj(content, output)
                    if os.name != "nt":
                        target.chmod((member.external_attr >> 16) & 0o777 or 0o644)
    else:
        with tarfile.open(archive, "r:gz") as source:
            members = source.getmembers()
            for member in members:
                if not (member.isfile() or member.isdir()):
                    raise SmokeFailure("archive-link")
            targets = validate_paths([(member.name, member.isfile()) for member in members],
                                     destination, name, case_sensitive=case_sensitive)
            for member, target in zip(members, targets):
                if target is None:
                    continue
                if member.isdir():
                    target.mkdir(parents=True, exist_ok=True)
                else:
                    target.parent.mkdir(parents=True, exist_ok=True)
                    with source.extractfile(member) as content, target.open("xb") as output:
                        shutil.copyfileobj(content, output)
                    if os.name != "nt":
                        target.chmod(member.mode & 0o777)


def verify(archive, destination, version, system, arch):
    name = f"AgentProxy-{version}-{system}-{arch}"
    extension = ".tar.gz" if archive.name.endswith(".tar.gz") else ".zip"
    if archive.name != name + extension:
        raise SmokeFailure("archive-name")
    sidecar = Path(str(archive) + ".sha256").read_text(encoding="utf-8").strip()
    if sidecar != digest(archive) + "  " + archive.name:
        raise SmokeFailure("archive-checksum")
    if destination.exists():
        raise SmokeFailure("destination-exists")
    destination.mkdir(parents=True)
    try:
        unpack(archive, destination, name, case_sensitive=system == "linux",
               allow_macos_metadata=system == "macos" and archive.suffix == ".zip")
        stage = destination / name
        manifest = json.loads((stage / "manifest.json").read_text(encoding="utf-8"))
        if (manifest.get("version"), manifest.get("os"), manifest.get("arch")) != (version, system, arch):
            raise SmokeFailure("manifest-platform")
        files = manifest.get("files")
        if not isinstance(files, dict) or not files:
            raise SmokeFailure("manifest-files")
        actual = {p.relative_to(stage).as_posix() for p in stage.rglob("*") if p.is_file()} - {"manifest.json"}
        if actual != set(files):
            raise SmokeFailure("manifest-files")
        for file, expected in files.items():
            path = safe_path(file)
            if forbidden(path) or not isinstance(expected, str) or not re.fullmatch("[0-9a-f]{64}", expected):
                raise SmokeFailure("manifest-files")
            if digest(stage.joinpath(*path.parts)) != expected:
                raise SmokeFailure("file-checksum")
        if (stage / "VERSION").read_text(encoding="utf-8").strip() != version:
            raise SmokeFailure("payload-version")
        required = (["AgentProxy.app/Contents/MacOS/AgentProxy", "AgentProxy.app/Contents/Helpers/agentproxy"]
                    if system == "macos" else ["AgentProxy.Desktop.exe", "agentproxy.exe"]
                    if system == "windows" else ["AgentProxy.Desktop", "agentproxy"])
        for file in required:
            path = stage / file
            if not path.is_file() or path.stat().st_size == 0 or os.name != "nt" and not os.access(path, os.X_OK):
                raise SmokeFailure("payload-executable")
        if system == "macos":
            info = plistlib.loads((stage / "AgentProxy.app/Contents/Info.plist").read_bytes())
            expected = {"CFBundleName": "AgentProxy", "CFBundleDisplayName": "AgentProxy",
                        "CFBundleIdentifier": "dev.agentproxy.macos", "CFBundleExecutable": "AgentProxy",
                        "CFBundleShortVersionString": version}
            if any(info.get(key) != value for key, value in expected.items()):
                raise SmokeFailure("payload-identity")
        return stage
    except Exception:
        shutil.rmtree(destination)
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path)
    parser.add_argument("--version", default=(ROOT / "VERSION").read_text().strip())
    parser.add_argument("--os", default={"Darwin": "macos", "Windows": "windows", "Linux": "linux"}[platform.system()])
    parser.add_argument("--arch", default="universal" if platform.system() == "Darwin" else "arm64" if platform.machine().lower() in ("arm64", "aarch64") else "x64")
    parser.add_argument("--destination", type=Path, default=ROOT / "build/verified install ü")
    parser.add_argument("--report", type=Path, default=ROOT / "build/verified-package.json")
    args = parser.parse_args()
    error = None
    report = {"phase": "archive"}
    # A failed verification must never leave a stale success pointer for runtime probes.
    args.report.unlink(missing_ok=True)
    try:
        archive = args.archive
        if archive is None:
            archives = list((ROOT / "build/packages").glob("*.zip")) + list((ROOT / "build/packages").glob("*.tar.gz"))
            if len(archives) != 1:
                raise SmokeFailure("archive-count")
            archive = archives[0]
        stage = verify(archive, args.destination, args.version, args.os, args.arch)
        args.report.parent.mkdir(parents=True, exist_ok=True)
        args.report.write_text(json.dumps({"packageRoot": str(stage.resolve())}) + "\n", encoding="utf-8")
        report.update(contentVerified=True, archiveSHA256=digest(archive))
    except Exception as caught:
        error = caught
    return finish("archive", report, error)


if __name__ == "__main__":
    sys.exit(main())
