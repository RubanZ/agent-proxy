import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

CI = Path(__file__).resolve().parents[1]


class JobSummaryTests(unittest.TestCase):
    def test_failed_step_is_reported_without_step_outputs(self):
        with tempfile.TemporaryDirectory(prefix="ci-job-summary-") as temp:
            root = Path(temp)
            scripts = root / "scripts/ci"
            scripts.mkdir(parents=True)
            for name in ("job_summary.py", "smoke_support.py"):
                if (CI / name).exists():
                    shutil.copy2(CI / name, scripts / name)
            env = os.environ.copy()
            env["CI_STEPS_JSON"] = json.dumps({"package": {"outcome": "failure", "outputs": {"password": "synthetic-canary"}}, "unknown-secret-step": {"outcome": "success"}})
            result = subprocess.run([sys.executable, str(scripts / "job_summary.py")], env=env,
                                    capture_output=True, text=True, timeout=10)
            path = root / "build/ci-evidence/job-smoke.json"
            self.assertTrue(path.exists())
            value = json.loads(path.read_text())
            self.assertEqual(value["steps"]["package"], "failure")
            self.assertEqual(value["result"], "failed")
            self.assertNotIn("synthetic-canary", path.read_text() + result.stdout + result.stderr)
            self.assertNotIn("unknown-secret-step", path.read_text())
            # Setup can fail before any named test/build step runs.
            env["CI_STEPS_JSON"] = "{}"
            env["CI_JOB_STATUS"] = "failure"
            subprocess.run([sys.executable, str(scripts / "job_summary.py")], env=env,
                           capture_output=True, text=True, timeout=10)
            self.assertEqual(json.loads(path.read_text())["result"], "failed")


if __name__ == "__main__":
    unittest.main()
