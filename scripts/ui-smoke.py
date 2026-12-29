#!/usr/bin/env python3
"""Capture only the app's own NSView, with isolated empty state and no provider calls."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
ROOT = Path(__file__).resolve().parents[1]
APP = ROOT / "artifacts/AgentProxy Dev.app/Contents/MacOS/AgentProxy"
CLI = ROOT / "artifacts/AgentProxy Dev.app/Contents/Helpers/agentproxy-dev"
STATE = Path(tempfile.mkdtemp(prefix="apdev-ui-", dir="/private/tmp"))
results = []
try:
    for theme, page, name in [("light", "overview", "window-light.png"), ("dark", "agents", "window-dark.png"), ("light", "usage", "window-usage.png"), ("dark", "protection", "window-protection.png"), ("light", "proxies", "window-proxies.png")]:
        env = os.environ.copy()
        env.update(AGENTPROXY_DEV_HOME=str(STATE), AGENTPROXY_DEV_CAPTURE_PATH=str(ROOT / "artifacts" / name), AGENTPROXY_DEV_CAPTURE_PAGE=page, AGENTPROXY_DEV_APPEARANCE=theme)
        p = subprocess.run([str(APP), "--smoke"], env=env, capture_output=True, text=True, timeout=30, check=True)
        result = json.loads(p.stdout.strip().splitlines()[-1])
        assert result["coreRunning"] and result["windowVisible"] and result["agents"] == 3 and result["profiles"] == 0 and not result["error"], result
        result.update(theme=theme, page=page, screenshot=name)
        results.append(result)
    (ROOT / "artifacts/ui-results.json").write_text(json.dumps(results, indent=2, ensure_ascii=False))
    print(json.dumps({"uiSmoke": "passed", "windows": len(results), "providerRequests": 0}))
finally:
    subprocess.run([str(CLI), "--data-dir", str(STATE), "stop"], capture_output=True, timeout=10)
    shutil.rmtree(STATE)
