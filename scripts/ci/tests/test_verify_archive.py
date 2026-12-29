import hashlib
import io
import json
import os
import plistlib
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
import warnings
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import verify_archive

CI = Path(__file__).resolve().parents[1]


class ArchiveTests(unittest.TestCase):
    def test_linux_executable_and_desktop_entry_are_distinct_but_exact_duplicates_fail(self):
        entries = [("AgentProxy-0.2.0-linux-x64/AgentProxy.Desktop", True),
                   ("AgentProxy-0.2.0-linux-x64/agentproxy.desktop", True)]
        paths = verify_archive.validate_paths(entries, Path("isolated"), "AgentProxy-0.2.0-linux-x64", case_sensitive=True)
        self.assertEqual([p.name for p in paths], ["AgentProxy.Desktop", "agentproxy.desktop"])
        with self.assertRaises(verify_archive.SmokeFailure):
            verify_archive.validate_paths(entries, Path("isolated"), "AgentProxy-0.2.0-linux-x64", case_sensitive=False)
        with self.assertRaises(verify_archive.SmokeFailure):
            verify_archive.validate_paths([entries[0], entries[0]], Path("isolated"), "AgentProxy-0.2.0-linux-x64", case_sensitive=True)

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-archive-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        scripts = self.root / "scripts/ci"
        scripts.mkdir(parents=True)
        for name in ("verify_archive.py", "smoke_support.py"):
            shutil.copy2(CI / name, scripts / name)
        (self.root / "VERSION").write_text("0.2.0\n")
        self.name = "AgentProxy-0.2.0-linux-x64"
        self.files = {"VERSION": b"0.2.0\n", "README.md": b"synthetic\n",
                      "agentproxy": b"synthetic-cli", "AgentProxy.Desktop": b"synthetic-gui"}

    def archive(self, *, kind="tar", extra=None, omit=None, tamper=None, manifest_changes=None):
        manifest = dict(version="0.2.0", os="linux", arch="x64", signature="unsigned",
                        files={k: hashlib.sha256(v).hexdigest() for k, v in self.files.items()})
        manifest.update(manifest_changes or {})
        entries = {f"{self.name}/{k}": v for k, v in self.files.items() if k != omit}
        if tamper:
            entries[f"{self.name}/{tamper}"] = b"modified"
        entries[self.name + "/manifest.json"] = json.dumps(manifest).encode()
        entries.update(extra or {})
        path = self.root / (self.name + (".tar.gz" if kind == "tar" else ".zip"))
        if kind == "tar":
            with tarfile.open(path, "w:gz") as archive:
                for name, data in entries.items():
                    info = tarfile.TarInfo(name)
                    info.mode = 0o755
                    info.size = len(data)
                    archive.addfile(info, io.BytesIO(data))
        else:
            with zipfile.ZipFile(path, "w") as archive:
                for name, data in entries.items():
                    info = zipfile.ZipInfo(name)
                    info.external_attr = (0o40755 if name.endswith("/") else 0o100755) << 16
                    archive.writestr(info, data)
        self.checksum(path)
        return path

    def checksum(self, path):
        Path(str(path) + ".sha256").write_text(hashlib.sha256(path.read_bytes()).hexdigest() + "  " + path.name + "\n")

    def verify(self, path, *, system="linux", arch="x64"):
        return subprocess.run([sys.executable, str(self.root / "scripts/ci/verify_archive.py"), "--archive", str(path),
                               "--version", "0.2.0", "--os", system, "--arch", arch,
                               "--destination", str(self.root / "new install ü"),
                               "--report", str(self.root / "report.json")],
                              capture_output=True, text=True, timeout=15)

    def mac_archive(self, metadata, *, tamper=None):
        self.name = "AgentProxy-0.2.0-macos-universal"
        self.files = {"VERSION": b"0.2.0\n", "README.md": b"synthetic\n",
                      "AgentProxy.app/Contents/MacOS/AgentProxy": b"synthetic-gui",
                      "AgentProxy.app/Contents/Helpers/agentproxy": b"synthetic-cli",
                      "AgentProxy.app/Contents/Info.plist": plistlib.dumps(dict(
                          CFBundleName="AgentProxy", CFBundleDisplayName="AgentProxy",
                          CFBundleIdentifier="dev.agentproxy.macos", CFBundleExecutable="AgentProxy",
                          CFBundleShortVersionString="0.2.0"))}
        entries = {name.replace("PACKAGE", self.name): data for name, data in metadata.items()}
        return self.archive(kind="zip", extra=entries, tamper=tamper,
                            manifest_changes={"os": "macos", "arch": "universal"})

    def test_release_display_name_and_technical_identity_are_verified(self):
        archive = self.mac_archive({})
        self.assertEqual(self.verify(archive, system="macos", arch="universal").returncode, 0)
        shutil.rmtree(self.root / "new install ü")
        info_path = "AgentProxy.app/Contents/Info.plist"
        info = plistlib.loads(self.files[info_path])
        info["CFBundleDisplayName"] = "AgentProxy Dev"
        self.files[info_path] = plistlib.dumps(info)
        archive = self.archive(kind="zip", manifest_changes={"os": "macos", "arch": "universal"})
        result = self.verify(archive, system="macos", arch="universal")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("payload-identity", result.stdout)

    def test_release_refuses_development_cli_name(self):
        self.files["agentproxy-dev"] = self.files.pop("agentproxy")
        result = self.verify(self.archive())
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("payload-executable", result.stdout)

    def provenance(self):
        # ditto AppleDouble: FinderInfo + ATTR(com.apple.provenance), empty resource fork.
        return bytes.fromhex("00051607000200004d6163204f53205820202020202020200002"
                             "00000009000000320000007100000002000000a300000000") + b"\0" * 34 + bytes.fromhex(
                                 "4154545200000000000000a3000000980000000b"
                                 "00000000000000000000000000000001000000980000000b000015"
                             ) + b"com.apple.provenance\0" + b"\0" * 11

    def test_ditto_root_and_known_provenance_metadata_extract_without_payload_changes(self):
        path = self.mac_archive({"__MACOSX/": b"", "__MACOSX/PACKAGE/": b"",
                                 "__MACOSX/PACKAGE/AgentProxy.app/": b"",
                                 "__MACOSX/PACKAGE/._README.md": self.provenance(),
                                 "__MACOSX/PACKAGE/._AgentProxy.app": self.provenance()})
        result = self.verify(path, system="macos", arch="universal")
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        extracted = self.root / "new install ü" / self.name
        self.assertEqual((extracted / "README.md").read_bytes(), b"synthetic\n")
        self.assertFalse((self.root / "new install ü/__MACOSX").exists())

    def test_arbitrary_appledouble_named_file_is_not_ignored(self):
        path = self.mac_archive({"__MACOSX/PACKAGE/._README.md": b"arbitrary hidden data"})
        self.assertNotEqual(self.verify(path, system="macos", arch="universal").returncode, 0)

    def test_metadata_requires_existing_payload_counterpart(self):
        path = self.mac_archive({"__MACOSX/PACKAGE/._not-in-payload": self.provenance()})
        self.assertNotEqual(self.verify(path, system="macos", arch="universal").returncode, 0)

    def test_metadata_directories_cannot_carry_data_or_hide_files(self):
        for metadata in ({"__MACOSX/": b"hidden data"},
                         {"__MACOSX/PACKAGE/arbitrary.txt": b"hidden data"},
                         {"__MACOSX/PACKAGE/README.md/": b""},
                         {"__MACOSX/PACKAGE/absent/": b""}):
            with self.subTest(metadata=list(metadata)):
                path = self.mac_archive(metadata)
                self.assertNotEqual(self.verify(path, system="macos", arch="universal").returncode, 0)

    def test_metadata_cannot_bypass_duplicate_link_or_traversal_checks(self):
        for kind in ("duplicate", "link", "traversal"):
            with self.subTest(kind=kind):
                path = self.mac_archive({"__MACOSX/PACKAGE/._README.md": self.provenance()})
                with warnings.catch_warnings():
                    warnings.simplefilter("ignore", UserWarning)  # Deliberately malformed duplicate ZIP fixture.
                    with zipfile.ZipFile(path, "a") as archive:
                        name = f"__MACOSX/{self.name}/._README.md"
                        if kind == "traversal":
                            name = f"__MACOSX/{self.name}/../../outside"
                        member = zipfile.ZipInfo(name)
                        member.external_attr = (0o120777 if kind == "link" else 0o100644) << 16
                        archive.writestr(member, self.provenance())
                self.checksum(path)
                self.assertNotEqual(self.verify(path, system="macos", arch="universal").returncode, 0)

    def test_known_metadata_does_not_exempt_tampered_payload(self):
        path = self.mac_archive({"__MACOSX/PACKAGE/._README.md": self.provenance()}, tamper="README.md")
        self.assertNotEqual(self.verify(path, system="macos", arch="universal").returncode, 0)

    def test_unknown_attribute_resource_fork_and_malformed_envelopes_fail(self):
        invalid = []
        for offset in (0, 7, 49, 50, 141):
            data = bytearray(self.provenance())
            data[offset] ^= 1
            invalid.append(bytes(data))
        invalid.extend((self.provenance() + b"hidden data", self.provenance()[:-1]))
        for index, data in enumerate(invalid):
            with self.subTest(case=index):
                path = self.mac_archive({"__MACOSX/PACKAGE/._README.md": data})
                self.assertNotEqual(self.verify(path, system="macos", arch="universal").returncode, 0)

    def test_macos_metadata_is_not_ignored_in_linux_zip(self):
        path = self.archive(kind="zip", extra={f"__MACOSX/{self.name}/._README.md": self.provenance()})
        self.assertNotEqual(self.verify(path).returncode, 0)

    def test_valid_tar_and_zip_extract_into_new_unicode_path(self):
        for kind in ("tar", "zip"):
            with self.subTest(kind=kind):
                path = self.archive(kind=kind)
                result = self.verify(path)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                extracted = self.root / "new install ü" / self.name
                self.assertEqual((extracted / "agentproxy").read_bytes(), b"synthetic-cli")
                if os.name != "nt":
                    self.assertTrue(os.access(extracted / "agentproxy", os.X_OK))
                shutil.rmtree(self.root / "new install ü")

    def test_tampered_file_fails_even_with_matching_archive_checksum(self):
        self.assertNotEqual(self.verify(self.archive(tamper="agentproxy")).returncode, 0)

    def test_missing_manifest_file_fails(self):
        self.assertNotEqual(self.verify(self.archive(omit="agentproxy")).returncode, 0)

    def test_unlisted_file_fails(self):
        self.assertNotEqual(self.verify(self.archive(extra={self.name + "/unexpected": b"data"})).returncode, 0)

    def test_archive_checksum_mismatch_fails(self):
        path = self.archive()
        Path(str(path) + ".sha256").write_text("0" * 64 + "  " + path.name + "\n")
        self.assertNotEqual(self.verify(path).returncode, 0)

    def test_wrong_version_os_and_arch_fail(self):
        for change in ({"version": "0.1.0"}, {"os": "windows"}, {"arch": "arm64"}):
            with self.subTest(change=change):
                self.assertNotEqual(self.verify(self.archive(manifest_changes=change)).returncode, 0)

    def test_path_traversal_is_rejected_before_extraction(self):
        for kind in ("tar", "zip"):
            with self.subTest(kind=kind):
                path = self.archive(kind=kind, extra={"../escaped": b"data"})
                self.assertNotEqual(self.verify(path).returncode, 0)
                self.assertFalse((self.root / "escaped").exists())

    def test_secret_filename_fails_even_when_listed_in_manifest(self):
        self.files["auth.json"] = b"synthetic-secret"
        result = self.verify(self.archive())
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("synthetic-secret", result.stdout + result.stderr)

    def test_symlink_and_hardlink_are_rejected(self):
        for kind in (tarfile.SYMTYPE, tarfile.LNKTYPE):
            with self.subTest(kind=kind):
                path = self.archive()
                # Repack the controlled tar with an extra link, never extract it in the test.
                with tarfile.open(path, "r:gz") as archive:
                    members = [(m, archive.extractfile(m).read()) for m in archive.getmembers()]
                with tarfile.open(path, "w:gz") as archive:
                    for member, data in members:
                        archive.addfile(member, io.BytesIO(data))
                    link = tarfile.TarInfo(self.name + "/link")
                    link.type, link.linkname = kind, "../../escaped"
                    archive.addfile(link)
                self.checksum(path)
                self.assertNotEqual(self.verify(path).returncode, 0)


if __name__ == "__main__":
    unittest.main()
