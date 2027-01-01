import Foundation

struct ProxyProfile: Codable, Identifiable, Equatable, Hashable, Sendable {
    var id: String
    var name: String
    var endpoint: String
}
struct AgentConfig: Codable, Identifiable, Equatable, Hashable, Sendable {
    var id: String
    var name: String
    var profileID: String
    var executable: String
    var mode: String
    var symbol: String { switch id { case "codex": "terminal.fill"; case "claude": "asterisk"; default: "sparkles" } }
    var modeTitle: String { switch mode { case "guarded": "Sandbox дерева процессов"; case "strict": "Строгий · заблокирован"; case "api": "Только API"; default: "Неизвестный режим · запуск заблокирован" } }
    var launchModeAvailable: Bool { mode == "guarded" || mode == "api" }
}
struct Configuration: Codable, Equatable, Sendable {
    var version: Int = 1
    var profiles: [ProxyProfile] = []
    var agents: [AgentConfig] = []
}
struct Session: Codable, Identifiable, Sendable {
    let id: String
    let agent: String
    let profile: String
    let mode: String
    let started: String
    let failures: Int
    var agentTitle: String { switch agent { case "codex": "Codex"; case "claude": "Claude Code"; case "agy": "Antigravity"; default: agent } }
    var modeTitle: String { switch mode { case "api": "Только API"; case "guarded": "Sandbox дерева процессов"; case "strict": "Строгий режим"; default: "Режим неизвестен" } }
    func startedLabel(locale: Locale = Locale(identifier: "ru_RU"), timeZone: TimeZone = .current) -> String {
        let parser = ISO8601DateFormatter()
        var date = parser.date(from: started)
        if date == nil { parser.formatOptions.insert(.withFractionalSeconds); date = parser.date(from: started) }
        guard let date else { return "Время неизвестно" }
        let formatter = DateFormatter(); formatter.locale = locale; formatter.timeZone = timeZone
        formatter.dateStyle = .medium; formatter.timeStyle = .short
        return formatter.string(from: date)
    }
}
struct TokenCounts: Codable, Sendable {
    let input: Int64
    let output: Int64
    let cached: Int64
    let cacheWrite: Int64
    let reasoning: Int64
}
struct UsageRow: Codable, Identifiable, Sendable {
    let agent: String
    let model: String
    let source: String
    let counts: TokenCounts
    let updated: String
    let available: [String]?
    var id: String { "\(agent)|\(model)|\(source)" }
}
struct Snapshot: Codable, Sendable {
    var bypass: ProxyBypass?
    var protocolVersion: Int?
    var addonVersion: Int?
    var memoryVersion: Int?
    var memoryTeamVersion: Int?
    var coreVersion: String?
    var running: Bool
    var config: Configuration
    var sessions: [Session]
    var usage: [UsageRow]
    var strictAvailable: Bool
    var protection: String
}
struct CLIError: LocalizedError {
    let message: String
    var errorDescription: String? { message }
}
struct CLIBridge: Sendable {
    let executable: URL
    let dataDirectory: URL
    /// nil: 15 с, для скачивания дополнений чуть больше предела ядра в 5 минут, для `secret`, `profile-save` и остальных команд `addon` 60 с: они пишут в защищённое хранилище, и пользователь может отвечать на диалог Keychain.
    var timeout: TimeInterval? = nil
    static var defaultDataDirectory: URL {
        FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Application Support/AgentProxy-Dev")
    }
    static func bundled() -> CLIBridge {
        let override = ProcessInfo.processInfo.environment["AGENTPROXY_DEV_HOME"]
        let data = override.map { URL(fileURLWithPath: $0) } ?? defaultDataDirectory
        return CLIBridge(executable: Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers").appendingPathComponent(AppIdentity.cliName), dataDirectory: data)
    }
    func call(_ arguments: [String], input: Data? = nil) async throws -> Data {
        let task = Task.detached(priority: .userInitiated) { try run(arguments, input: input) }
        return try await withTaskCancellationHandler { try await task.value } onCancel: { task.cancel() }
    }
    func limit(for arguments: [String]) -> TimeInterval {
        if let timeout { return timeout }
        if arguments.first == "addon", ["install", "update"].contains(arguments.dropFirst().first) { return 330 }
        // The CLI itself waits for Git up to 4 minutes.
        if arguments.first == "memory", ["team", "publish", "retract", "words"].contains(arguments.dropFirst().first) { return 270 }
        return ["secret", "profile-save", "addon"].contains(arguments.first) ? 60 : 15
    }
    private func run(_ arguments: [String], input: Data?) throws -> Data {
        let cancelled = CLIError(message: "Операция отменена")
        if Task.isCancelled { throw cancelled }
        let process = Process()
        process.executableURL = executable
        process.arguments = ["--data-dir", dataDirectory.path] + arguments
        let output = Pipe(), errors = Pipe(), stdin = Pipe()
        process.standardOutput = output; process.standardError = errors
        process.standardInput = input == nil ? FileHandle.nullDevice : stdin
        let handles = [stdin.fileHandleForWriting, output.fileHandleForReading, errors.fileHandleForReading]
        defer { for handle in handles { try? handle.close() } }
        for handle in handles { _ = fcntl(handle.fileDescriptor, F_SETFL, O_NONBLOCK) }
        // Завершившийся helper не должен ронять приложение через SIGPIPE.
        _ = fcntl(handles[0].fileDescriptor, F_SETNOSIGPIPE, 1)
        // SuspendingClock не считает сон компьютера временем ожидания.
        let deadline = SuspendingClock.now + .seconds(limit(for: arguments))
        try process.run()

        var received = [Data(), Data()], sent = 0
        var buffer = [UInt8](repeating: 0, count: 65536)
        var polled = [pollfd(fd: input == nil ? -1 : handles[0].fileDescriptor, events: Int16(POLLOUT), revents: 0)]
            + handles[1...].map { pollfd(fd: $0.fileDescriptor, events: Int16(POLLIN), revents: 0) }
        while true {
            // Проверяем до чтения: после выхода helper все его данные уже в pipe. EOF не ждём, pipe может держать потомок.
            let exited = !process.isRunning
            _ = poll(&polled, nfds_t(polled.count), exited ? 0 : 20)
            if let input, polled[0].fd >= 0 {
                let count = input.dropFirst(sent).withUnsafeBytes { write(polled[0].fd, $0.baseAddress, $0.count) }
                if count > 0 { sent += count }
                if sent == input.count || (count < 0 && errno != EAGAIN && errno != EINTR) { polled[0].fd = -1; try? handles[0].close() }
            }
            var progress = false
            for index in 0..<2 where polled[index + 1].fd >= 0 {
                var count: Int
                repeat { count = read(polled[index + 1].fd, &buffer, buffer.count) } while count < 0 && errno == EINTR
                if count > 0 {
                    progress = true
                    // stderr вычитываем полностью, но храним только начало для сообщения.
                    if index == 0 || received[1].count < buffer.count { received[index].append(contentsOf: buffer[..<count]) }
                } else if count == 0 || errno != EAGAIN { polled[index + 1].fd = -1 }
            }
            if exited && !progress { break }
            let isCancelled = Task.isCancelled
            if isCancelled || SuspendingClock.now >= deadline {
                Self.stop(process)
                throw isCancelled ? cancelled : CLIError(message: "Команда ядра не ответила вовремя и была прервана. Её результат неизвестен: обновите статус перед повтором.")
            }
        }
        if process.terminationStatus != 0 {
            let message = String(decoding: received[1], as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines)
            throw CLIError(message: message.isEmpty ? "Команда не выполнена" : String(message.prefix(1500)))
        }
        return received[0]
    }
    /// Сигнал получает только PID собственного helper, не группа: ядро, запущенное через `start`, продолжает работать.
    private static func stop(_ process: Process) {
        for signal in [SIGTERM, SIGKILL] where process.isRunning {
            kill(process.processIdentifier, signal)
            let limit = SuspendingClock.now + .milliseconds(500)
            while process.isRunning && SuspendingClock.now < limit { usleep(10_000) }
        }
    }
    static func shellQuote(_ value: String) -> String { "'" + value.replacingOccurrences(of: "'", with: "'\"'\"'") + "'" }
    /// Use the selected bundle even if PATH points at a different installation.
    func terminalCommand(agent: String) -> String {
        let options = dataDirectory.path == Self.defaultDataDirectory.path ? "" : " --data-dir " + Self.shellQuote(dataDirectory.path)
        return Self.shellQuote(executable.path) + options + " " + Self.shellQuote(agent)
    }
    /// The project of an add-on is the directory the command is started in.
    func terminalCommand(agent: String, project: String) -> String { "cd " + Self.shellQuote(project) + " && " + terminalCommand(agent: agent) }
    func terminalScript(agent: String) -> String {
        "#!/bin/zsh\n" + Self.shellQuote(executable.path) + " --data-dir " + Self.shellQuote(dataDirectory.path) + " run " + Self.shellQuote(agent) + " --\nagentproxy_exit=$?\nprintf '\\n\(AppIdentity.name): код завершения %s\\n' \"$agentproxy_exit\"\nexit \"$agentproxy_exit\"\n"
    }
}

struct ParsedProxy: Codable, Sendable {
 let scheme: String; let host: String; let port: String; let endpoint: String
 let username: String; let password: String; let hasCredentials: Bool
 var options: String? = nil
}
struct ProxyCredentials: Codable, Sendable { let username: String; let password: String; var options: String? = nil }
struct ConnectionValidation: Encodable { let endpoint: String; let credentials: ProxyCredentials }
struct ConnectionEngineStatus: Decodable, Sendable {
    let state: String; let version: String; let message: String
    var installedVersion: String? = nil; var availableVersion: String? = nil
    var releaseURL: String? = nil; var updateState: String? = nil; var updateMessage: String? = nil
    var progress: Int? = nil; var canInstall: Bool? = nil
    var updating: Bool { updateState == "checking" || updateState == "installing" }
}
func profileAddressLabel(_ endpoint: String) -> String {
    guard let url = URL(string: endpoint) else { return "Адрес недоступен" }
    return "\((url.scheme ?? "").uppercased()) · \(url.host ?? "") · \(url.port.map(String.init) ?? "")"
}
