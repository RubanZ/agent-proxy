import XCTest
@testable import AgentProxy

final class InstalledAgentsTests: XCTestCase {
    @MainActor func testVisibilityPreservesImportedConnectionProfiles() throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("import-visibility-\(UUID())")
        defer { try? FileManager.default.removeItem(at: directory) }
        let model = AppModel(bridge: CLIBridge(executable: URL(fileURLWithPath: "/missing/helper"), dataDirectory: directory))
        let profiles = [ProxyProfile(id: "imported", name: "Synthetic import", endpoint: "vless://127.0.0.1:443"), ProxyProfile(id: "legacy", name: "Existing route", endpoint: "socks5://127.0.0.1:1080")]
        let config = Configuration(profiles: profiles, agents: [AgentConfig(id: "codex", name: "Codex", profileID: "imported", executable: "", mode: "guarded")])
        model.snapshot = Snapshot(running: true, config: config, sessions: [], usage: [], strictAvailable: false, protection: "test")
        model.installedAgents = [InstalledAgent(id: "codex", name: "Codex", command: "codex", path: "/test/codex", managed: true, reason: "")]
        model.setAgentVisible("codex", false)
        XCTAssertTrue(model.visibleAgents.isEmpty)
        XCTAssertEqual(model.config, config)
        model.setAgentVisible("codex", true)
        XCTAssertEqual(model.quickLaunchItems.first?.agent?.profileID, "imported")
        XCTAssertEqual(model.config, config)
    }

    @MainActor func testNativeMenuSourceAfterHideRestoreAndDetectionRefresh() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("agent-menu-source-\(UUID())")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let fixture = directory.appendingPathComponent("detected.json")
        let helper = directory.appendingPathComponent("trusted-discovery-helper")
        try ("#!/bin/sh\nexec /bin/cat " + CLIBridge.shellQuote(fixture.path) + "\n").write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: directory))
        let codex = InstalledAgent(id: "codex", name: "Codex", command: "codex", path: "/test/codex", managed: true, reason: "")
        let gemini = InstalledAgent(id: "gemini", name: "Gemini", command: "gemini", path: "/test/gemini", managed: false, reason: "unsupported")
        model.snapshot = Snapshot(running: true, config: Configuration(agents: [AgentConfig(id: "codex", name: "Codex", profileID: "test", executable: "", mode: "guarded")]), sessions: [], usage: [], strictAvailable: false, protection: "test")
        try JSONEncoder().encode([codex, gemini]).write(to: fixture)
        await model.refreshAgents()
        XCTAssertNil(model.error)
        XCTAssertEqual(model.quickLaunchItems.map(\.title), ["Открыть Codex", "Gemini · запуск недоступен"])
        XCTAssertTrue(model.quickLaunchItems[0].enabled)
        var evidence = ["initial": model.quickLaunchItems.map(\.title)]
        model.setAgentVisible("codex", false)
        evidence["hidden"] = model.quickLaunchItems.map(\.title)
        XCTAssertEqual(model.quickLaunchItems.map(\.id), ["gemini"])
        model.setAgentVisible("codex", true)
        evidence["restored"] = model.quickLaunchItems.map(\.title)
        XCTAssertEqual(model.quickLaunchItems.map(\.id), ["codex", "gemini"])
        try JSONEncoder().encode([gemini]).write(to: fixture)
        await model.refreshAgents()
        evidence["removedAfterRefresh"] = model.quickLaunchItems.map(\.title)
        XCTAssertEqual(model.quickLaunchItems.map(\.id), ["gemini"])
        try JSONEncoder().encode([InstalledAgent]()).write(to: fixture)
        await model.refreshAgents()
        evidence["notFoundAfterRefresh"] = model.quickLaunchItems.map(\.title)
        XCTAssertTrue(model.quickLaunchItems.isEmpty)
        print("AGENT_MENU_SOURCE " + String(decoding: try JSONEncoder().encode(evidence), as: UTF8.self))
    }

    @MainActor func testVisibilityRestartAndSharedSurfacesPreserveConfiguration() throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("agent-visibility-test-\(UUID())")
        defer { try? FileManager.default.removeItem(at: directory) }
        let bridge = CLIBridge(executable: URL(fileURLWithPath: "/missing/helper"), dataDirectory: directory)
        let model = AppModel(bridge: bridge)
        let codex = InstalledAgent(id: "codex", name: "Codex", command: "codex", path: "/test/codex", managed: true, reason: "")
        let gemini = InstalledAgent(id: "gemini", name: "Gemini", command: "gemini", path: "/test/gemini", managed: false, reason: "Unsupported")
        model.installedAgents = [codex, gemini]; model.discoveryLoaded = true
        let config = Configuration(agents: [AgentConfig(id: "codex", name: "Codex", profileID: "test-route", executable: "/test/codex", mode: "strict")])
        model.snapshot = Snapshot(running: true, config: config, sessions: [Session(id: "active-test-session", agent: "codex", profile: "test-route", mode: "strict", started: "test", failures: 0)], usage: [UsageRow(agent: "codex", model: "test", source: "test", counts: TokenCounts(input: 42, output: 1, cached: 0, cacheWrite: 0, reasoning: 0), updated: "test", available: nil)], strictAvailable: false, protection: "test")
        XCTAssertEqual(model.quickLaunchItems.map(\.title), ["Открыть Codex", "Gemini · запуск недоступен"])
        XCTAssertFalse(model.quickLaunchItems[0].enabled) // Strict remains blocked.
        XCTAssertNil(model.quickLaunchItems[1].agent)
        model.setAgentVisible("codex", false)
        XCTAssertEqual(model.visibleAgents.map(\.id), ["gemini"])
        XCTAssertEqual(model.quickLaunchItems.map(\.id), ["gemini"])
        XCTAssertEqual(model.config, config)
        XCTAssertEqual(model.snapshot?.sessions.first?.id, "active-test-session")
        XCTAssertEqual(model.snapshot?.usage.first?.counts.input, 42)
        let restarted = AppModel(bridge: bridge)
        restarted.installedAgents = [codex, gemini]; restarted.discoveryLoaded = true
        XCTAssertEqual(restarted.visibleAgents.map(\.id), ["gemini"])
        restarted.setAgentVisible("gemini", false)
        XCTAssertTrue(restarted.visibleAgents.isEmpty)
        XCTAssertTrue(restarted.quickLaunchItems.isEmpty)
        XCTAssertEqual(restarted.agentsEmptyMessage, "Все агенты скрыты")
        // Removal does not erase the hidden choice; reinstall respects it.
        restarted.installedAgents = []
        XCTAssertTrue(restarted.quickLaunchItems.isEmpty)
        XCTAssertEqual(restarted.agentsEmptyMessage, "Агенты не найдены")
        restarted.installedAgents = [codex]
        XCTAssertTrue(restarted.visibleAgents.isEmpty)
        restarted.setAgentVisible("codex", true)
        XCTAssertEqual(restarted.visibleAgents, [codex])
        XCTAssertEqual(restarted.quickLaunchItems.map(\.id), ["codex"])
        XCTAssertEqual(try AgentVisibility(directory: directory).load(), ["gemini"])
    }
}
