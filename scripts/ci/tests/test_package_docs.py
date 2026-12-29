import hashlib
import json
from pathlib import Path
import re
import shutil
import sys
import tarfile
import tempfile
import unittest
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import package_docs
import verify_archive

ROOT = Path(__file__).resolve().parents[3]
LINK = re.compile(r"!?\[[^\]]*\]\(([^)\s]+)\)")


def anchors(text):
    plain = re.sub(r"(?s)```.*?```", "", text)
    return {re.sub(r"[^\w\- ]", "", title.strip().lower()).replace(" ", "-")
            for title in re.findall(r"(?m)^#{1,6} (.+)$", plain)}


def broken_links(folder):
    """Relative links and pictures of every delivered Markdown file that do not open inside the folder."""
    broken = []
    for page in sorted(folder.rglob("*.md")):
        text = re.sub(r"(?s)```.*?```", "", page.read_text(encoding="utf-8"))
        for link in LINK.findall(text) + re.findall(r'<(?:img|a)\b[^>]*?\b(?:src|href)="([^"]+)"', text):
            if re.match(r"[a-z][a-z0-9+.-]*:", link):
                continue
            path, _, anchor = link.partition("#")
            target = (page.parent / path).resolve() if path else page.resolve()
            if not target.is_relative_to(folder.resolve()) or not target.is_file():
                broken.append(f"{page.relative_to(folder).as_posix()} -> {link}")
            elif anchor and anchor not in anchors(target.read_text(encoding="utf-8")):
                broken.append(f"{page.relative_to(folder).as_posix()} -> {link}")
    return broken


class PackagedDocumentationTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-docs-test-")
        self.addCleanup(self.temp.cleanup)
        self.folder = Path(self.temp.name) / "AgentProxy-0.2.0-linux-x64"
        self.folder.mkdir()

    def staged(self):
        package_docs.stage_docs(ROOT, self.folder)
        return {p.relative_to(self.folder).as_posix() for p in self.folder.rglob("*") if p.is_file()}

    def test_readme_opens_with_pictures_and_local_documents(self):
        files = self.staged()
        self.assertEqual(broken_links(self.folder), [])
        pictures = sorted(name for name in files if name.endswith(".png"))
        self.assertEqual(pictures, ["docs/images/agentproxy/agent-route.png", "docs/images/agentproxy/icon.png",
                                    "docs/images/agentproxy/overview.png",
                                    "docs/images/agentproxy/sing-box-kernel.png"])
        for name in pictures:
            self.assertEqual((self.folder / name).read_bytes()[:8], b"\x89PNG\r\n\x1a\n")
        # The delivered README is the repository README, not a rewritten copy.
        self.assertEqual((self.folder / "README.md").read_bytes(), (ROOT / "README.md").read_bytes())

    def test_license_is_linked_and_delivered_verbatim(self):
        self.assertIn("LICENSE", self.staged())
        self.assertEqual((self.folder / "LICENSE").read_bytes(), (ROOT / "LICENSE").read_bytes())
        self.assertIn("(LICENSE)", (self.folder / "README.md").read_text(encoding="utf-8"))

    def test_readme_shows_release_commands_and_links_to_cli(self):
        self.staged()
        text = (self.folder / "README.md").read_text(encoding="utf-8")
        self.assertIn('href="#запуск-из-терминала"', text)
        self.assertNotIn("agentproxy-dev", text)
        for agent in ("codex", "claude", "agy"):
            self.assertIn(f"`agentproxy {agent}`", text)

    def test_only_the_listed_materials_are_delivered(self):
        files = self.staged()
        self.assertEqual(files, set(package_docs.DOCS) | set(package_docs.LEGACY))
        self.assertEqual(len(package_docs.DOCS), len(set(package_docs.DOCS)))
        for name in package_docs.DOCS:
            self.assertTrue(name in {"README.md", "LICENSE"} or name.startswith("docs/"), name)
            self.assertNotIn("..", name.split("/"))
        # Whole folders are never copied: sources, CI files and unlisted documents stay out.
        self.assertTrue((ROOT / "docs/verification.md").is_file())
        self.assertNotIn("docs/verification.md", files)
        self.assertFalse([name for name in files if name.startswith((".github", "scripts/", "core/", "macos/", "desktop/"))])
        for name in files:
            self.assertFalse(verify_archive.forbidden(Path(name)), name)

    def test_previous_connection_links_path_still_opens(self):
        self.staged()
        self.assertEqual((self.folder / "connection-links.md").read_bytes(), (ROOT / "docs/connection-links.md").read_bytes())
        self.assertEqual((self.folder / "docs/connection-links.md").read_bytes(), (ROOT / "docs/connection-links.md").read_bytes())

    def test_missing_or_linked_material_stops_packaging(self):
        source = Path(self.temp.name) / "source"
        for name in package_docs.DOCS:
            (source / name).parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(ROOT / name, source / name)
        picture = source / "docs/images/agentproxy/overview.png"
        picture.unlink()
        with self.assertRaises(SystemExit):
            package_docs.stage_docs(source, self.folder)
        picture.symlink_to(ROOT / "docs/images/agentproxy/overview.png")
        with self.assertRaises(SystemExit):
            package_docs.stage_docs(source, self.folder)

    def test_packager_delivers_documentation_only_through_the_list(self):
        script = (ROOT / "scripts/ci/package.py").read_text(encoding="utf-8")
        self.assertEqual(script.count("stage_docs(ROOT,folder)"), 1)
        self.assertNotIn("README.md", script)
        self.assertNotIn("connection-links", script)
        self.assertNotIn(".replace(", script)

    def control_archive(self, system, kind):
        """A control package assembled the way package.py does it, minus the native build."""
        name = f"AgentProxy-0.2.0-{system}-x64"
        stage = Path(self.temp.name) / "stage" / name
        stage.mkdir(parents=True)
        binaries = ["AgentProxy.Desktop.exe", "agentproxy.exe"] if system == "windows" else ["AgentProxy.Desktop", "agentproxy"]
        for binary in binaries:
            (stage / binary).write_bytes(b"synthetic")
            (stage / binary).chmod(0o755)
        (stage / "VERSION").write_text("0.2.0\n")
        package_docs.stage_docs(ROOT, stage)
        files = {p.relative_to(stage).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest()
                 for p in sorted(stage.rglob("*")) if p.is_file()}
        (stage / "manifest.json").write_text(json.dumps({"version": "0.2.0", "os": system, "arch": "x64", "files": files}))
        archive = Path(self.temp.name) / (name + kind)
        if kind == ".zip":
            with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as out:
                for path in sorted(stage.rglob("*")):
                    if path.is_file():
                        out.write(path, path.relative_to(stage.parent))
        else:
            with tarfile.open(archive, "w:gz") as out:
                out.add(stage, arcname=name)
        Path(str(archive) + ".sha256").write_text(hashlib.sha256(archive.read_bytes()).hexdigest() + "  " + archive.name + "\n")
        return archive, files

    def test_unpacked_windows_and_linux_archives_keep_manifest_and_links(self):
        for system, kind in (("linux", ".tar.gz"), ("windows", ".zip")):
            with self.subTest(system=system):
                archive, files = self.control_archive(system, kind)
                unpacked = verify_archive.verify(archive, Path(self.temp.name) / ("unpacked ü " + system), "0.2.0", system, "x64")
                self.assertEqual(broken_links(unpacked), [])
                for name in package_docs.DOCS:
                    self.assertEqual(hashlib.sha256((unpacked / name).read_bytes()).hexdigest(), files[name])
                    self.assertEqual((unpacked / name).read_bytes(), (ROOT / name).read_bytes())


if __name__ == "__main__":
    unittest.main()
