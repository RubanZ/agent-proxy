# Installed agents on macOS

The overview and native quick-launch menu use `AppModel.visibleAgents`; the menu
renders `quickLaunchItems` derived from exactly that collection. Configure shows
all detected installations, including hidden ones, with a visibility switch and
an explicit “Обновить список” (Refresh list) action. An empty overview and menu retain a link to
Configure. Visibility lives in `agent-visibility.json` inside the selected data
directory; it does not change agent configuration, assigned profiles, credentials,
usage history, sessions, or installed programs. A hidden choice survives removal
and reinstallation of the CLI.

Terminal commands come from the same enabled quick-launch items as the menu.
The copy button uses the absolute path to the bundled CLI and retains custom
data directories. Hiding an agent leaves manual launches available.

`discover-agents` reads an optional JSON object of configured executable paths
from stdin and returns installation records. `--path-only` bounds the scan to
the supplied PATH for diagnostics and isolated testing. The existing `discover`
output remains compatible with other desktop clients. The configuration schema
still has the original three managed agent adapters: Codex, Claude Code and agy.
Other detected CLIs are informational entries with no launch action. Rovo is
reported only as an acli installation; its subcommand has not been verified.
`managed` means that a launch adapter and an acceptable executable are available,
not that authentication, a model request, a particular CLI version, or a proxy
connection has been verified. Strict remains blocked and Guard is unchanged.

## Primary source comparison

All three supplied screenshots were inspected. The used Orca installation is
`/Applications/Orca.app`, version **1.4.320**, commit
**af1d70b5aac6ed693dd88b749bb05b39d4380c68** according to
`Contents/Resources/orca-local-build.json`; `Info.plist` agrees with the version.
No Orca checkout was found among the 28 locally registered repositories or the
usual local source directories checked. This is a comparison with the actual
installed build's packaged JavaScript, not a claim to have audited an upstream
checkout at that revision.

Primary files under `Contents/Resources/app.asar.unpacked/`:

- `out/renderer/assets/agent-catalog-0B9fDQJy.js`: the complete catalog, 47 entries,
  comprising 46 independent CLI commands and virtual Claude Agent Teams.
- `out/shared/shell/command-resolution/node-cli-command-resolution.js`: inherited
  PATH, then version-manager/system directories, then bundled Codex fallbacks.
- `system-cli-install-dirs.js`, `nvm-version-directories.js`,
  `fnm-default-alias-dirs.js` in the same directory: install locations, numeric
  Node version ordering and preferred nvm default aliases, fnm default paths.
- `codex-app-launcher.js`: real Codex CLI files in ChatGPT.app and Codex.app,
  in both user and system Applications directories.
- `cli-fs-reads.js`: file/executable checks without running a CLI.

Copies of the available source files, their SHA-256 manifest and the build
metadata are retained in the local `artifacts/installed-agents/` evidence
directory. Some modules named by the ASAR header are absent from its unpacked
tree; detection code that only exists in minified backend chunks was not treated
as a complete source-level audit. No CLI version/model probes were run.

Deliberate differences from Orca:

- `core/internal/platform/agent_catalog.go` preserves AgentProxy's stable `agy`
  ID for Orca's `antigravity` and its Claude Code display name. Teams is not
  counted as a second installation of Claude; Rovo's compound command is not
  executed or assumed to work.
- macOS supplements the GUI PATH with known nvm/fnm, Volta, asdf, mise,
  local/pnpm/yarn/bun, Nix, Homebrew, MacPorts and bundled Codex locations. Shell
  startup files and login shells are never executed. Numeric nvm default aliases
  are supported; arbitrary shell expressions, shell aliases/functions and custom
  Orca command settings are not imported.
- Paths and inode identities are deduplicated after symlink resolution. Known
  AgentProxy locations, script wrappers, the running helper, renamed byte-for-byte
  copies (including universal Mach-O) and identifiable Go helper builds are
  excluded. A wrapper earlier in PATH does not prevent finding a later real CLI.
- Managed automatic resolution retains the binary/Node/Bun policy; arbitrary
  shell scripts need an explicit configured path. Missing interpreters or invalid
  configured paths do not silently enable a fallback launch.
- Windows and Linux retain their prior PATH and platform protection policy.
  Cross-compilation is distinct from native runtime acceptance on those systems.

## Local verification

Build the real Release package with `python3 scripts/ci/package.py`, then prepare
the separate test application with `python3 scripts/installed-agents-smoke.py`.
The test bundle has its own identifier `dev.agentproxy.installed-agents-test-c94803b0-hint`,
sanitized environment, synthetic CLI files and data directory
`/private/tmp/ap-installed-agents-smoke`. Its helper adapter only adds
`--path-only` to discovery; other operations use the packaged Release helper.
No provider CLI is launched. The untouched package remains under `build/stage`.

Launch that test app with `orca computer launch-app <absolute-test-app-path>
--json`, then run `python3 scripts/installed-agents-ui.py`. This checks switches,
the overview, all hidden, restore, remove/refresh, empty/refresh and reinstall.
Use the same stopped test bundle/profile to check persisted visibility on restart.
Only test-window screenshots are captured. `InstalledAgentsTests` also tests the
actual `quickLaunchItems` source used by `MenuContent`, including enabled state,
hidden/restored entries and refresh after removal; it does not show a menu.

The current computer-use runtime cannot open/capture native menu-bar surfaces
without foreground interaction. The missing screenshot of the real native menu
is an explicit acceptance gap; no mock menu image is substituted. Foreground
interaction requires separate owner permission. Keep the synthetic test bundle
for that later check, never the installed application.

Visibility is also tested with imported connection profiles alongside existing
SOCKS profiles. Hiding and restoring an installed agent preserves the imported
endpoint, profile binding and protection mode; it does not provision an engine.
The separate connection GUI acceptance harness remains responsible for import,
save/reopen, managed-engine validation and local fail-closed routing evidence.
