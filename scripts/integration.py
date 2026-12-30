#!/usr/bin/env python3
"""Loopback routing with curl and a native foreground-validating Codex double."""
import concurrent.futures
import http.server
import json
import os
from pathlib import Path
import shutil
import socket
import socketserver
import subprocess
import tempfile
import threading
import time
import sys
import uuid

ROOT = Path(__file__).resolve().parents[1]
CLI = Path(os.environ.get("AGENTPROXY_CI_CLI", ROOT / ("build/agentproxy.exe" if os.name=="nt" else "build/agentproxy"))).resolve()
TEMP_ROOT = Path(tempfile.mkdtemp(prefix="apdev-", dir="/private/tmp" if sys.platform=="darwin" else None))
STATE = TEMP_ROOT / "private"
ENV = {k: v for k, v in os.environ.items() if "proxy" not in k.lower()}
ENV.pop("AGENTPROXY_DEV_MANAGED", None)
ENV["SYNTHETIC_CODEX_CURL"] = shutil.which("curl.exe" if os.name=="nt" else "curl") or ""
CODEX_DOUBLE = TEMP_ROOT / ("synthetic-codex.exe" if os.name=="nt" else "synthetic-codex")
CODEX_AUDIT = TEMP_ROOT / "codex-foreground-counts"
ENV["SYNTHETIC_CODEX_AUDIT"] = str(CODEX_AUDIT)
if os.name == "nt": ENV["APPDATA"] = str(TEMP_ROOT / "appdata")
servers = []
core_started = False

def command(*args, value=None, ok=True):
    p = subprocess.run([str(CLI), "--data-dir", str(STATE), *args], input=None if value is None else json.dumps(value), text=True, encoding="utf-8", errors="replace", capture_output=True, timeout=30, env=ENV)
    if ok and p.returncode != 0:
        raise AssertionError(f"{args[0]} failed: {p.stderr}")
    if not ok and p.returncode == 0:
        raise AssertionError(f"{args[0]} unexpectedly succeeded")
    return p

class Quiet(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_): pass

class Origin(Quiet):
    hits = 0
    def do_GET(self):
        type(self).hits += 1
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"DIRECT")

def check_guarded_ssh(config, disabled):
    # The fixtures only exchange SSH identification lines. No keys or auth.
    direct, via = [], []
    class Target(socketserver.StreamRequestHandler):
        def handle(self):
            self.connection.settimeout(4)
            self.wfile.write(b"SSH-2.0-LocalTest\r\n")
            direct.append(self.rfile.readline(256))

    class Gateway(Quiet):
        def do_CONNECT(self):
            self.connection.settimeout(4)
            self.wfile.write(b"HTTP/1.1 200 OK\r\n\r\nSSH-2.0-ProxyTest\r\n")
            via.append((self.path, "Proxy-Authorization" in self.headers, self.rfile.readline(256)))

    target = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Target)
    gateway = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Gateway)
    for server in (target, gateway):
        servers.append(server)
        threading.Thread(target=server.serve_forever, daemon=True).start()

    fixture = json.loads(json.dumps(config))
    agent = next(a for a in fixture["agents"] if a["id"] == "claude")
    agent["executable"] = "/bin/sh"
    profile = next(p for p in fixture["profiles"] if p["id"] == agent["profileID"])
    profile["endpoint"] = f"http://127.0.0.1:{gateway.server_port}"
    command("config", "set", value=fixture)
    command("bypass", "set", value={**disabled, "rules": ["127.0.0.1"]})
    cfg = TEMP_ROOT / "ssh-test"
    cfg.write_text(f"Host local-test\n HostName 127.0.0.1\n Port {target.server_address[1]}\n"
                   "Host *\n BatchMode yes\n ConnectTimeout 5\n IdentityAgent none\n IdentityFile none\n"
                   " UserKnownHostsFile /dev/null\n GlobalKnownHostsFile /dev/null\n StrictHostKeyChecking yes\n")
    # Both servers deliberately end before key exchange, so success requires
    # observing the client banner on the intended route, not a zero exit code.
    command("run", "claude", "--", "-c", 'exec ssh -F "$1" local-test', "check", str(cfg), ok=False)
    assert len(direct) == 1 and direct[0].startswith(b"SSH-2.0-") and not via
    git = """set -eu
cd "$1"
test "$GIT_SSH" = "$(command -v ssh)"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_SSH_COMMAND="$GIT_SSH -F $1/ssh-test"
exec /usr/bin/git ls-remote ssh://git@git.test.invalid:2222/example.git
"""
    command("run", "claude", "--", "-c", git, "check", str(TEMP_ROOT), ok=False)
    assert len(direct) == 1 and len(via) == 1
    assert via[0][:2] == ("git.test.invalid:2222", False) and via[0][2].startswith(b"SSH-2.0-")
    command("config", "set", value=config)


