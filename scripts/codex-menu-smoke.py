#!/usr/bin/env python3
"""Opt-in real Codex PTY smoke: temporary homes, synthetic proxy, no login or prompts.
Build first. Captures terminal data only in memory and prints boolean outcomes.
"""
import fcntl
import json
import os
from pathlib import Path
import pty
import re
import select
import shutil
import signal
import socket
import struct
import subprocess
import tempfile
import termios
import time

ROOT = Path(__file__).resolve().parents[1]
CLI = ROOT / "artifacts/AgentProxy Dev.app/Contents/Helpers/agentproxy-dev"
TEMP = Path(tempfile.mkdtemp(prefix="apdev-menu-", dir="/private/tmp"))
DATA = TEMP / "dev"
ENV = {"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": str(TEMP / "home"), "CODEX_HOME": str(TEMP / "codex"), "TMPDIR": str(TEMP), "TERM": "xterm-256color", "LANG": "en_US.UTF-8", "NO_UPDATE_NOTIFIER": "1", "DISABLE_AUTOUPDATER": "1"}
for name in ("home", "codex", "work"):
    (TEMP / name).mkdir()

def cli(*args, value=None):
    p = subprocess.run([str(CLI), "--data-dir", str(DATA), *args], input=None if value is None else json.dumps(value), capture_output=True, text=True, env=ENV, timeout=15)
    if p.returncode:
        raise RuntimeError("isolated CLI operation failed")
    return p.stdout

def has_managed_flag(parent):
    queue = [parent]
    for _ in range(5):
        children = []
        for pid in queue:
            p = subprocess.run(["/usr/bin/pgrep", "-P", str(pid)], capture_output=True, text=True)
            for token in p.stdout.split():
                child = int(token); children.append(child)
                args = subprocess.run(["/bin/ps", "-p", str(child), "-o", "command="], capture_output=True, text=True).stdout
                if "--no-daemon" in args:
                    return True
        queue = children
        if not queue:
            break
    return False

def tui(label, argv):
    pid, fd = pty.fork()
    if pid == 0:
        os.chdir(TEMP / "work")
        os.execve(argv[0], argv, ENV)
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 120, 0, 0))
    buffer = b""; seen = False; flag = False; exited = None; interrupted = False; forced = False
    start = time.monotonic(); last_interrupt = start
    try:
        while time.monotonic() - start < 25:
            done, status = os.waitpid(pid, os.WNOHANG)
            if done:
                exited = status; break
            if select.select([fd], [], [], 0.1)[0]:
                try: chunk = os.read(fd, 65536)
                except OSError: chunk = b""
                buffer += chunk
                if b"\x1b[6n" in chunk: os.write(fd, b"\x1b[1;1R")
                if b"\x1b]11;?" in chunk: os.write(fd, b"\x1b]11;rgb:0000/0000/0000\x07")
            text = re.sub(r"\x1b\[[0-?]*[ -/]*[@-~]", "", buffer.decode("utf-8", "replace"))
            seen |= "Sign in" in text or "Welcome to Codex" in text
            if seen and not flag: flag = has_managed_flag(pid)
            now = time.monotonic()
            if (seen and now - start > 3 and not interrupted) or now - start > 15 and not interrupted or interrupted and now - last_interrupt > 2:
                os.write(fd, b"\x03"); interrupted = True; last_interrupt = now
        if exited is None:
            done, status = os.waitpid(pid, os.WNOHANG)
            if done: exited = status
            else:
                forced = True; os.kill(pid, signal.SIGTERM); _, exited = os.waitpid(pid, 0)
        failed_ps = b"failed to invoke ps for pid-managed app server" in buffer
        result = {"path": label, "interactiveSignIn": seen, "automaticNoDaemonInChild": flag, "pidManagedPsFailure": failed_ps, "exitCode": os.waitstatus_to_exitcode(exited), "ctrlC": interrupted, "forced": forced, "modelPrompts": 0}
        print(json.dumps(result), flush=True)
        assert seen and flag and not failed_ps and interrupted and not forced, "PTY startup acceptance failed"
    finally:
        os.close(fd)

try:
    discovery = json.loads(subprocess.run([str(CLI), "discover"], env=ENV, capture_output=True, text=True, check=True).stdout)
    original = discovery["codex"]
    assert original.startswith("/")
    cli("start")
    config = json.loads(cli("config"))
    probe = socket.socket(); probe.bind(("127.0.0.1", 0)); port = probe.getsockname()[1]; probe.close()
    profile_id = TEMP.name
    config["profiles"] = [{"id": profile_id, "name": "Synthetic local test", "endpoint": f"http://127.0.0.1:{port}"}]
    config["agents"][0].update(profileID=profile_id, executable=original, mode="guarded")
    cli("config", "set", value=config)
    # Compile the exact CLIBridge.terminalScript used by the native menu action.
    swift = TEMP / "main.swift"
    swift.write_text('import Foundation\nlet b = CLIBridge(executable: URL(fileURLWithPath: CommandLine.arguments[1]), dataDirectory: URL(fileURLWithPath: CommandLine.arguments[2]))\ntry b.terminalScript(agent: "codex").write(toFile: CommandLine.arguments[3], atomically: true, encoding: .utf8)\n')
    generator = TEMP / "generate"
    subprocess.run(["/usr/bin/swiftc", "-module-cache-path", str(ROOT / "build/clang-cache"), str(ROOT / "macos/Sources/AgentProxy/Models.swift"), str(swift), "-o", str(generator)], capture_output=True, check=True, timeout=60)
    command = TEMP / "codex.command"
    subprocess.run([str(generator), str(CLI), str(DATA), str(command)], check=True)
    tui("menu-generated-command", ["/bin/zsh", "-f", str(command)])
    tui("CLI", [str(CLI), "--data-dir", str(DATA), "run", "codex", "--"])
    status = json.loads(cli("status"))
    assert not status["sessions"] and not status["usage"]
    print(json.dumps({"temporarySessionsCleaned": True, "usageEmpty": True, "userConfigurationUsed": False, "workingProxyUsed": False}))
finally:
    try: cli("stop")
    except Exception: pass
    shutil.rmtree(TEMP)
