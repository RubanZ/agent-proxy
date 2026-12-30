using Avalonia;
using Avalonia.Controls;
using Avalonia.Layout;
using Avalonia.Media;
using System.Text.Json.Nodes;

namespace AgentProxy.Desktop;

internal sealed class ProxyBypassEditor : Window
{
    readonly CheckBox localhost = new() { Content = "Этот компьютер (localhost)" };
    readonly CheckBox networks = new() { Content = "Локальная сеть" };
    readonly TextBox rules = new()
    {
        AcceptsReturn = true, Height = 140, TextWrapping = TextWrapping.Wrap,
        FontFamily = FontFamily.Parse("Consolas, DejaVu Sans Mono, monospace")
    };
    readonly TextBlock error = new() { TextWrapping = TextWrapping.Wrap, Foreground = Brushes.IndianRed };
    bool saving;

    public static string Summary(JsonObject settings)
    {
        var labels = new List<string>();
        if (settings["localhost"]!.GetValue<bool>()) labels.Add("Этот компьютер");
        if (settings["privateNetworks"]!.GetValue<bool>()) labels.Add("Локальная сеть");
        int count = settings["rules"]!.AsArray().Count;
        if (count != 0) labels.Add($"Свои правила ({count})");
        return labels.Count == 0 ? "Исключений нет" : string.Join(" · ", labels);
    }

    static TextBlock Label(string text) => new() { Text = text, TextWrapping = TextWrapping.Wrap };

    public ProxyBypassEditor(JsonObject current, CoreBridge core)
    {
        Title = "Исключения прокси";
        Width = 560; Height = 640; MinWidth = 440; MinHeight = 380;
        WindowStartupLocation = WindowStartupLocation.CenterOwner;
        localhost.IsChecked = current["localhost"]!.GetValue<bool>();
        networks.IsChecked = current["privateNetworks"]!.GetValue<bool>();
        rules.Text = string.Join("\n", current["rules"]!.AsArray().Select(rule => rule!.ToString()));
        Avalonia.Automation.AutomationProperties.SetName(rules, "Домены, IP-адреса и диапазоны");
        var reset = new Button { Content = "По умолчанию" };
        var cancel = new Button { Content = "Отмена", IsCancel = true };
        var save = new Button { Content = "Сохранить" };
        save.Classes.Add("accent");
        var actions = new StackPanel
        {
            Orientation = Orientation.Horizontal, Spacing = 10, HorizontalAlignment = HorizontalAlignment.Right,
            Children = { reset, cancel, save }
        };
        var form = new StackPanel
        {
            Spacing = 12, Margin = new Thickness(24),
            Children =
            {
                Label("Эти адреса доступны напрямую для всех профилей. Изменения действуют со следующего запуска агента."),
                localhost, Label("В режиме «Только API» некоторые программы обращаются к localhost напрямую при любом положении переключателя."),
                networks, Label("10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, fc00::/7"),
                new TextBlock { Text = "Домены, IP-адреса и диапазоны", FontWeight = FontWeight.SemiBold },
                Label("По одному правилу на строку. Например, example.org, *.example.org, 192.0.2.5, 192.0.2.0/24 или 192.0.2.10-192.0.2.20."),
                rules,
                Label("Маска *.example.org охватывает поддомены любого уровня. Для самого example.org добавьте отдельную строку."),
                error, actions
            }
        };
        Content = new ScrollViewer { Content = form };
        reset.Click += (_, _) => { localhost.IsChecked = networks.IsChecked = true; rules.Text = ""; error.Text = ""; };
        cancel.Click += (_, _) => Close();
        Closing += (_, args) => { if (saving) args.Cancel = true; };
        save.Click += async (_, _) =>
        {
            if (saving) return;
            saving = true;
            form.IsEnabled = false;
            JsonObject? saved = null;
            try
            {
                var lines = (rules.Text ?? "").Split(['\r','\n'], StringSplitOptions.RemoveEmptyEntries | StringSplitOptions.TrimEntries);
                var draft = new JsonObject
                {
                    ["localhost"] = localhost.IsChecked == true,
                    ["privateNetworks"] = networks.IsChecked == true,
                    ["rules"] = new JsonArray(lines.Select(line => (JsonNode?)JsonValue.Create(line)).ToArray())
                };
                saved = await core.Json(["bypass", "set"], draft.ToJsonString());
            }
            catch (Exception ex)
            {
                error.Text = ex is InvalidOperationException ? ex.Message : "Не удалось сохранить исключения. Проверьте связь с AgentProxy.";
            }
            finally { saving = false; form.IsEnabled = true; }
            if (saved != null) Close(saved);
        };
    }
}
