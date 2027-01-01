import XCTest
@testable import AgentProxy

/// A status requested before a change must not replace the result of that change.
@MainActor final class PollingTests: XCTestCase {
    private var folder: URL!
    private var model: AppModel!

    override func setUp() async throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("polling-\(UUID())")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let helper = folder.appendingPathComponent("helper")
        // "status" reads the old answer, then waits for the test before giving it.
        try #"""
        #!/bin/sh
        dir="$2"; shift 2
        case "$*" in
          status) /usr/bin/touch "$dir/asked"; until test -e "$dir/answer"; do /bin/sleep 0.02; done
            if test -e "$dir/fail"; then exit 1; fi
            /bin/cat "$dir/status.json";;
          "bypass set") /bin/cat;;
          *) echo '{}';;
        esac
        """#.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        try Data(#"{"protocolVersion":2,"profileSaveVersion":2,"configRevision":1,"running":true,"config":{"version":1,"profiles":[],"agents":[]},"bypass":{"localhost":true,"privateNetworks":true,"rules":[]},"sessions":[],"usage":[],"strictAvailable":false,"protection":"old"}"#.utf8).write(to: folder.appendingPathComponent("status.json"))
        model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: folder))
        model.snapshot = Snapshot(running: true, config: Configuration(), sessions: [], usage: [], strictAvailable: false, protection: "new")
        model.profileRevision = 2
    }
    override func tearDown() async throws { try? FileManager.default.removeItem(at: folder) }

    private func poll(_ meanwhile: () async throws -> Void) async throws {
        let poll = Task { await model.poll() }
        for _ in 0..<500 where !FileManager.default.fileExists(atPath: folder.appendingPathComponent("asked").path) { try await Task.sleep(for: .milliseconds(10)) }
        try await meanwhile()
        try Data().write(to: folder.appendingPathComponent("answer"))
        await poll.value
    }

    func testQuietPollUpdatesTheWindow() async throws {
        try await poll {}
        XCTAssertEqual(model.snapshot?.protection, "old")
        XCTAssertEqual(model.profileRevision, 1)
    }
    func testOldAnswerDoesNotReplaceAnAction() async throws {
        try await poll { await model.action { self.model.profileRevision = 3; self.model.notice = "Сохранено" } }
        XCTAssertEqual(model.snapshot?.protection, "new")
        XCTAssertEqual(model.profileRevision, 3)
        XCTAssertEqual(model.notice, "Сохранено")
    }
    func testOldAnswerDoesNotReplaceSavedExceptions() async throws {
        let saved = ProxyBypass(localhost: false, privateNetworks: false, rules: ["192.0.2.1"], unixSockets: false)
        try await poll { try await model.saveBypass(saved) }
        XCTAssertEqual(model.snapshot?.bypass, saved)
    }
    func testOldFailureDoesNotReplaceAnAction() async throws {
        try Data().write(to: folder.appendingPathComponent("fail"))
        try await poll { await model.action {} }
        XCTAssertTrue(model.running)
        XCTAssertNil(model.error)
    }
}
