import Foundation

/// A private Git repository with notes of the team, from `memory status`.
struct MemoryTeam: Codable, Identifiable, Equatable, Sendable {
    struct Rejected: Codable, Equatable, Hashable, Sendable {
        var file: String
        var reason: String
        /// The name comes from a repository: it must not reorder or hide the text around it.
        var name: String { memoryPlain(file) }
    }
    var name: String
    var url: String
    var branch: String
    var projects: [String]
    var visibility: String
    var notes: Int
    var synced: String?
    var syncing: Bool
    var rejected: [Rejected]
    var rejectedTotal: Int
    var error: String?
    var id: String { name }
}
func memoryPlain(_ text: String) -> String {
    String(String.UnicodeScalarView(text.unicodeScalars.map { scalar in
        switch scalar.properties.generalCategory {
        case .control, .format, .lineSeparator, .paragraphSeparator, .privateUse, .unassigned: "\u{FFFD}"
        default: scalar
        }
    }))
}

/// Answer of `memory publish` and `memory retract`.
struct MemoryDraft: Codable, Equatable, Sendable {
    struct Finding: Codable, Equatable, Hashable, Sendable {
        var level: String
        var kind: String
        var line: Int?
        var column: Int?
        var length: Int?
        var blocks: Bool { level != "warning" } // an unknown level stops as well
        var title: String {
            // The tail about a command is for the terminal.
            let text = kind.components(separatedBy: ": memory team allow")[0]
            return text.prefix(1).uppercased() + text.dropFirst()
        }
        var place: String? {
            guard let line, line > 0 else { return nil }
            guard let column, column > 0 else { return "строка \(line)" }
            return "строка \(line), знак \(column)"
        }
        /// What to do about a refusal.
        func advice(store: String) -> String? {
            guard blocks else { return nil }
            if kind.hasPrefix("проект не разрешён") { return "Добавьте проект в настройках памяти: там у хранилища \(store) есть блок «Разрешённые проекты»." }
            if kind.hasPrefix("репозиторий публичный") { return "Закройте репозиторий от посторонних или подключите другой." }
            if kind.contains("адреса Git") { return "Добавьте репозиторию проекта адрес (git remote) и сохраните заметку заново." }
            if kind.contains("user.name") { return "Исправьте user.name и user.email в настройках Git." }
            if kind.contains("64 КиБ") { return "Сохраните заметку короче и опубликуйте её." }
            if kind.hasPrefix("невидимый") { return "Сохраните заметку заново без этого символа и опубликуйте её." }
            return "Исправьте это место: сохраните заметку заново и опубликуйте новую. Если это настоящий ключ или пароль, не отправляйте его."
        }
    }
    var id: String
    var store: String
    var url: String
    var branch: String
    var visibility: String
    var path: String
    var file: String?
    var gitAuthor: String
    var findings: [Finding]
    var blocked: Bool
    var hash: String?
    var published: Bool
    var commit: String?
    var notice: String
    var pushURL: String? // where Git really sends it
    var redirect: String? { pushURL.flatMap { $0.isEmpty || $0 == url ? nil : $0 } }
    /// This very file in this very place. Not the hash: it changes with the rules, and the file may be the same.
    var attempt: [String] { [pushURL ?? url, branch, path, file ?? ""] }
    var warnings: [Finding] { findings.filter { !$0.blocks } }

    /// A line of the file with the places to look at. Columns count Unicode scalars, as in the core.
    struct Line: Identifiable, Equatable {
        struct Piece: Equatable { var text: String; var marked: Bool }
        let id: Int
        var pieces: [Piece]
        var findings: [Finding]
        var text: String { pieces.map(\.text).joined() }
        func excerpt(_ f: Finding) -> String? {
            guard let column = f.column, let length = f.length, column > 0, length > 0 else { return nil }
            return String(String.UnicodeScalarView(text.unicodeScalars.dropFirst(column - 1).prefix(length)))
        }
    }
    var lines: [Line] {
        guard let file else { return [] }
        var all = file.unicodeScalars.split(separator: "\n", omittingEmptySubsequences: false).map(Array.init)
        if all.last?.isEmpty == true { all.removeLast() }
        return all.enumerated().map { index, scalars in
            let found = findings.filter { $0.line == index + 1 }
            var marks = [Bool](repeating: false, count: scalars.count)
            for f in found {
                guard let column = f.column, column > 0 else { marks = marks.map { _ in true }; continue }
                for at in (column - 1)..<max(column - 1, min(scalars.count, column - 1 + (f.length ?? 0))) { marks[at] = true }
            }
            var pieces: [Line.Piece] = []
            for (scalar, marked) in zip(scalars, marks) {
                if pieces.last?.marked == marked { pieces[pieces.count - 1].text.unicodeScalars.append(scalar) } else { pieces.append(.init(text: String(scalar), marked: marked)) }
            }
            return Line(id: index + 1, pieces: pieces, findings: found)
        }
    }
}

