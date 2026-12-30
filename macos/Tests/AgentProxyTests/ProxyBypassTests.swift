import XCTest
@testable import AgentProxy

final class ProxyBypassTests: XCTestCase {
    @MainActor func testSaveSendsOnlyBypassSettingsAndKeepsProfile() async throws {
        let directory = FileManager.default.temporaryDirectory.appendingPathComponent("bypass-\(UUID())")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: directory) }
        let helper = directory.appendingPathComponent("save-helper")
        let script = """
        #!/bin/sh
        shift 2
        test "$*" = "bypass set" || exit 1
        /bin/cat
        """
        try script.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        let model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: directory))
        let config = Configuration(profiles: [ProxyProfile(id: "test", name: "Test", endpoint: "http://proxy.invalid:8080")])
        model.snapshot = Snapshot(running: true, config: config, sessions: [], usage: [], strictAvailable: false, protection: "test")
        let saved = ProxyBypass(localhost: false, privateNetworks: true, rules: ["192.0.2.1", "*.example.org"], unixSockets: false)
        try await model.saveBypass(saved)
        XCTAssertEqual(model.snapshot?.bypass, saved)
        XCTAssertEqual(model.config, config)
    }

    func testUnixSocketsAreIndependentAndResetWithDefaults() throws {
        var settings = try JSONDecoder().decode(ProxyBypass.self, from: Data(#"{"localhost":false,"privateNetworks":false,"rules":[],"unixSockets":true}"#.utf8))
        XCTAssertEqual(settings.summary, "Unix-сокеты")
        XCTAssertEqual(settings.diagnosticArguments, ["diagnose-guard", "--unix-sockets"])
        settings.rulesText = " *.example.org\r\n example.org \n192.0.2.1"
        settings.unixSockets = false
        XCTAssertEqual(settings.rules, ["*.example.org", "example.org", "192.0.2.1"])
        XCTAssertEqual(settings.diagnosticArguments, ["diagnose-guard"])
        XCTAssertEqual(try JSONDecoder().decode(ProxyBypass.self, from: JSONEncoder().encode(settings)), settings)
        settings.reset()
        XCTAssertTrue(settings.rules.isEmpty)
        XCTAssertEqual(settings.summary, "Этот компьютер · Локальная сеть · Unix-сокеты")
        XCTAssertEqual(settings.diagnosticArguments, ["diagnose-guard", "--localhost", "--unix-sockets"])
    }

    func testRulesAndSwitchesRoundTrip() throws {
        var settings = try JSONDecoder().decode(ProxyBypass.self, from: Data(#"{"localhost":true,"privateNetworks":true,"rules":[]}"#.utf8))
        settings.reset()
        XCTAssertNil(settings.unixSockets)
        XCTAssertEqual(settings.diagnosticArguments, ["diagnose-guard", "--localhost"])
        XCTAssertEqual(settings.summary, "Этот компьютер · Локальная сеть")
        settings.rulesText = " 192.0.2.1 \r\n\r\n2001:db8::/32\n192.0.2.8-192.0.2.10 "
        settings.localhost = false
        XCTAssertEqual(settings.rules, ["192.0.2.1", "2001:db8::/32", "192.0.2.8-192.0.2.10"])
        XCTAssertEqual(settings.summary, "Локальная сеть · Свои правила (3)")
        XCTAssertEqual(try JSONDecoder().decode(ProxyBypass.self, from: JSONEncoder().encode(settings)), settings)
        settings.privateNetworks = false
        settings.rulesText = " \n"
        XCTAssertEqual(settings.summary, "Исключений нет")
    }
}
