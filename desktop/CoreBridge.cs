using System.Text;
using System.Diagnostics;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

public sealed class CoreBridge
{
    public string Executable { get; } = Environment.GetEnvironmentVariable("AGENTPROXY_DEV_CLI") ?? Path.Combine(AppContext.BaseDirectory, OperatingSystem.IsWindows() ? "agentproxy.exe" : "agentproxy");
    public string DataDirectory { get; } = Environment.GetEnvironmentVariable("AGENTPROXY_DEV_HOME") ?? Path.Combine(OperatingSystem.IsWindows() ? Environment.GetFolderPath(Environment.SpecialFolder.ApplicationData) : Environment.GetEnvironmentVariable("XDG_CONFIG_HOME") ?? Path.Combine(Environment.GetFolderPath(Environment.SpecialFolder.UserProfile), ".config"), "AgentProxy-Dev");
    public async Task<string> Call(string[] args, string? input = null)
    {
        var info = new ProcessStartInfo(Executable) { RedirectStandardOutput = true, RedirectStandardError = true, RedirectStandardInput = true, UseShellExecute = false, CreateNoWindow = true,StandardInputEncoding=new UTF8Encoding(false),StandardOutputEncoding=new UTF8Encoding(false),StandardErrorEncoding=new UTF8Encoding(false) }; info.ArgumentList.Add("--data-dir"); info.ArgumentList.Add(DataDirectory); foreach (var arg in args) info.ArgumentList.Add(arg);
        using var p = new Process { StartInfo = info }; p.Start(); var output = p.StandardOutput.ReadToEndAsync(); var errors = p.StandardError.ReadToEndAsync(); if (input != null) await p.StandardInput.WriteAsync(input); p.StandardInput.Close(); using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(args.FirstOrDefault() == "addon" && args.ElementAtOrDefault(1) is "install" or "update" ? 330 : args.FirstOrDefault() is "profile-save" or "secret" or "addon" ? 60 : 15));
        try { await p.WaitForExitAsync(timeout.Token); } catch { if(!p.HasExited)p.Kill(true); if(args.FirstOrDefault()=="profile-save"||args.FirstOrDefault()=="secret"&&args.ElementAtOrDefault(1) is "set" or "delete")throw new ProfileSavePendingException();if(args.FirstOrDefault()=="addon")throw new InvalidOperationException("AgentProxy не ответил вовремя. Результат операции с дополнением неизвестен: сначала сверьте состояние со службой, затем повторите нужное действие.");throw new InvalidOperationException("AgentProxy не ответил вовремя"); }
        string text = await output, error = await errors;
        if (p.ExitCode != 0 && args.FirstOrDefault() == "addon")
        {
            // Key values must never be reflected by an error from a helper.
            if (args.ElementAtOrDefault(1) == "key") throw new InvalidOperationException("Не удалось изменить ключ. Проверьте системное хранилище и повторите; значение не показывается.");
            throw new InvalidOperationException("Дополнения: " + (error.Length > 0 ? error.Trim()[..Math.Min(error.Trim().Length, 1500)] : "Команда не выполнена. Проверьте связь со службой и повторите."));
        }
        if (p.ExitCode != 0 && args.FirstOrDefault() == "bypass")
        {
            int index = error.IndexOf("Исключения:", StringComparison.Ordinal);
            throw new InvalidOperationException(index >= 0 ? error[index..].Trim() : "Не удалось сохранить исключения. Проверьте связь с AgentProxy.");
        }
        if(p.ExitCode!=0&&error.Contains("обновления ядра требуют"))throw new InvalidOperationException("Обновления ядра требуют новой службы AgentProxy. Завершите свои сессии и перезапустите AgentProxy вручную.");
        if(p.ExitCode!=0&&error.Contains("sing-box"))throw new InvalidOperationException("Ядро sing-box не прошло проверку или не добавлено. Проверьте обновления в разделе Прокси и установите проверенный выпуск. Прямой выход запрещён.");
        if(p.ExitCode!=0&&error.Contains("PROFILE_RESULT_UNKNOWN"))throw new ProfileSavePendingException();
        if(p.ExitCode!=0&&(error.Contains("PROFILE_SAVE_REJECTED:")||error.Contains("PROFILE_SAVE_NOT_SENT:")))throw new ProfileSaveRejectedException(error);
        if (p.ExitCode != 0) { if (error.Contains("защита не реализована") || error.Contains("строгий режим")) throw new InvalidOperationException("Обязательная защита на этой ОС не подтверждена. Запуск заблокирован."); if (error.Contains("Secret Service")) throw new InvalidOperationException("Secret Service недоступен. Установите secret-tool и разблокируйте системное хранилище."); if (error.Contains("неверный адрес прокси")) throw new InvalidOperationException("Неверный адрес прокси: проверьте схему, сервер и порт."); throw new InvalidOperationException("Операция ядра не выполнена. Проверьте профиль, доступность прокси и защищённое хранилище."); }
        return text;
    }
    public async Task<JsonObject> Json(string[] args, string? input = null) => (JsonNode.Parse(await Call(args, input)) as JsonObject) ?? throw new InvalidOperationException("Неверный ответ ядра");
    public string TerminalCommand(string agent, string? project = null)
    {
        bool windows = OperatingSystem.IsWindows();
        string Quote(string value) => "'" + value.Replace("'", windows ? "''" : "'\"'\"'") + "'";
        var command = (windows ? "& " : "") + Quote(Executable) + " --data-dir " + Quote(DataDirectory) + " run " + Quote(agent) + " --";
        return project == null ? command : (windows ? "Set-Location -LiteralPath " : "cd -- ") + Quote(project) + (windows ? "\n" : " && ") + command;
    }
    public void Launch(string agent)
    {
        if (OperatingSystem.IsWindows())
        {
            var p = new ProcessStartInfo(Executable) { UseShellExecute = true }; foreach (string arg in new[] { "--data-dir", DataDirectory, "run", agent, "--" }) p.ArgumentList.Add(arg); Process.Start(p); return;
        }
        foreach (string terminal in new[] { "x-terminal-emulator", "gnome-terminal", "konsole", "xterm" })
        {
            if (!File.Exists("/usr/bin/" + terminal)) continue; var p = new ProcessStartInfo("/usr/bin/" + terminal) { UseShellExecute = false }; p.ArgumentList.Add(terminal == "gnome-terminal" ? "--" : "-e"); foreach (string arg in new[] { Executable, "--data-dir", DataDirectory, "run", agent, "--" }) p.ArgumentList.Add(arg); Process.Start(p); return;
        }
        throw new InvalidOperationException("Не найден терминал. Установите xterm или запускайте комплектный CLI из своего терминала.");
    }
}
