using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

internal sealed record KernelPresentation(string Status, string? Primary, string? Notice, bool ShowIntegrity)
{
    public static KernelPresentation From(JsonObject? state)
    {
        string? installed = state?["installedVersion"]?.ToString();
        if(string.IsNullOrEmpty(installed)) installed=state?["state"]?.ToString()=="ready" ? state?["version"]?.ToString() : null;
        string available=state?["availableVersion"]?.ToString()??"", operation=state?["updateState"]?.ToString()??"";
        bool updating=operation is "checking" or "installing", can=state?["canInstall"]?.GetValue<bool>()==true;
        string status=state?["state"]?.ToString()=="invalid" ? "Ядро не прошло проверку целостности" : installed==null ? "Ядро не установлено" : operation=="checked"&&!string.IsNullOrEmpty(available)&&!can ? installed==available ? $"{installed} — установлена последняя совместимая версия" : $"Установлена версия {installed}. Более новой совместимой версии нет" : $"Установлена версия {installed}";
        string? primary=can&&!updating&&!string.IsNullOrEmpty(available) ? (installed==null?"Установить ":"Обновить до ")+available : null;
        string? notice=operation=="error" ? state?["updateMessage"]?.ToString() is {Length:>0} error ? error : "Не удалось проверить выпуски. Повторите попытку" : updating ? state?["updateMessage"]?.ToString() : null;
        return new(status,primary,notice,installed!=null&&state?["state"]?.ToString()=="ready");
    }
}