def proxy(marker):
    class Handler(Quiet):
        def do_CONNECT(self):
            self.send_response(200, "Connection Established")
            self.end_headers()
            request = self.rfile.readline()
            if not request: return
            headers = []
            while True:
                line = self.rfile.readline()
                if line in (b"\r\n", b"\n", b""): break
                headers.append(line)
            if any(b"proxy-authorization" in line.lower() for line in headers):
                raise AssertionError("local credential leaked to target")
            body = marker.encode()
            self.wfile.write(f"HTTP/1.1 200 OK\r\nContent-Length: {len(body)}\r\nConnection: close\r\n\r\n".encode() + body)
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    servers.append(server)
    return server

try:
    subprocess.run(["go", "build", "-C", str(ROOT / "core"), "-o", str(CODEX_DOUBLE), "./internal/platform/testdata/codex-curl"], check=True, timeout=60, env={**ENV, "GOCACHE": str(TEMP_ROOT / "go-cache")})
    command("start")
    core_started = True
    config = json.loads(command("config").stdout)
    agents = ["codex", "claude", "agy"]
    proxies = [proxy(agent) for agent in agents]
    config["profiles"] = [{"id": f"smoke-{uuid.uuid4().hex}-{agent}", "name": f"Test {agent}", "endpoint": f"http://127.0.0.1:{server.server_port}"} for agent, server in zip(agents, proxies)]
    for agent, profile in zip(config["agents"], config["profiles"]):
        agent.update(profileID=profile["id"], executable=str(CODEX_DOUBLE) if agent["id"]=="codex" else ENV["SYNTHETIC_CODEX_CURL"], mode="guarded" if sys.platform=="darwin" else "api")
    command("config", "set", value=config)
    state_mode = (STATE / "state.json").stat().st_mode & 0o777
    socket_mode = (STATE / "core.sock").stat().st_mode & 0o777 if os.name!="nt" else None
    assert os.name=="nt" or state_mode == 0o600 and socket_mode == 0o600
    for agent in agents:
        assert json.loads(command("check", agent).stdout)["reachable"]
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as executor:
        results = list(executor.map(lambda a: command(a, "--silent", "--show-error", "--max-time", "4", "http://api-test.invalid/").stdout, agents))
    assert results == agents, results
    assert CODEX_AUDIT.read_text().splitlines() == ["1"], "Codex input must contain one foreground flag"
    origin = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Origin)
    servers.append(origin)
    threading.Thread(target=origin.serve_forever, daemon=True).start()
    url = f"http://localhost:{origin.server_port}/"
    local = f"http://127.0.0.1:{origin.server_port}/"
    defaults = json.loads(command("bypass").stdout)
    assert defaults == {"localhost": True, "privateNetworks": True, "unixSockets": sys.platform == "darwin", "rules": []}
    def local_request(bypass):
        return command("run", "claude", "--", "--silent", "--fail", "--max-time", "3", "--noproxy", bypass, local).stdout
    assert local_request("*") == "DIRECT" and local_request("") == "DIRECT"
    disabled = {"localhost": False, "privateNetworks": False, "unixSockets": False, "rules": []}
    if sys.platform == "darwin":
        # Independent HTTP endpoint like a CLI's local Unix transport. No real user IPC.
        class UnixOrigin(Origin):
            hits = 0

        ipc_path = TEMP_ROOT / "cli.sock"
        ipc = socketserver.UnixStreamServer(str(ipc_path), UnixOrigin)
        servers.append(ipc)
        threading.Thread(target=ipc.serve_forever, daemon=True).start()

        def via_socket(path, ok):
            return command("run", "claude", "--", "--silent", "--fail", "--max-time", "3",
                           "--noproxy", "*", "--unix-socket", str(path), "http://localhost/status", ok=ok)

        for tcp in (True, False):
            for unix in (True, False):
                command("bypass", "set", value={**disabled, "localhost": tcp, "unixSockets": unix})
                result = via_socket(ipc_path, unix)
                if unix:
                    assert result.stdout == "DIRECT"
                via_socket(STATE / "core.sock", False)
        assert UnixOrigin.hits == 2 and Origin.hits == 2
        check_guarded_ssh(config, disabled)
    command("bypass", "set", value=disabled)
    assert local_request("") == "claude"
    command("bypass", "set", value={**disabled, "rules": ["127.0.0.1-127.0.0.5"]})
    assert local_request("") == "DIRECT"
    assert Origin.hits == 3
    # From here on, test the restrictive policy and retain the original no-fallback assertions.
    command("bypass", "set", value=disabled)
    Origin.hits = 0
    if sys.platform=="darwin":
        command("run", "codex", "--", "--silent", "--max-time", "2", "--noproxy", "*", url, ok=False)
        config["agents"][0]["executable"] = "/bin/sh"
        command("config", "set", value=config)
        command("run", "codex", "--", "-c", f"/usr/bin/curl --noproxy '*' --silent --max-time 2 {url}", ok=False)
        assert Origin.hits == 0, "child escaped guard"
        config["agents"][0]["executable"] = str(CODEX_DOUBLE)
    config["agents"][0]["mode"] = "strict"
    command("config", "set", value=config)
    assert "строгий" in command("run", "codex", "--", url, ok=False).stderr
    assert "строгий" in command("codex", url, ok=False).stderr
    config["agents"][0]["mode"] = "guarded" if sys.platform=="darwin" else "api"
    command("config", "set", value=config)
    for server in proxies:
        server.shutdown(); server.server_close()
    for agent in agents:
        command("run", agent, "--", "--silent", "--fail", "--max-time", "4", url, ok=False)
    expected_codex_launches = 3 if sys.platform=="darwin" else 2
    assert CODEX_AUDIT.read_text().splitlines() == ["1"] * expected_codex_launches, "Codex failure scenarios must also reach the double with one foreground flag"
    assert Origin.hits == 0, "proxy failure fell back to direct"
    status = json.loads(command("status").stdout)
    assert ("Guard и Strict не реализованы" in status["protection"]) == (sys.platform != "darwin")
    assert not status["sessions"]
    assert not status["usage"], "production-like status must not have demo usage"
    command("stop")
    core_started = False
    time.sleep(0.15)
    command("start")
    core_started = True
    assert json.loads(command("bypass").stdout) == disabled
    assert json.loads(command("config").stdout) == config, "settings not persisted"
    print(json.dumps({"result": "passed", "simultaneousRoutes": 3, "routingMode": "guarded" if sys.platform=="darwin" else "api", "descendantIsolationTested": sys.platform=="darwin", "sshRoutesTested": sys.platform=="darwin", "proxyFailure": "fail-closed", "childDirectHits": Origin.hits, "strict": "blocked", "ipcMode": oct(socket_mode) if socket_mode is not None else "named-pipe DACL", "stateMode": oct(state_mode) if os.name!="nt" else "private DACL", "settingsRestart": "persisted", "providerRequests": 0}, ensure_ascii=False))
finally:
    try:
        if core_started:
            command("stop")
    finally:
        for server in servers:
            server.shutdown(); server.server_close()
        shutil.rmtree(TEMP_ROOT)
