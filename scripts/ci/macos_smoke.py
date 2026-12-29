#!/usr/bin/env python3
"""Probe the unpacked SwiftUI app; retain only typed, safe evidence."""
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
        # A capture is required by the app's --smoke path; never upload the raw image.
        env.update(AGENTPROXY_DEV_CAPTURE_PATH=str(temp / "own-window.png"),
                   AGENTPROXY_DEV_CAPTURE_PAGE="proxies", AGENTPROXY_DEV_SMOKE_PROFILE="1")
        report["phase"] = "gui"
        result = run([stage / "AgentProxy.app/Contents/MacOS/AgentProxy", "--smoke"], env=env, timeout=30)
        value = summary(result.stdout, "windowVisible")
        report.update(require_true(value, ("windowVisible", "coreRunning", "profileEditorPassed")))
        if value.get("agents") != 3 or value.get("profiles") != 0:
            raise SmokeFailure("summary-check")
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
    return finish("macos", report, error)


if __name__ == "__main__":
    sys.exit(main())
