using Avalonia;
using Avalonia.Controls;
using Avalonia.Controls.ApplicationLifetimes;
using Avalonia.Layout;
using Avalonia.Media;
using Avalonia.Media.Imaging;
using Avalonia.Threading;
using Avalonia.VisualTree;
using Avalonia.Platform.Storage;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

public sealed class MainWindow : Window
{
    readonly CoreBridge core = new(); readonly StackPanel page = new() { Spacing = 16 }; readonly TextBlock status = new() { Text = "Подключение к AgentProxy…" }; readonly TextBlock message = new() { TextWrapping = TextWrapping.Wrap }; readonly ListBox nav = new() { ItemsSource = new[] { "Обзор", "Агенты", "Прокси", "Токены", "Защита" } };
    JsonObject snapshot = new(); bool busy; readonly bool smoke; DispatcherTimer timer = new() { Interval = TimeSpan.FromSeconds(3) };
    JsonObject? connectionEngine; bool engineUpdatesRequested;
    bool EngineUpdating => connectionEngine?["updateState"]?.ToString() is "checking" or "installing";
    string? pendingProfileOperation;
    JsonObject? pendingProfileDraft; ulong pendingProfileRevision;
    JsonObject Config => (JsonObject)snapshot["config"]!; bool Running => snapshot["running"]?.GetValue<bool>() == true;
    static TextBlock Text(string text, int size = 14) => new() { Text = text, FontSize = size, TextWrapping = TextWrapping.Wrap };
    static StackPanel Stack(params Control[] children) { var s = new StackPanel { Spacing = 12 }; foreach (var c in children) s.Children.Add(c); return s; }
    static Border Card(Control c) => new() { Child = c, Padding = new Thickness(20), CornerRadius = new CornerRadius(10), BorderBrush = new SolidColorBrush(Color.FromArgb(70, 128, 128, 128)), BorderThickness = new Thickness(1) };
    Button Button(string label, Func<Task> action) { var b = new Button { Content = label }; b.Click += async (_, _) => await Act(action); return b; }
    public MainWindow(bool smoke)
    {
        this.smoke = smoke;
#if DEBUG
        Title = "AgentProxy Dev";
#else
        Title = "AgentProxy";
#endif
        Width = 1120; Height = 800; MinWidth = 860; MinHeight = 600;
        var left = Stack(Text(Title!, 24), Text(OperatingSystem.IsWindows() ? "WINDOWS" : "LINUX", 12), nav, status); left.Width = 210; left.Margin = new Thickness(20);
        var toolbar = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { Button("Обновить", Refresh), Button("Запустить AgentProxy", async () => { await core.Call(["start"]); engineUpdatesRequested=false;connectionEngine=null;await Refresh(); }), Button("Остановить AgentProxy…", ConfirmStop) } };
        var scroll = new ScrollViewer { Content = page, VerticalScrollBarVisibility = Avalonia.Controls.Primitives.ScrollBarVisibility.Auto, Margin = new Thickness(0,16,0,0) };
        var right = new Grid { RowDefinitions = new RowDefinitions("Auto,Auto,*"), Margin = new Thickness(24) };
        right.Children.Add(toolbar);Grid.SetRow(message,1);right.Children.Add(message);Grid.SetRow(scroll,2);right.Children.Add(scroll);
        var grid = new Grid { ColumnDefinitions = new ColumnDefinitions("Auto,*") }; grid.Children.Add(left); Grid.SetColumn(right, 1); grid.Children.Add(right); Content = grid;
        nav.SelectionChanged += (_, _) => {if(nav.SelectedIndex!=2)engineUpdatesRequested=false;Render();}; nav.SelectedIndex = 0;
        Opened += async (_, _) => { if (smoke && Environment.GetEnvironmentVariable("AGENTPROXY_DEV_SMOKE") != "1") { Environment.ExitCode = 2; Close(); return; } await Act(async () => { await core.Call(["start"]); engineUpdatesRequested=false;connectionEngine=null;await Refresh(); }); if (smoke) await Smoke(); };
        timer.Tick += async (_, _) => { if (!busy && Running) { if(nav.SelectedIndex is 0 or 3) await Act(Refresh); else if(nav.SelectedIndex==2) await Act(CheckEngine); } }; timer.Start(); Closed += (_, _) => timer.Stop();
    }
    async Task Act(Func<Task> work) { if (busy) return; busy = true; message.Text = ""; try { await work(); } catch (Exception e) { message.Text = e is InvalidOperationException ? e.Message : "Не удалось выполнить операцию. Данные профиля не изменены автоматически."; } finally { busy = false; } }
    async Task Refresh() { try { var loaded = await core.Json(["status"]); if ((loaded["protocolVersion"]?.GetValue<int>() ?? 0) < 2) throw new InvalidOperationException("Работает старое ядро AgentProxy. Завершите свои сессии и перезапустите AgentProxy вручную; оно не будет остановлено автоматически."); snapshot = loaded; status.Text = $"AgentProxy работает · сессий: {snapshot["sessions"]?.AsArray().Count ?? 0}"; if(connectionEngine==null){try{connectionEngine=await core.Json(["engine","status"]);}catch{}} Render(); } catch { snapshot["running"]=false;status.Text="Связь с AgentProxy потеряна";throw;} }
    async Task CheckEngine(){connectionEngine=await core.Json(["engine","status"]);Render();}
    async Task UpdateEngine(bool force=false) { connectionEngine=await core.Json(["engine",force?"refresh":"updates"]);Render(); }
    async Task InstallEngine() { var version=connectionEngine?["availableVersion"]?.ToString();if(string.IsNullOrEmpty(version)||connectionEngine?["canInstall"]?.GetValue<bool>()!=true)return;connectionEngine=await core.Json(["engine","install"],new JsonObject{["version"]=version}.ToJsonString());Render(); }
    async Task AddEngineFile(string path){connectionEngine=await core.Json(["engine","add"],new JsonObject{["source"]=path}.ToJsonString());Render();}
    async Task ChooseEngine(){var files=await StorageProvider.OpenFilePickerAsync(new FilePickerOpenOptions{Title="Добавить ядро sing-box 1.14.12",AllowMultiple=false});if(files.Count==1){string? path=files[0].TryGetLocalPath();if(path==null)throw new InvalidOperationException("Выберите локальный файл ядра sing-box");await AddEngineFile(path);}}
    static string AddressLabel(string endpoint){if(!Uri.TryCreate(endpoint,UriKind.Absolute,out var uri))return "Адрес недоступен";return $"{uri.Scheme.ToUpperInvariant()} · {uri.Host} · {uri.Port}";}
    async Task Save(JsonObject c) { await core.Call(["config", "set"], c.ToJsonString()); await Refresh(); }
    async Task ConfirmStop() { var dialog = new Window { Title = "Остановить AgentProxy?", Width = 420, Height = 210, WindowStartupLocation = WindowStartupLocation.CenterOwner }; var yes = new Button { Content = "Остановить AgentProxy" }; var no = new Button { Content = "Отмена" }; yes.Click += (_, _) => dialog.Close(true); no.Click += (_, _) => dialog.Close(false); dialog.Content = new StackPanel { Margin = new Thickness(24), Spacing = 16, Children = { Text("Активные управляемые команды потеряют сеть. Продолжить?"), yes, no } }; if (await dialog.ShowDialog<bool>(this)) { await core.Call(["stop"]); snapshot["running"] = false; status.Text = "AgentProxy остановлен"; Render(); } }
    void Render()
    {
        page.Children.Clear(); if (snapshot["config"] == null) { page.Children.Add(Text("Запустите AgentProxy, чтобы загрузить профили и состояние.", 22)); return; }
        page.Children.Add(Text(nav.SelectedItem?.ToString() ?? "Обзор", 30));
        switch (nav.SelectedIndex) { case 1: Agents(); break; case 2: Proxies(); break; case 3: Usage(); break; case 4: Protection(); break; default: Overview(); break; }
    }
    HyperlinkButton ReleaseLink() => new() { Content = "Официальный выпуск", NavigateUri = new Uri(connectionEngine?["releaseURL"]?.ToString() is {Length:>0} link ? link : SingBoxRelease.Url) };
    void Overview()
    {
        page.Children.Add(Text("Отдельный маршрут для каждого агента. Настройки действуют на новые запуски.")); page.Children.Add(Card(Text($"Профилей: {Config["profiles"]!.AsArray().Count}   •   Активных сессий: {snapshot["sessions"]!.AsArray().Count}")));
        var tokens = TokenUsageSummary.From(snapshot["usage"]?.AsArray());
        var tokenValue = Text(tokens.Value, 26);
        ToolTip.SetTip(tokenValue, tokens.Exact);
        Avalonia.Automation.AutomationProperties.SetName(tokenValue, tokens.Exact);
        var usageCard = Stack(tokenValue, Text("Расход токенов"));
        if (tokens.Detail.Length > 0) usageCard.Children.Add(Text(tokens.Detail));
        page.Children.Add(Card(usageCard));
        if (Config["profiles"]!.AsArray().Count == 0) page.Children.Add(Card(Stack(Text("Начните с прокси", 22), Text("Вставьте HTTP, HTTPS, SOCKS5 или одиночную VLESS/Trojan/SS/VMess/Hysteria2/TUIC ссылку. Для новых схем установите ядро sing-box в разделе «Прокси»."), Button("Добавить профиль", () => EditProfile(null)))));
        foreach (var a in Config["agents"]!.AsArray()) { var agent = a!.AsObject(); string id = agent["id"]!.GetValue<string>(); page.Children.Add(Card(Stack(Text(agent["name"]!.GetValue<string>(), 20), Text($"Режим: {agent["mode"]} · {(string.IsNullOrEmpty(agent["profileID"]?.ToString()) ? "Прокси не выбран" : "Профиль выбран")} · {(string.IsNullOrEmpty(agent["profileID"]?.ToString())?"Выберите профиль":ProtectionBlocks(agent)?"Защита недоступна — запуск заблокирован":"Можно запускать")}"), LaunchButton(agent, id)))); }
        foreach (var s in snapshot["sessions"]!.AsArray()) page.Children.Add(Card(Text($"{s!["agent"]} · ошибок прокси: {s["failures"]}")));
    }
    static bool ProtectionBlocks(JsonObject a) => a["mode"]!.ToString() == "strict" || a["mode"]!.ToString() == "guarded" && !OperatingSystem.IsMacOS();
    Button LaunchButton(JsonObject a, string id, Func<bool>? hasChanges = null) { var button=Button("Открыть в терминале", async () => { if(hasChanges?.Invoke()==true)throw new InvalidOperationException("Сначала сохраните или отмените изменения агента."); if (string.IsNullOrEmpty(a["profileID"]?.ToString())) throw new InvalidOperationException("Выберите прокси-профиль в настройках агента."); if (ProtectionBlocks(a)) throw new InvalidOperationException("Обязательная защита на этой ОС не подтверждена. Запуск заблокирован."); core.Launch(id); await Task.CompletedTask; });button.IsEnabled=hasChanges?.Invoke()!=true&&!ProtectionBlocks(a)&&!string.IsNullOrEmpty(a["profileID"]?.ToString());ToolTip.SetTip(button,ProtectionBlocks(a)?"Защита недоступна: запуск заблокирован. Режим выбирается в разделе Агенты.":"Запуск через выбранный прокси-профиль");return button; }
    void Agents()
    {
        foreach (var node in Config["agents"]!.AsArray())
        {
            var a = (JsonObject)node!.DeepClone(); string id = a["id"]!.ToString(); var profiles = Config["profiles"]!.AsArray(); var names = new List<string> { "Прокси не выбран" }; names.AddRange(profiles.Select(p => p!["name"]!.ToString())); var select = new ComboBox { ItemsSource = names, SelectedIndex = 0, HorizontalAlignment = HorizontalAlignment.Stretch }; for (int i = 0; i < profiles.Count; i++) if (profiles[i]!["id"]!.ToString() == a["profileID"]!.ToString()) select.SelectedIndex = i + 1;
            var mode = new ComboBox { ItemsSource = new[] { "Guarded — обязательная защита", "Только API — без изоляции потомков", "Strict — системная изоляция" }, SelectedIndex = a["mode"]!.ToString() switch { "api" => 1, "strict" => 2, _ => 0 }, HorizontalAlignment = HorizontalAlignment.Stretch }; var path = new TextBox { Text = a["executable"]!.ToString(), PlaceholderText = "Абсолютный путь к исходному CLI" };
            string SelectedProfile() => select.SelectedIndex > 0 ? profiles[select.SelectedIndex - 1]!["id"]!.ToString() : "";
            string SelectedMode() => mode.SelectedIndex switch { 1 => "api", 2 => "strict", _ => "guarded" };
            bool Dirty() => SelectedProfile()!=a["profileID"]!.ToString() || SelectedMode()!=a["mode"]!.ToString() || (path.Text??"")!=a["executable"]!.ToString();
            var hint=Text("");
            var save=Button("Сохранить", async () => { var c=(JsonObject)Config.DeepClone();var row=c["agents"]!.AsArray().First(x=>x!["id"]!.ToString()==id)!;row["profileID"]=SelectedProfile();row["mode"]=SelectedMode();row["executable"]=path.Text??"";await Save(c); });
            var check=Button("Проверить выбранный прокси",async()=>{if(Dirty())throw new InvalidOperationException("Сначала сохраните или отмените изменения агента.");await core.Call(["check",id]);message.Text="Прокси отвечает по TCP/TLS. Авторизация и API не проверялись.";});
            var launch=LaunchButton(a,id,Dirty);
            var cancel=Button("Отменить изменения",()=>{select.SelectedIndex=0;for(int i=0;i<profiles.Count;i++)if(profiles[i]!["id"]!.ToString()==a["profileID"]!.ToString())select.SelectedIndex=i+1;mode.SelectedIndex=a["mode"]!.ToString() switch{"api"=>1,"strict"=>2,_=>0};path.Text=a["executable"]!.ToString();return Task.CompletedTask;});
            void UpdateActions(){bool dirty=Dirty();save.IsEnabled=dirty;cancel.IsEnabled=dirty;check.IsEnabled=!dirty&&!string.IsNullOrEmpty(a["profileID"]!.ToString());launch.IsEnabled=!dirty&&!ProtectionBlocks(a)&&!string.IsNullOrEmpty(a["profileID"]!.ToString());hint.Text=dirty?"Сохраните или отмените изменения, чтобы проверять прокси и запускать агента.":"";}
            select.SelectionChanged+=(_,_)=>UpdateActions();mode.SelectionChanged+=(_,_)=>UpdateActions();path.PropertyChanged+=(_,e)=>{if(e.Property==TextBox.TextProperty)UpdateActions();};UpdateActions();
            page.Children.Add(Card(Stack(Text(a["name"]!.ToString(),22),Text("Прокси-профиль"),select,Text("Защита запуска"),mode,Text("Guarded и Strict на Windows/Linux блокируют запуск. Только API — явный ограниченный режим, прямые соединения потомков возможны."),path,hint,save,cancel,check,launch)));
        }
    }
    async Task BeginEngineCheck(){try{await UpdateEngine();}catch{message.Text="Не удалось проверить выпуски. Повторите проверку.";}}
    async Task EditBypass()
    {
        if (snapshot["bypass"] is not JsonObject current) return;
        var result = await new ProxyBypassEditor(current, core).ShowDialog<JsonObject?>(this);
        if (result == null) return;
        snapshot["bypass"] = result;
        Render();
        message.Text = "Исключения сохранены. Новые правила применятся при следующем запуске агента.";
    }
    void Proxies() {
        var exclusions = Button("Настроить исключения", EditBypass);
        exclusions.IsEnabled = Running && snapshot["bypass"] is JsonObject;
        var summary = snapshot["bypass"] is JsonObject bypass ? ProxyBypassEditor.Summary(bypass)
            : "Для настройки исключений перезапустите AgentProxy после завершения сессий.";
        ToolTip.SetTip(exclusions, summary);
        var profileActions = new StackPanel
        {
            Orientation = Orientation.Horizontal, Spacing = 12,
            Children = { Button("Добавить профиль", () => EditProfile(null)), exclusions }
        };
        if(!engineUpdatesRequested && Running) {engineUpdatesRequested=true;_ = BeginEngineCheck();}
        var panel=KernelPresentation.From(connectionEngine);
        var engineBox=Stack(Text("Ядро sing-box",22),Text(panel.Status));
        if(EngineUpdating)engineBox.Children.Add(new ProgressBar{Minimum=0,Maximum=100,Value=connectionEngine?["progress"]?.GetValue<int>()??0,IsIndeterminate=connectionEngine?["updateState"]?.ToString()=="checking"});
        if(panel.Notice!=null)engineBox.Children.Add(Text(panel.Notice));
        if(panel.Primary!=null){var install=Button(panel.Primary,InstallEngine);install.Classes.Add("accent");engineBox.Children.Add(install);}
        var check=Button("Проверить обновления",()=>UpdateEngine(true));check.IsEnabled=!EngineUpdating;engineBox.Children.Add(check);
        var secondary=Stack();
        if(panel.ShowIntegrity)secondary.Children.Add(Button("Проверить целостность",CheckEngine));
        secondary.Children.Add(ReleaseLink());
        var local=Button("Установить из файла…",ChooseEngine);local.IsEnabled=!EngineUpdating;secondary.Children.Add(local);
        engineBox.Children.Add(new Expander{Header="Дополнительно",Content=secondary});
        engineBox.Children.Add(Text("Проверка выпусков выполняется автоматически. Загрузка и установка — только по нажатию. Архив и файл проверяются до переключения; текущие сессии продолжают работать."));page.Children.Add(Card(engineBox)); page.Children.Add(profileActions); if (Config["profiles"]!.AsArray().Count == 0) page.Children.Add(Text("Профилей пока нет. Вставьте полную ссылку или заполните поля вручную.")); foreach (var n in Config["profiles"]!.AsArray()) { var p = (JsonObject)n!.DeepClone(); page.Children.Add(Card(Stack(Text(p["name"]!.ToString(), 22), Text(AddressLabel(p["endpoint"]!.ToString())), Button("Изменить", () => EditProfile(p)), Button("Удалить", async () => { var d = new Window { Title = "Удалить профиль?", Width = 380, Height = 180 }; var yes = new Button { Content = "Удалить" }; yes.Click += (_, _) => d.Close(true); var no = new Button { Content = "Отмена" }; no.Click += (_, _) => d.Close(false); d.Content = Stack(Text("Назначения агентам будут очищены. Текущие сессии сохранят маршрут."), yes, no); if (!await d.ShowDialog<bool>(this)) return; var c = (JsonObject)Config.DeepClone(); var ps = c["profiles"]!.AsArray(); ps.Remove(ps.First(x => x!["id"]!.ToString() == p["id"]!.ToString())); foreach (var a in c["agents"]!.AsArray()) if (a!["profileID"]!.ToString() == p["id"]!.ToString()) a["profileID"] = ""; await core.Call(["secret", "delete", p["id"]!.ToString()]); await Save(c); })))); } }
    async Task EditProfile(JsonObject? profile)
    {
        // Capture config and revision together when the editor opens. An idle
        // page can be older than a change made by another application window.
        bool resume=pendingProfileOperation!=null;
        if(!resume)await Refresh();
        if(resume)profile=(JsonObject?)pendingProfileDraft?.DeepClone();
        if(!resume&&profile!=null)
        {
            var current=Config["profiles"]!.AsArray().FirstOrDefault(p=>p!["id"]!.ToString()==profile["id"]!.ToString());
            if(current==null)throw new InvalidOperationException("Профиль удалён в другом окне. Обновите список профилей.");
            profile=(JsonObject)current.DeepClone();
        }
        if(!resume&&(snapshot["profileSaveVersion"]?.GetValue<int>()!=2||snapshot["configRevision"]==null))throw new InvalidOperationException("Работает старое ядро AgentProxy. сохранение профиля недоступно. Завершите свои сессии и перезапустите AgentProxy вручную.");
        ulong expectedRevision=resume?pendingProfileRevision:snapshot["configRevision"]!.GetValue<ulong>();
        var editor=new ProxyEditor(core,profile,async draft=>
        {
            if(pendingProfileOperation!=null){await ResolveProfileSave();return;}
            var clean=(JsonObject)draft.DeepClone();var credentials=clean["credentials"]?.DeepClone();clean.Remove("credentials");
            pendingProfileOperation=Guid.NewGuid().ToString();
            pendingProfileDraft=(JsonObject)draft.DeepClone();pendingProfileRevision=expectedRevision;
            var request=new JsonObject{["operationVersion"]=2,["operationID"]=pendingProfileOperation,["expectedRevision"]=expectedRevision,["profile"]=clean};
            if(credentials!=null)request["credentials"]=credentials;
            try{ApplyProfileResult(await core.Json(["profile-save"],request.ToJsonString()));}
            catch(Exception e){if(pendingProfileOperation==null)throw;if(e is ProfileSaveRejectedException or System.ComponentModel.Win32Exception){ClearPendingProfile();throw;}await ResolveProfileSave();}
        },async()=>
        {
            var operation=pendingProfileOperation;
            if(operation==null)return null;
            await core.Call(["start"]);
            var result=await core.Json(["profile-save-result",operation]);
            if(result["operationVersion"]?.GetValue<int>()!=2)throw new ProfileSavePendingException();
            if(result["operationState"]?.ToString()!="unknown"){ApplyProfileResult(result);return null;}
            // Fetch fresh configuration independently of a missing/evicted receipt.
            await Refresh();
            if(snapshot["profileSaveVersion"]?.GetValue<int>()!=2)throw new ProfileSavePendingException();
            ulong revision=snapshot["configRevision"]!.GetValue<ulong>();
            string id=pendingProfileDraft!["id"]!.ToString();
            var current=Config["profiles"]!.AsArray().FirstOrDefault(p=>p!["id"]!.ToString()==id);
            return new ProfileEditorRecovery(revision,(JsonObject?)current?.DeepClone(),()=>
            {
                if(pendingProfileOperation!=operation||snapshot["configRevision"]!.GetValue<ulong>()!=revision)throw new InvalidOperationException("Состояние изменилось. Сверьте его с AgentProxy ещё раз.");
                expectedRevision=revision;ClearPendingProfile();
            });
        },resume);
        if(await editor.ShowDialog<JsonObject?>(this)==null)return;
        Render();message.Text="Профиль сохранён";
    }
    void ClearPendingProfile(){pendingProfileOperation=null;pendingProfileDraft=null;}
    async Task ResolveProfileSave(){try{ApplyProfileResult(await core.Json(["profile-save-result",pendingProfileOperation!]));}catch{if(pendingProfileOperation!=null)throw new ProfileSavePendingException();throw;}}
    void ApplyProfileResult(JsonObject result){
        if(result["operationVersion"]?.GetValue<int>()!=2)throw new ProfileSavePendingException();
        snapshot["config"]=result["config"]!.DeepClone();snapshot["configRevision"]=result["configRevision"]!.DeepClone();
        switch(result["operationState"]?.ToString()){
            case "committed":ClearPendingProfile();return;
            case "failed":case "cancelled":ClearPendingProfile();throw new ProfileSaveRejectedException(result["errorCode"]?.ToString()=="conflict"?"Настройки изменились. Откройте профиль заново.":"Операция завершена без сохранения. Черновик можно повторить.");
            default:throw new ProfileSavePendingException();
        }
    }
    void Usage() { page.Children.Add(Text("Наблюдаемые счётчики — не счёт провайдера. Отсутствующие данные неизвестны.")); var rows = snapshot["usage"]!.AsArray(); if (rows.Count == 0) page.Children.Add(Card(Text("Нет данных о токенах. Отсутствие событий не означает нулевой расход.", 22))); foreach (var r in rows) { string Count(string key) => r!["available"]?.AsArray().Any(v => v!.ToString() == key) == true ? r["counts"]![key]!.ToString() : "—"; page.Children.Add(Card(Stack(Text($"{r!["agent"]} · {(r["model"]!.ToString() == "unknown" ? "Модель неизвестна" : r["model"])}", 20), Text($"Вход: {Count("input")}  Выход: {Count("output")}  Кэш: {Count("cached")}  Кэш · запись: {Count("cacheWrite")}  Рассуждения: {Count("reasoning")}"), Text(r["source"]!.ToString())))); } page.Children.Add(Text("Claude: OTEL metrics; Codex/agy: явный JSON stream/import через комплектный CLI. Промпты, ответы и ключи не сохраняются.")); }
    void Protection() { page.Children.Add(Card(Stack(Text("Защита по платформам", 22), Text("macOS: проверяемый Sandbox дерева процессов. Windows/Linux: Guard и Strict пока недоступны и блокируют запуск. API-режим задаёт прокси окружением, без защиты от обхода дочерними командами."), Text("Сбой прокси не включает прямой fallback в брокере. Системная изоляция DNS/IPv6/UDP/IPC не заявляется. Не активируются расширения, firewall или настройки сети хоста.")))); }
    async Task Smoke() { if(ConnectionAcceptance.Enabled){await ConnectionAcceptance.Run(core,this,page);if(Application.Current?.ApplicationLifetime is IClassicDesktopStyleApplicationLifetime acceptance)acceptance.Shutdown(Environment.ExitCode);return;} try { if (snapshot["config"] == null) throw new InvalidOperationException("No core"); await DesktopSmoke.Run(core, this, page); Environment.ExitCode = 0; } catch (Exception error) { Console.WriteLine(System.Text.Json.JsonSerializer.Serialize(new{desktopSmoke="failed",phase=DesktopSmoke.Phase,errorClass=error.GetType().Name})); Environment.ExitCode = 1; } finally { await DesktopSmoke.Cleanup(core);if (Application.Current?.ApplicationLifetime is IClassicDesktopStyleApplicationLifetime d) d.Shutdown(Environment.ExitCode); } }
    public Task SmokeRefresh()=>Refresh();
    public Task AcceptanceAddEngine(string path)=>AddEngineFile(path);
    public bool SmokeLaunchBlocked()=>page.GetVisualDescendants().OfType<Button>().Where(b=>b.Content?.ToString()=="Открыть в терминале").Count(b=>!b.IsEnabled)==3;
    public void SmokePage(int index) { nav.SelectedIndex = index; Render(); }
}
