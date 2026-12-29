using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

internal static class TokenUsageSummaryTests
{
    public static void Run()
    {
        JsonObject Row(long input = 1234567, long output = 123, string[]? fields = null) => new() {
            ["counts"] = new JsonObject { ["input"] = input, ["output"] = output, ["cached"] = 800, ["cacheWrite"] = 20, ["reasoning"] = 40 },
            ["available"] = new JsonArray((fields ?? ["input", "output"]).Select(f => (JsonNode?)JsonValue.Create(f)).ToArray()) };
        void Equal(string expected, string actual) { if (expected != actual) throw new InvalidOperationException($"Token summary: expected {expected}, got {actual}"); }
        Equal("1,23M", TokenUsageSummary.From(new JsonArray(Row(), Row(10, 20))).Value);
        Equal("Нет данных", TokenUsageSummary.From(null).Value);
        Equal("", TokenUsageSummary.From(null).Detail);
        Equal("По сохранённым данным", TokenUsageSummary.From(new JsonArray(Row())).Detail);
        Equal("Нет данных", TokenUsageSummary.From(new JsonArray()).Value);
        Equal("Нет данных", TokenUsageSummary.From(new JsonArray(Row(fields: []))).Value);
        var legacy = Row(); legacy.Remove("available");
        Equal("Нет данных", TokenUsageSummary.From(new JsonArray(legacy)).Value);
        Equal("Нет данных", TokenUsageSummary.From(new JsonArray(Row(fields: ["cached"]))).Value);
        Equal("0", TokenUsageSummary.From(new JsonArray(Row(0, 0))).Value);
        var partial = TokenUsageSummary.From(new JsonArray(Row(7, 99, ["input"]), Row(fields: [])));
        Equal("7", partial.Value);
        if (partial.Detail != "Неполные данные") throw new InvalidOperationException("Missing partial coverage");
        Equal("18 446 744 073 709 551 614 токенов", TokenUsageSummary.From(new JsonArray(Row(long.MaxValue, long.MaxValue))).Exact);
        foreach (var (raw, expected) in new (long, string)[] { (0,"0"),(850,"850"),(999,"999"),(1000,"1K"),(1050,"1,05K"),(12500,"12,5K"),(999499,"999K"),(999500,"1M"),(1200000,"1,2M"),(3450000000,"3,45B"),(1691356902468,"1,69T") }) Equal(expected, TokenUsageSummary.Compact(raw));
        Equal("12.5K", TokenUsageSummary.Compact(12500, System.Globalization.CultureInfo.GetCultureInfo("en-US")));
        var claude = Row(100,20,["input","output","cached","cacheWrite"]); claude["agent"]="claude";claude["source"]="claude-otel";claude["counts"]!["cached"]=1000L;claude["counts"]!["cacheWrite"]=80L;
        Equal("1 200 токенов", TokenUsageSummary.From(new JsonArray(claude)).Exact);
        Equal("https://github.com/SagerNet/sing-box/releases/tag/v1.14.12", SingBoxRelease.Url);
    }
}
