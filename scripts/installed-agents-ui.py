#!/usr/bin/env python3
"""Exercise only the prepared synthetic Release window via Orca accessibility.

No launch buttons or credentials are touched. This intentionally does not use
foreground input: native menu-bar capture requires a separate permitted action.
"""
import json
from pathlib import Path
import re
import shutil
import subprocess

ROOT = Path(__file__).resolve().parents[1]
OUT = ROOT / "artifacts/installed-agents"
PROFILE = Path("/private/tmp/ap-installed-agents-smoke")
APP = "dev.agentproxy.installed-agents-test-c94803b0-hint"


def computer(*args):
    result = subprocess.run(["orca", "computer", *args, "--app", APP, "--json"], capture_output=True, text=True, timeout=30)
    value = json.loads(result.stdout)
    if not value.get("ok"):
        raise RuntimeError(value.get("error"))
    return value["result"]


def state():
    try:
        return computer("get-app-state")
    except RuntimeError as error:
        if "action_timeout" not in str(error):
            raise
        # A read-only recovery, never a repeated write or click.
        computer("wait", "--text", "AgentProxy", "--timeout", "10000")
        return computer("get-app-state")


def tree(value):
    return value["snapshot"]["treeText"]


def assert_terminal_guidance(text):
    assert "Запуск из терминала" in text
    assert "agentproxy-dev " not in text and "agentproxy gemini" not in text
    assert "При запуске действуют сохранённые профиль и режим защиты." in text
    assert "Скрытие агента не ограничивает ручные команды." in text


def click(pattern):
    current = state()
    match = re.search(r"(?m)^\s*(\d+) " + pattern, tree(current))
    if not match:
        raise AssertionError("Missing UI control: " + pattern)
    computer("click", "--element-index", match[1], "--full-tree")
    return state()


def toggle(name, visible):
    current = state()
    match = re.search(r"(?m)^\s*(\d+) switch Показывать " + re.escape(name) + r", Value: ([01])", tree(current))
    assert match, "missing switch " + name
    if int(match[2]) != int(visible):
        computer("click", "--element-index", match[1], "--full-tree")
    current = state()
    assert f"switch Показывать {name}, Value: {int(visible)}" in tree(current)
    return current


def capture(name):
    value = state()
    if "text Запуск из терминала" in tree(value):
        assert_terminal_guidance(tree(value))
    shutil.copyfile(value["screenshot"]["path"], OUT / name)
    (OUT / (name + ".json")).write_text(json.dumps(value, ensure_ascii=False, indent=2))
    return tree(value)


def capture_terminal_help(name):
    current = state()
    overflow = "scroll bar" in tree(current)
    if overflow:
        areas = re.findall(r"(?m)^\s*(\d+) scroll area", tree(current))
        result = computer("scroll", "--element-index", areas[-1], "--direction", "down", "--pages", "1", "--full-tree")
        assert result["action"]["delivery"] == "background"
    text = capture(name)
    assert_terminal_guidance(text)
    if overflow:
        current = state()
        areas = re.findall(r"(?m)^\s*(\d+) scroll area", tree(current))
        result = computer("scroll", "--element-index", areas[-1], "--direction", "up", "--pages", "1", "--full-tree")
        assert result["action"]["delivery"] == "background"
    return text


def main():
    assert PROFILE.exists() and (OUT / "test-profile.json").exists()
    helper = OUT / "AgentProxy Installed Test.app/Contents/Helpers/agentproxy-core"
    base = [str(helper), "--data-dir", str(PROFILE / "data")]
    before = json.loads(subprocess.check_output(base + ["status"]))
    codex = next(agent for agent in before["config"]["agents"] if agent["id"] == "codex")
    assert codex["profileID"] and codex["mode"] == "guarded"
    current = tree(state())
    if "outline row (selected) Агенты" not in current:
        click(r"outline row Агенты$")
    for name in ["Claude Code", "Codex", "Gemini"]:
        toggle(name, True)
    capture("02-settings-installed.png")
    text = capture_terminal_help("02a-settings-supported-help.png")
    assert "agentproxy codex" in text and "agentproxy claude" in text
    click(r"outline row Обзор$")
    capture("01-overview-installed.png")
    click(r"button Настроить$")
    toggle("Codex", False)
    capture("03-settings-codex-hidden.png")
    click(r"outline row Обзор$")
    text = capture("04-overview-codex-hidden.png")
    assert "text Codex" not in text and "text Claude Code" in text and "text Gemini" in text
    click(r"button Настроить$")
    toggle("Claude Code", False)
    toggle("Gemini", False)
    text = capture_terminal_help("05a-settings-all-hidden.png")
    assert "agentproxy codex" not in text and "agentproxy claude" not in text
    click(r"outline row Обзор$")
    text = capture("05-overview-all-hidden.png")
    assert "Все агенты скрыты" in text and "button Настроить" in text
    click(r"button Настроить$")
    toggle("Codex", True)
    capture("06-settings-restored.png")
    # Removal and installation happen only to inert synthetic files in our own bin.
    cli = PROFILE / "bin/codex"
    saved = cli.read_bytes()
    cli.unlink()
    click(r"button Обновить список$")
    text = capture_terminal_help("07-settings-after-removal.png")
    assert "agentproxy codex" not in text
    assert "Установлено: 2" in text and "switch Показывать Codex" not in text
    for name in ["claude", "gemini"]:
        (PROFILE / "bin" / name).rename(PROFILE / (name + ".fixture"))
    click(r"button Обновить список$")
    text = capture_terminal_help("08-settings-not-found.png")
    assert "agentproxy codex" not in text and "agentproxy claude" not in text
    assert "Установлено: 0" in text and "Агенты не найдены" in text
    click(r"outline row Обзор$")
    text = capture("09-overview-not-found.png")
    assert "Агенты не найдены" in text and "button Настроить" in text
    cli.write_bytes(saved)
    cli.chmod(0o700)
    for name in ["claude", "gemini"]:
        (PROFILE / (name + ".fixture")).rename(PROFILE / "bin" / name)
    click(r"button Настроить$")
    click(r"button Обновить список$")
    text = capture("10-settings-reinstalled.png")
    assert "Установлено: 3" in text and "switch Показывать Codex, Value: 1" in text
    assert "switch Показывать Claude Code, Value: 0" in text
    assert not (PROFILE / "CLI-WAS-EXECUTED").exists()
    after = json.loads(subprocess.check_output(base + ["status"]))
    assert after["config"] == before["config"], "visibility must preserve modes, paths and routes"
    assert after["sessions"] == before["sessions"] and after["usage"] == before["usage"]
    (OUT / "ui-checks.json").write_text(json.dumps({"toggle": True, "sharedOverview": True, "allHidden": True, "restore": True, "removalRefresh": True, "notFound": True, "reinstallRefresh": True, "cliNotExecuted": True, "terminalCommands": {"availableSupportedGuarded": True, "hidden": True, "codexAbsent": True, "zeroInstalled": True}, "configurationSessionsHistoryPreserved": True, "nativeMenuBar": "pending: computer-use reports menus=false and menubar=false"}, indent=2))
    print("Passed: switches, overview, refresh, terminal commands with supported/hidden/absent Codex/zero CLI, unchanged configuration and history, no CLI execution")


if __name__ == "__main__":
    main()
