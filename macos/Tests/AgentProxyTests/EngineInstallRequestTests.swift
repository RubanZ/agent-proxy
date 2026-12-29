import XCTest
@testable import AgentProxy

final class EngineInstallRequestTests: XCTestCase {
    /// Opening «Прокси», the manual refresh, status reads and the periodic fetch ask the helper only for
    /// the release list or the current state. The install command is sent by the install action alone.
    @MainActor func testOnlyInstallActionSendsEngineInstall() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("engine-requests-\(UUID())")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let log = directory.appendingPathComponent("calls.log")
        let snapshot = directory.appendingPathComponent("snapshot.json")
        let reply = directory.appendingPathComponent("engine.json")
        let helper = directory.appendingPathComponent("recording-helper")
        let quote = CLIBridge.shellQuote
        try ("#!/bin/sh\nshift 2\nprintf '%s\\n' \"$*\" >> " + quote(log.path)
            + "\nif [ \"$1 $2\" = 'engine install' ]; then /bin/cat >> " + quote(log.path) + "; printf '\\n' >> " + quote(log.path) + "; fi"
            + "\nif [ \"$1\" = status ]; then exec /bin/cat " + quote(snapshot.path) + "; fi\nexec /bin/cat " + quote(reply.path) + "\n")
            .write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        try #"{"protocolVersion":2,"engineUpdateVersion":1,"profileSaveVersion":2,"configRevision":1,"coreVersion":"test","running":true,"config":{"version":1,"profiles":[],"agents":[]},"sessions":[],"usage":[],"strictAvailable":false,"protection":"test"}"#
            .write(to: snapshot, atomically: true, encoding: .utf8)
        func engine(canInstall: Bool) throws {
            try #"{"state":"missing","version":"1.14.12","message":"","installedVersion":"","availableVersion":"1.14.12","updateState":"checked","canInstall":\#(canInstall)}"#
                .write(to: reply, atomically: true, encoding: .utf8)
        }
        func calls() throws -> [String] {
            ((try? String(contentsOf: log, encoding: .utf8)) ?? "").split(separator: "\n").map(String.init)
        }
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: directory))

        // Nothing is offered yet: the install action must not reach the helper at all.
        try engine(canInstall: false)
        try await model.fetch()
        await model.checkConnectionEngineUpdates()
        await model.checkConnectionEngineUpdates(force: true)
        try await model.refreshConnectionEngine()
        await model.installConnectionEngine()
        XCTAssertNil(model.error)
        XCTAssertEqual(try calls(), ["status", "engine status", "engine updates", "engine refresh", "engine status"])

        // A release is offered. Checking, refreshing and polling still never install.
        try engine(canInstall: true)
        await model.checkConnectionEngineUpdates()
        try await model.fetch()
        try await model.refreshConnectionEngine()
        XCTAssertEqual(model.connectionEngine?.canInstall, true)
        XCTAssertFalse(try calls().contains { $0.contains("install") || $0.contains("add") })

        // Only the action behind the «Установить» button sends the command, once, with the offered version.
        await model.installConnectionEngine()
        let all = try calls()
        XCTAssertEqual(all.filter { $0 == "engine install" }.count, 1)
        XCTAssertEqual(Array(all.suffix(2)), ["engine install", #"{"version":"1.14.12"}"#])
        XCTAssertFalse(all.contains("engine add"))
    }
}
