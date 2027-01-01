import Foundation

/// One hook, MCP server or skill, described by the core.
struct AddonComponent: Codable, Equatable, Hashable, Sendable {
    var kind: String
    var title: String
    var detail: String?
    var agents: [String]
    var unpinned: Bool?
    var fact: String
    var kindTitle: String { switch kind { case "hook": "Хук"; case "mcp": "Сервер MCP"; case "skill": "Навык"; default: "" } }
}
struct AddonKey: Codable, Equatable, Hashable, Sendable {
    var name: String
    var description: String?
    var required: Bool
    var secret: Bool
}
struct AddonFailure: Codable, Equatable, Hashable, Sendable {
    var time: String
    var message: String
    var date: String {
        (try? Date(time, strategy: .iso8601)).map { $0.formatted(.dateTime.day().month().hour().minute().locale(Locale(identifier: "ru_RU"))) } ?? time
    }
}
/// `addon list`. Key values never reach the interface, only the names of the keys that are set.
struct Addon: Codable, Identifiable, Equatable, Sendable {
    struct Spec: Codable, Equatable, Sendable {
        var name: String
        var version: String?
        var description: String?
        var license: String?
        var keys: [AddonKey]?
        var warnings: [String]?
    }
    var id: String
    var url: String
    var ref: String?
    var path: String?
    var commit: String
    var digest: String
    var enabled: Bool
    var agents: [String]
    var projects: [String]?
    var keysSet: [String]?
    var missingKeys: [String]?
    var errors: [AddonFailure]?
    var duplicates: [String]?
    var components: [AddonComponent]
    var spec: Spec

    var name: String { spec.name }
    /// Keys of the current version, then the ones left from an earlier version.
    var keys: [AddonKey] {
        let known = spec.keys ?? []
        return known + (keysSet ?? []).filter { name in !known.contains { $0.name == name } }
            .map { AddonKey(name: $0, description: "Этой версии ключ не нужен", required: false, secret: true) }
    }
    func isSet(_ key: AddonKey) -> Bool { keysSet?.contains(key.name) == true }
    var scope: String {
        let count = projects?.count ?? 0
        return addonAgents(agents) + " · " + (count == 0 ? "все проекты" : "выбранных папок: \(count)")
    }
    var shortState: String { needsAttention ? "требует внимания" : enabled ? "включено" : "выключено" }
    var needsAttention: Bool { !(errors ?? []).isEmpty || enabled && !problems.isEmpty }
    /// What happened and what to do about it. Hook and server failures are listed separately.
    var problems: [AddonProblem] {
        (missingKeys ?? []).map {
            AddonProblem(title: "Не задан ключ \($0)", advice: "Без него часть дополнения не заработает. Задайте ключ ниже, в разделе «Ключи».")
        } + (duplicates ?? []).map {
            let agent = addonAgents([$0])
            return AddonProblem(title: "Такой же плагин уже установлен в \(agent)", advice: "\(enabled ? "Его хуки и серверы MCP запускаются дважды" : "Если включить дополнение, его хуки и серверы MCP запустятся дважды"). Оставьте что-то одно: выключите дополнение для \(agent) здесь или отключите плагин в самом \(agent).")
        }
    }
}
struct AddonProblem: Equatable, Hashable { let title: String; let advice: String }

/// `addon install` and `addon update`: downloaded, shown, not installed.
struct AddonPreview: Codable, Equatable, Sendable {
    var id: String
    var url: String
    var ref: String?
    var path: String?
    var commit: String
    var digest: String
    var version: String?
    var description: String?
    var license: String?
    var components: [AddonComponent]
    var keys: [AddonKey]?
    var warnings: [String]?
    var previousCommit: String?
    var added: [String]?
    var removed: [String]?
    var files: [String]?
    var risk: String
    var isUpdate: Bool { previousCommit != nil }
    func commandsChanged(from installed: Addon?) -> Bool {
        guard let installed else { return !(added ?? []).isEmpty || !(removed ?? []).isEmpty }
        return installed.components != components
    }
    var becomes: [AddonComponent] { Self.pick(added, from: components) }
    func was(_ installed: Addon?) -> [AddonComponent] { Self.pick(removed, from: installed?.components ?? []) }
    /// A line without a structured match is still shown as the core wrote it.
    private static func pick(_ facts: [String]?, from components: [AddonComponent]) -> [AddonComponent] {
        (facts ?? []).map { fact in components.first { $0.fact == fact } ?? AddonComponent(kind: "", title: fact, agents: [], fact: fact) }
    }
}
struct AddonDraft: Equatable { var url = ""; var ref = ""; var path = "" }
enum AddonsState: Equatable { case unknown, ready, failed(String) }

let addonAgentIDs = ["claude", "codex"]
func addonAgents(_ ids: [String]) -> String {
    ids.map { switch $0 { case "claude": "Claude Code"; case "codex": "Codex"; default: $0 } }.joined(separator: ", ")
}

