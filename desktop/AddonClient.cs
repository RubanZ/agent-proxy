using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

/// The existing CLI is the only authority for downloads, consent and key storage.
internal sealed class AddonClient(Func<string[], string?, Task<string>> call)
{
    public AddonClient(CoreBridge core) : this(core.Call) { }
    async Task<JsonNode> Request(string[] args, string? input = null)
    {
        var result = await call(["addon", .. args], input);
        // discard/remove/key succeed without stdout in the existing CLI contract.
        if (string.IsNullOrWhiteSpace(result) && args[0] is "discard" or "remove" or "key") return new JsonObject();
        return JsonNode.Parse(result) ?? throw new InvalidOperationException("Пустой ответ дополнений");
    }
    public async Task<JsonArray> List() => (await Request(["list"])) as JsonArray ?? throw new InvalidOperationException("Неверный список дополнений");
    public async Task<JsonObject> Preview(string url, string reference, string path) => (await Request(
        ["install", "-", .. Option("ref", reference), .. Option("path", path)], url.Trim())).AsObject();
    public async Task<JsonObject> Update(string id, string reference) => (await Request(["update", id, .. Option("ref", reference)])).AsObject();
    static string[] Option(string name, string value) => string.IsNullOrWhiteSpace(value) ? [] : [$"--{name}={value.Trim()}"];
    public async Task Confirm(JsonObject preview, bool consent)
    {
        if (!consent) throw new InvalidOperationException("Подтвердите просмотр состава и рисков этой версии.");
        await Request(["confirm", preview["id"]!.ToString(), preview["digest"]!.ToString()]);
    }
    public async Task Enable(string id, IEnumerable<string> agents, IEnumerable<string>? projects)
    {
        var selected = agents.ToArray(); var folders = projects?.ToArray();
        if (selected.Length == 0 || selected.Any(a => a is not ("claude" or "codex"))) throw new InvalidOperationException("Выберите Claude Code и/или Codex.");
        if (folders is { Length: 0 }) throw new InvalidOperationException("Отметьте папку или выберите «Все проекты».");
        await Request(["enable", id, "--agent=" + string.Join(',', selected), .. (folders ?? []).Select(p => "--project=" + p)]);
    }
    public async Task Disable(string id) => await Request(["disable", id]);
    public async Task Remove(string id) => await Request(["remove", id]);
    public async Task Discard(string id) => await Request(["discard", id]);
    public async Task SetKey(string id, string name, string value) => await Request(["key", "set", id, name], value);
    public async Task DeleteKey(string id, string name) => await Request(["key", "delete", id, name]);
    public static string AgentName(string id) => id switch { "claude" => "Claude Code", "codex" => "Codex", "agy" => "Antigravity", _ => id };
    public static string[] Strings(JsonNode? node) => node is JsonArray a ? a.Select(n => n!.ToString()).ToArray() : [];
    public static string Version(JsonObject addon) => addon["version"]?.ToString() ?? addon["spec"]?["version"]?.ToString() ?? "не указана";
}
