using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

internal sealed class RouteDrafts
{
    readonly Dictionary<string, JsonObject> drafts = [];
    public JsonObject Value(JsonObject saved) => (JsonObject)(drafts.GetValueOrDefault(saved["id"]!.ToString()) ?? saved).DeepClone();
    public bool Dirty(JsonObject saved) => !JsonNode.DeepEquals(saved, Value(saved));
    public void Set(JsonObject draft) => drafts[draft["id"]!.ToString()] = (JsonObject)draft.DeepClone();
    public void Cancel(string id) => drafts.Remove(id);
    public static string Mode(string? mode) => mode switch { "api" => "Только API", "strict" => "Strict — запуск заблокирован", "guarded" => "Guarded — запуск заблокирован", _ => "Неизвестный режим — запуск заблокирован" };
    public static bool Blocks(string? mode) => mode != "api";
    public static string Profile(JsonObject config, string? id) => config["profiles"]?.AsArray().FirstOrDefault(p => p?["id"]?.ToString() == id)?["name"]?.ToString() ?? "Не выбран";
}
