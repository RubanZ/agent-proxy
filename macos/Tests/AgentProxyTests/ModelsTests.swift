import XCTest
@testable import AgentProxy
final class ModelsTests: XCTestCase {
    func testShellArgumentsCannotExecuteSubstitutions() {
        XCTAssertEqual(CLIBridge.shellQuote("a'b$(touch x)"), "'a'\"'\"'b$(touch x)'")
        let bridge = CLIBridge(executable: URL(fileURLWithPath: "/a b/agentproxy-dev"), dataDirectory: URL(fileURLWithPath: "/test dir"))
        let script = bridge.terminalScript(agent: "codex")
        XCTAssertTrue(script.contains("'/a b/agentproxy-dev' --data-dir '/test dir' run 'codex' --"))
        XCTAssertFalse(script.contains("status=$?"))
    }
    func testCopiedCommandUsesBundleAndPreservesCustomProfile() {
        let url = URL(fileURLWithPath: "/Folder's App/Contents/Helpers/agentproxy")
        let bridge = CLIBridge(executable: url, dataDirectory: CLIBridge.defaultDataDirectory)
        XCTAssertEqual(bridge.terminalCommand(agent: "claude"), "'/Folder'\"'\"'s App/Contents/Helpers/agentproxy' 'claude'")
        let custom = CLIBridge(executable: url, dataDirectory: URL(fileURLWithPath: "/test env"))
        XCTAssertEqual(custom.terminalCommand(agent: "codex"), "'/Folder'\"'\"'s App/Contents/Helpers/agentproxy' --data-dir '/test env' 'codex'")
    }
    func testUnknownUsageStaysUnknown() throws {
        let data = Data(#"{"agent":"agy","model":"unknown","source":"agy-headless","counts":{"input":5,"output":2,"cached":0,"cacheWrite":0,"reasoning":0},"updated":"test"}"#.utf8)
        let row = try JSONDecoder().decode(UsageRow.self, from: data)
        XCTAssertEqual(row.model, "unknown")
        XCTAssertEqual(row.counts.input, 5)
    }
    func testGeneratedTerminalScriptRunsWithSpacesAndPreservesExitStatus() throws {
        let folder = FileManager.default.temporaryDirectory.appendingPathComponent("agentproxy shell \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: folder) }
        let helper = folder.appendingPathComponent("fake cli")
        try "#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 7\n".write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        let bridge = CLIBridge(executable: helper, dataDirectory: folder.appendingPathComponent("data with space"))
        let script = folder.appendingPathComponent("launch.command")
        try bridge.terminalScript(agent: "codex").write(to: script, atomically: true, encoding: .utf8)
        let process = Process(); let pipe = Pipe()
        process.executableURL = URL(fileURLWithPath: "/bin/zsh"); process.arguments = ["-f", script.path]; process.standardOutput = pipe; process.standardError = pipe
        try process.run(); let output = pipe.fileHandleForReading.readDataToEndOfFile(); process.waitUntilExit()
        XCTAssertEqual(process.terminationStatus, 7)
        let text = String(decoding: output, as: UTF8.self)
        XCTAssertTrue(text.contains("--data-dir\n\(bridge.dataDirectory.path)\nrun\ncodex\n--\n"))
        XCTAssertFalse(text.contains("read-only variable"))
    }

}
