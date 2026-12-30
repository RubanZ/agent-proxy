using Avalonia;
using Avalonia.Controls;
using Avalonia.Layout;
using Avalonia.Media;
using Avalonia.Platform.Storage;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

/// Retained across navigation so source, consent and scope drafts cannot disappear on refresh.
internal sealed class AddonsPanel : UserControl
{
    readonly AddonClient client;
    readonly CoreBridge core;
    readonly StackPanel body = new() { Spacing = 14 };
    readonly TextBlock message = T("");
    readonly TextBlock progress = T("");
    readonly TextBox url = Input("Адрес Git"), reference = Input("Ветка, тег или коммит"), path = Input("Каталог в репозитории");
    JsonArray installed = [];
    JsonObject? preview;
    string? open;
    bool busy, loaded, running, supported;
    internal bool IsWorking => busy;
    public AddonsPanel(CoreBridge core)
    {
        this.core = core; client = new(core);
        Content = new StackPanel { Spacing = 12, Children = { progress, message, B("Сверить состояние со службой", async () => { if (!running || !supported) return; installed = await client.List(); loaded = true; preview = null; Render(); }), body } };
    }
    static TextBlock T(string text, int size = 14) => new() { Text = text, FontSize = size, TextWrapping = TextWrapping.Wrap };
    static TextBox Input(string label) { var field = new TextBox { PlaceholderText = label, HorizontalAlignment = HorizontalAlignment.Stretch }; Avalonia.Automation.AutomationProperties.SetName(field, label); return field; }
    static bool Flag(JsonNode? n) => n?.GetValue<bool>() == true;
    static string S(JsonNode? n) => n?.ToString() ?? "";
    static StackPanel Row(params Control[] controls) { var row = new WrapPanel { Orientation = Orientation.Horizontal }; foreach (var c in controls) { c.Margin = new Thickness(0, 0, 10, 6); row.Children.Add(c); } return new StackPanel { Children = { row } }; }
    Button B(string text, Func<Task> work) { var b = new Button { Content = T(text) }; Avalonia.Automation.AutomationProperties.SetName(b, text); b.Click += async (_, _) => await Act(work); return b; }
    void Title(string text) => body.Children.Add(T(text, 20));
    void Line(string text) => body.Children.Add(T(text));
    async Task Act(Func<Task> work)
    {
        if (busy) return;
        busy = true; body.IsEnabled = false; progress.Text = "Выполняется операция…"; message.Text = "";
        try { await work(); }
        catch (Exception e) { message.Text = e is InvalidOperationException ? e.Message : "Не удалось выполнить операцию. Проверьте связь со службой и повторите."; }
        finally { busy = false; body.IsEnabled = running && supported; progress.Text = ""; }
    }
    public async Task Load(bool running, bool supported)
    {
        bool wasAvailable = this.running && this.supported;
        this.running = running; this.supported = supported;
        if (!running || !supported) { Render(); return; }
        // Keep the current form and its checkboxes when returning from another section.
        if (loaded) { if (!wasAvailable) Render(); return; }
        Render();
        await Act(async () => { installed = await client.List(); loaded = true; Render(); });
    }
    public void ShowList() { open = null; preview = null; Render(); }
    public void ShowCard(string id) { open = id; preview = null; Render(); }
    void Render()
    {
        body.Children.Clear();
        if (!running) { Line("Служба остановлена. Запустите AgentProxy на панели инструментов."); return; }
        if (!supported) { Line("Работает служба без поддержки дополнений. Завершите сессии, затем вручную остановите и запустите AgentProxy. Остановка обрывает их сеть."); return; }
        if (preview != null) { Review(); return; }
        var addon = installed.OfType<JsonObject>().FirstOrDefault(a => S(a["id"]) == open);
        if (addon != null) { Card(addon); return; }
        Title("Дополнения из Git");
        Line("Серверы MCP, хуки и навыки для Claude Code и Codex. Antigravity их не подключает.");
        body.Children.Add(Row(B("Добавить из Git…", () => { Source(); return Task.CompletedTask; }), B("Обновить список", async () => { installed = await client.List(); loaded = true; Render(); })));
        if (installed.Count == 0) Line(loaded ? "Дополнений пока нет." : "Список не загружен. Нажмите «Обновить список».");
        foreach (var item in installed.OfType<JsonObject>())
        {
            var id = S(item["id"]);
            Title(S(item["spec"]?["name"]) + " · " + AddonClient.Version(item));
            Line($"{(Flag(item["enabled"]) ? "Включено" : "Выключено")} · {string.Join(", ", AddonClient.Strings(item["agents"]).Select(AddonClient.AgentName))}");
            Line(S(item["url"]));
            if (AddonClient.Strings(item["missingKeys"]).Length > 0 || item["errors"] is JsonArray { Count: > 0 } || AddonClient.Strings(item["duplicates"]).Length > 0) Line("Требует внимания — откройте карточку.");
            body.Children.Add(B("Открыть «" + S(item["spec"]?["name"]) + "»", () => { ShowCard(id); return Task.CompletedTask; }));
            body.Children.Add(new Separator());
        }
        Line("Изменения действуют на следующие запуски. Открытые сессии сохраняют свою версию.");
    }
    void Source(JsonObject? addon = null)
    {
        body.Children.Clear(); preview = null;
        Title(addon == null ? "Добавить из Git" : "Посмотреть обновление");
        if (addon == null) { Line("Адрес Git"); body.Children.Add(url); }
        else { reference.Text = S(addon["ref"]); Line("До подтверждения остаётся установленная версия «" + AddonClient.Version(addon) + "»."); }
        Line("Ветка, тег или коммит"); body.Children.Add(reference);
        if (addon == null) { Line("Каталог в репозитории (необязательно)"); body.Children.Add(path); }
        Line("Git скачивает файлы с вашими настройками доступа, в обход прокси AgentProxy. Скачивание ничего не запускает и не устанавливает. Адрес должен быть без пароля и токена.");
        body.Children.Add(Row(B("Отмена", () => { Render(); return Task.CompletedTask; }), B("Скачать и просмотреть", async () => {
            preview = addon == null ? await client.Preview(url.Text ?? "", reference.Text ?? "", path.Text ?? "") : await client.Update(S(addon["id"]), reference.Text ?? ""); Render();
        })));
    }
    void SourceInfo(JsonObject node)
    {
        Line("Источник: " + S(node["url"]));
        Line("Версия: " + AddonClient.Version(node));
        Line("Ветка, тег или коммит: " + S(node["ref"]));
        if (!string.IsNullOrEmpty(S(node["path"]))) Line("Каталог: " + S(node["path"]));
        Line("Коммит: " + S(node["commit"]));
    }
    void Components(JsonNode? node)
    {
        if (node is not JsonArray { Count: > 0 } list) { Line("Хуков, MCP и навыков нет."); return; }
        foreach (var c in list)
        {
            Line($"{S(c?["kind"]) switch { "hook" => "Хук", "mcp" => "Сервер MCP", "skill" => "Навык", _ => "Компонент" }} · {S(c?["title"])} · {string.Join(", ", AddonClient.Strings(c?["agents"]).Select(AddonClient.AgentName))}");
            var command = new SelectableTextBlock { Text = S(c?["detail"]), TextWrapping = TextWrapping.Wrap, FontFamily = new FontFamily("monospace") }; body.Children.Add(command);
            if (Flag(c?["unpinned"])) Line("Команда загружает код из реестра пакетов или сети. Он не закреплён Git-коммитом и может измениться без подтверждения.");
        }
    }
    void Review()
    {
        var candidate = preview!;
        bool update = !string.IsNullOrEmpty(S(candidate["previousCommit"]));
        Title(update ? "Проверка обновления" : "Проверка перед установкой"); SourceInfo(candidate);
        Line("Код подтверждения: " + S(candidate["digest"]));
        if (update)
        {
            Title("Было");
            var previous = installed.OfType<JsonObject>().FirstOrDefault(a => S(a["id"]) == S(candidate["id"]));
            if (previous != null) { SourceInfo(previous); Components(previous["components"]); }
            else Line("Прежний коммит: " + S(candidate["previousCommit"]));
            Title("Станет");
            SourceInfo(candidate);
            if (previous != null && JsonNode.DeepEquals(previous["components"], candidate["components"]) && AddonClient.Strings(candidate["files"]).Length > 0)
                Line("Команды не изменились, но содержимое файлов изменилось. Сверьте состав и список файлов ниже.");
        }
        Components(candidate["components"]);
        foreach (var file in AddonClient.Strings(candidate["files"])) Line("Файл: " + file);
        Title("Ключи");
        foreach (var key in candidate["keys"] as JsonArray ?? []) Line($"{S(key?["name"])} · {(Flag(key?["required"]) ? "обязательный" : "необязательный")} · {S(key?["description"])}");
        Title("Риски");
        Line(S(candidate["risk"]));
        Line("Чужой код может читать и менять файлы и видеть окружение агента. Просмотр не гарантирует безопасность. Команды внутри скриптов AgentProxy не разбирает.");
        Line("На Windows/Linux Guarded и Strict блокируют запуск. «Только API» выбирается явно и допускает прямые соединения потомков. Режим автоматически не меняется.");
        foreach (var warning in AddonClient.Strings(candidate["warnings"])) Line(warning);
        Line(update ? "До подтверждения остаётся прежняя версия. Агенты, папки и включённость сохранятся." : "После установки дополнение выключено. Включение выполняется отдельно.");
        var consent = new CheckBox { Content = "Я проверил состав и риски этой версии" };
        var confirm = B(update ? "Обновить до этой версии" : "Установить эту версию", async () => {
            await client.Confirm(candidate, consent.IsChecked == true); preview = null; open = S(candidate["id"]); installed = await client.List(); Render();
        }); confirm.Classes.Add("accent"); confirm.IsEnabled = false; consent.IsCheckedChanged += (_, _) => confirm.IsEnabled = consent.IsChecked == true;
        body.Children.Add(consent);
        body.Children.Add(Row(B("Отмена", () => { preview = null; Render(); return Task.CompletedTask; }), B("Удалить скачанное", async () => { await client.Discard(S(candidate["id"])); preview = null; Render(); }), confirm));
    }
    void Card(JsonObject addon)
    {
        string id = S(addon["id"]);
        body.Children.Add(B("К списку дополнений", () => { ShowList(); return Task.CompletedTask; }));
        Title(S(addon["spec"]?["name"]) + (Flag(addon["enabled"]) ? " · Включено" : " · Выключено")); SourceInfo(addon);
        foreach (var key in AddonClient.Strings(addon["missingKeys"])) Line("Не задан обязательный ключ: " + key + ". Задайте его ниже.");
        foreach (var agent in AddonClient.Strings(addon["duplicates"])) Line("Такой же плагин установлен в " + AddonClient.AgentName(agent) + ". Выключите здесь или вручную в агенте, чтобы избежать двойного запуска.");
        if (addon["errors"] is JsonArray { Count: > 0 } errors)
        {
            Title("Последние ошибки"); foreach (var e in errors) Line(S(e?["time"]) + " · " + S(e?["message"]));
            Line("Ошибка дополнения не мешает старту агента. Проверьте ключи и программы из состава, обновите или выключите дополнение. Защита автоматически не меняется.");
        }
        Scope(addon);
        Title("Ключи");
        var keys = (addon["spec"]?["keys"] as JsonArray ?? []).OfType<JsonObject>().Select(k => (JsonObject)k.DeepClone()).ToList();
        foreach (var name in AddonClient.Strings(addon["keysSet"]).Where(name => !keys.Any(k => S(k["name"]) == name))) keys.Add(new JsonObject { ["name"] = name, ["description"] = "Ключ прежней версии" });
        if (keys.Count == 0) Line("Дополнение не просит ключей.");
        foreach (var key in keys)
        {
            string name = S(key["name"]); bool set = AddonClient.Strings(addon["keysSet"]).Contains(name);
            Line(name + " · " + (set ? "Задан" : Flag(key["required"]) ? "Не задан — нужен для работы" : "Не задан") + " · " + S(key["description"]));
            var actions = new List<Control> { B(set ? "Заменить «" + name + "»…" : "Задать «" + name + "»…", () => { Key(addon, name); return Task.CompletedTask; }) };
            if (set) actions.Add(B("Удалить ключ «" + name + "»…", () => { Confirm("Удалить ключ " + name + "? Новые запуски его не получат.", async () => { await client.DeleteKey(id, name); await Reload(); }); return Task.CompletedTask; }));
            body.Children.Add(Row(actions.ToArray()));
        }
        Line("Ключи хранятся в системном хранилище. Сохранённые значения здесь не показываются.");
        Title("Состав"); Components(addon["components"]);
        foreach (var warning in AddonClient.Strings(addon["spec"]?["warnings"])) Line(warning);
        body.Children.Add(Row(B("Посмотреть обновление…", () => { Source(addon); return Task.CompletedTask; }), B("Удалить дополнение…", () => { Confirm("Удалить дополнение, ключи и данные? Данные исчезнут сразу, новые запуски не получат дополнение. Открытые сессии сохраняют свою версию.", async () => { await client.Remove(id); open = null; await Reload(); }); return Task.CompletedTask; })));
    }
    async Task Reload() { installed = await client.List(); Render(); }
    void Scope(JsonObject addon)
    {
        Title("Подключение для следующих запусков");
        var agents = new[] { "claude", "codex" }.Select(id => new CheckBox { Content = AddonClient.AgentName(id), Tag = id, IsChecked = AddonClient.Strings(addon["agents"]).Contains(id) }).ToArray();
        foreach (var a in agents) body.Children.Add(a);
        var projects = AddonClient.Strings(addon["projects"]);
        var all = new CheckBox { Content = "Все проекты", IsChecked = projects.Length == 0 }; body.Children.Add(all);
        Line("Снимите «Все проекты» и отметьте папки. Включаются и вложенные каталоги.");
        var folders = new StackPanel { Spacing = 8 }; body.Children.Add(folders);
        void Folder(string value) { if (folders.Children.OfType<CheckBox>().Any(c => c.Tag?.ToString() == value)) return; folders.Children.Add(new CheckBox { Content = T(value), Tag = value, IsChecked = true }); }
        foreach (var p in projects) Folder(p);
        void Available() => folders.IsEnabled = all.IsChecked != true;
        all.IsCheckedChanged += (_, _) => Available(); Available();
        body.Children.Add(B("Добавить папку…", async () => { var top = TopLevel.GetTopLevel(this); if (top == null) return; var selected = await top.StorageProvider.OpenFolderPickerAsync(new FolderPickerOpenOptions { Title = "Проекты дополнения", AllowMultiple = true }); foreach (var folder in selected) { var local = folder.TryGetLocalPath(); if (local != null) Folder(local); } if (selected.Count > 0) all.IsChecked = false; }));
        var actions = new List<Control> { B(Flag(addon["enabled"]) ? "Сохранить подключение" : "Включить", async () => { await client.Enable(S(addon["id"]), agents.Where(a => a.IsChecked == true).Select(a => a.Tag!.ToString()!), all.IsChecked == true ? null : folders.Children.OfType<CheckBox>().Where(c => c.IsChecked == true).Select(c => c.Tag!.ToString()!)); await Reload(); }) };
        if (Flag(addon["enabled"])) actions.Add(B("Выключить", async () => { await client.Disable(S(addon["id"])); await Reload(); }));
        body.Children.Add(Row(actions.ToArray()));
        if (projects.Length > 0 && Flag(addon["enabled"]))
        {
            Line("Кнопка «Открыть» не выбирает рабочую папку. Выполните в терминале проекта:");
            foreach (var project in projects) foreach (var agent in AddonClient.Strings(addon["agents"])) body.Children.Add(new SelectableTextBlock { Text = core.TerminalCommand(agent, project), TextWrapping = TextWrapping.Wrap, FontFamily = new FontFamily("monospace") });
        }
    }
    void Confirm(string text, Func<Task> work)
    {
        body.Children.Clear(); Title("Подтверждение"); Line(text);
        body.Children.Add(Row(B("Отмена", () => { Render(); return Task.CompletedTask; }), B("Подтвердить удаление", work)));
    }
    void Key(JsonObject addon, string name)
    {
        body.Children.Clear(); Title("Задать ключ «" + name + "»");
        var value = Input("Значение ключа"); value.PasswordChar = '●'; body.Children.Add(value);
        Line("Значение сохранится в системном хранилище и останется скрытым. Новый ключ получат следующие сессии.");
        body.Children.Add(Row(B("Отмена", () => { value.Text = ""; Render(); return Task.CompletedTask; }), B("Сохранить ключ", async () => {
            if (string.IsNullOrEmpty(value.Text)) throw new InvalidOperationException("Введите значение.");
            await client.SetKey(S(addon["id"]), name, value.Text); value.Text = ""; await Reload();
        })));
    }
}