extension AppModel {
    /// A service from an older build has no field at all.
    var addonsSupported: Bool { snapshot?.addonVersion == 1 }

    func openAddons() { addonOpen = nil; selection = "addons" }
    func openAddon(_ id: String) { addonOpen = id; selection = "addons" }

    /// Never called for a stopped service: the CLI would start it.
    func loadAddons() async {
        guard running, addonsSupported else { return }
        addonLoads += 1
        let load = addonLoads
        do {
            let list = try JSONDecoder().decode([Addon].self, from: try await addonCall(["list"]))
            guard load == addonLoads else { return }
            if list != addons { addons = list }
            if addonsState != .ready { addonsState = .ready }
        } catch {
            guard load == addonLoads, !Task.isCancelled else { return }
            let failed = AddonsState.failed(error.localizedDescription)
            if addonsState != failed { addonsState = failed }
        }
    }
    @discardableResult
    private func addonCall(_ arguments: [String], input: String? = nil) async throws -> Data {
        do { return try await bridge.call(["addon"] + arguments, input: input.map { Data($0.utf8) }) }
        catch { throw CLIError(message: addonMessage(error.localizedDescription)) }
    }
    private func addonChange(_ arguments: [String], input: String? = nil) async throws {
        try await addonCall(arguments, input: input)
        await loadAddons()
    }
    /// The address goes through stdin: a pasted one may contain a token.
    func previewAddon(_ draft: AddonDraft) async throws -> AddonPreview {
        func clean(_ value: String) -> String { value.trimmingCharacters(in: .whitespacesAndNewlines) }
        var arguments = ["install", "-"]
        if !clean(draft.ref).isEmpty { arguments.append("--ref=" + clean(draft.ref)) }
        if !clean(draft.path).isEmpty { arguments.append("--path=" + clean(draft.path)) }
        return try JSONDecoder().decode(AddonPreview.self, from: await addonCall(arguments, input: clean(draft.url)))
    }
    func previewAddonUpdate(_ id: String, ref: String) async throws -> AddonPreview {
        let ref = ref.trimmingCharacters(in: .whitespacesAndNewlines)
        return try JSONDecoder().decode(AddonPreview.self, from: await addonCall(["update", id] + (ref.isEmpty ? [] : ["--ref=" + ref])))
    }
    /// The digest pins what was on the screen; the core refuses anything else.
    func confirmAddon(_ preview: AddonPreview) async throws {
        try await addonChange(["confirm", preview.id, preview.digest])
        notice = preview.isUpdate ? "Дополнение \(preview.id) обновлено для новых запусков. Открытые сессии доработают со своей версией."
            : "Дополнение \(preview.id) установлено и выключено. Задайте ключи, выберите агентов и включите его."
    }
    func discardAddon(_ preview: AddonPreview) async throws { try await addonCall(["discard", preview.id]) }
    /// An empty list means «all» for the core, so an empty choice must not get there.
    func enableAddon(_ id: String, agents: [String], projects: [String]?) async throws {
        guard !agents.isEmpty else { throw CLIError(message: "Выберите хотя бы одного агента") }
        guard projects?.isEmpty != true else { throw CLIError(message: "Отметьте хотя бы одну папку или выберите «Все проекты»") }
        try await addonChange(["enable", id, "--agent=" + agents.joined(separator: ",")] + (projects ?? []).map { "--project=" + $0 })
    }
    func disableAddon(_ id: String) async throws { try await addonChange(["disable", id]) }
    func setAddonEnabled(_ addon: Addon, _ enabled: Bool) async {
        await action {
            if enabled { try await self.enableAddon(addon.id, agents: addon.agents, projects: addon.projects?.isEmpty == false ? addon.projects : nil) }
            else { try await self.disableAddon(addon.id) }
        }
    }
    func removeAddon(_ id: String) async throws {
        try await addonChange(["remove", id])
        if addonOpen == id { addonOpen = nil }
        notice = "Дополнение \(id) удалено вместе с ключами и данными"
    }
    func setAddonKey(_ id: String, _ key: String, value: String) async throws { try await addonChange(["key", "set", id, key], input: value) }
    func deleteAddonKey(_ id: String, _ key: String) async throws { try await addonChange(["key", "delete", id, key]) }
}

/// Drops the program name and explains Git failures, keeping the original text.
func helperMessage(_ text: String) -> String {
    var text = text
    if let name = text.range(of: #"^AgentProxy[^:\n]*: "#, options: .regularExpression) { text.removeSubrange(name) }
    return text
}
func addonMessage(_ text: String) -> String {
    let text = helperMessage(text)
    guard text.hasPrefix("git: ") else { return text }
    return "Git не смог скачать дополнение. Проверьте адрес, версию, сеть и доступ к репозиторию.\n" + text
}
