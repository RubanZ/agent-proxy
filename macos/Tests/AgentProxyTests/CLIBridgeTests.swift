import XCTest
@testable import AgentProxy

/// Синтетический helper: настоящие процессы, без ядра, сети и Keychain. alarm ограничивает жизнь любого процесса.
final class CLIBridgeTests: XCTestCase {
    private var folder: URL!
    private let secret = "synthetic-secret-value"

    override func setUpWithError() throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("agentproxy bridge \(UUID().uuidString)")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let script = #"""
        #!/usr/bin/perl
        use POSIX (); $| = 1; alarm 12;
        my ($dir, $mode) = @ARGV[1, 2];
        sub record { my ($name, $pid) = @_; open(my $f, '>', "$dir/$name.tmp"); print $f $pid; close $f; rename "$dir/$name.tmp", "$dir/$name"; }
        sub core { my $pid = fork(); if (!$pid) { POSIX::setsid(); alarm 12; sleep 60; exit 0; } record('core', $pid); }
        if ($mode eq 'echo') { binmode STDIN; binmode STDOUT; local $/; print scalar <STDIN>; }
        if ($mode eq 'ok') { print 'ok'; }
        if ($mode eq 'hang') { print STDERR <STDIN>; record('pid', $$); sleep 60; }
        if ($mode eq 'stubborn') { $SIG{TERM} = 'IGNORE'; record('pid', $$); sleep 60; }
        if ($mode eq 'stderr') { print STDERR 'x' x 1000000; print 'ok'; }
        if ($mode eq 'fail') { print STDERR 'x' x 1000000; exit 7; }
        if ($mode eq 'silent') { exit 7; }
        if ($mode eq 'core-exit') { core(); print 'ok'; }
        if ($mode eq 'core-hang') { core(); record('pid', $$); sleep 60; }
        if ($mode eq 'profile-save' || $mode eq 'status') {
            alarm 30; my $request = <STDIN> // '';
            if ($request eq 'stubborn') { $SIG{TERM} = 'IGNORE'; record('pid', $$); sleep 60; }
            sleep 8; sleep 8; print 'saved';
        }
        """#
        try script.write(to: folder.appendingPathComponent("helper"), atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: folder.appendingPathComponent("helper").path)
    }
    override func tearDown() { try? FileManager.default.removeItem(at: folder) }

    private func bridge(timeout: TimeInterval? = 10) -> CLIBridge {
        CLIBridge(executable: folder.appendingPathComponent("helper"), dataDirectory: folder, timeout: timeout)
    }
    private func pid(_ name: String) throws -> pid_t {
        try XCTUnwrap(pid_t(String(contentsOf: folder.appendingPathComponent(name), encoding: .utf8)))
    }
    private func alive(_ pid: pid_t) -> Bool { kill(pid, 0) == 0 }
    private func failure(_ bridge: CLIBridge, _ arguments: [String], input: Data? = nil) async -> String? {
        do { _ = try await bridge.call(arguments, input: input); return nil } catch { return error.localizedDescription }
    }

    func testHungHelperTimesOutWithoutLeakingSecretsAndIsStopped() async throws {
        let start = Date()
        let message = await failure(bridge(timeout: 3), ["hang", secret], input: Data(secret.utf8))
        XCTAssertLessThan(Date().timeIntervalSince(start), 8)
        XCTAssertTrue(try XCTUnwrap(message).contains("не ответила вовремя"))
        XCTAssertFalse(try XCTUnwrap(message).contains(secret))
        XCTAssertFalse(alive(try pid("pid")))
    }
    func testHelperIgnoringTerminationIsKilled() async throws {
        let start = Date()
        let message = await failure(bridge(timeout: 3), ["stubborn"])
        XCTAssertNotNil(message)
        XCTAssertLessThan(Date().timeIntervalSince(start), 8)
        XCTAssertFalse(alive(try pid("pid")))
    }
    func testCancellationStopsHelperPromptly() async throws {
        let bridge = bridge(timeout: 11)
        let task = Task { try await bridge.call(["stubborn"]) }
        while !FileManager.default.fileExists(atPath: folder.appendingPathComponent("pid").path) { try await Task.sleep(for: .milliseconds(20)) }
        let start = Date()
        task.cancel()
        do { _ = try await task.value; XCTFail("ожидалась отмена") } catch { XCTAssertEqual(error.localizedDescription, "Операция отменена") }
        XCTAssertLessThan(Date().timeIntervalSince(start), 2)
        XCTAssertFalse(alive(try pid("pid")))
    }
    func testFullStderrDoesNotBlockSuccess() async throws {
        let data = try await bridge().call(["stderr"])
        XCTAssertEqual(data, Data("ok".utf8))
    }
    func testLargeInputAndOutputRoundTrip() async throws {
        let payload = Data((0..<1_000_000).map { UInt8($0 % 251) })
        let data = try await bridge().call(["echo"], input: payload)
        XCTAssertEqual(data, payload)
    }
    func testHelperIgnoringInputDoesNotCrashApp() async throws {
        let data = try await bridge().call(["ok"], input: Data(count: 1_000_000))
        XCTAssertEqual(data, Data("ok".utf8))
    }
    func testFailureMessagesAreBoundedAndNeverEmpty() async {
        let long = await failure(bridge(), ["fail"]), silent = await failure(bridge(), ["silent"])
        XCTAssertEqual(long?.count, 1500)
        XCTAssertEqual(silent, "Команда не выполнена")
    }
    func testDetachedCoreSurvivesTimeoutAndDoesNotHoldFinishedHelper() async throws {
        let data = try await bridge().call(["core-exit"])
        XCTAssertEqual(data, Data("ok".utf8))
        let first = try pid("core")
        XCTAssertTrue(alive(first)); kill(first, SIGKILL)

        let message = await failure(bridge(timeout: 3), ["core-hang"])
        XCTAssertNotNil(message)
        XCTAssertFalse(alive(try pid("pid")))
        let second = try pid("core")
        XCTAssertTrue(alive(second)); kill(second, SIGKILL)
    }
    func testOnlyProtectedStorageCommandsGetLongLimit() {
        let bridge = bridge(timeout: nil)
        for command in [["secret", "set", "id"], ["secret", "get", "id"], ["secret", "delete", "id"], ["profile-save"]] { XCTAssertEqual(bridge.limit(for: command), 60, "\(command)") }
        for command in [["start"], ["stop"], ["status"], ["config", "set"], ["check", "secret"], ["proxy-parse"], []] { XCTAssertEqual(bridge.limit(for: command), 15, "\(command)") }
    }
    func testTwoEightSecondStagesFitProfileSaveButNotOrdinaryCommand() async throws {
        let bridge = bridge(timeout: nil)
        let start = Date()
        let saved = Task { try await bridge.call(["profile-save"], input: Data("request".utf8)) }
        let message = await failure(bridge, ["status"])
        let elapsed = Date().timeIntervalSince(start)
        XCTAssertTrue(try XCTUnwrap(message).contains("не ответила вовремя"))
        XCTAssertGreaterThanOrEqual(elapsed, 14.9)
        XCTAssertLessThan(elapsed, 18)
        let data = try await saved.value
        XCTAssertEqual(data, Data("saved".utf8))
        XCTAssertGreaterThanOrEqual(Date().timeIntervalSince(start), 15.9)
    }
    func testProfileSaveTimeoutReportsUnknownResultAndStopsHelper() async throws {
        let message = await failure(bridge(timeout: 3), ["profile-save"], input: Data("stubborn".utf8))
        XCTAssertTrue(try XCTUnwrap(message).contains("результат неизвестен"))
        XCTAssertFalse(alive(try pid("pid")))
    }
    func testProfileSaveWithLongLimitIsCancelledPromptly() async throws {
        let bridge = bridge(timeout: nil)
        let task = Task { try await bridge.call(["profile-save"], input: Data("stubborn".utf8)) }
        while !FileManager.default.fileExists(atPath: folder.appendingPathComponent("pid").path) { try await Task.sleep(for: .milliseconds(20)) }
        let start = Date()
        task.cancel()
        do { _ = try await task.value; XCTFail("ожидалась отмена") } catch { XCTAssertEqual(error.localizedDescription, "Операция отменена") }
        XCTAssertLessThan(Date().timeIntervalSince(start), 2)
        XCTAssertFalse(alive(try pid("pid")))
    }
    @MainActor func testControlRecoversAfterRepeatedTimeouts() async throws {
        func descriptors() throws -> Int { try FileManager.default.contentsOfDirectory(atPath: "/dev/fd").count }
        let model = AppModel(bridge: bridge(timeout: 0.5))
        let before = try descriptors()
        let start = Date()
        for _ in 0..<4 {
            await model.action { _ = try await model.bridge.call(["hang"]) }
            XCTAssertFalse(model.busy)
            XCTAssertNotNil(model.error)
        }
        XCTAssertLessThan(Date().timeIntervalSince(start), 8)
        XCTAssertLessThanOrEqual(try descriptors(), before + 2)
        let healthy = bridge()
        var result = Data()
        await model.action { result = try await healthy.call(["ok"]) }
        XCTAssertEqual(result, Data("ok".utf8))
        XCTAssertNil(model.error)
        XCTAssertFalse(model.busy)
    }
}
