import SwiftUI
import AppKit

@MainActor
final class AppModel: ObservableObject {
    @Published var snapshot: Snapshot?
    @Published var profileRevision: UInt64?
    @Published var profileSaveAvailable = false
    @Published var pendingProfileOperation: String?
    private var pendingProfileID: String?
    @Published var pendingProfileDraft: ProfileEditorDraft?
    @Published var error: String?
    @Published var notice: String?
    @Published var busy = false
    @Published var selection = "overview"
    @Published var selectedAgentID = "codex"
    @Published var routeDrafts = RouteDrafts()
    @Published var discovery: [String: String] = [:]
    @Published var installedAgents: [InstalledAgent] = []
    @Published private(set) var hiddenAgents: Set<String> = []
    @Published var discoveryLoaded = false
    @Published var diagnostics: String?
    @Published var profileSmokeStage = 0
    @Published var profileSmokeDone = false
    @Published var profileSmokeFailed = false
    @Published var connectionEngine: ConnectionEngineStatus?
    @Published var addons: [Addon] = []
    @Published var addonsState = AddonsState.unknown
    @Published var addonOpen: String?
    @Published var addonDraft = AddonDraft()
    var addonLoads = 0
    @Published var memory = MemoryState()
    var memoryLoads = 0, memoryNoteLoads = 0
    let bridge: CLIBridge
    private var polling: Task<Void, Never>?
    private var changes = 0 // a poll older than the last change is dropped
    init(bridge: CLIBridge = .bundled()) {
        self.bridge = bridge
        do { hiddenAgents = try AgentVisibility(directory: bridge.dataDirectory).load() }
        catch { self.error = "Не удалось прочитать видимость агентов: \(error.localizedDescription)" }
    }
    var visibleAgents: [InstalledAgent] { installedAgents.filter { !hiddenAgents.contains($0.id) } }
    var quickLaunchItems: [AgentQuickLaunchItem] {
        visibleAgents.map { installed in
            let agent = installed.managed ? config.agents.first(where: { $0.id == installed.id }) : nil
            return AgentQuickLaunchItem(id: installed.id, title: agent == nil ? "\(installed.name) · запуск недоступен" : "Открыть \(installed.name)", agent: agent, enabled: running && !busy && agent.map { !$0.profileID.isEmpty && $0.launchModeAvailable && !routeDrafts.isDirty($0) } == true)
        }
    }
    var agentsEmptyMessage: String {
        !discoveryLoaded ? "Поиск агентов…" : installedAgents.isEmpty ? "Агенты не найдены" : "Все агенты скрыты"
    }
    func setAgentVisible(_ id: String, _ visible: Bool) {
        var hidden = hiddenAgents
        if visible { hidden.remove(id) } else { hidden.insert(id) }
        do { try AgentVisibility(directory: bridge.dataDirectory).save(hidden); hiddenAgents = hidden }
        catch { self.error = "Не удалось сохранить видимость: \(error.localizedDescription)" }
    }
    func discoverAgents() async throws {
        let paths = Dictionary(uniqueKeysWithValues: config.agents.map { ($0.id, $0.executable) })
        let data = try await bridge.call(["discover-agents"], input: JSONEncoder().encode(paths))
        let found = try JSONDecoder().decode([InstalledAgent].self, from: data)
        installedAgents = found
        discovery = Dictionary(uniqueKeysWithValues: found.map { ($0.id, $0.path) })
        discoveryLoaded = true
    }
    func refreshAgents() async { await action { try await self.discoverAgents() } }
    var config: Configuration { snapshot?.config ?? Configuration() }
    var running: Bool { snapshot?.running == true }
    var activeCount: Int { snapshot?.sessions.count ?? 0 }
    func boot() async {
        await action {
            _ = try await self.bridge.call(["start"])
            try await self.fetch()
        }
        // Detection does not need a running core (including failed/old-core startup).
        do { try await discoverAgents() } catch { self.error = error.localizedDescription }
        await loadAddons()
        if polling == nil {
            polling = Task { [weak self] in
                while !Task.isCancelled {
                    try? await Task.sleep(for: .seconds(3))
                    guard let self else { return }
                    await self.poll()
                }
            }
        }
    }
    func poll() async {
        guard running && !busy else { return }
        let seen = changes
        do { try await fetch { self.changes == seen } } catch where changes == seen { snapshot?.running = false; self.error = "Связь с AgentProxy потеряна. Маршруты недоступны; прямой выход не включается." } catch {}
    }
    func fetch(while current: () -> Bool = { true }) async throws {
        let data = try await bridge.call(["status"])
        let loaded = try JSONDecoder().decode(Snapshot.self, from: data)
        guard (loaded.protocolVersion ?? 0) >= 2 else { throw CLIError(message: "Работает старое ядро AgentProxy. Завершите свои сессии и вручную перезапустите AgentProxy; автоматической остановки нет.") }
        let capabilities = try JSONDecoder().decode(ProfileSaveCapabilities.self, from: data)
        guard current() else { return }
        profileSaveAvailable = capabilities.profileSaveVersion == 2 && capabilities.configRevision != nil
        profileRevision = profileSaveAvailable ? capabilities.configRevision : nil
        snapshot = loaded
        if connectionEngine == nil { try? await refreshConnectionEngine() }
    }
    func refreshConnectionEngine() async throws {
        connectionEngine = try JSONDecoder().decode(ConnectionEngineStatus.self, from: await bridge.call(["engine", "status"]))
    }
    private var engineUpdatePoll: Task<Void, Never>?
    func checkConnectionEngineUpdates(force: Bool = false) async {
        await requestConnectionEngineUpdate(force ? "refresh" : "updates")
    }
    func installConnectionEngine() async {
        guard let version = connectionEngine?.availableVersion, connectionEngine?.canInstall == true else { return }
        await requestConnectionEngineUpdate("install", version: version)
    }
    private func requestConnectionEngineUpdate(_ command: String, version: String? = nil) async {
        do {
            let input = try version.map { try JSONSerialization.data(withJSONObject: ["version": $0]) }
            connectionEngine = try JSONDecoder().decode(ConnectionEngineStatus.self, from: await bridge.call(["engine", command], input: input))
            engineUpdatePoll?.cancel()
            engineUpdatePoll = Task { [weak self] in
                for _ in 0..<480 {
                    guard let self, self.connectionEngine?.updating == true, !Task.isCancelled else { break }
                    try? await Task.sleep(for: .milliseconds(500))
                    if Task.isCancelled { break }
                    do { try await self.refreshConnectionEngine() } catch { self.error = error.localizedDescription; break }
                }
            }
        } catch { self.error = error.localizedDescription }
    }
    func addConnectionEngine(_ source: URL) async throws {
        let input = try JSONSerialization.data(withJSONObject: ["source": source.path])
        connectionEngine = try JSONDecoder().decode(ConnectionEngineStatus.self, from: await bridge.call(["engine", "add"], input: input))
    }
    func chooseConnectionEngine() async {
        await action {
            let panel = NSOpenPanel(); panel.canChooseDirectories = false; panel.allowsMultipleSelection = false
            panel.title = "Добавить ядро sing-box 1.14.12"; panel.prompt = "Проверить и добавить"
            if panel.runModal() == .OK, let url = panel.url { try await self.addConnectionEngine(url) }
            try await self.refreshConnectionEngine()
        }
    }
    func action(_ work: () async throws -> Void) async {
        guard !busy else { return }
        busy = true; changes += 1; error = nil; notice = nil
        do { try await work() } catch { self.error = error.localizedDescription }
        busy = false
    }
    func refresh() async { await action {
        if self.pendingProfileOperation != nil {
            do { _ = try await self.resolveProfileSave() } catch { self.error = error.localizedDescription }
        }
        try await self.fetch()
        try await self.discoverAgents()
        await self.loadAddons()
        await self.loadMemory(); await self.loadMemoryNotes()
    } }
    // Explicit, read-only recovery. Restarting a core never establishes whether
    // an operation committed: only its durable receipt can confirm that.
    func prepareProfileRecovery() async throws -> ProfileEditorRecovery? {
        guard let id = pendingProfileOperation, let profileID = pendingProfileID else { return nil }
        _ = try await bridge.call(["start"])
        let data = try await bridge.call(["profile-save-result", id])
        let result = try JSONDecoder().decode(ProfileSaveResult.self, from: data)
        guard result.operationVersion == 2 else { throw CLIError(message: "Ядро AgentProxy не поддерживает проверку результата") }
        if result.operationState != "unknown" { _ = try applyProfileResult(result); return nil }
        try await fetch()
        guard profileSaveAvailable, let revision = profileRevision else { throw CLIError(message: "Сохранение профиля недоступно в этом ядре") }
        return ProfileEditorRecovery(operationID: id, revision: revision, currentProfile: config.profiles.first { $0.id == profileID })
    }
    func acceptProfileRecovery(_ recovery: ProfileEditorRecovery) throws -> UInt64 {
        guard pendingProfileOperation == recovery.operationID, profileRevision == recovery.revision else {
            throw CLIError(message: "Состояние изменилось. Сверьте его с AgentProxy ещё раз.")
        }
        clearPendingProfile()
        notice = nil; error = nil
        return recovery.revision
    }
    private func clearPendingProfile() {
        pendingProfileOperation = nil; pendingProfileID = nil; pendingProfileDraft = nil
    }
    func start() async { await boot() }
    func stop() async { await action { _ = try await self.bridge.call(["stop"]); self.snapshot?.running = false; self.snapshot?.sessions = []; self.notice = "Маршруты закрыты. Активные команды потеряют сеть." } }
    func save(_ config: Configuration) async throws {
        _ = try await bridge.call(["config", "set"], input: JSONEncoder().encode(config))
        try await fetch()
    }
    func saveBypass(_ bypass: ProxyBypass) async throws {
        let data = try await bridge.call(["bypass", "set"], input: JSONEncoder().encode(bypass))
        snapshot?.bypass = try JSONDecoder().decode(ProxyBypass.self, from: data)
        changes += 1
        diagnostics = nil
        notice = "Исключения сохранены. Новые правила применятся при следующем запуске агента."
    }
    func saveAgent(_ agent: AgentConfig) async {
        await action {
            try await self.fetch()
            var config = self.config
            guard let index = config.agents.firstIndex(where: { $0.id == agent.id }) else { return }
            guard !self.routeDrafts.conflicts(with: config.agents[index]) else { throw CLIError(message: "Маршрут изменён в другом окне. Черновик сохранён. Сверьте его с текущим состоянием или отмените изменения.") }
            config.agents[index] = agent
            try await self.save(config)
            self.routeDrafts.cancel(agent.id)
            try await self.discoverAgents()
            self.notice = "Настройки сохранены. Изменения применятся к новым запускам."
        }
    }
    func saveProfile(_ profile: ProxyProfile, updateCredentials: Bool, username: String, password: String, options: String = "", expectedRevision: UInt64? = nil) async -> Bool {
        var saved = false
        await action {
            if self.pendingProfileOperation != nil {
                let sameProfile = self.pendingProfileID == profile.id
                saved = try await self.resolveProfileSave() && sameProfile
                return
            }
            try Task.checkCancellation()
            guard self.profileSaveAvailable, let revision = expectedRevision ?? self.profileRevision else {
                throw CLIError(message: "Работает старое ядро AgentProxy. согласованное сохранение профиля недоступно. Завершите свои сессии и перезапустите AgentProxy вручную.")
            }
            let id = UUID().uuidString.lowercased()
            let request = ProfileSaveRequest(operationID: id, expectedRevision: revision, profile: profile, credentials: updateCredentials ? ProxyCredentials(username: username, password: password, options: options) : nil)
            self.pendingProfileOperation = id; self.pendingProfileID = profile.id
            self.pendingProfileDraft = ProfileEditorDraft(profile: profile, credentials: request.credentials, revision: revision)
            do {
                let data = try await self.bridge.call(["profile-save"], input: JSONEncoder().encode(request))
                let result = try JSONDecoder().decode(ProfileSaveResult.self, from: data)
                saved = try self.applyProfileResult(result)
            } catch {
                if self.pendingProfileOperation == nil { throw error }
                let message = error.localizedDescription
                if message.contains("PROFILE_SAVE_REJECTED:") || message.contains("PROFILE_SAVE_NOT_SENT:") {
                    self.clearPendingProfile()
                    throw CLIError(message:message.replacingOccurrences(of:"PROFILE_SAVE_REJECTED: ",with:"").replacingOccurrences(of:"PROFILE_SAVE_NOT_SENT: ",with:""))
                }
                saved = try await self.resolveProfileSave()
            }
        }
        return saved
    }
    private func resolveProfileSave() async throws -> Bool {
        guard let id = pendingProfileOperation else { return false }
        let bridge = self.bridge
        // A cancelled caller must still reconcile the submitted operation.
        do {
            let data = try await Task.detached { try await bridge.call(["profile-save-result", id]) }.value
            return try applyProfileResult(JSONDecoder().decode(ProfileSaveResult.self, from: data))
        } catch {
            if pendingProfileOperation == nil { throw error }
            throw CLIError(message: "Результат сохранения пока неизвестен. Обновите статус для проверки без повторной записи.")
        }
    }
    private func applyProfileResult(_ result: ProfileSaveResult) throws -> Bool {
        guard result.operationVersion == 2 else { throw CLIError(message: "Ядро AgentProxy не подтвердило версию операции сохранения") }
        snapshot?.config = result.config; profileRevision = result.configRevision
        switch result.operationState {
        case "committed":
            clearPendingProfile()
            notice = "Прокси-профиль сохранён"; return true
        case "failed", "cancelled":
            clearPendingProfile()
            throw CLIError(message: result.errorCode == "conflict" ? "Настройки изменились. Откройте профиль заново." : "Операция завершена без сохранения. Черновик можно повторить.")
        default: throw CLIError(message: "Результат сохранения пока неизвестен. Обновите статус для проверки без повторной записи.")
        }
    }
    func deleteProfile(_ profile: ProxyProfile) async {
        await action {
            var config = self.config
            config.profiles.removeAll { $0.id == profile.id }
            for i in config.agents.indices where config.agents[i].profileID == profile.id { config.agents[i].profileID = "" }
            _ = try await self.bridge.call(["secret", "delete", profile.id])
            try await self.save(config)
        }
    }
    func check(_ agent: AgentConfig) async {
        await action {
            guard self.config.agents.first(where: { $0.id == agent.id }) == agent, !self.routeDrafts.isDirty(agent) else { throw CLIError(message: "Сначала сохраните или отмените черновик маршрута этого агента.") }
            _ = try await self.bridge.call(["check", agent.id])
            self.notice = "Прокси для \(agent.name) отвечает по TCP/TLS. Авторизация и доступность API не проверялись."
        }
    }
    func diagnose() async {
        await action {
            let arguments = self.snapshot?.bypass?.diagnosticArguments ?? ["diagnose-guard"]
            let data = try await self.bridge.call(arguments)
            guard let result = try JSONSerialization.jsonObject(with: data) as? [String: Bool] else { throw CLIError(message: "Не удалось прочитать диагностику") }
            let access = result["directConnected"] == true ? "разрешён" : "запрещён"
            let sockets = result["unixConnected"].map { $0 ? "разрешены" : "запрещены" } ?? "не проверены"
            let listeners = result["unixListening"].map { $0 ? "разрешено" : "запрещено" } ?? "не проверено"
            self.diagnostics = "Порт AgentProxy доступен\nЛокальный TCP по IPv4 \(access)\nЛокальный TCP по IPv6 \(result["ipv6Tested"] == true ? access : "не проверен")\nПодключения к Unix-сокетам \(sockets)\nСоздание Unix-сокетов \(listeners)\nUDP заблокирован\nДочерний процесс наследует правила"
        }
    }
    func launch(_ agent: AgentConfig) async {
        await action {
            guard self.config.agents.first(where: { $0.id == agent.id }) == agent, !self.routeDrafts.isDirty(agent) else { throw CLIError(message: "Сначала сохраните или отмените черновик маршрута этого агента.") }
            try await self.discoverAgents()
            guard self.visibleAgents.contains(where: { $0.id == agent.id && $0.managed }) else { throw CLIError(message: "CLI недоступен или скрыт. Обновите список в настройке агентов.") }
            guard !agent.profileID.isEmpty else { throw CLIError(message: "Сначала выберите прокси-профиль") }
            guard agent.launchModeAvailable else { throw CLIError(message: "Выбранный режим защиты не подтверждён. Запуск заблокирован; режим автоматически не меняется.") }
            let directory = self.bridge.dataDirectory.appendingPathComponent("terminal", isDirectory: true)
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
            let script = directory.appendingPathComponent("\(agent.id).command")
            try self.bridge.terminalScript(agent: agent.id).write(to: script, atomically: true, encoding: .utf8)
            try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: script.path)
            let configuration = NSWorkspace.OpenConfiguration()
            configuration.activates = true
            try await NSWorkspace.shared.open([script], withApplicationAt: URL(fileURLWithPath: "/System/Applications/Utilities/Terminal.app"), configuration: configuration)
        }
    }
}
