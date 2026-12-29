#!/usr/bin/env python3
"""Run the actual Fluent GUI from the verified, relocated archive payload."""
import os
import sys

from smoke_support import (SmokeFailure, cleanup, cli_path, finish, package_root,
                           private_environment, require_true, run, summary, temporary_data)


def main():
    report = {"phase": "package"}
    error = None
    temp = None
    try:
        stage = package_root()
        cli = cli_path(stage)
        temp = temporary_data()
        env = private_environment(temp)
        report["phase"] = "gui"
        exe = stage / ("AgentProxy.Desktop.exe" if os.name == "nt" else "AgentProxy.Desktop")
        result = run([exe, "--smoke"], env=env, timeout=90)
        value = summary(result.stdout, "desktopSmoke")
        if value["desktopSmoke"] != "passed" or value.get("pages") != 5:
            raise SmokeFailure("summary-check")
        fields = ("nativeWindow", "profileEditor", "profileReopen", "percentDecodeOnce",
                  "serverBinding", "proxyRouting", "failureClosed", "usageDedupe",
                  "guardBlocked", "secretRoundtrip")
        report.update(require_true(value, fields))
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
    return finish("desktop", report, error)


if __name__ == "__main__":
    sys.exit(main())
