import Foundation

/// `memory status`, `list`, `search` and `show`, as the core prints them.
struct MemoryWriter: Codable, Equatable, Sendable {
    var agent: String // "" — notes are written by the working agent
    var model: String?
    var limit: Int?
    var otherProviders: Bool
    // Only in the common settings.
    var today: Int?
    var waiting: Int?
    var running: Bool?
    var recent: [MemoryWriterEvent]?
}
struct MemoryWriterEvent: Codable, Equatable, Hashable, Sendable {
    var time: String
    var store: String
    var agent: String
    var saved: Int
    var reason: String?
    var result: String {
        // The hint about the command is for the terminal; here the same choice is in the settings.
        guard let reason = reason?.components(separatedBy: ": memory writer")[0], !reason.isEmpty else { return saved == 0 ? "Сохранять было нечего" : "Сохранено заметок: \(saved)" }
        return saved == 0 ? reason.prefix(1).uppercased() + reason.dropFirst() : "Сохранено заметок: \(saved). Остальные отклонены: \(reason)"
    }
}
struct MemoryStore: Codable, Identifiable, Equatable, Sendable {
    var name: String
    var path: String
    var `default`: Bool
    var folders: [String]
    var notes: Int
    var error: String?
    var writer: MemoryWriter?
    var id: String { name }
}
struct MemoryStatus: Codable, Equatable, Sendable {
    var enabled: Bool
    var stores: [MemoryStore]
    var error: String?
    var writer: MemoryWriter
    var errors: [AddonFailure]
    // Absent in the answers of an older service.
    var teams: [MemoryTeam]?
    var words: [String]?
}
struct MemoryNote: Codable, Identifiable, Equatable, Hashable, Sendable {
    var id: String
    var project: String
    var title: String
    var text: String?
    var keywords: [String]?
    var agent: String
    var created: String
    var author: String? // who published it, only in a team store
    var store: String?
    var byline: String {
        if let author, !author.isEmpty { return agent == "user" ? author : "\(author) · \(writer)" }
        return writer
    }
    private var writer: String {
        switch agent {
        case "user": "Вы"
        case "claude-writer": "Отдельный агент, Claude Code"
        case "codex-writer": "Отдельный агент, Codex"
        default: addonAgents([agent])
        }
    }
    var date: String { memoryDate(created) }
}
func memoryDate(_ text: String) -> String { AddonFailure(time: text, message: "").date }

/// Edited settings of the separate agent, common or of one store.
struct MemoryWriterDraft: Equatable {
    static let common = "common"
    var agent = ""
    var model = ""
    var limit = 30
    var all = false
    init(_ saved: MemoryWriter?) {
        guard let saved else { agent = Self.common; return }
        agent = saved.agent; model = saved.model ?? ""; limit = saved.limit ?? 30; all = saved.otherProviders
    }
    var separate: Bool { addonAgentIDs.contains(agent) }
    var valid: Bool { !separate || (1...1000).contains(limit) }
    func effective(_ common: MemoryWriter) -> MemoryWriterDraft { agent == Self.common ? MemoryWriterDraft(common) : self }
    /// New conversations would leave the computer, so the person agrees once more.
    func needsConsent(from saved: MemoryWriter?, common: MemoryWriter) -> Bool {
        let new = effective(common), old = MemoryWriterDraft(saved).effective(common)
        return new.separate && (new.agent != old.agent || new.all && !old.all)
    }
    func arguments(store: String?) -> [String] {
        let store = store.map { ["--store=" + $0] } ?? []
        if agent == Self.common { return ["writer", "reset"] + store }
        guard separate else { return ["writer", "off"] + store }
        let model = model.trimmingCharacters(in: .whitespacesAndNewlines)
        return ["writer", "on", "--agent=" + agent, "--sessions=" + (all ? "all" : "own"), "--limit=\(limit)"] + (model.isEmpty ? [] : ["--model=" + model]) + store
    }
}
func memoryProvider(_ agent: String) -> String { agent == "claude" ? "Anthropic" : "OpenAI" }

/// What the list of notes shows: a personal store or one of the team.
struct MemorySource: Equatable, Identifiable {
    var name: String
    var notes: Int
    var error: String?
    var team = false
    var id: String { name }
}
struct MemoryState: Equatable {
    static let page = 50
    var work: [String: String] = [:] // long operations of team stores
    var status: MemoryStatus?
    var failure: String?
    var store: String?
    var query = ""
    var notes: [MemoryNote]?
    var notesFailure: String?
    var more = false
    /// The chosen store, or the default one when it is gone.
    var shown: MemorySource? { sources.first { $0.name == store } ?? sources.first { $0.name == status?.stores.first(where: \.default)?.name } ?? sources.first }
    var sources: [MemorySource] {
        (status?.stores ?? []).map { MemorySource(name: $0.name, notes: $0.notes, error: $0.error) } + (status?.teams ?? []).map { MemorySource(name: $0.name, notes: $0.notes, team: true) }
    }
    /// Leading dashes would be read as a flag and mean nothing for the search.
    var words: String { String(query.trimmingCharacters(in: .whitespacesAndNewlines).drop { $0 == "-" }) }
}

