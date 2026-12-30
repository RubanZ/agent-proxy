#!/usr/bin/env python3
"""Capture routing integration errors without publishing raw child output."""
import sys
import shutil

from smoke_support import (ROOT, SmokeFailure, cli_path, finish, package_root,
                           private_environment, run, summary, temporary_data)


def main():
    report = {"phase": "package"}
    error = None
    temp = None
    try:
        cli = cli_path(package_root())
        temp = temporary_data()
        env = private_environment(temp)
        env["AGENTPROXY_CI_CLI"] = str(cli)
        report["phase"] = "routing"
        result = run([sys.executable, ROOT / "scripts/integration.py"], env=env, timeout=180)
        value = summary(result.stdout, "result")
        if (value.get("result") != "passed" or value.get("simultaneousRoutes") != 3
                or value.get("childDirectHits") != 0 or value.get("providerRequests") != 0
                or value.get("proxyFailure") != "fail-closed" or value.get("strict") != "blocked"
                or value.get("settingsRestart") != "persisted"):
            raise SmokeFailure("summary-check")
        guarded = sys.platform == "darwin"
        if value.get("routingMode") != ("guarded" if guarded else "api") or value.get("descendantIsolationTested") is not guarded:
            raise SmokeFailure("summary-check")
        if value.get("sshRoutesTested") is not guarded:
            raise SmokeFailure("summary-check")
        report.update(sshRoutesTested=guarded, simultaneousRoutes=3, childDirectHits=0, providerRequests=0,
                      descendantIsolationTested=guarded, failureClosed=True, strictBlocked=True,
                      settingsRestart=True)
    except Exception as caught:
        error = caught
    finally:
        if temp is not None:
            shutil.rmtree(temp)
    return finish("integration", report, error)


if __name__ == "__main__":
    sys.exit(main())
