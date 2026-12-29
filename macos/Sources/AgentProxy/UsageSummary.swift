import Foundation

// Persisted, deduplicated counters. Claude OTEL cache categories are exclusive
// of input; other sources use input + output without re-adding subcounts.
struct TokenUsageSummary {
    let value: String
    let detail: String
    let exact: String

    init(rows: [UsageRow]) {
        var total = Decimal.zero
        var known = false
        var partial = false
        for row in rows {
            let fields = row.available ?? []
            let counts = ["input": row.counts.input, "output": row.counts.output, "cached": row.counts.cached, "cacheWrite": row.counts.cacheWrite]
            let required = row.agent == "claude" && row.source == "claude-otel" ? ["input", "output", "cached", "cacheWrite"] : ["input", "output"]
            for field in required {
                if fields.contains(field) { total += Decimal(counts[field]!); known = true }
                else { partial = true }
            }
        }
        let formatter = NumberFormatter()
        formatter.locale = Locale(identifier: "ru_RU")
        formatter.numberStyle = .decimal
        formatter.usesGroupingSeparator = true
        formatter.groupingSeparator = " "
        formatter.groupingSize = 3
        formatter.maximumFractionDigits = 0
        var hundreds = total / 100
        var whole = Decimal.zero; NSDecimalRound(&whole, &hundreds, 0, .down)
        let last = NSDecimalNumber(decimal: total - whole * 100).intValue
        let noun = (11...14).contains(last) ? "токенов" : last % 10 == 1 ? "токен" : (2...4).contains(last % 10) ? "токена" : "токенов"
        exact = known ? formatter.string(from: NSDecimalNumber(decimal: total))! + " " + noun : "Нет данных"
        value = known ? Self.compact(total) : "Нет данных"
        detail = !known ? "" : partial ? "Неполные данные" : "По сохранённым данным"
    }
    static func compact(_ total: Decimal, locale: Locale = Locale(identifier: "ru_RU")) -> String {
        let suffixes = ["", "K", "M", "B", "T"]
        var unit = 0
        var divisor = Decimal(1)
        while total >= divisor * 1000 && unit < 4 { unit += 1; divisor *= 1000 }
        var rounded = total
        while true {
            var scaled = total / divisor
            var places = 0
            if unit > 0 { places = 2; var magnitude = scaled; while magnitude >= 10 { places -= 1; magnitude /= 10 } }
            NSDecimalRound(&rounded, &scaled, places, .plain)
            if rounded >= 1000 && unit > 0 && unit < 4 { unit += 1; divisor *= 1000; continue }
            let formatter = NumberFormatter()
            formatter.locale = locale; formatter.numberStyle = .decimal
            formatter.usesGroupingSeparator = false; formatter.maximumFractionDigits = max(places, 0)
            return formatter.string(from: NSDecimalNumber(decimal: rounded))! + suffixes[unit]
        }
    }

}

enum SingBoxRelease {
    static let version = "1.14.12"
    static let url = URL(string: "https://github.com/SagerNet/sing-box/releases/tag/v\(version)")!
}
