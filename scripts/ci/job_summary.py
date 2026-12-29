#!/usr/bin/env python3
"""Keep a fixed list of step outcomes even if the build failed before smoke."""
import json
import os
import sys

from smoke_support import SmokeFailure, finish


def main():
    report = {"phase": "job", "steps": {}}
    error = None
    try:
        steps = json.loads(os.environ["CI_STEPS_JSON"])
        status = os.environ.get("CI_JOB_STATUS", "success")
        if status not in {"success", "failure", "cancelled"}:
            raise SmokeFailure("invalid-job-status")
        report["jobStatus"] = status
        for name in ("race", "vet", "harness", "package", "archive", "ipc", "routing",
                     "linux_routing", "macos_gui", "windows_gui", "linux_gui", "packages"):
            outcome = steps.get(name, {}).get("outcome", "skipped")
            if outcome not in {"success", "failure", "cancelled", "skipped"}:
                raise SmokeFailure("invalid-step-outcome")
            report["steps"][name] = outcome
        if status != "success" or any(value in {"failure", "cancelled"} for value in report["steps"].values()):
            raise SmokeFailure("job-step")
    except Exception as caught:
        error = caught
    return finish("job", report, error)


if __name__ == "__main__":
    sys.exit(main())
