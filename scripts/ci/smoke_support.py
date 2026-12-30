"""Shared CI-only boundaries: private data, checked exits and allowlisted evidence."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time

ROOT = Path(__file__).resolve().parents[2]
EVIDENCE = ROOT / "build/ci-evidence"


class SmokeFailure(Exception):
    def __init__(self, code, exit_code=None, details=None):
        self.code = code
        self.exit_code = exit_code
        self.details = details or {}


def diagnostics(stdout, stderr):
    details = {"ownerError": "принадлежать" in stderr,
               "aclError": "DACL" in stderr, "ipcError": "pipe" in stderr}
    phases = {"initialization", "profile-editor", "editor-socks5", "editor-https",
              "editor-invalid", "editor-anonymous", "secret-store", "profile-reopen",
              "profile-and-agent-regressions",
              "broker-route", "broker-failure", "usage", "guard", "window"}
    classes = {"InvalidOperationException", "JsonException", "TimeoutException",
               "TaskCanceledException", "IOException", "Win32Exception"}
    for line in stdout.splitlines():
        try:
            value = json.loads(line)
        except ValueError:
            continue
        if not isinstance(value, dict) or value.get("desktopSmoke") != "failed":
            continue
        if isinstance(value.get("phase"), str) and value["phase"] in phases:
            details["guiPhase"] = value["phase"]
        check = value.get("regressionCheck")
        if type(check) is int and 1 <= check <= 200:
            details["guiCheck"] = check
        if isinstance(value.get("errorClass"), str) and value["errorClass"] in classes:
            details["guiErrorClass"] = value["errorClass"]
    return details


def package_root():
    value = json.loads((ROOT / "build/verified-package.json").read_text(encoding="utf-8"))
    stage = Path(value["packageRoot"]).resolve()
    if not stage.is_relative_to((ROOT / "build/verified install ü").resolve()) or not stage.is_dir():
        raise SmokeFailure("unverified-package")
    return stage


def cli_path(stage):
    app = stage / "AgentProxy.app"
    return app / "Contents/Helpers/agentproxy" if app.is_dir() else stage / ("agentproxy.exe" if os.name == "nt" else "agentproxy")


def run(args, *, env=None, timeout=15):
    result = subprocess.run([str(a) for a in args], env=env, capture_output=True,
                            text=True, encoding="utf-8", errors="replace", timeout=timeout)
    if result.returncode:
        raise SmokeFailure("process-exit", result.returncode, diagnostics(result.stdout, result.stderr))
    return result


def summary(stdout, discriminator):
    found = []
    for line in stdout.splitlines():
        try:
            value = json.loads(line)
        except (ValueError, TypeError):
            continue
        if isinstance(value, dict) and discriminator in value:
            found.append(value)
    if len(found) != 1:
        raise SmokeFailure("invalid-summary")
    value = found[0]
    if value.get("error") or value.get("errorClass"):
        raise SmokeFailure("diagnostic-error")
    return value


def require_true(value, fields):
    if any(value.get(field) is not True for field in fields):
        raise SmokeFailure("summary-check")
    return {field: True for field in fields}


def finish(name, report, error=None):
    # Never serialize exception messages, stdout, stderr, URLs or arbitrary GUI fields.
    report["result"] = "passed" if error is None else "failed"
    if error is not None:
        report["errorClass"] = error.code if isinstance(error, SmokeFailure) else "timeout" if isinstance(error, subprocess.TimeoutExpired) else "harness-error"
        if isinstance(error, SmokeFailure) and error.exit_code is not None:
            report["exitCode"] = error.exit_code
        if isinstance(error, SmokeFailure):
            report.update(error.details)
    EVIDENCE.mkdir(parents=True, exist_ok=True)
    text = json.dumps(report, sort_keys=True)
    (EVIDENCE / (name + "-smoke.json")).write_text(text + "\n", encoding="utf-8")
    print(text)
    return 0 if error is None else 1


def private_environment(temp):
    # Preserve OS/runtime/desktop context, never provider credentials or ambient proxy settings.
    allowed = {"PATH", "SystemRoot", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT",
               "TEMP", "TMP", "TMPDIR", "LANG", "LC_ALL", "DISPLAY", "XAUTHORITY",
               "DBUS_SESSION_BUS_ADDRESS", "XDG_RUNTIME_DIR", "LD_LIBRARY_PATH"}
    env = {key: value for key, value in os.environ.items() if key in allowed}
    env.update(AGENTPROXY_DEV_HOME=str(temp / "data"), AGENTPROXY_DEV_SMOKE="1",
               AGENTPROXY_DEV_REQUIRE_SECRET_STORE="1")
    if os.name == "nt":
        env["APPDATA"] = str(temp / "appdata")
    return env


def temporary_data():
    return Path(tempfile.mkdtemp(prefix="apdev-smoke-", dir="/private/tmp" if os.sys.platform == "darwin" else None))


def cleanup(cli, temp, env):
    try:
        # Fluent smoke already stops its own core. Do not treat "not running" as a failed stop.
        status = subprocess.run([str(cli), "--data-dir", str(temp / "data"), "status"],
                                env=env, capture_output=True, timeout=10)
        if status.returncode == 0:
            run([cli, "--data-dir", temp / "data", "stop"], env=env, timeout=10)
            for _ in range(30):
                status = subprocess.run([str(cli), "--data-dir", str(temp / "data"), "status"],
                                        env=env, capture_output=True, timeout=3)
                if status.returncode != 0:
                    break
                time.sleep(0.1)
            else:
                raise SmokeFailure("cleanup-core-running")
    finally:
        shutil.rmtree(temp)
