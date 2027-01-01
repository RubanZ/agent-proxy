import AppKit
import SwiftUI
import XCTest
@testable import AgentProxy

/// Synthetic helper instead of the CLI: no Git, no network, no service.
@MainActor final class MemoryTeamTests: XCTestCase {
    private var folder: URL!
    private var model: AppModel!

    override func setUp() async throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent("memory-team-\(UUID())")
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        let helper = folder.appendingPathComponent("helper")
        try #"""
        #!/bin/sh
        dir="$2"; shift 2
        printf '%s\n' "$*" >> "$dir/calls"
        step="$2"; case "$*" in *--confirm=*) step=confirm;; esac
        if test -f "$dir/slow-$step"; then /bin/sleep 0.4; fi
        if test -f "$dir/fail-$step"; then /bin/cat "$dir/fail-$step" >&2; exit 1; fi
        case "$step" in
          confirm) /bin/cat "$dir/sent.json";;
          publish|retract) /bin/cat "$dir/draft.json";;
          list|search) /bin/cat "$dir/notes.json";;
          show) /bin/cat "$dir/note.json";;
          *) /bin/cat "$dir/status.json";;
        esac
        """#.write(to: helper, atomically: true, encoding: .utf8)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: helper.path)
        model = AppModel(bridge: CLIBridge(executable: helper, dataDirectory: folder))
        model.snapshot = Self.snapshot()
        model.memory.status = Self.status()
        try write(Self.status(), "status.json")
        try write([Self.teamNote], "notes.json"); try write(Self.teamNote, "note.json")
        try write(Self.draft(), "draft.json"); try write(Self.sent(), "sent.json")
    }
    override func tearDown() async throws { try? FileManager.default.removeItem(at: folder) }

    static func snapshot(team: Int? = 1) -> Snapshot { var s = MemoryTests.snapshot(version: 1); s.memoryTeamVersion = team; return s }
    static let file = "---\nid: n1\nproject: git.example.org/demo/shop\nauthor: Demo Person\n---\n\n# Повторный вебхук создаёт второй заказ\n\n👍 Пишите на shop@example.org, если заказ задвоился.\nРешение: уникальный индекс по event_id.\n"
    static let mail = MemoryDraft.Finding(level: "warning", kind: "почта", line: 9, column: 13, length: 16)
    static let access = MemoryDraft.Finding(level: "warning", kind: "не удалось проверить, что репозиторий закрыт от посторонних")
    static func draft(hash: String? = "aaa", findings: [MemoryDraft.Finding] = [mail], file: String? = file, retract: Bool = false) -> MemoryDraft {
        MemoryDraft(id: "n1", store: "team", url: "git@git.example.org:demo/notes.git", branch: "main", visibility: "private", path: "notes/n1.md", file: file, gitAuthor: file == nil ? "" : "Demo Person <demo@example.org>",
                    findings: findings, blocked: hash == nil, hash: hash, published: false,
                    notice: retract ? "Заметка пропадёт из поиска коллег после синхронизации, но останется в истории Git и в их копиях. Если в ней был ключ или пароль, отзовите его." : "Файл увидят все, у кого есть доступ к репозиторию. Убрать его бесследно нельзя: он останется в истории Git и в копиях коллег. Проверка находит не все секреты.")
    }
    static func sent() -> MemoryDraft { var d = draft(); d.published = true; d.commit = "0123456789abcdef0123456789abcdef01234567"; return d }
    static var teamNote: MemoryNote { var n = MemoryTests.note(1); n.author = "Demo Person"; n.store = "team"; return n }
    static func team(_ name: String = "team") -> MemoryTeam {
        MemoryTeam(name: name, url: "git@git.example.org:demo/notes.git", branch: "main", projects: ["git.example/demo/shop", "git.example.org/demo/site"], visibility: "private", notes: 14, synced: "2026-12-30T10:00:00Z", syncing: false,
                   rejected: [.init(file: "notes/a\u{202E}b.md", reason: "файл больше 64 КиБ")], rejectedTotal: 1)
    }
    static func status() -> MemoryStatus { var s = MemoryTests.status(); s.teams = [team()]; s.words = ["Ромашка"]; return s }
    private func write<T: Encodable>(_ value: T, _ name: String) throws { try JSONEncoder().encode(value).write(to: folder.appendingPathComponent(name)) }
    private func put(_ text: String, _ name: String) throws { try Data(text.utf8).write(to: folder.appendingPathComponent(name)) }
    private func drop(_ name: String) throws { try FileManager.default.removeItem(at: folder.appendingPathComponent(name)) }
    private func calls() -> [String] {
        let text = (try? String(contentsOf: folder.appendingPathComponent("calls"), encoding: .utf8)) ?? ""
        try? FileManager.default.removeItem(at: folder.appendingPathComponent("calls"))
        return text.split(separator: "\n").map(String.init)
    }
    private func confirmations() -> [String] { calls().filter { $0.contains("--confirm=") } }
    private func publication(retract: Bool = false) async -> MemoryPublication {
        let p = MemoryPublication(model: model, note: MemoryTests.note(1), store: "team", retract: retract)
        await p.check()
        return p
    }

    // MARK: Stores
    func testOldServiceShowsNothingOfTheTeam() async throws {
        model.snapshot = Self.snapshot(team: nil); model.memory = MemoryState()
        await model.loadMemory()
        XCTAssertEqual(model.memory.status?.stores.count, 2)
        XCTAssertEqual(model.memoryTeams, [])
        XCTAssertEqual(model.memory.sources.map(\.name), ["personal", "work"])
        XCTAssertNil(model.memory.status?.words)
        XCTAssertNil(model.memoryPublication(MemoryTests.note(1), store: "personal"))
        let old = try JSONDecoder().decode(MemoryStatus.self, from: Data(#"{"enabled":true,"stores":[],"writer":{"agent":"","otherProviders":false},"errors":[]}"#.utf8))
        XCTAssertNil(old.teams)
    }
    func testTeamCommands() async throws {
        try await model.addMemoryTeam(name: " team ", url: " git@git.example.org:demo/notes.git ", branch: "")
        try await model.addMemoryTeam(name: "team", url: "u", branch: "notes")
        await model.syncMemoryTeam("team")
        try await model.allowMemoryProject(" git@git.example.org:demo/shop.git ", team: "team")
        try await model.changeMemoryWord(" Ромашка ", add: true)
        try await model.changeMemoryWord("Ромашка", add: false)
        await model.removeMemoryTeam("team")
        XCTAssertEqual(calls(), ["memory team add team git@git.example.org:demo/notes.git", "memory team add team u --branch=notes", "memory team sync team",
                                 "memory team allow team git@git.example.org:demo/shop.git", "memory words add Ромашка", "memory words remove Ромашка", "memory team remove team"])
        for bad in ["--force", " ", "-x"] { do { try await model.changeMemoryWord(bad, add: true); XCTFail(bad) } catch {} }
        XCTAssertEqual(calls(), [])
        XCTAssertGreaterThan(model.bridge.limit(for: ["memory", "team", "add"]), 240)
        XCTAssertGreaterThan(model.bridge.limit(for: ["memory", "publish", "n1"]), 240)
        XCTAssertEqual(model.bridge.limit(for: ["memory", "list"]), 15)
    }
    func testLongWorkLeavesTheWindowUsableAndRunsOnce() async throws {
        try put("", "slow-team")
        let first = Task { await model.syncMemoryTeam("team") }
        while model.memory.work["team"] == nil { await Task.yield() }
        XCTAssertFalse(model.busy)
        await model.syncMemoryTeam("team")
        await first.value
        XCTAssertNil(model.memory.work["team"])
        XCTAssertEqual(calls().filter { $0.hasPrefix("memory team sync") }.count, 1)
    }
    /// An answer requested before the end of a long command must not bring the removed store back.
    func testLateStatusDoesNotUndoALongCommand() async throws {
        try put("", "slow-team"); try put("", "slow-status")
        var gone = Self.status(); gone.teams = []
        let removal = Task { await model.removeMemoryTeam("team") }
        while model.memory.work["team"] == nil { await Task.yield() }
        try await Task.sleep(for: .milliseconds(250))
        let poll = Task { await model.loadMemory() }
        try await Task.sleep(for: .milliseconds(50))
        try write(gone, "status.json")
        await removal.value
        XCTAssertEqual(model.memoryTeams, [])
        try write(Self.status(), "status.json")
        await poll.value
        XCTAssertEqual(model.memoryTeams, [])
    }
    func testSyncFailureIsShownOnceInTheSection() async throws {
        try put("AgentProxy Dev: git: нет доступа\n", "fail-team")
        var broken = Self.status(); broken.teams?[0].error = "нет доступа"
        try write(broken, "status.json")
        await model.syncMemoryTeam("team")
        XCTAssertNil(model.error)
        XCTAssertEqual(model.memoryTeams.first?.error, "нет доступа")
        try write(Self.status(), "status.json")
        await model.syncMemoryTeam("team")
        XCTAssertEqual(model.error, "git: нет доступа")
    }
    func testTeamNotesKeepTheirAuthorAndAreNotPersonal() async throws {
        model.chooseMemoryStore("team")
        await model.loadMemoryNotes()
        XCTAssertEqual(calls(), ["memory list --store=team --limit=50 --offset=0"])
        XCTAssertEqual(model.memory.shown?.team, true)
        XCTAssertEqual(model.memory.notes?.first?.byline, "Demo Person · Codex")
        var own = Self.teamNote; own.agent = "user"
        XCTAssertEqual(own.byline, "Demo Person")
        XCTAssertEqual(model.memoryPublication(Self.teamNote, store: "team")?.retract, true)
        XCTAssertEqual(model.memoryPublication(MemoryTests.note(1), store: "personal")?.retract, false)
        XCTAssertEqual(Self.team().rejected[0].name, "notes/a\u{FFFD}b.md")
    }

    // MARK: Publication
    func testPlacesAreCountedInScalars() {
        let line = Self.draft().lines[8]
        XCTAssertEqual(line.id, 9)
        XCTAssertEqual(line.excerpt(Self.mail), "shop@example.org")
        XCTAssertEqual(line.pieces.filter(\.marked).map(\.text), ["shop@example.org"])
        XCTAssertEqual(line.text, "👍 Пишите на shop@example.org, если заказ задвоился.")
        XCTAssertEqual(Self.draft().lines.count, 10)
        let whole = Self.draft(findings: [.init(level: "block", kind: "x", line: 3)]).lines[2]
        XCTAssertEqual(whole.pieces.map(\.marked), [true])
        let outside = Self.draft(findings: [.init(level: "warning", kind: "x", line: 3, column: 900, length: 5)]).lines[2]
        XCTAssertEqual(outside.pieces.map(\.marked), [false])
    }
    /// Settings of Git may replace the address, so the person sees where the file really goes.
    func testRealAddressIsShownWhenGitReplacesIt() {
        var d = Self.draft()
        XCTAssertNil(d.redirect)
        d.pushURL = d.url
        XCTAssertNil(d.redirect)
        d.pushURL = "ssh://git@git.example.org/demo/notes.git"
        XCTAssertEqual(d.redirect, "ssh://git@git.example.org/demo/notes.git")
        XCTAssertEqual(MemoryPublication.Failure("заметка не отправлена: хранилище с этим именем подключили заново, посмотрите файл ещё раз"), .stale)
    }
    func testWarningsNeedTheirOwnConsent() async {
        let p = await publication()
        XCTAssertEqual(calls(), ["memory publish n1 --store=team"])
        XCTAssertFalse(p.accepted); XCTAssertTrue(p.sendable); XCTAssertFalse(p.canSend)
        await p.send()
        XCTAssertEqual(calls(), [])
        p.accepted = true
        await p.send()
        XCTAssertEqual(confirmations(), ["memory publish n1 --store=team --confirm=aaa --accept-warnings"])
        XCTAssertEqual(p.phase, .sent)
        XCTAssertEqual(p.draft?.commit, Self.sent().commit)
    }
    func testCleanFileIsSentWithoutAcceptingWarnings() async throws {
        try write(Self.draft(findings: []), "draft.json")
        let p = await publication(retract: true)
        await p.send()
        XCTAssertEqual(confirmations(), ["memory retract n1 --store=team --confirm=aaa"])
    }
    func testBlockedFileCannotBeSent() async throws {
        let block = MemoryDraft.Finding(level: "block", kind: "проект не разрешён для этого хранилища: memory team allow", line: 3)
        // The second one is inconsistent: a hash must not outweigh a block.
        for draft in [Self.draft(hash: nil, findings: [block]), Self.draft(hash: "aaa", findings: [block]), Self.draft(hash: "aaa", findings: [.init(level: "new", kind: "x")])] {
            try write(draft, "draft.json")
            let p = await publication(); p.accepted = true; p.reviewed = true
            XCTAssertFalse(p.sendable)
            await p.send()
            XCTAssertEqual(confirmations(), [])
        }
        XCTAssertEqual(block.title, "Проект не разрешён для этого хранилища")
        XCTAssertEqual(block.advice(store: "team")?.contains("Разрешённые проекты"), true)
    }
    func testStaleFileIsShownAgainAndNeedsAnotherReview() async throws {
        let p = await publication(); p.accepted = true
        try put("AgentProxy Dev: заметка не отправлена: файл, правила или результаты проверок изменились. Посмотрите новый файл и подтвердите его хеш\n", "fail-confirm")
        try write(Self.draft(hash: "bbb"), "draft.json")
        await p.send()
        XCTAssertEqual(confirmations().count, 1) // the new hash did not go by itself
        XCTAssertEqual(p.draft?.hash, "bbb"); XCTAssertEqual(p.phase, .shown); XCTAssertTrue(p.changed)
        XCTAssertNil(p.doubt); XCTAssertTrue(p.changeText.contains("Прежний файл не отправлен"))
        XCTAssertFalse(p.accepted); XCTAssertFalse(p.reviewed)
        p.accepted = true
        XCTAssertFalse(p.canSend)
        try drop("fail-confirm")
        p.reviewed = true
        await p.send()
        XCTAssertEqual(confirmations(), ["memory publish n1 --store=team --confirm=bbb --accept-warnings"])
    }
    func testAnotherCheckThatFindsChangesAsksForAReview() async throws {
        let p = await publication()
        await p.check()
        XCTAssertFalse(p.changed)
        try write(Self.draft(hash: "ccc"), "draft.json")
        p.accepted = true
        await p.check()
        XCTAssertTrue(p.changed); XCTAssertFalse(p.accepted)
    }
    func testUnknownOutcomeRepeatsTheSameCommand() async throws {
        let p = await publication(); p.accepted = true
        try put("AgentProxy Dev: неизвестно, ушла ли заметка: ядро не ответило. Повторите ту же команду: второй копии не будет\n", "fail-confirm")
        try write(Self.draft(hash: "bbb"), "draft.json")
        await p.send()
        XCTAssertEqual(p.phase, .unknown); XCTAssertEqual(p.draft?.hash, "aaa"); XCTAssertEqual(p.failure, "Ядро не ответило")
        // The repetition has not reached the repository, the first attempt still may have.
        try put("AgentProxy Dev: заметка не отправлена: git: нет сети\n", "fail-confirm")
        await p.send()
        XCTAssertEqual(p.phase, .unknown)
        try drop("fail-confirm")
        await p.send()
        XCTAssertEqual(Set(confirmations()), ["memory publish n1 --store=team --confirm=aaa --accept-warnings"])
        XCTAssertEqual(p.phase, .sent)
    }
    private static let stale = "AgentProxy Dev: заметка не отправлена: файл, правила или результаты проверок изменились. Посмотрите новый файл и подтвердите его хеш\n"
    private static let lost = "AgentProxy Dev: неизвестно, ушла ли заметка: git: нет сети. Повторите ту же команду: второй копии не будет\n"
    /// The core puts the reason inside, and the reason may look like another outcome.
    func testExplicitUnknownIsStrongerThanTheReasonInside() async throws {
        for reason in ["хранилище с этим именем подключили заново, посмотрите файл ещё раз", "файл, правила или результаты проверок изменились", "заметка не отправлена"] {
            let message = "неизвестно, ушла ли заметка: \(reason). Повторите ту же команду: второй копии не будет"
            XCTAssertEqual(MemoryPublication.Failure(message), .unknown, reason)
            try put(message, "fail-confirm")
            let p = await publication(); p.accepted = true
            await p.send()
            XCTAssertEqual(p.phase, .unknown); XCTAssertEqual(p.draft?.hash, "aaa"); XCTAssertFalse(p.changed); XCTAssertNotNil(p.doubt)
        }
    }
    func testChangedFileAfterUnknownOutcomeKeepsTheDoubt() async throws {
        // The hash changes with the rules as well, so only the text tells whether this is the same file.
        for (retract, another) in [(false, false), (false, true), (true, false), (true, true)] {
            var second = Self.draft(hash: "bbb", file: another ? Self.file + "\nAnother line\n" : Self.file)
            try write(Self.draft(), "draft.json")
            let p = await publication(retract: retract); p.accepted = true
            XCTAssertNil(p.doubt)
            try put(Self.lost, "fail-confirm")
            await p.send()
            try put(Self.stale, "fail-confirm"); try write(second, "draft.json")
            await p.send()
            XCTAssertEqual(p.phase, .shown); XCTAssertEqual(p.draft?.hash, "bbb"); XCTAssertTrue(p.changed)
            XCTAssertEqual(p.doubt?.contains("неизвестен"), true)
            XCTAssertEqual(p.changeText.contains("не отправлен"), false)
            p.accepted = true
            XCTAssertFalse(p.canSend)
            await p.choose("other")
            XCTAssertEqual(p.store, "team")
            // Neither another check nor a refusal of the new file tells what happened to the first one.
            await p.check()
            XCTAssertNotNil(p.doubt); XCTAssertFalse(p.reviewed)
            p.accepted = true; p.reviewed = true
            try put("AgentProxy Dev: хранилище занято другой операцией, повторите позже\n", "fail-confirm")
            await p.send()
            XCTAssertEqual(p.phase, .shown); XCTAssertNotNil(p.doubt)
            second.published = true; try write(second, "sent.json")
            try drop("fail-confirm"); _ = calls()
            await p.send()
            XCTAssertEqual(confirmations(), ["memory \(retract ? "retract" : "publish") n1 --store=team --confirm=bbb --accept-warnings"])
            XCTAssertEqual(p.phase, .sent); XCTAssertEqual(p.doubt != nil, another)
        }
    }
    /// From the review: F1 may stay in the history whatever happens to F2.
    func testReviewNewFileCannotSettleUnknownOldFile() async throws {
        let p = await publication(); p.accepted = true
        try put(Self.lost, "fail-confirm")
        await p.send()
        var second = Self.draft(hash: "bbb", file: Self.file + "\nA different reviewed file\n")
        try put(Self.stale, "fail-confirm"); try write(second, "draft.json")
        await p.send()
        XCTAssertNotNil(p.doubt)
        p.accepted = true; p.reviewed = true
        try drop("fail-confirm")
        second.published = true; second.commit = String(repeating: "b", count: 40)
        try write(second, "sent.json")
        await p.send()
        XCTAssertEqual(p.phase, .sent)
        XCTAssertNotNil(p.doubt, "Success of different F2 does not settle the unknown F1")
    }
    /// The store was connected again under the same name: its answers say nothing about the first repository.
    func testAnotherRepositoryDoesNotSettleTheDoubt() async throws {
        let p = await publication(); p.accepted = true
        try put(Self.lost, "fail-confirm")
        await p.send()
        var other = Self.draft(hash: "bbb"); other.url = "git@git.example.org:demo/other.git"
        try put(Self.stale, "fail-confirm"); try write(other, "draft.json")
        await p.send()
        p.accepted = true; p.reviewed = true
        try drop("fail-confirm"); other.published = true; try write(other, "sent.json")
        await p.send()
        XCTAssertEqual(p.phase, .sent); XCTAssertNotNil(p.doubt)
    }
    func testFileFoundInTheRepositorySettlesTheDoubt() async throws {
        let p = await publication(); p.accepted = true
        try put(Self.lost, "fail-confirm")
        await p.send()
        var there = Self.draft(hash: "bbb"); there.published = true
        try put(Self.stale, "fail-confirm"); try write(there, "draft.json")
        await p.send()
        XCTAssertNil(p.doubt); XCTAssertFalse(p.sendable)
        XCTAssertFalse(p.changeText.contains("не отправлен"))
        // Removed by a colleague since: the earlier file had been sent all the same.
        try write(Self.draft(hash: "ccc"), "draft.json")
        await p.check()
        XCTAssertFalse(p.changeText.contains("не отправлен"))
    }
    func testAnotherFileFoundInTheRepositoryKeepsTheDoubt() async throws {
        let p = await publication(); p.accepted = true
        try put(Self.lost, "fail-confirm")
        await p.send()
        var there = Self.draft(hash: "bbb", file: Self.file + "\nAnother line\n"); there.published = true
        try put(Self.stale, "fail-confirm"); try write(there, "draft.json")
        await p.send()
        XCTAssertNotNil(p.doubt); XCTAssertFalse(p.sendable)
    }
    func testUnreadableAnswerAndUnfamiliarErrorAreUnknown() async throws {
        try put("{", "sent.json")
        let p = await publication(); p.accepted = true
        await p.send()
        XCTAssertEqual(p.phase, .unknown)
        XCTAssertEqual(MemoryPublication.Failure("AgentProxy не ответил вовремя"), .unknown)
        XCTAssertEqual(MemoryPublication.Failure("хранилище занято другой операцией, повторите позже"), .notSent)
    }
    func testRefusalInsideAnAgentSessionIsShownAndNotBypassed() async throws {
        let p = await publication(); p.accepted = true
        try put("AgentProxy Dev: в сессии агента отправка запрещена: посмотрите файл и подтвердите его сами в обычном терминале\n", "fail-confirm")
        await p.send()
        XCTAssertEqual(p.phase, .shown)
        XCTAssertEqual(p.failure?.hasPrefix("В сессии агента отправка запрещена"), true)
        XCTAssertEqual(confirmations().count, 1)
    }
    func testDoubleClickSendsOnce() async throws {
        try put("", "slow-confirm")
        let p = await publication(); p.accepted = true
        async let first: Void = p.send()
        async let second: Void = p.send()
        _ = await (first, second)
        XCTAssertEqual(confirmations().count, 1)
        await p.send()
        XCTAssertEqual(confirmations(), [])
    }

    // MARK: Screens
    func testEveryTeamScreenDrawsInBothThemes() async throws {
        NSApplication.shared.setActivationPolicy(.prohibited)
        let window = NSSize(width: 1120, height: 780), sheet = NSSize(width: 720, height: 640), form = NSSize(width: 860, height: 1900)
        let stale = "заметка не отправлена: файл, правила или результаты проверок изменились", lost = "неизвестно, ушла ли заметка: ядро не ответило. Повторите ту же команду: второй копии не будет"
        @MainActor func screen(_ name: String, _ size: NSSize, end: Bool = false, _ view: @MainActor () async throws -> AnyView) async throws {
            for theme in [NSAppearance.Name.aqua, .darkAqua] {
                for file in ["fail-confirm", "fail-publish"] { try? drop(file) }
                var unchecked = Self.draft(findings: [Self.mail, Self.access]); unchecked.visibility = "unknown"; unchecked.pushURL = "ssh://git@git.example.org/demo/notes.git"
                try write(unchecked, "draft.json"); try write(Self.sent(), "sent.json"); try write(Self.status(), "status.json"); try write([Self.teamNote], "notes.json"); try write(Self.teamNote, "note.json")
                model.snapshot = Self.snapshot(); model.memory = MemoryState(); model.memory.status = Self.status(); model.selection = "memory"; model.error = nil
                let suffix = theme == .aqua ? "-light" : "-dark", view = try await view()
                try await draw("memory-team-" + name + suffix, AnyView(view.environmentObject(model)), size, theme, end: end ? "memory-team-" + name + "-end" + suffix : nil)
            }
        }
        @MainActor func publication(_ draft: MemoryDraft? = nil, retract: Bool = false, _ act: @MainActor (MemoryPublication) async throws -> Void = { _ in }) async throws -> AnyView {
            if let draft { try write(draft, "draft.json") }
            let p = await self.publication(retract: retract)
            try await act(p)
            return AnyView(MemoryPublicationSheet(publication: p))
        }
        try await screen("settings", form) { AnyView(MemorySettings()) }
        try await screen("settings-empty", form) {
            var s = Self.status(); s.teams![0].projects = []; s.teams![0].visibility = "unknown"; s.teams![0].error = "git: нет доступа к репозиторию"; s.teams![0].synced = nil; s.teams![0].rejected = []; s.teams![0].notes = 0; s.words = []
            self.model.memory.status = s; try self.write(s, "status.json"); return AnyView(MemorySettings())
        }
        try await screen("rejected", NSSize(width: 860, height: 800)) { AnyView(Form { MemoryTeamSection(team: Self.team(), rejectedShown: true) }.formStyle(.grouped)) }
        try await screen("connect", NSSize(width: 560, height: 420)) { AnyView(MemoryTeamSheet()) }
        try await screen("connecting", NSSize(width: 560, height: 420)) { self.model.memory.work["team"] = "Подключаем…"; return AnyView(MemoryTeamSheet(name: "team", url: "git@git.example.org:demo/notes.git")) }
        try await screen("connect-failed", NSSize(width: 560, height: 420)) { AnyView(MemoryTeamSheet(name: "team", url: "git@git.example.org:demo/notes.git", failure: "репозиторий публичный: его видят все. Закройте его или подключите другой")) }
        try await screen("publish", sheet, end: true) { try await publication() }
        try await screen("blocked", sheet, end: true) { try await publication(Self.draft(hash: nil, findings: [.init(level: "block", kind: "проект не разрешён для этого хранилища: memory team allow", line: 3), Self.mail])) }
        try await screen("secret", sheet) { try await publication(Self.draft(hash: nil, findings: [.init(level: "block", kind: "ключ GitHub", line: 9, column: 4, length: 40)], file: nil)) }
        try await screen("stale", sheet, end: true) { try await publication { p in p.accepted = true; try self.put(stale, "fail-confirm"); try self.write(Self.draft(hash: "bbb"), "draft.json"); await p.send() } }
        try await screen("unknown", sheet, end: true) { try await publication { p in p.accepted = true; try self.put(lost, "fail-confirm"); await p.send() } }
        for retract in [false, true] {
            try await screen(retract ? "retract-unknown-then-stale" : "unknown-then-stale", sheet, end: true) { try await publication(retract: retract) { p in
                p.accepted = true; try self.put(lost, "fail-confirm"); await p.send()
                try self.put(stale, "fail-confirm"); try self.write(Self.draft(hash: "bbb"), "draft.json"); await p.send()
            } }
        }
        for retract in [false, true] {
            try await screen(retract ? "retract-sent-with-doubt" : "sent-with-doubt", sheet) { try await publication(retract: retract) { p in
                p.accepted = true; try self.put(lost, "fail-confirm"); await p.send()
                var second = Self.draft(hash: "bbb", file: Self.file + "\nAnother line\n")
                try self.put(stale, "fail-confirm"); try self.write(second, "draft.json"); await p.send()
                second.published = true; second.commit = Self.sent().commit; try self.write(second, "sent.json"); try self.drop("fail-confirm")
                p.accepted = true; p.reviewed = true; await p.send()
                XCTAssertEqual(p.phase, .sent)
            } }
        }
        let replaced = "настройки Git (insteadOf) ведут вместо адреса хранилища в другой репозиторий: ssh://git@very-long-internal-host.git.example.org:2222/department/platform/demo-team-notes.git. Уберите эту замену или подключите хранилище прямо по этому адресу"
        try await screen("replaced-connect", NSSize(width: 560, height: 420)) { AnyView(MemoryTeamSheet(name: "team", url: "https://git.example.org/demo/notes.git", failure: memorySentence(replaced))) }
        try await screen("replaced-sync", NSSize(width: 860, height: 800)) { var t = Self.team(); t.error = replaced; return AnyView(Form { MemoryTeamSection(team: t) }.formStyle(.grouped)) }
        try await screen("replaced-publish", sheet) { try self.put("AgentProxy Dev: " + replaced, "fail-publish"); return try await publication() }
        try await screen("replaced-banner", window) { self.model.error = replaced; return AnyView(ContentView()) }
        try await screen("sent", sheet) { try await publication { p in p.accepted = true; await p.send() } }
        try await screen("retract", sheet) { try await publication(Self.draft(findings: [], file: "---\nid: n1\ndeleted: 2027-01-01\nauthor: Demo Person\n---\n", retract: true), retract: true) }
        try await screen("notes", window) { self.model.memory.store = "team"; self.model.memory.notes = [Self.teamNote]; return AnyView(ContentView()) }
        try await screen("note", NSSize(width: 560, height: 480)) { AnyView(MemoryNoteSheet(note: Self.teamNote, store: "team")) }
        try await screen("personal-note", NSSize(width: 560, height: 480)) { try self.write(MemoryTests.note(1), "note.json"); return AnyView(MemoryNoteSheet(note: MemoryTests.note(1), store: "personal")) }
        try await screen("old-service", form) { self.model.snapshot = Self.snapshot(team: nil); self.model.memory.status = MemoryTests.status(); return AnyView(MemorySettings()) }
    }
}
