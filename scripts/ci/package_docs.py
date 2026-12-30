"""Documentation delivered next to the application.

The README has to open from the unpacked archive exactly as it does in the
repository: same text, same relative links, same pictures. Only the files
named here are delivered. Folders are never copied as a whole, so drafts,
logs and private files cannot follow the documentation into a package.
"""
import shutil

DOCS = (
    "README.md",
    "LICENSE",
    "docs/reference.md",
    "docs/connection-links.md",
    "docs/telemetry.md",
    "docs/platforms.md",
    "docs/installed-agents.md",
    "docs/config.example.json",
    "docs/third-party-licenses.txt",
    "docs/images/agentproxy/icon.png",
    "docs/images/agentproxy/overview.png",
    "docs/images/agentproxy/agent-route.png",
    "docs/images/agentproxy/sing-box-kernel.png",
)
# Earlier packages kept this guide next to the README; that path keeps working.
LEGACY = {"connection-links.md": "docs/connection-links.md"}


def stage_docs(root, folder):
    for target, source in [(name, name) for name in DOCS] + list(LEGACY.items()):
        path = root / source
        if path.is_symlink() or not path.is_file():
            raise SystemExit("Documentation file missing: " + source)
        (folder / target).parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(path, folder / target)
