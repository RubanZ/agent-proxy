"""Exercise the CI boundary with synthetic executables, never user profiles."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

CI = Path(__file__).resolve().parents[1]
CANARY = "synthetic-private-output-must-not-leak"


@unittest.skipIf(os.name == "nt", "fixture uses POSIX executable scripts")
class SmokeFixture(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix="ci-smoke-test-")
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        (self.root / "scripts/ci").mkdir(parents=True)
        for script in CI.glob("*.py"):
            shutil.copy2(script, self.root / "scripts/ci" / script.name)
        self.stage = self.root / "build/stage/AgentProxy-0.2.0-linux-x64"
        self.stage.mkdir(parents=True)
        self.extracted = self.root / "build/verified install ü/AgentProxy-0.2.0-linux-x64"
        self.extracted.mkdir(parents=True)
        (self.root / "build/verified-package.json").write_text(json.dumps({"packageRoot": str(self.extracted)}))
        for folder in (self.stage, self.extracted):
            self.executable(folder / "agentproxy", "import sys\nraise SystemExit(1 if sys.argv[-1]=='status' else 0)")

    def executable(self, path, body):
        path.write_text(f"#!{sys.executable}\n" + body + "\n")
        path.chmod(0o700)



@unittest.skipIf(os.name == "nt", "fixture uses POSIX executable scripts")
class DesktopSmokeTests(SmokeFixture):
    def run_smoke(self, visible=True, exit_code=0, extra=None):
        summary = dict(desktopSmoke="passed", nativeWindow=visible, pages=5,
                       profileEditor=True, profileReopen=True, percentDecodeOnce=True,
                       serverBinding=True, proxyRouting=True, failureClosed=True,
                       usageDedupe=True, guardBlocked=True, secretRoundtrip=True)
        summary.update(extra or {})
        body = f"import json,sys\nprint({CANARY!r},file=sys.stderr)\nprint({json.dumps(summary)!r})\nraise SystemExit({exit_code})"
        for folder in (self.stage, self.extracted):
            self.executable(folder / "AgentProxy.Desktop", body)
        return subprocess.run([sys.executable, str(self.root / "scripts/ci/desktop_smoke.py")],
                              capture_output=True, text=True, timeout=15)

    def report(self):
        # New location is deliberately separate from distributable packages.
        return json.loads((self.root / "build/ci-evidence/desktop-smoke.json").read_text())

    def test_invisible_native_window_fails_even_with_passed_summary(self):
        result = self.run_smoke(visible=False)
        self.assertNotEqual(result.returncode, 0)

    def test_failure_keeps_safe_report_without_raw_output(self):
        result = self.run_smoke(exit_code=7)
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue((self.root / "build/ci-evidence/desktop-smoke.json").exists())
        self.assertEqual(self.report()["result"], "failed")
        self.assertEqual(self.report()["exitCode"], 7)
        self.assertNotIn(CANARY, result.stdout + result.stderr + json.dumps(self.report()))

    def test_arbitrary_summary_fields_are_not_published(self):
        result = self.run_smoke(extra={"password": CANARY, "platform": CANARY})
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(CANARY, result.stdout + result.stderr)

    def test_executes_extracted_binary_not_staging(self):
        self.run_smoke()
        self.executable(self.stage / "AgentProxy.Desktop", "raise SystemExit(99)")
        result = subprocess.run([sys.executable, str(self.root / "scripts/ci/desktop_smoke.py")],
                                capture_output=True, text=True, timeout=15)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_cleanup_error_blocks_success(self):
        self.run_smoke()
        self.executable(self.extracted / "agentproxy", "import sys\nraise SystemExit(0 if sys.argv[-1]=='status' else 4)")
        result = subprocess.run([sys.executable, str(self.root / "scripts/ci/desktop_smoke.py")],
                                capture_output=True, text=True, timeout=15)
        self.assertNotEqual(result.returncode, 0)

    def test_diagnostic_error_cannot_override_success(self):
        result = self.run_smoke(extra={"error": CANARY})
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn(CANARY, result.stdout + result.stderr)

    def test_failed_gui_retains_only_known_diagnostic_phase(self):
        result = self.run_smoke(exit_code=1, extra={"desktopSmoke": "failed", "phase": "secret-store", "errorClass": "InvalidOperationException"})
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.report().get("guiPhase"), "secret-store")
        self.assertEqual(self.report().get("guiErrorClass"), "InvalidOperationException")
        self.run_smoke(exit_code=1, extra={"desktopSmoke": "failed", "phase": "profile-and-agent-regressions"})
        self.assertEqual(self.report().get("guiPhase"), "profile-and-agent-regressions")
        result = self.run_smoke(exit_code=1, extra={"phase": CANARY, "errorClass": CANARY})
        self.assertNotIn(CANARY, result.stdout + result.stderr + json.dumps(self.report()))


@unittest.skipIf(os.name == "nt", "fixture uses POSIX executable scripts")
class OtherSmokeTests(SmokeFixture):
    # Separate cases below exercise the real Mac/IPC wrappers with disposable processes.
    def test_mac_failure_always_saves_safe_report(self):
        (self.root / "VERSION").write_text("0.2.0\n")
        for stage in (self.root / "build/stage/AgentProxy-0.2.0-macos-universal", self.extracted):
            app = stage / "AgentProxy.app/Contents"
            (app / "MacOS").mkdir(parents=True)
            (app / "Helpers").mkdir()
            self.executable(app / "Helpers/agentproxy", "import sys\nraise SystemExit(1 if sys.argv[-1]=='status' else 0)")
            self.executable(app / "MacOS/AgentProxy", f"import sys\nprint({CANARY!r},file=sys.stderr)\nraise SystemExit(8)")
        result = subprocess.run([sys.executable, str(self.root / "scripts/ci/macos_smoke.py")],
                                capture_output=True, text=True, timeout=15)
        self.assertNotEqual(result.returncode, 0)
        path = self.root / "build/ci-evidence/macos-smoke.json"
        self.assertTrue(path.exists())
        self.assertEqual(json.loads(path.read_text())["exitCode"], 8)
        self.assertNotIn(CANARY, result.stdout + result.stderr + path.read_text())

    def test_integration_failure_keeps_exit_code_and_hides_raw_error(self):
        (self.root / "scripts/integration.py").write_text(f"import sys\nprint({CANARY!r},file=sys.stderr)\nraise SystemExit(6)\n")
        result = subprocess.run([sys.executable, str(self.root / "scripts/ci/integration_smoke.py")],
                                capture_output=True, text=True, timeout=15)
        path = self.root / "build/ci-evidence/integration-smoke.json"
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(path.exists())
        self.assertEqual(json.loads(path.read_text())["exitCode"], 6)
        self.assertNotIn(CANARY, result.stdout + result.stderr + path.read_text())

    def test_core_nonzero_serve_keeps_safe_diagnostic(self):
        self.executable(self.extracted / "agentproxy", f"import sys\nprint({CANARY!r},file=sys.stderr)\nraise SystemExit(9)")
        build_cli = self.root / "build/agentproxy"
        self.executable(build_cli, f"import sys\nprint({CANARY!r},file=sys.stderr)\nraise SystemExit(9)")
        result = subprocess.run([sys.executable, str(self.root / "scripts/ci/core_probe.py")],
                                capture_output=True, text=True, timeout=15)
        self.assertNotEqual(result.returncode, 0)
        path = self.root / "build/ci-evidence/core-smoke.json"
        self.assertTrue(path.exists())
        self.assertEqual(json.loads(path.read_text())["exitCode"], 9)
        self.assertNotIn(CANARY, result.stdout + result.stderr + path.read_text())


if __name__ == "__main__":
    unittest.main()