/// One note on its way to a team store or out of it. Only the hash of the file on the screen is ever sent.
@MainActor final class MemoryPublication: ObservableObject, Identifiable {
    enum Phase { case loading, shown, sending, unknown, sent }
    enum Failure: Equatable {
        case stale, notSent, unknown
        /// Whatever is not surely a refusal may have been sent.
        init(_ message: String) {
            // First of all: the reason inside an unknown outcome may look like any other answer.
            if message.contains("неизвестно, ушла ли заметка") { self = .unknown }
            else if message.contains("файл, правила или результаты проверок изменились") || message.contains("посмотрите файл ещё раз") { self = .stale }
            else if ["заметка не отправлена", "хранилище занято", "в сессии агента отправка запрещена", "работает старое ядро", "командное хранилище"].contains(where: message.contains) { self = .notSent }
            else { self = .unknown }
        }
    }
    let note: MemoryNote
    let retract: Bool
    private let model: AppModel
    private var checks = 0
    @Published private(set) var store: String
    @Published private(set) var draft: MemoryDraft?
    @Published private(set) var phase = Phase.loading
    @Published private(set) var failure: String?
    /// The file differs from the one the person has already seen.
    @Published private(set) var changed = false
    /// What may have been sent earlier. Only an answer about the same file in the same place settles it.
    @Published private var doubts: Set<[String]> = []
    private var doubted = false
    @Published var accepted = false
    @Published var reviewed = false

    init(model: AppModel, note: MemoryNote, store: String, retract: Bool) {
        self.model = model; self.note = note; self.store = store; self.retract = retract
    }
    /// Nothing in the file forbids sending it. Otherwise there is no button at all.
    var sendable: Bool {
        guard phase != .loading, phase != .sent, let draft else { return false }
        return draft.hash?.isEmpty == false && !draft.blocked && !draft.findings.contains(where: \.blocks) && !draft.published
    }
    var canSend: Bool {
        guard phase == .shown || phase == .unknown, sendable, let draft else { return false }
        return (draft.warnings.isEmpty || accepted) && (!changed || reviewed)
    }
    var doubt: String? {
        guard !doubts.isEmpty else { return nil }
        if phase == .sent { return "Исход прошлой отправки неизвестен. \(retract ? "Прежняя отметка об удалении могла" : "Прежний файл мог") тоже уйти и остаться в истории Git." }
        return "Исход прошлой отправки неизвестен. " + (retract ? "Заметка могла уже пропасть из хранилища, а могла и остаться." : "Заметка могла уйти, а могла и не уйти.")
    }
    var changeText: String {
        let refused = !doubted && draft?.published != true
        return "Файл или результаты проверок изменились. \(refused ? "Прежний файл не отправлен. " : "")Ниже новый, посмотрите его заново."
    }
    private var command: [String] { ["memory", retract ? "retract" : "publish", note.id, "--store=" + store] }

