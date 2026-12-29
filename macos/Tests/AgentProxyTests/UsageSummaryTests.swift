import XCTest
@testable import AgentProxy

final class UsageSummaryTests: XCTestCase {
    func row(_ input: Int64 = 1234567, _ output: Int64 = 123, fields: [String]? = ["input", "output"]) -> UsageRow {
        UsageRow(agent: "codex", model: "synthetic", source: "codex-exec", counts: TokenCounts(input: input, output: output, cached: 800, cacheWrite: 20, reasoning: 40), updated: "test", available: fields)
    }
    func testUsesSavedInputAndOutputWithoutAddingCacheOrReasoning() {
        let summary = TokenUsageSummary(rows: [row(), row(10, 20)])
        XCTAssertEqual(summary.value, "1,23M")
        XCTAssertEqual(summary.exact, "1 234 720 токенов")
        XCTAssertEqual(summary.detail, "По сохранённым данным")
    }
    func testEmptyAndEventsWithoutCountersAreNotZero() {
        for rows: [UsageRow] in [[], [row(fields: [])], [row(fields: nil)], [row(fields: ["cached"])]] {
            XCTAssertEqual(TokenUsageSummary(rows: rows).value, "Нет данных")
            XCTAssertEqual(TokenUsageSummary(rows: rows).detail, "")
        }
    }
    func testKnownZeroAndPartialCoverage() {
        XCTAssertEqual(TokenUsageSummary(rows: [row(0, 0)]).value, "0")
        let summary = TokenUsageSummary(rows: [row(7, 99, fields: ["input"]), row(fields: [])])
        XCTAssertEqual(summary.value, "7")
        XCTAssertEqual(summary.detail, "Неполные данные")
    }
    func testLargeValuesDoNotOverflow() {
        XCTAssertEqual(TokenUsageSummary(rows: [row(Int64.max, Int64.max)]).exact, "18 446 744 073 709 551 614 токенов")
    }
    func testCompactBoundariesAndLocale() {
        let pairs: [(Int64, String)] = [(0,"0"),(850,"850"),(999,"999"),(1000,"1K"),(1050,"1,05K"),(12500,"12,5K"),(999499,"999K"),(999500,"1M"),(1200000,"1,2M"),(3450000000,"3,45B"),(1691356902468,"1,69T")]
        for (raw, expected) in pairs { XCTAssertEqual(TokenUsageSummary.compact(Decimal(raw)), expected) }
        XCTAssertEqual(TokenUsageSummary.compact(12500, locale: Locale(identifier: "en_US")), "12.5K")
    }
    func testClaudeCacheIsExclusiveAndMustBeCountedOnce() {
        let row = UsageRow(agent: "claude", model: "synthetic", source: "claude-otel", counts: TokenCounts(input: 100, output: 20, cached: 1000, cacheWrite: 80, reasoning: 99), updated: "test", available: ["input", "output", "cached", "cacheWrite", "reasoning"])
        XCTAssertEqual(TokenUsageSummary(rows: [row]).exact, "1 200 токенов")
        XCTAssertEqual(TokenUsageSummary(rows: [row]).value, "1,2K")
    }
    func testOfficialReleaseIsPinned() {
        XCTAssertEqual(SingBoxRelease.url.absoluteString, "https://github.com/SagerNet/sing-box/releases/tag/v1.14.12")
    }
}