extension AppModel {
    var memorySupported: Bool { snapshot?.memoryVersion == 1 }

    /// Never called for a stopped service: the CLI would start it.
    func loadMemory() async {
        guard running, memorySupported else { return }
        memoryLoads += 1
        let load = memoryLoads
        do {
            let status = try await memoryStatus(["status"])
            if load == memoryLoads { showMemory(status) }
        } catch {
            if load == memoryLoads, !Task.isCancelled, memory.failure != error.localizedDescription { memory.failure = error.localizedDescription }
        }
    }
    private func showMemory(_ answer: MemoryStatus) {
        var status = answer
        if !memoryTeamSupported { status.teams = nil; status.words = nil }
        if memory.status != status { memory.status = status }
        if memory.failure != nil { memory.failure = nil }
    }
    private func memoryCall(_ arguments: [String]) async throws -> Data {
        do { return try await bridge.call(["memory"] + arguments) }
        catch { throw CLIError(message: helperMessage(error.localizedDescription)) }
    }
    private func memoryStatus(_ arguments: [String]) async throws -> MemoryStatus {
        try JSONDecoder().decode(MemoryStatus.self, from: await memoryCall(arguments))
    }
    /// Commands that change settings answer with the new state.
    func changeMemory(_ arguments: [String]) async throws {
        memoryLoads += 1 // an older answer must not replace this one
        let status = try await memoryStatus(arguments)
        memoryLoads += 1 // neither may one asked during a long command
        showMemory(status)
    }
    func setMemoryEnabled(_ on: Bool) async { await action { try await self.changeMemory([on ? "enable" : "disable"]) } }
    func saveMemoryWriter(_ draft: MemoryWriterDraft, store: String?) async throws {
        guard draft.valid else { throw CLIError(message: "Лимит запусков в день — от 1 до 1000") }
        try await changeMemory(draft.arguments(store: store))
    }
    /// The core refuses while folders are bound; without a binding they use the default store.
    func removeMemoryStore(_ store: MemoryStore) async throws {
        for folder in store.folders { try await changeMemory(["folder", "unbind", folder]) }
        try await changeMemory(["store", "remove", store.name, "--force"])
    }
    /// Keeps what is already on the screen; `more` adds a page.
    func loadMemoryNotes(more: Bool = false) async {
        guard running, memorySupported, let store = memory.shown?.name else { return }
        memoryNoteLoads += 1
        let load = memoryNoteLoads, words = memory.words, shown = more ? memory.notes?.count ?? 0 : 0
        let limit = more ? MemoryState.page : min(500, max(MemoryState.page, memory.notes?.count ?? 0))
        do {
            let arguments = words.isEmpty ? ["list", "--store=" + store, "--limit=\(limit)", "--offset=\(shown)"] : ["search", words, "--store=" + store, "--limit=\(MemoryState.page)"]
            let found = try JSONDecoder().decode([MemoryNote]?.self, from: await memoryCall(arguments)) ?? []
            guard load == memoryNoteLoads, !Task.isCancelled else { return }
            let known = Set((more ? memory.notes ?? [] : []).map(\.id)) // a new note shifts the pages
            let notes = (more ? memory.notes ?? [] : []) + found.filter { !known.contains($0.id) }
            if memory.notes != notes { memory.notes = notes }
            memory.more = words.isEmpty && found.count == limit
            memory.notesFailure = nil
        } catch {
            if load == memoryNoteLoads, !Task.isCancelled { memory.notesFailure = error.localizedDescription }
        }
    }
    func chooseMemoryStore(_ name: String) { memory.store = name; memory.notes = nil; memory.more = false }
    func openMemoryNote(_ id: String, store: String) async throws -> MemoryNote {
        try JSONDecoder().decode(MemoryNote.self, from: await memoryCall(["show", id, "--store=" + store]))
    }
    func removeMemoryNote(_ id: String, store: String) async throws {
        _ = try await memoryCall(["remove", id, "--store=" + store])
        memory.notes?.removeAll { $0.id == id }
        await loadMemory()
        await loadMemoryNotes()
    }
}
