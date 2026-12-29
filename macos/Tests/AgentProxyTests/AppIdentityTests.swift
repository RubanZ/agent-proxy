import XCTest
@testable import AgentProxy

final class AppIdentityTests: XCTestCase {
    func testBuildIdentityAndTerminalMessage() {
        #if DEBUG || AGENTPROXY_DEVELOPMENT
        XCTAssertEqual(CLIBridge.bundled().executable.lastPathComponent, "agentproxy-dev")
        XCTAssertEqual(AppIdentity.name, "AgentProxy Dev")
        XCTAssertEqual(AppIdentity.platformLabel, "DEV · MACOS")
        #else
        XCTAssertEqual(CLIBridge.bundled().executable.lastPathComponent, "agentproxy")
        XCTAssertEqual(AppIdentity.name, "AgentProxy")
        XCTAssertEqual(AppIdentity.platformLabel, "MACOS")
        XCTAssertFalse(AppIdentity.environmentLabel.contains("разработ"))
        #endif
        let bridge = CLIBridge(executable: URL(fileURLWithPath: "/app/agentproxy"), dataDirectory: URL(fileURLWithPath: "/data/AgentProxy-Dev"))
        let script = bridge.terminalScript(agent: "codex")
        XCTAssertTrue(script.contains("\\n\(AppIdentity.name): код завершения"))
        XCTAssertTrue(script.contains("'/app/agentproxy' --data-dir '/data/AgentProxy-Dev'"))
    }
}
