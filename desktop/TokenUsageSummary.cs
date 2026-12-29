using System.Globalization;
using System.Numerics;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

// The same persisted, deduplicated rows as the Tokens page. Claude OTEL cache
// categories are exclusive of input. Reasoning and totals are never added again.
internal sealed record TokenUsageSummary(string Value, string Detail, string Exact)
{
    public static TokenUsageSummary From(JsonArray? rows)
    {
        BigInteger total = 0; bool known = false, partial = false;
        foreach (var row in rows ?? [])
        {
            bool Has(string field) => row?["available"]?.AsArray().Any(v => v?.ToString() == field) == true;
            var required = row?["agent"]?.ToString() == "claude" && row?["source"]?.ToString() == "claude-otel"
                ? new[] { "input", "output", "cached", "cacheWrite" } : new[] { "input", "output" };
            foreach (var field in required)
                if (Has(field)) { total += row!["counts"]![field]!.GetValue<long>(); known = true; }
                else partial = true;
        }
        var format = (NumberFormatInfo)CultureInfo.InvariantCulture.NumberFormat.Clone();
        format.NumberGroupSeparator = " ";
        int last = (int)(total % 100);
        string noun = last is >=11 and <=14 ? "токенов" : last%10==1 ? "токен" : last%10 is >=2 and <=4 ? "токена" : "токенов";
        return new(known ? Compact(total) : "Нет данных",
            !known ? "" : partial ? "Неполные данные" : "По сохранённым данным", known ? total.ToString("N0", format) + " " + noun : "Нет данных");
    }
    internal static string Compact(BigInteger total, CultureInfo? culture = null)
    {
        string[] suffixes = ["", "K", "M", "B", "T"];
        int unit = 0; BigInteger divisor = 1;
        while (total >= divisor * 1000 && unit < 4) { unit++; divisor *= 1000; }
        while (true) {
            int places = unit == 0 ? 0 : 3 - (total / divisor).ToString(CultureInfo.InvariantCulture).Length;
            BigInteger scale = BigInteger.Pow(10, Math.Max(0, places));
            BigInteger quantum = places < 0 ? divisor * BigInteger.Pow(10, -places) : divisor / scale;
            BigInteger rounded = (total + quantum / 2) / quantum * quantum;
            if (unit > 0 && unit < 4 && rounded >= divisor * 1000) { unit++; divisor *= 1000; continue; }
            var whole = BigInteger.DivRem(rounded, divisor, out var remainder);
            string fraction = places <= 0 ? "" : (remainder * scale / divisor).ToString().PadLeft(places, '0').TrimEnd('0');
            return whole.ToString(CultureInfo.InvariantCulture) + (fraction.Length == 0 ? "" : (culture ?? CultureInfo.GetCultureInfo("ru-RU")).NumberFormat.NumberDecimalSeparator + fraction) + suffixes[unit];
        }
    }

}
internal static class SingBoxRelease
{
    public const string Version = "1.14.12";
    public const string Url = "https://github.com/SagerNet/sing-box/releases/tag/v" + Version;
}
