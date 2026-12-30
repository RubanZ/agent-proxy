import XCTest
@testable import AgentProxy

final class SessionPresentationTests: XCTestCase {
    func testActualSessionRouteAndLocalizedTime() {
        let session = Session(id: "fixture", agent: "codex", profile: "Прежний профиль", mode: "api", started: "2026-12-30T09:00:00Z", failures: 0)
        XCTAssertEqual(session.profile, "Прежний профиль")
        XCTAssertEqual(session.agentTitle, "Codex"); XCTAssertEqual(session.modeTitle, "Только API")
        let label = session.startedLabel(timeZone: TimeZone(secondsFromGMT: 5 * 3600)!)
        XCTAssertTrue(label.contains("30 дек.")); XCTAssertTrue(label.contains("14:00"))
        XCTAssertFalse(label.contains("T09:")); XCTAssertFalse(label.contains("Z"))
    }
    func testFractionalTimeUnknownTimeAndMode() {
        let session = Session(id: "fixture", agent: "claude", profile: "Работа", mode: "guarded", started: "2026-12-30T09:00:00.123Z", failures: 1)
        XCTAssertEqual(session.agentTitle, "Claude Code"); XCTAssertEqual(session.modeTitle, "Sandbox дерева процессов")
        XCTAssertTrue(session.startedLabel(timeZone: TimeZone(secondsFromGMT: 0)!).contains("09:00"))
        let unknown = Session(id: "x", agent: "x", profile: "Фактический", mode: "new-mode", started: "bad", failures: 0)
        XCTAssertEqual(unknown.modeTitle, "Режим неизвестен"); XCTAssertEqual(unknown.startedLabel(), "Время неизвестно")
    }
}
