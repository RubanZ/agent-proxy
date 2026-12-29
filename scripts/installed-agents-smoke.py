#!/usr/bin/env python3
"""Prepare a separate Release app/profile; only synthetic CLI files are scanned.

Run after scripts/ci/package.py, then operate the app with Orca computer-use.
The helper adapter adds --path-only to discovery; all status/config operations
use the unmodified Release core. No provider CLI is executed or authenticated.
"""
import json
import os
from pathlib import Path
import plistlib
import shlex
import shutil
import subprocess

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "artifacts/installed-agents"
PROFILE = Path("/private/tmp/ap-installed-agents-smoke")
APP = OUT / "AgentProxy Installed Test.app"


def main():
    if PROFILE.exists() or APP.exists():
        raise SystemExit("Test profile/app already exists; preserve evidence and clean only its own stopped processes before rerun")
    OUT.mkdir(parents=True, exist_ok=True)
    for path in [PROFILE, PROFILE / "data", PROFILE / "home", PROFILE / "tmp", PROFILE / "bin", PROFILE / "wrappers"]:
        path.mkdir(mode=0o700, exist_ok=True)
    for agent in ["codex", "claude", "gemini"]:
        path = PROFILE / "bin" / agent
        path.write_text("#!/usr/bin/env node\nrequire('fs').writeFileSync(" + json.dumps(str(PROFILE / "CLI-WAS-EXECUTED")) + ", 'unexpected');\nprocess.exit(99);\n")
        path.chmod(0o700)
    # A wrapper before the original must never mask the real installation.
    wrapper = PROFILE / "wrappers/codex"
    wrapper.write_text("#!/bin/sh\nexec agentproxy codex\n")
    wrapper.chmod(0o700)
    node = shutil.which("node")
    if not node:
        raise SystemExit("A readable installed node runtime is required; no installation is attempted")
    (PROFILE / "bin/node").symlink_to(Path(node).resolve())
    version = (ROOT / "VERSION").read_text().strip()
    shutil.copytree(ROOT / "build/stage" / f"AgentProxy-{version}-macos-universal/AgentProxy.app", APP)
    contents = APP / "Contents"
    info_path = contents / "Info.plist"
    info = plistlib.loads(info_path.read_bytes())
    info["CFBundleIdentifier"] = "dev.agentproxy.installed-agents-test-c94803b0-hint"
    info["CFBundleName"] = info["CFBundleDisplayName"] = "AgentProxy Installed Test"
    info_path.write_bytes(plistlib.dumps(info))
    native = contents / "MacOS/AgentProxyNative"
    (contents / "MacOS/AgentProxy").rename(native)
    environment = {
        "HOME": str(PROFILE / "home"), "TMPDIR": str(PROFILE / "tmp"),
        "PATH": str(PROFILE / "wrappers") + ":" + str(PROFILE / "bin") + ":/usr/bin:/bin",
        "AGENTPROXY_DEV_HOME": str(PROFILE / "data"), "AGENTPROXY_DEV_SMOKE": "1",
        "AGENTPROXY_DEV_APPEARANCE": "light", "LANG": "en_US.UTF-8",
    }
    # env -i prevents ambient credentials/proxy/provider/session settings entering this process tree.
    launcher = contents / "MacOS/AgentProxy"
    launcher.write_text("#!/bin/sh\nexec /usr/bin/env -i " + " ".join(shlex.quote(k + "=" + v) for k, v in environment.items()) + " " + shlex.quote(str(native)) + ' -ApplePersistenceIgnoreState YES -NSQuitAlwaysKeepsWindows NO\n')
    launcher.chmod(0o700)
    helper = contents / "Helpers/agentproxy-core"
    (contents / "Helpers/agentproxy").rename(helper)
    adapter = contents / "Helpers/agentproxy"
    adapter.write_text("#!/bin/sh\nif [ \"$3\" = discover-agents ]; then\n exec " + shlex.quote(str(helper)) + ' "$@" --path-only\nfi\nexec ' + shlex.quote(str(helper)) + ' "$@"\n')
    adapter.chmod(0o700)
    subprocess.run(["codesign", "--force", "--deep", "--sign", "-", str(APP)], check=True)
    base = [str(helper), "--data-dir", str(PROFILE / "data")]
    subprocess.run(base + ["start"], env=environment, check=True, capture_output=True)
    config = json.loads(subprocess.run(base + ["config"], env=environment, check=True, capture_output=True, text=True).stdout)
    config["profiles"] = [{"id": "test-route", "name": "Тестовый маршрут", "endpoint": "http://127.0.0.1:9"}]
    for agent in config["agents"]:
        agent["profileID"] = "test-route"
    subprocess.run(base + ["config", "set"], env=environment, input=json.dumps(config), check=True, capture_output=True, text=True)
    (OUT / "test-profile.json").write_text(json.dumps({"app": str(APP), "profile": str(PROFILE), "bundleId": info["CFBundleIdentifier"], "discoveryAdapter": "--path-only", "launches": "never executed", "releaseCore": str(helper)}, indent=2))
    print(APP)


if __name__ == "__main__":
    main()
