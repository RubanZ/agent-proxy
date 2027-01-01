#!/usr/bin/env python3
"""Probe the unpacked SwiftUI app; retain only typed, safe evidence."""
import json
import sys

from smoke_support import (SmokeFailure, cleanup, cli_path, finish, package_root,
                           private_environment, require_true, run, summary, temporary_data)


def addon_repository(folder):
    """A synthetic add-on; its server is described but never started."""
    (folder / ".claude-plugin").mkdir(parents=True)
    (folder / "skills/notes").mkdir(parents=True)
    (folder / ".claude-plugin/plugin.json").write_text(json.dumps({"name": "smoke-addon", "version": "1.0.0"}))
    (folder / ".mcp.json").write_text(json.dumps({"mcpServers": {"smoke": {"command": "true", "env": {"T": "${SMOKE_TOKEN}"}}}}))
    (folder / "skills/notes/SKILL.md").write_text("---\nname: notes\ndescription: Synthetic\n---\n")
    git = ["git", "-C", folder, "-c", "user.name=ci", "-c", "user.email=ci@example.org"]
    for command in (["init", "-q"], ["add", "-A"], ["commit", "-q", "-m", "synthetic"]):
        run(git + command)
    return folder.as_uri()


def team_repository(folder):
    """An empty bare repository instead of a Git server, and a project that names one."""
    bare, project = folder / "team.git", folder / "project"
    run(["git", "init", "-q", "--bare", "-b", "main", bare])
    run(["git", "init", "-q", project])
    run(["git", "-C", project, "remote", "add", "origin", "git@git.example.org:team/app.git"])
    return bare, project


def check_team_repository(bare):
    """One note was published and withdrawn: its text stays only in the history."""
    git = ["git", "-c", "safe.bareRepository=all", "--git-dir", bare]
    actions = [line.split()[1] for line in run(git + ["log", "--format=%s", "main"]).stdout.splitlines()]
    last, first = (run(git + ["grep", "-h", "", revision, "--", "notes"]).stdout for revision in ("main", "main~1"))
    if actions != ["retract", "publish"] or "Нужен уникальный индекс" not in first or "Нужен" in last or "deleted:" not in last:
        raise SmokeFailure("team-repository")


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
        # Before the first start: the service keeps the environment it was started with.
        (temp / "gitconfig").write_text("[user]\n\tname = CI Person\n\temail = ci@example.org\n")
        env.update(GIT_CONFIG_GLOBAL=str(temp / "gitconfig"), GIT_CONFIG_NOSYSTEM="1")
        report["phase"] = "gui"
        result = run([stage / "AgentProxy.app/Contents/MacOS/AgentProxy", "--smoke"], env=env, timeout=30)
        value = summary(result.stdout, "windowVisible")
        report.update(require_true(value, ("windowVisible", "coreRunning", "profileEditorPassed")))
        if value.get("agents") != 3 or value.get("profiles") != 0:
            raise SmokeFailure("summary-check")
        report["phase"] = "addons"
        bare, project = team_repository(temp)
        env.update(AGENTPROXY_DEV_CAPTURE_PAGE="addons", AGENTPROXY_DEV_SMOKE_PROFILE="0",
                   AGENTPROXY_DEV_SMOKE_TEAM=bare.as_uri(), AGENTPROXY_DEV_SMOKE_PROJECT=str(project),
                   AGENTPROXY_DEV_SMOKE_ADDON=addon_repository(temp / "addon"))
        result = run([stage / "AgentProxy.app/Contents/MacOS/AgentProxy", "--smoke"], env=env, timeout=90)
        value = summary(result.stdout, "windowVisible")
        report.update(require_true(value, ("windowVisible", "coreRunning", "addonsReady", "addonFlowPassed", "memoryFlowPassed", "teamFlowPassed")))
        check_team_repository(bare)
        if value.get("addons") != 1:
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
