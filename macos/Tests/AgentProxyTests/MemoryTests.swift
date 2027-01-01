import AppKit
import SwiftUI
import XCTest
@testable import AgentProxy

/// Synthetic helper instead of the CLI: records arguments and answers from files.
@MainActor final class MemoryTests: XCTestCase {
    private var folder: URL!
    private var model: AppModel!

    override func setUp() async throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("memory-\(UUID())")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let helper = folder.appendingPathComponent("helper")
        try #"""
        #!/bin/sh
        dir="$2"; shift 2
        printf '%s\n' "$*" >> "$dir/calls"
        if test -f "$dir/fail"; then /bin/cat "$dir/fail" >&2; exit 1; fi
        case "$2" in
          list|search) /bin/cat "$dir/notes.json";;
          show) /bin/cat "$dir/note.json";;
          remove) echo '{"ok":true}';;
          *) /bin/cat "$dir/status.json";;
        esac
        """#.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: folder))
        model.snapshot = Self.snapshot(version: 1)
        try write(Self.status(), "status.json")
        try write((0..<50).map { Self.note($0) }, "notes.json")
    }
    override func tearDown() async throws { try? FileManager.default.removeItem(at: folder) }

    static func snapshot(version: Int?) -> Snapshot {
        Snapshot(addonVersion: 1, memoryVersion: version, running: true, config: Configuration(agents: ["claude", "codex"].map { AgentConfig(id: $0, name: $0, profileID: "", executable: "", mode: "guarded") }),
                 sessions: [], usage: [], strictAvailable: false, protection: "test")
    }
    static func note(_ n: Int) -> MemoryNote {
        MemoryNote(id: "n\(n)", project: "git.example/demo/shop", title: "Повторная доставка вебхука \(n) создаёт второй заказ", text: "Платёжный сервис повторяет вебхук через 30 секунд.\nРешение: уникальный индекс по event_id.",
                   keywords: ["вебхук", "webhook"], agent: ["claude", "codex", "user", "claude-writer"][n % 4], created: "2026-12-30T10:00:00Z")
    }
    static func status(enabled: Bool = true, writer: MemoryWriter = MemoryWriter(agent: "", otherProviders: false)) -> MemoryStatus {
        MemoryStatus(enabled: enabled, stores: [
            MemoryStore(name: "personal", path: "/demo/a.sqlite", default: true, folders: [], notes: 120),
            MemoryStore(name: "work", path: "/demo/b.sqlite", default: false, folders: ["/demo/work"], notes: 2, writer: MemoryWriter(agent: "", otherProviders: false)),
        ], writer: writer, errors: [])
    }
    private func write<T: Encodable>(_ value: T, _ name: String) throws { try JSONEncoder().encode(value).write(to: folder.appendingPathComponent(name)) }
    private func calls() -> [String] {
        let text = (try? String(contentsOf: folder.appendingPathComponent("calls"), encoding: .utf8)) ?? ""
        try? FileManager.default.removeItem(at: folder.appendingPathComponent("calls"))
        return text.split(separator: "\n").map(String.init)
    }

    func testStoppedAndOldServicesAreLeftAlone() async {
        model.snapshot = Self.snapshot(version: nil)
        await model.loadMemory()
        XCTAssertFalse(model.memorySupported)
        model.snapshot = Self.snapshot(version: 1); model.snapshot?.running = false
        await model.loadMemory(); await model.loadMemoryNotes()
        XCTAssertEqual(calls(), [])
    }
    func testRealStatusIsRead() throws {
        let raw = #"{"enabled":true,"stores":[{"name":"personal","path":"/x","default":true,"folders":[],"notes":1,"bytes":4096,"writer":{"agent":"claude","model":"haiku","limit":3,"otherProviders":false}}],"writer":{"agent":"","otherProviders":false,"today":1,"waiting":0,"running":false,"recent":[{"time":"2026-12-31T15:49:45Z","store":"personal","agent":"codex","saved":0,"reason":"Codex: вход не выполнен"}]},"errors":[]}"#
        let status = try JSONDecoder().decode(MemoryStatus.self, from: Data(raw.utf8))
        XCTAssertEqual(status.stores[0].writer?.limit, 3)
        XCTAssertEqual(status.writer.recent?.first?.result, "Codex: вход не выполнен")
        XCTAssertEqual(MemoryWriterEvent(time: "", store: "", agent: "codex", saved: 0, reason: "нет согласия: memory writer on --sessions all").result, "Нет согласия")
    }
    func testNotesArePagedSearchedAndRemoved() async throws {
        await model.loadMemory(); await model.loadMemoryNotes()
        XCTAssertEqual(calls(), ["memory status", "memory list --store=personal --limit=50 --offset=0"])
        XCTAssertTrue(model.memory.more)
        try write([Self.note(49), Self.note(50)], "notes.json") // the last one again: a new note has shifted the page
        await model.loadMemoryNotes(more: true)
        XCTAssertEqual(calls(), ["memory list --store=personal --limit=50 --offset=50"])
        XCTAssertEqual(model.memory.notes?.count, 51)
        XCTAssertFalse(model.memory.more)
        model.memory.query = " --force вебхука "
        await model.loadMemoryNotes()
        XCTAssertEqual(calls(), ["memory search force вебхука --store=personal --limit=50"])
        XCTAssertEqual(model.memory.notes?.count, 2)
        try await model.removeMemoryNote("n49", store: "personal")
        XCTAssertEqual(calls().first, "memory remove n49 --store=personal")
        try Data("null".utf8).write(to: folder.appendingPathComponent("notes.json"))
        await model.loadMemoryNotes()
        XCTAssertEqual(model.memory.notes, [])
    }
    func testMissingStoreFallsBackToTheDefaultOne() async {
        await model.loadMemory()
        model.chooseMemoryStore("work")
        XCTAssertEqual(model.memory.shown?.name, "work")
        model.memory.status?.stores.removeLast()
        XCTAssertEqual(model.memory.shown?.name, "personal")
    }
    func testChangesShowTheAnswerAndFailuresKeepTheState() async throws {
        await model.loadMemory()
        try write(Self.status(enabled: false), "status.json")
        await model.setMemoryEnabled(false)
        XCTAssertEqual(model.memory.status?.enabled, false)
        try "AgentProxy Dev: хранилище с таким именем уже есть\n".write(to: folder.appendingPathComponent("fail"), atomically: true, encoding: .utf8)
        await model.action { try await self.model.changeMemory(["store", "add", "work"]) }
        XCTAssertEqual(model.error, "хранилище с таким именем уже есть")
        XCTAssertEqual(model.memory.status?.stores.count, 2)
    }
    /// The core refuses to remove a store that still has folders.
    func testRemovedStoreReleasesItsFoldersFirst() async throws {
        try await model.removeMemoryStore(Self.status().stores[1])
        XCTAssertEqual(calls(), ["memory folder unbind /demo/work", "memory store remove work --force"])
    }
    func testWriterCommands() {
        var draft = MemoryWriterDraft(MemoryWriter(agent: "", otherProviders: false))
        XCTAssertEqual(draft.arguments(store: nil), ["writer", "off"])
        draft.agent = "claude"; draft.model = " haiku "; draft.limit = 5
        XCTAssertEqual(draft.arguments(store: nil), ["writer", "on", "--agent=claude", "--sessions=own", "--limit=5", "--model=haiku"])
        draft.all = true; draft.model = ""
        XCTAssertEqual(draft.arguments(store: "work"), ["writer", "on", "--agent=claude", "--sessions=all", "--limit=5", "--store=work"])
        draft.limit = 0
        XCTAssertFalse(draft.valid)
        XCTAssertEqual(MemoryWriterDraft(nil).arguments(store: "work"), ["writer", "reset", "--store=work"])
    }
    func testConsentIsAskedWheneverMoreConversationsLeave() {
        let off = MemoryWriter(agent: "", otherProviders: false), own = MemoryWriter(agent: "claude", otherProviders: false)
        func draft(_ agent: String, all: Bool = false) -> MemoryWriterDraft { var d = MemoryWriterDraft(off); d.agent = agent; d.all = all; return d }
        XCTAssertTrue(draft("claude").needsConsent(from: off, common: off))
        XCTAssertFalse(draft("claude").needsConsent(from: own, common: own))
        XCTAssertTrue(draft("claude", all: true).needsConsent(from: own, common: own))
        XCTAssertTrue(draft("codex").needsConsent(from: own, common: own))
        XCTAssertFalse(draft("").needsConsent(from: own, common: own))
        // A store leaves its own «off» for common settings that send conversations.
        XCTAssertTrue(MemoryWriterDraft(nil).needsConsent(from: off, common: own))
        XCTAssertFalse(MemoryWriterDraft(nil).needsConsent(from: off, common: off))
        XCTAssertFalse(draft("claude").needsConsent(from: nil, common: own))
    }

    func testEveryScreenDrawsInBothThemes() async throws {
        NSApplication.shared.setActivationPolicy(.prohibited)
        var on = Self.status(writer: MemoryWriter(agent: "claude", model: "haiku", limit: 30, otherProviders: false, today: 4, waiting: 1, running: true, recent: [
            MemoryWriterEvent(time: "2026-12-30T10:00:00Z", store: "personal", agent: "claude", saved: 2),
            MemoryWriterEvent(time: "2026-12-30T09:00:00Z", store: "work", agent: "codex", saved: 0, reason: "нет согласия отправлять переписку другому провайдеру: memory writer on --sessions all")]))
        on.errors = [AddonFailure(time: "2026-12-30T10:00:00Z", message: "файл хранилища повреждён, AgentProxy его не меняет: /demo/b.sqlite")]
        on.stores[1].error = "файл хранилища повреждён"
        let window = NSSize(width: 1120, height: 780), content = AnyView(ContentView())
        func screen(_ name: String, _ view: AnyView, size: NSSize, ends: Bool = false, _ prepare: () throws -> Void) async throws {
            for theme in [NSAppearance.Name.aqua, .darkAqua] {
                model.snapshot = Self.snapshot(version: 1); model.memory = MemoryState(); model.memory.status = on; model.memory.notes = (0..<12).map { Self.note($0) }
                model.selection = "memory"
                try write(on, "status.json"); try write(model.memory.notes, "notes.json"); try write(Self.note(1), "note.json")
                try prepare()
                let suffix = theme == .aqua ? "-light" : "-dark"
                try await draw("memory-" + name + suffix, AnyView(view.environmentObject(model)), size, theme, end: ends ? "memory-" + name + "-end" + suffix : nil)
            }
        }
        try await screen("notes", content, size: window) {}
        try await screen("notes-narrow", content, size: NSSize(width: 920, height: 650)) {}
        try await screen("no-notes", content, size: window) { model.memory.notes = []; try write([MemoryNote](), "notes.json") }
        try await screen("settings", AnyView(MemorySettings()), size: NSSize(width: 860, height: 1500)) {}
        try await screen("off", content, size: window) { let off = MemoryStatus(enabled: false, stores: [], writer: MemoryWriter(agent: "", otherProviders: false), errors: []); model.memory.status = off; try write(off, "status.json") }
        try await screen("note", AnyView(MemoryNoteSheet(note: Self.note(1), store: "personal")), size: NSSize(width: 560, height: 480)) {}
        try await screen("consent", AnyView(MemoryWriterSheet(store: nil, saved: MemoryWriter(agent: "", otherProviders: false), common: on.writer, agent: "claude")), size: NSSize(width: 560, height: 640)) {}
        try await screen("old-service", content, size: window) { model.snapshot = Self.snapshot(version: nil) }
    }
}
