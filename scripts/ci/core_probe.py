#!/usr/bin/env python3
"""Probe foreground and detached core startup, only in a new private data child."""
import json
import subprocess
import sys
import tempfile
import time

from smoke_support import (SmokeFailure, cleanup, cli_path, finish, package_root,
                           private_environment, run, temporary_data)


def main():
    report = {"phase": "package"}
    error = None
    temp = server = None
    with tempfile.TemporaryFile() as diagnostic:
        try:
            cli = cli_path(package_root())
            temp = temporary_data()
            env = private_environment(temp)
            base = [cli, "--data-dir", temp / "data"]
            report["phase"] = "foreground"
            server = subprocess.Popen([str(a) for a in base + ["serve"]], env=env,
                                      stdout=subprocess.DEVNULL, stderr=diagnostic)
            time.sleep(.5)
            if server.poll() is not None:
                raise SmokeFailure("foreground-exit", server.returncode)
            status = json.loads(run(base + ["status"], env=env).stdout)
            if status.get("running") is not True or status.get("protocolVersion", 0) < 2:
                raise SmokeFailure("core-status")
            report["foreground"] = True
            report["phase"] = "foreground-stop"
            run(base + ["stop"], env=env)
            if server.wait(timeout=5) != 0:
                raise SmokeFailure("foreground-exit", server.returncode)
            report["phase"] = "detached"
            run(base + ["start"], env=env, timeout=20)
            status = json.loads(run(base + ["status"], env=env).stdout)
            if status.get("running") is not True or status.get("protocolVersion", 0) < 2:
                raise SmokeFailure("core-status")
            report.update(detached=True, privateIPC=True)
        except Exception as caught:
            error = caught
        finally:
            if temp is not None:
                try:
                    cleanup(cli, temp, env)
                    report["cleanupPassed"] = True
                except Exception as caught:
                    report["cleanupPassed"] = False
                    if error is None:
                        error = caught
                        report["phase"] = "cleanup"
            if server is not None and server.poll() is None:
                server.terminate()
                try:
                    server.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    server.kill()
                    server.wait(timeout=5)
            diagnostic.seek(0)
            text = diagnostic.read(65536).decode("utf-8", errors="replace")
            report.update(ownerError="принадлежать" in text, aclError="DACL" in text, ipcError="pipe" in text)
    return finish("core", report, error)


if __name__ == "__main__":
    sys.exit(main())