    func choose(_ name: String) async {
        guard phase == .loading || phase == .shown, doubts.isEmpty, name != store else { return }
        store = name; draft = nil; changed = false
        await check()
    }
    /// Sends nothing.
    func check() async {
        guard phase == .loading || phase == .shown else { return }
        checks += 1
        let check = checks, old = draft
        phase = .loading; failure = nil
        do {
            let new = try JSONDecoder().decode(MemoryDraft.self, from: await model.bridge.call(command))
            guard check == checks else { return }
            if let old, old != new { changed = true }
            draft = new; accepted = false; reviewed = false
            if new.published { doubts.remove(new.attempt) }
        } catch {
            guard check == checks else { return }
            failure = Self.text(error)
        }
        phase = .shown
    }
    func send() async {
        guard canSend, let draft, let hash = draft.hash else { return }
        let repeated = phase == .unknown
        phase = .sending; failure = nil
        do {
            let data = try await model.bridge.call(command + ["--confirm=" + hash] + (draft.warnings.isEmpty ? [] : ["--accept-warnings"]))
            guard let sent = try? JSONDecoder().decode(MemoryDraft.self, from: data), sent.published else { doubt(draft); return }
            doubts.remove(sent.attempt)
            self.draft = sent; phase = .sent
            await model.loadMemory(); await model.loadMemoryNotes()
        } catch {
            switch Failure(error.localizedDescription) {
            case .stale:
                self.draft = nil; changed = true; accepted = false; reviewed = false; phase = .shown
                await check()
            // A failed repetition says nothing about the first attempt.
            case .notSent where repeated: failure = "Повтор не прошёл. " + Self.text(error); phase = .unknown
            case .notSent: failure = Self.text(error); phase = .shown
            case .unknown: failure = Self.text(error); doubt(draft)
            }
        }
    }
    private func doubt(_ draft: MemoryDraft) { doubts.insert(draft.attempt); doubted = true; phase = .unknown }
    private static func text(_ error: Error) -> String {
        var text = helperMessage(error.localizedDescription)
        // The sheet says this itself.
        for part in ["неизвестно, ушла ли заметка: ", ". Повторите ту же команду: второй копии не будет"] { text = text.replacingOccurrences(of: part, with: "") }
        if text.contains("заметка уже опубликована") { return "Эта заметка уже есть в хранилище. Чтобы изменить её, сохраните новую взамен и опубликуйте новую." }
        return memorySentence(text)
    }
}
func memorySentence(_ text: String) -> String { text.prefix(1).uppercased() + text.dropFirst() }

extension AppModel {
    var memoryTeamSupported: Bool { memorySupported && snapshot?.memoryTeamVersion == 1 }
    /// Publishing for a personal note, withdrawal for one of the team; nil without team stores.
    func memoryPublication(_ note: MemoryNote, store: String) -> MemoryPublication? {
        if memoryTeams.contains(where: { $0.name == store }) { return MemoryPublication(model: self, note: note, store: store, retract: true) }
        guard let team = memoryTeams.first(where: { $0.projects.contains(note.project) }) ?? memoryTeams.first else { return nil }
        return MemoryPublication(model: self, note: note, store: team.name, retract: false)
    }
    var memoryTeams: [MemoryTeam] { memoryTeamSupported ? memory.status?.teams ?? [] : [] }

    /// Git may work for minutes. The rest of the window stays usable, so this does not take `busy`.
    func workOnMemoryTeam(_ name: String, _ text: String, _ arguments: [String]) async throws {
        guard memory.work[name] == nil else { return }
        memory.work[name] = text
        defer { memory.work[name] = nil }
        do { try await changeMemory(["team"] + arguments) }
        catch { await loadMemory(); throw error }
    }
    func addMemoryTeam(name: String, url: String, branch: String) async throws {
        let name = name.trimmingCharacters(in: .whitespacesAndNewlines), url = url.trimmingCharacters(in: .whitespacesAndNewlines), branch = branch.trimmingCharacters(in: .whitespacesAndNewlines)
        try memoryArguments(name, url)
        try await workOnMemoryTeam(name, "Подключаем…", ["add", name, url] + (branch.isEmpty ? [] : ["--branch=" + branch]))
    }
    /// The reason of a failed synchronization stays in the section of the store.
    func syncMemoryTeam(_ name: String) async {
        do { try await workOnMemoryTeam(name, "Синхронизируем…", ["sync", name]) }
        catch { if let team = memoryTeams.first(where: { $0.name == name }), team.error == nil, !team.syncing { self.error = error.localizedDescription } }
    }
    func removeMemoryTeam(_ name: String) async {
        do { try await workOnMemoryTeam(name, "Отключаем…", ["remove", name]) } catch { self.error = error.localizedDescription }
    }
    func allowMemoryProject(_ address: String, team: String) async throws {
        let address = address.trimmingCharacters(in: .whitespacesAndNewlines)
        try memoryArguments(address)
        try await changeMemory(["team", "allow", team, address])
    }
    func changeMemoryWord(_ word: String, add: Bool) async throws {
        let word = word.trimmingCharacters(in: .whitespacesAndNewlines)
        try memoryArguments(word)
        try await changeMemory(["words", add ? "add" : "remove", word])
    }
    /// The CLI would read leading dashes as a flag.
    private func memoryArguments(_ values: String...) throws {
        guard !values.contains(where: { $0.isEmpty || $0.hasPrefix("-") }) else { throw CLIError(message: "Значение не может быть пустым или начинаться с дефиса") }
    }
}
