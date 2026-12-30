import AppKit
import SwiftUI
import XCTest
@testable import AgentProxy

/// Synthetic helper instead of the CLI: records arguments and stdin, answers `addon list` from a file.
@MainActor final class AddonsTests: XCTestCase {
    private var folder: URL!
    private var model: AppModel!

    override func setUp() async throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("addons-\(UUID())")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let helper = folder.appendingPathComponent("helper")
        try #"""
        #!/bin/sh
        dir="$2"; shift 2
        printf '%s\n' "$*" >> "$dir/calls"
        if test -f "$dir/fail"; then /bin/cat "$dir/fail" >&2; exit 1; fi
        case "$2" in
          list) /bin/cat "$dir/list.json";;
          install) /bin/cat >> "$dir/stdin"; /bin/cat "$dir/preview.json";;
          update) /bin/cat "$dir/preview.json";;
          key) if test "$3" = set; then /bin/cat >> "$dir/stdin"; fi;;
        esac
        """#.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: folder))
        model.snapshot = Self.snapshot(version: 1)
        try write([Self.addon()])
    }
    override func tearDown() async throws { try? FileManager.default.removeItem(at: folder) }

    static func snapshot(version: Int?) -> Snapshot {
        Snapshot(addonVersion: version, running: true, config: Configuration(), sessions: [], usage: [], strictAvailable: false, protection: "test")
    }
    static let hook = AddonComponent(kind: "hook", title: "SessionStart", detail: "sh ${CLAUDE_PLUGIN_ROOT}/hooks/start.sh", agents: ["claude", "codex"], fact: "[claude, codex] хук SessionStart: sh start.sh")
    static func server(_ package: String) -> AddonComponent {
        AddonComponent(kind: "mcp", title: "workspace", detail: "npx -y \(package) DEMO_TOKEN=${DEMO_TOKEN}", agents: ["claude", "codex"], unpinned: true, fact: "[claude, codex] сервер MCP workspace: \(package)")
    }
    static let skill = AddonComponent(kind: "skill", title: "project-notes", detail: "Ведёт заметки о проекте", agents: ["claude", "codex"], fact: "[claude, codex] навык project-notes")
    static let key = AddonKey(name: "DEMO_TOKEN", description: "Токен демонстрационного сервиса", required: true, secret: true)
    static func addon(_ name: String = "workspace-helper", enabled: Bool = false) -> Addon {
        Addon(id: name, url: "https://git.example/demo/\(name)", ref: "v1.0", commit: String(repeating: "1", count: 40), digest: "old", enabled: enabled, agents: ["claude", "codex"],
              components: [hook, server("@demo/workspace-mcp"), skill],
              spec: .init(name: name, version: "1.0", description: "Заметки и поиск по рабочей папке", license: "MIT", keys: [key]))
    }
    static func preview(update: Bool = false) -> AddonPreview {
        var p = AddonPreview(id: "workspace-helper", url: "https://git.example/demo/workspace-helper", ref: "v1.0", commit: String(repeating: "1", count: 40), digest: "digest-1", version: "1.0",
                             description: "Заметки и поиск по рабочей папке", license: "MIT", components: [hook, server("@demo/workspace-mcp"), skill], keys: [key],
                             warnings: ["команды / и субагенты плагина Claude не подключаются"],
                             risk: "Дополнение выполняет чужой код с правами вашего пользователя и может читать ваши файлы. Sandbox на Mac ограничивает только сеть, на Windows и Linux его нет.")
        if update {
            p.ref = "v1.1"; p.version = "1.1"; p.commit = String(repeating: "2", count: 40); p.digest = "digest-2"; p.previousCommit = String(repeating: "1", count: 40)
            p.components[1] = server("@demo/workspace-mcp@2")
            p.removed = [server("@demo/workspace-mcp").fact]; p.added = [server("@demo/workspace-mcp@2").fact]
            p.files = ["~ .mcp.json", "~ hooks/start.sh", "+ skills/project-notes/template.md"]
        }
        return p
    }
    private func write(_ list: [Addon]) throws { try JSONEncoder().encode(list).write(to: folder.appendingPathComponent("list.json")) }
    private func text(_ name: String) -> String { (try? String(contentsOf: folder.appendingPathComponent(name), encoding: .utf8)) ?? "" }
    private func fail(_ message: String?) throws {
        let file = folder.appendingPathComponent("fail")
        if let message { try message.write(to: file, atomically: true, encoding: .utf8) } else { try FileManager.default.removeItem(at: file) }
    }
    private func message(_ work: () async throws -> Void) async -> String? {
        do { try await work(); return nil } catch { return error.localizedDescription }
    }

    func testAddressAndKeysGoThroughStdinOnly() async throws {
        try JSONEncoder().encode(Self.preview()).write(to: folder.appendingPathComponent("preview.json"))
        let found = try await model.previewAddon(AddonDraft(url: " https://user:synthetic-token@git.example/a ", ref: "v1.0", path: "tools/a"))
        XCTAssertEqual(found.digest, "digest-1")
        XCTAssertFalse(found.isUpdate)
        try await model.setAddonKey("workspace-helper", "DEMO_TOKEN", value: "synthetic-value")
        XCTAssertEqual(text("stdin"), "https://user:synthetic-token@git.example/asynthetic-value")
        XCTAssertEqual(text("calls"), "addon install - --ref=v1.0 --path=tools/a\naddon key set workspace-helper DEMO_TOKEN\naddon list\n")
        XCTAssertFalse([model.error, model.notice].compactMap { $0 }.joined().contains("synthetic"))
    }
    func testConfirmSendsTheShownDigestAndLeavesTheAddonOff() async throws {
        try await model.confirmAddon(Self.preview())
        XCTAssertEqual(text("calls"), "addon confirm workspace-helper digest-1\naddon list\n")
        XCTAssertEqual(model.addons.map(\.enabled), [false])
        XCTAssertTrue(try XCTUnwrap(model.notice).contains("выключено"))
    }
    func testEmptyChoiceNeverBecomesEverything() async throws {
        let agents = await message { try await model.enableAddon("a", agents: [], projects: nil) }
        let folders = await message { try await model.enableAddon("a", agents: ["codex"], projects: []) }
        XCTAssertNotNil(agents); XCTAssertNotNil(folders)
        XCTAssertEqual(text("calls"), "")
    }
    func testSwitchKeepsSavedScope() async throws {
        var addon = Self.addon(); addon.agents = ["codex"]; addon.projects = ["/demo/one", "/demo/two"]
        await model.setAddonEnabled(addon, true)
        await model.setAddonEnabled(addon, false)
        XCTAssertEqual(text("calls"), "addon enable workspace-helper --agent=codex --project=/demo/one --project=/demo/two\naddon list\naddon disable workspace-helper\naddon list\n")
        XCTAssertNil(model.error)
    }
    func testStoppedAndOldServicesAreLeftAlone() async throws {
        model.snapshot = Self.snapshot(version: nil)
        await model.loadAddons()
        XCTAssertFalse(model.addonsSupported)
        model.snapshot = Self.snapshot(version: 1); model.snapshot?.running = false
        await model.loadAddons()
        XCTAssertEqual(text("calls"), "")
        let old = #"{"protocolVersion":2,"running":true,"config":{"version":1,"profiles":[],"agents":[]},"sessions":[],"usage":[],"strictAvailable":false,"protection":""}"#
        XCTAssertNil(try JSONDecoder().decode(Snapshot.self, from: Data(old.utf8)).addonVersion)
    }
    func testFailedReloadKeepsTheListAndGitErrorKeepsTheDraft() async throws {
        await model.loadAddons()
        XCTAssertEqual(model.addonsState, .ready)
        try fail("AgentProxy Dev: git: fatal: unable to access\n")
        model.addonDraft.url = "https://git.example/typo"
        let error = await message { _ = try await model.previewAddon(model.addonDraft) }
        XCTAssertEqual(error, "Git не смог скачать дополнение. Проверьте адрес, версию, сеть и доступ к репозиторию.\ngit: fatal: unable to access")
        XCTAssertEqual(model.addonDraft.url, "https://git.example/typo")
        await model.loadAddons()
        XCTAssertEqual(model.addons.count, 1)
        guard case .failed = model.addonsState else { return XCTFail("no failure") }
        try fail(nil)
        await model.loadAddons()
        XCTAssertEqual(model.addonsState, .ready)
    }
    func testRemovedAddonClosesItsCard() async throws {
        model.openAddon("workspace-helper")
        try write([])
        try await model.removeAddon("workspace-helper")
        XCTAssertNil(model.addonOpen)
        XCTAssertEqual(model.addons, [])
        XCTAssertEqual(text("calls"), "addon remove workspace-helper\naddon list\n")
    }
    func testUpdateShowsBeforeAndAfter() {
        let p = Self.preview(update: true)
        XCTAssertEqual(p.was(Self.addon()), [Self.server("@demo/workspace-mcp")])
        XCTAssertEqual(p.becomes, [Self.server("@demo/workspace-mcp@2")])
        XCTAssertEqual(p.was(nil).map(\.title), p.removed)
    }
    func testAttentionAndLeftoverKeys() {
        var addon = Self.addon(); addon.missingKeys = ["DEMO_TOKEN"]
        XCTAssertFalse(addon.needsAttention, "a new add-on is off and waits for its keys")
        addon.enabled = true; addon.duplicates = ["codex"]
        XCTAssertTrue(addon.needsAttention)
        XCTAssertEqual(addon.problems.count, 2)
        XCTAssertTrue(addon.problems[1].advice.contains("дважды"))
        addon.keysSet = ["DEMO_TOKEN", "OLD"]
        XCTAssertEqual(addon.keys.map(\.name), ["DEMO_TOKEN", "OLD"])
        XCTAssertEqual(addon.scope, "Claude Code, Codex · все проекты")
    }
    func testLimitsAndProjectCommand() {
        let bridge = CLIBridge(executable: URL(fileURLWithPath: "/a b/cli"), dataDirectory: CLIBridge.defaultDataDirectory)
        XCTAssertGreaterThan(bridge.limit(for: ["addon", "install", "-"]), 300)
        XCTAssertEqual(bridge.limit(for: ["addon", "key", "set"]), 60)
        XCTAssertEqual(bridge.limit(for: ["status"]), 15)
        XCTAssertEqual(bridge.terminalCommand(agent: "codex", project: "/demo/it's"), #"cd '/demo/it'"'"'s' && '/a b/cli' 'codex'"#)
    }

    /// Draws the real views in a window that is never shown. AGENTPROXY_SNAPSHOT_DIR keeps the images.
    func testEveryScreenDrawsInBothThemes() async throws {
        NSApplication.shared.setActivationPolicy(.prohibited)
        var on = Self.addon(enabled: true); on.missingKeys = ["DEMO_TOKEN"]; on.duplicates = ["codex"]; on.projects = ["/demo/project", "/demo/second"]
        on.errors = [AddonFailure(time: "2026-12-30T10:00:00Z", message: "хук SessionStart: exit status 1: node: command not found")]
        var long = Self.addon("very-long-addon-name-for-research-of-network-tools-compatibility"); long.url = "https://git.example/department-of-long-names/very-long-repository-name-for-research-of-network-tools-compatibility"
        var ready = Self.addon("review-notes", enabled: true); ready.agents = ["codex"]
        let list = AnyView(AddonsView()), content = AnyView(ContentView())
        func screen(_ name: String, _ view: AnyView, size: NSSize = NSSize(width: 860, height: 700), ends: Bool = false, _ prepare: () -> Void) async throws {
            for theme in [NSAppearance.Name.aqua, .darkAqua] {
                model.snapshot = Self.snapshot(version: 1); model.addons = [on, ready, long]; model.addonsState = .ready; model.addonOpen = nil; model.addonDraft = AddonDraft()
                model.selection = "addons"
                prepare()
                let suffix = theme == .aqua ? "-light" : "-dark"
                try await draw(name + suffix, view, size, theme, end: ends ? name + "-end" + suffix : nil)
            }
        }
        // Loads fail quietly here, so the prepared state stays on the screen.
        try write([on, ready, long])
        try await screen("list", content, size: NSSize(width: 1120, height: 780)) {}
        try await screen("card-window", content, size: NSSize(width: 1120, height: 780)) { model.addonOpen = on.id }
        try await screen("list-narrow", content, size: NSSize(width: 920, height: 650)) {}
        try await screen("overview", content, size: NSSize(width: 1120, height: 980)) { model.selection = "overview" }
        try await screen("card", AnyView(AddonCard(id: on.id)), size: NSSize(width: 860, height: 2350)) {}
        try await screen("card-long", AnyView(AddonCard(id: long.id)), size: NSSize(width: 710, height: 900)) {}
        try await screen("confirm", AnyView(AddonSourceSheet(updating: nil, preview: Self.preview())), size: NSSize(width: 640, height: 640), ends: true) { model.addons = [] }
        try await screen("update", AnyView(AddonSourceSheet(updating: on, preview: Self.preview(update: true))), size: NSSize(width: 640, height: 640), ends: true) {}
        try await screen("git-error", AnyView(AddonSourceSheet(updating: nil, failure: addonMessage("git: fatal: unable to access 'https://git.example/demo/typo/': Could not resolve host: git.example"))), size: NSSize(width: 640, height: 420)) { model.addonDraft = AddonDraft(url: "https://git.example/demo/typo", ref: "v1.0") }
        try await screen("key", AnyView(AddonKeySheet(addon: on, key: Self.key)), size: NSSize(width: 460, height: 260)) {}
        try write([])
        try await screen("empty", list) { model.addons = [] }
        try await screen("old-service", list) { model.snapshot = Self.snapshot(version: nil); model.addons = [] }
        try fail("AgentProxy: реестр дополнений повреждён, дополнения не подключены")
        try await screen("list-error", list) { model.addons = []; model.addonsState = .unknown }
    }
    private func draw(_ name: String, _ view: AnyView, _ size: NSSize, _ theme: NSAppearance.Name, end: String?) async throws {
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.titled, .fullSizeContentView], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.appearance = NSAppearance(named: theme)
        let host = NSHostingView(rootView: view.environmentObject(model).frame(width: size.width, height: size.height).background(Color(nsColor: .windowBackgroundColor)))
        window.contentView = host
        host.frame = NSRect(origin: .zero, size: size)
        for _ in 0..<8 { host.layoutSubtreeIfNeeded(); try await Task.sleep(for: .milliseconds(25)) }
        XCTAssertFalse(window.isVisible)
        // A view that needs more than the window would push it off the screen; 60 covers the title bar.
        XCTAssertLessThanOrEqual(host.subviews.map(\.frame.height).max() ?? 0, size.height + 60, "\(name) does not fit")
        try capture(host, name)
        if let end {
            func scroll(in view: NSView) -> NSScrollView? { view as? NSScrollView ?? view.subviews.lazy.compactMap(scroll).first }
            let content = try XCTUnwrap(scroll(in: host))
            content.documentView?.scroll(NSPoint(x: 0, y: content.documentView?.bounds.maxY ?? 0))
            for _ in 0..<4 { host.layoutSubtreeIfNeeded(); try await Task.sleep(for: .milliseconds(25)) }
            try capture(host, end)
        }
        window.contentView = nil
    }
    private func capture(_ host: NSView, _ name: String) throws {
        let bitmap = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds))
        host.cacheDisplay(in: host.bounds, to: bitmap)
        var colors = Set<String>()
        for x in stride(from: 5, to: bitmap.pixelsWide, by: 61) { for y in stride(from: 5, to: bitmap.pixelsHigh, by: 13) { colors.insert(bitmap.colorAt(x: x, y: y)?.description ?? "") } }
        XCTAssertGreaterThan(colors.count, 5, "\(name) is blank")
        if let directory = ProcessInfo.processInfo.environment["AGENTPROXY_SNAPSHOT_DIR"] {
            try XCTUnwrap(bitmap.representation(using: .png, properties: [:])).write(to: URL(fileURLWithPath: directory).appendingPathComponent(name + ".png"))
        }
    }
}
