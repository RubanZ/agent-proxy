import XCTest
@testable import AgentProxy

final class RouteDraftTests: XCTestCase {
    func testSwitchPreservesPerAgentDraftAndCancelRestoresSaved() {
        let saved = AgentConfig(id: "codex", name: "Codex", profileID: "work", executable: "/fixture/codex", mode: "guarded")
        var other = saved; other.id = "claude"
        var routes = RouteDrafts(), draft = saved
        draft.profileID = "personal"; draft.mode = "api"; routes.set(draft)
        XCTAssertTrue(routes.isDirty(saved)); XCTAssertFalse(routes.isDirty(other))
        XCTAssertEqual(routes.value(for: saved), draft)
        routes.cancel(other.id); XCTAssertTrue(routes.isDirty(saved))
        routes.cancel(saved.id); XCTAssertEqual(routes.value(for: saved), saved)
        XCTAssertFalse(routes.isDirty(saved))
        var unknown = saved; unknown.mode = "future-mode"
        XCTAssertFalse(unknown.launchModeAvailable)
        XCTAssertTrue(unknown.modeTitle.contains("заблокирован"))
    }
    func testExternalRouteChangeKeepsDraftAndReportsConflict() {
        let saved = AgentConfig(id: "codex", name: "Codex", profileID: "work", executable: "/fixture/codex", mode: "guarded")
        var routes = RouteDrafts(), draft = saved, external = saved
        draft.mode = "api"; routes.set(draft, relativeTo: saved)
        external.executable = "/changed/elsewhere"
        XCTAssertFalse(routes.conflicts(with: saved))
        XCTAssertTrue(routes.conflicts(with: external))
        XCTAssertEqual(routes.value(for: external), draft)
        routes.cancel(saved.id)
        XCTAssertFalse(routes.conflicts(with: external))
        XCTAssertEqual(routes.value(for: external), external)
    }
    @MainActor func testDirtyRouteBlocksMenuAndLaunchWithoutStartingHelper() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("route-smoke-\(UUID())")
        defer { try? FileManager.default.removeItem(at: dir) }
        let model = AppModel(bridge: CLIBridge(executable: URL(fileURLWithPath: "/must-not-run"), dataDirectory: dir))
        let saved = AgentConfig(id: "codex", name: "Codex", profileID: "work", executable: "/fixture/codex", mode: "guarded")
        model.snapshot = Snapshot(running: true, config: Configuration(agents: [saved]), sessions: [], usage: [], strictAvailable: false, protection: "fixture")
        model.installedAgents = [InstalledAgent(id: "codex", name: "Codex", command: "codex", path: "/fixture/codex", managed: true, reason: "")]
        XCTAssertTrue(model.quickLaunchItems[0].enabled)
        var changed = saved; changed.profileID = "personal"; model.routeDrafts.set(changed)
        XCTAssertFalse(model.quickLaunchItems[0].enabled)
        await model.launch(saved)
        XCTAssertTrue(model.error?.contains("черновик") == true)
        await model.check(saved)
        XCTAssertTrue(model.error?.contains("черновик") == true)
    }
}
