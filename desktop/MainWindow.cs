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
    readonly CoreBridge core = new(); readonly StackPanel page = new() { Spacing = 16 }; readonly TextBlock status = new() { Text = "Подключение к AgentProxy…" }; readonly TextBlock message = new() { TextWrapping = TextWrapping.Wrap }; readonly ListBox nav = new() { ItemsSource = new[] { "Обзор", "Агенты", "Прокси", "Токены", "Защита", "Дополнения", "Быстрый запуск" } };
    JsonObject snapshot = new(); bool busy; int epoch, polls; string? pollError; readonly bool smoke; DispatcherTimer timer = new() { Interval = TimeSpan.FromSeconds(3) };
    JsonObject? connectionEngine; bool engineUpdatesRequested;
    readonly RouteDrafts routeDrafts = new();
    readonly Dictionary<string, JsonObject> routeBaselines = [];
    string selectedAgent = "codex";
    readonly AddonsPanel addons;
    JsonArray installedAgents = [];
    HashSet<string> hiddenAgents = [];
    string? discoveryError;
    bool RouteDirty(JsonObject saved) => routeDrafts.Dirty(saved);
    static StackPanel Actions(params Control[] controls) { var wrap = new WrapPanel(); foreach(var c in controls) { c.Margin = new Thickness(0,0,10,6); wrap.Children.Add(c); } return new StackPanel { Children = { wrap } }; }
    void OpenRoute(string id) { selectedAgent = id; nav.SelectedIndex = 1; Render(); }
    async Task OpenAddons() { nav.SelectedIndex = 5; await addons.Load(Running, snapshot["addonVersion"]?.GetValue<int>() == 1); }

    bool EngineUpdating => connectionEngine?["updateState"]?.ToString() is "checking" or "installing";
    string? pendingProfileOperation;
    JsonObject? pendingProfileDraft; ulong pendingProfileRevision;
    JsonObject Config => (JsonObject)snapshot["config"]!; bool Running => snapshot["running"]?.GetValue<bool>() == true;
    static TextBlock Text(string text, int size = 14) => new() { Text = text, FontSize = size, TextWrapping = TextWrapping.Wrap };
    static StackPanel Stack(params Control[] children) { var s = new StackPanel { Spacing = 12 }; foreach (var c in children) s.Children.Add(c); return s; }
    static Border Card(Control c) => new() { Child = c, Padding = new Thickness(0,12,0,12) };
    Button Button(string label, Func<Task> action) { var b = new Button { Content = label }; b.Click += async (_, _) => await Act(action); return b; }
    public MainWindow(bool smoke)
    {
        this.smoke = smoke;
        addons = new AddonsPanel(core);
        try { var file = Path.Combine(core.DataDirectory,"agent-visibility.json"); if(File.Exists(file)) hiddenAgents = System.Text.Json.JsonSerializer.Deserialize<HashSet<string>>(File.ReadAllText(file)) ?? []; }
        catch { message.Text = "Не удалось прочитать видимость агентов."; }
#if DEBUG
        Title = "AgentProxy Dev";
#else
        Title = "AgentProxy";
#endif
        Width = 1120; Height = 800; MinWidth = 860; MinHeight = 600;
        var left = Stack(Text(Title!, 18), nav, status); left.Width = 210; left.Margin = new Thickness(20);
        var toolbar = Actions(Button("Обновить", Refresh), Button("Запустить AgentProxy", async () => { await core.Call(["start"]); engineUpdatesRequested=false;connectionEngine=null;await Refresh(); }), Button("Остановить AgentProxy…", ConfirmStop));
        var scroll = new ScrollViewer { Content = page, VerticalScrollBarVisibility = Avalonia.Controls.Primitives.ScrollBarVisibility.Auto, Margin = new Thickness(0,16,0,0) };
        var right = new Grid { RowDefinitions = new RowDefinitions("Auto,Auto,*"), Margin = new Thickness(24) };
        right.Children.Add(toolbar);Grid.SetRow(message,1);right.Children.Add(message);Grid.SetRow(scroll,2);right.Children.Add(scroll);
        var grid = new Grid { ColumnDefinitions = new ColumnDefinitions("Auto,*") }; grid.Children.Add(left); Grid.SetColumn(right, 1); grid.Children.Add(right); Content = grid;
        nav.SelectionChanged += async (_, _) => {message.Text="";if(nav.SelectedIndex!=2)engineUpdatesRequested=false;Render();if(nav.SelectedIndex==5)await addons.Load(Running,snapshot["addonVersion"]?.GetValue<int>()==1);}; nav.SelectedIndex = 0;
        Opened += async (_, _) => { if (smoke && Environment.GetEnvironmentVariable("AGENTPROXY_DEV_SMOKE") != "1") { Environment.ExitCode = 2; Close(); return; } await Act(async () => { await core.Call(["start"]); engineUpdatesRequested=false;connectionEngine=null;await Refresh(); }); if (smoke) await Smoke(); };
        timer.Tick += async (_, _) => await Tick(); timer.Start(); Closed += (_, _) => timer.Stop();
    }
    static string Describe(Exception e) => e is InvalidOperationException ? e.Message : "Не удалось выполнить операцию. Данные профиля не изменены автоматически.";
    async Task Act(Func<Task> work) { if (busy) return; busy = true; epoch++; message.Text = ""; try { await work(); } catch (Exception e) { message.Text = Describe(e); } finally { busy = false; } }
    Task Tick()
    {
        if (busy || polls > 0 || !Running) return Task.CompletedTask;
        if (nav.SelectedIndex == 2) return Poll(async () => { var next = await core.Json(["engine", "status"]); return () => ShowEngine(next); });
        if (nav.SelectedIndex is not (0 or 3)) return Task.CompletedTask;
        return Poll(async () =>
        {
            try { var next = await Load(); return () => { if (Apply(next)) Render(); }; }
            catch (Exception e) { return () => { Lost(); throw new InvalidOperationException(Describe(e)); }; }
        });
    }
    // Background work never takes the gate of user actions. Its answer is dropped if
    // the person has done something since, left the page or is holding a button down:
    // a redraw would swallow that click. The next tick brings the same data.
    internal async Task Poll(Func<Task<Action>> load, string? failure = null)
    {
        int mine = ++epoch, shown = nav.SelectedIndex; polls++;
        bool Current() => mine == epoch && !busy && nav.SelectedIndex == shown && !page.GetVisualDescendants().OfType<Button>().Any(b => b.IsPressed);
        try
        {
            var show = await load();
            if (!Current()) return;
            show();
            if (pollError != null && message.Text == pollError) message.Text = "";
            pollError = null;
        }
        catch (Exception e) { if (Current()) message.Text = pollError = failure ?? Describe(e); }
        finally { polls--; }
    }
    sealed record Answer(JsonObject State, JsonArray? Agents, JsonObject? Engine);
    async Task<Answer> Load()
    {
        var state = await core.Json(["status"]);
        if ((state["protocolVersion"]?.GetValue<int>() ?? 0) < 2) throw new InvalidOperationException("Работает старое ядро AgentProxy. Завершите свои сессии и перезапустите AgentProxy вручную; оно не будет остановлено автоматически.");
        var agents = await DiscoverAgents(state["config"]!);
        JsonObject? engine = null;
        if (connectionEngine == null) { try { engine = await core.Json(["engine", "status"]); } catch { } }
        return new(state, agents, engine);
    }
    /// Returns whether there is anything new to draw.
    bool Apply(Answer next)
    {
        bool changed = !JsonNode.DeepEquals(snapshot, next.State) || next.Engine != null;
        snapshot = next.State; connectionEngine = next.Engine ?? connectionEngine;
        status.Text = $"AgentProxy работает · сессий: {snapshot["sessions"]?.AsArray().Count ?? 0}";
        return ShowAgents(next.Agents) || changed;
    }
    bool ShowAgents(JsonArray? found)
    {
        string? error = found == null ? "Не удалось обновить обнаружение CLI. Показан прежний список. Повторите обновление." : null;
        bool changed = error != discoveryError || found != null && !JsonNode.DeepEquals(installedAgents, found);
        discoveryError = error; installedAgents = found ?? installedAgents;
        return changed;
    }
    void Lost() { snapshot["running"] = false; status.Text = "Связь с AgentProxy потеряна"; }
    async Task Refresh() { try { Apply(await Load()); Render(); if (nav.SelectedIndex == 5) await addons.Load(Running, snapshot["addonVersion"]?.GetValue<int>() == 1); } catch { Lost(); throw; } }
    void ShowEngine(JsonObject next) { bool changed = !JsonNode.DeepEquals(connectionEngine, next); connectionEngine = next; if (changed) Render(); }
    async Task CheckEngine(){connectionEngine=await core.Json(["engine","status"]);Render();}
    async Task UpdateEngine() { connectionEngine=await core.Json(["engine","refresh"]);Render(); }
    async Task InstallEngine() { var version=connectionEngine?["availableVersion"]?.ToString();if(string.IsNullOrEmpty(version)||connectionEngine?["canInstall"]?.GetValue<bool>()!=true)return;connectionEngine=await core.Json(["engine","install"],new JsonObject{["version"]=version}.ToJsonString());Render(); }
    async Task AddEngineFile(string path){connectionEngine=await core.Json(["engine","add"],new JsonObject{["source"]=path}.ToJsonString());Render();}
    async Task ChooseEngine(){var files=await StorageProvider.OpenFilePickerAsync(new FilePickerOpenOptions{Title="Добавить ядро sing-box 1.14.12",AllowMultiple=false});if(files.Count==1){string? path=files[0].TryGetLocalPath();if(path==null)throw new InvalidOperationException("Выберите локальный файл ядра sing-box");await AddEngineFile(path);}}
    static string AddressLabel(string endpoint){if(!Uri.TryCreate(endpoint,UriKind.Absolute,out var uri))return "Адрес недоступен";return $"{uri.Scheme.ToUpperInvariant()} · {uri.Host} · {uri.Port}";}
    async Task Save(JsonObject c) { await core.Call(["config", "set"], c.ToJsonString()); await Refresh(); }
    async Task ConfirmStop() { var dialog = new Window { Title = "Остановить AgentProxy?", Width = 420, Height = 210, WindowStartupLocation = WindowStartupLocation.CenterOwner }; var yes = new Button { Content = "Остановить AgentProxy" }; var no = new Button { Content = "Отмена" }; yes.Click += (_, _) => dialog.Close(true); no.Click += (_, _) => dialog.Close(false); dialog.Content = new StackPanel { Margin = new Thickness(24), Spacing = 16, Children = { Text("Активные управляемые команды потеряют сеть. Продолжить?"), yes, no } }; if (await dialog.ShowDialog<bool>(this)) { await core.Call(["stop"]); snapshot["running"] = false; status.Text = "AgentProxy остановлен"; Render(); } }
    void Render()
    {
        page.Children.Clear(); if (snapshot["config"] == null) { page.Children.Add(Text("Запустите AgentProxy, чтобы загрузить профили и состояние.", 22)); return; }
        page.Children.Add(Text(nav.SelectedItem?.ToString() ?? "Обзор", 24));
        switch (nav.SelectedIndex) { case 1: Agents(); break; case 2: Proxies(); break; case 3: Usage(); break; case 4: Protection(); break; case 5: page.Children.Add(addons); break; case 6: QuickLaunch(); break; default: Overview(); break; }
    }
    HyperlinkButton ReleaseLink() => new() { Content = "Официальный выпуск", NavigateUri = new Uri(connectionEngine?["releaseURL"]?.ToString() is {Length:>0} link ? link : SingBoxRelease.Url) };
    async Task<JsonArray?> DiscoverAgents(JsonNode config)
    {
        try {
            var paths = new JsonObject();
            foreach(var a in config["agents"]!.AsArray()) paths[a!["id"]!.ToString()] = a["executable"]!.ToString();
            return JsonNode.Parse(await core.Call(["discover-agents"], paths.ToJsonString()))!.AsArray();
        } catch { return null; }
    }
    void Overview()
    {
        page.Children.Add(Text("Агенты для следующего запуска",20));
        page.Children.Add(Text("Назначения ниже действуют на новые запуски. Открытые сессии сохраняют прежние маршруты."));
        if(discoveryError!=null)page.Children.Add(Text(discoveryError));
        var table = new Grid { ColumnDefinitions = new ColumnDefinitions("1.2*,1.2*,1.5*,Auto"), RowDefinitions = new RowDefinitions("Auto") };
        void Cell(Control control,int row,int column) { control.Margin = new Thickness(0,8,12,8); Grid.SetRow(control,row); Grid.SetColumn(control,column); table.Children.Add(control); }
        foreach(var (label,col) in new[]{("Агент",0),("Профиль",1),("Защита",2),("Действия",3)})Cell(Text(label),0,col);
        int row=0;
        var visible=installedAgents.OfType<JsonObject>().Where(a=>!hiddenAgents.Contains(a["id"]!.ToString())).ToArray();
        foreach(var found in visible)
        {
            row++;table.RowDefinitions.Add(new RowDefinition(GridLength.Auto));
            string id=found["id"]!.ToString();var agent=Config["agents"]!.AsArray().OfType<JsonObject>().FirstOrDefault(a=>a["id"]!.ToString()==id);
            Cell(Text(found["name"]!.ToString()),row,0);
            if(agent!=null&&found["managed"]?.GetValue<bool>()==true){
                Cell(Text(RouteDrafts.Profile(Config,agent["profileID"]?.ToString())),row,1);
                Cell(Text(RouteDrafts.Mode(agent["mode"]?.ToString())+(RouteDirty(agent)?"\nЕсть черновик":"")),row,2);
                Cell(Actions(Button("Маршрут",()=>{OpenRoute(id);return Task.CompletedTask;}),LaunchButton(agent,id)),row,3);
            }else {Cell(Text("—"),row,1);Cell(Text(found["reason"]?.ToString()??"Запуск не поддерживается"),row,2);}
        }
        page.Children.Add(table);
        if(visible.Length==0)page.Children.Add(Stack(Text("Агенты не найдены или скрыты."),Button("Найти и настроить агентов",()=>{nav.SelectedIndex=1;return Task.CompletedTask;})));
        if(Config["profiles"]!.AsArray().Count==0)page.Children.Add(Button("Добавить прокси-профиль",()=>EditProfile(null)));
        page.Children.Add(Actions(Button("Дополнения",OpenAddons),Button("Быстрый запуск",()=>{nav.SelectedIndex=6;return Task.CompletedTask;})));
        page.Children.Add(Text("Текущие сессии",20));
        var sessions=snapshot["sessions"]!.AsArray();
        if(sessions.Count==0)page.Children.Add(Text("Активных сессий нет."));
        foreach(var session in sessions)page.Children.Add(Text($"{session!["agent"]} · профиль сессии: {session["profile"]} · {RouteDrafts.Mode(session["mode"]?.ToString())} · ошибок прокси: {session["failures"]}"));
        var tokens=TokenUsageSummary.From(snapshot["usage"]?.AsArray());
        var summary=Text($"Профилей: {Config["profiles"]!.AsArray().Count} · сессий: {sessions.Count} · токены: {tokens.Value}");
        ToolTip.SetTip(summary,tokens.Exact);Avalonia.Automation.AutomationProperties.SetName(summary,tokens.Exact);page.Children.Add(summary);
        page.Children.Add(Text("Сеть остальных приложений не меняется."));
    }
    static bool ProtectionBlocks(JsonObject a) => RouteDrafts.Blocks(a["mode"]?.ToString());
    bool Available(JsonObject a) => Running && !RouteDirty(a) && !ProtectionBlocks(a) && !string.IsNullOrEmpty(a["profileID"]?.ToString()) && !hiddenAgents.Contains(a["id"]!.ToString()) && installedAgents.OfType<JsonObject>().Any(f=>f["id"]?.ToString()==a["id"]!.ToString()&&f["managed"]?.GetValue<bool>()==true);
    Button LaunchButton(JsonObject a,string id,Func<bool>? hasChanges=null)
    {
        var button=Button("Открыть в терминале",async()=>{
            if(RouteDirty(a)||hasChanges?.Invoke()==true)throw new InvalidOperationException("Сначала сохраните или отмените черновик маршрута.");
            if(!Available(a))throw new InvalidOperationException("Запуск заблокирован. Проверьте CLI, профиль и выбранный режим защиты в маршруте.");
            core.Launch(id);await Task.CompletedTask;
        });
        button.IsEnabled=Available(a)&&hasChanges?.Invoke()!=true;
        ToolTip.SetTip(button,ProtectionBlocks(a)?"Защита недоступна на этой ОС. Запуск заблокирован; режим автоматически не меняется.":"Для запуска нужны сохранённый маршрут, доступный CLI и выбранный профиль.");
        Avalonia.Automation.AutomationProperties.SetName(button,"Открыть "+a["name"]);
        return button;
    }
    void Agents()
    {
        var rows=Config["agents"]!.AsArray().OfType<JsonObject>().ToArray();
        if(rows.Length==0){page.Children.Add(Text("Нет поддерживаемых агентов в настройках."));return;}
        var picker=new ComboBox { ItemsSource=rows.Select(a=>a["name"]!.ToString()).ToArray(),SelectedIndex=Math.Max(0,Array.FindIndex(rows,a=>a["id"]!.ToString()==selectedAgent)),HorizontalAlignment=HorizontalAlignment.Stretch };
        Avalonia.Automation.AutomationProperties.SetName(picker,"Агент");
        page.Children.Add(Text("Агент"));page.Children.Add(picker);
        picker.SelectionChanged+=(_,_)=>{if(picker.SelectedIndex>=0){selectedAgent=rows[picker.SelectedIndex]["id"]!.ToString();Render();}};
        page.Children.Add(Text("При переключении черновик сохраняется у своего агента. Запуск доступен после сохранения или отмены."));
        var saved=rows[picker.SelectedIndex];string id=saved["id"]!.ToString();var draft=routeDrafts.Value(saved);
        var profiles=Config["profiles"]!.AsArray();
        var names=new[]{"Не выбран"}.Concat(profiles.Select(p=>p!["name"]!.ToString())).ToArray();
        var select=new ComboBox { ItemsSource=names,SelectedIndex=0,HorizontalAlignment=HorizontalAlignment.Stretch };
        for(int i=0;i<profiles.Count;i++)if(profiles[i]!["id"]!.ToString()==draft["profileID"]!.ToString())select.SelectedIndex=i+1;
        var mode=new ComboBox { ItemsSource=new[]{"Guarded — обязательная защита","Только API — без изоляции потомков","Strict — системная изоляция"},SelectedIndex=draft["mode"]!.ToString() switch{"api"=>1,"strict"=>2,_=>0},HorizontalAlignment=HorizontalAlignment.Stretch };
        var path=new TextBox { Text=draft["executable"]!.ToString(),PlaceholderText="Абсолютный путь к исходному CLI" };
        Avalonia.Automation.AutomationProperties.SetName(select,"Прокси-профиль");Avalonia.Automation.AutomationProperties.SetName(mode,"Защита запуска");Avalonia.Automation.AutomationProperties.SetName(path,"Путь CLI");
        var hint=Text("");
        var save=Button("Сохранить",async()=>{
            var latest=await core.Json(["status"]);
            var current=latest["config"]!["agents"]!.AsArray().First(a=>a!["id"]!.ToString()==id)!;
            if(routeBaselines.TryGetValue(id,out var baseline)&&!JsonNode.DeepEquals(baseline,current))throw new InvalidOperationException("Маршрут изменён в другом окне. Черновик сохранён. Сверьте его с текущим состоянием или отмените изменения.");
            var config=latest["config"]!.AsObject();var index=config["agents"]!.AsArray().IndexOf(current);config["agents"]!.AsArray()[index]=routeDrafts.Value(saved);
            await core.Call(["config","set"],config.ToJsonString());routeDrafts.Cancel(id);routeBaselines.Remove(id);await Refresh();message.Text="Сохранено для следующего запуска. Открытые сессии не изменились.";
        });
        var cancel=new Button { Content="Отменить изменения" };
        var check=Button("Проверить прокси",async()=>{if(RouteDirty(saved))throw new InvalidOperationException("Сначала сохраните или отмените черновик.");await core.Call(["check",id]);message.Text="Прокси отвечает по TCP/TLS. Авторизация и API не проверялись.";});
        var launch=LaunchButton(saved,id);
        void Update(){
            var next=(JsonObject)saved.DeepClone();next["profileID"]=select.SelectedIndex>0?profiles[select.SelectedIndex-1]!["id"]!.ToString():"";next["mode"]=mode.SelectedIndex switch{1=>"api",2=>"strict",_=>"guarded"};next["executable"]=path.Text??"";
            if(!routeBaselines.ContainsKey(id))routeBaselines[id]=(JsonObject)saved.DeepClone();
            routeDrafts.Set(next);bool dirty=RouteDirty(saved);save.IsEnabled=dirty;cancel.IsEnabled=dirty;check.IsEnabled=!dirty&&!string.IsNullOrEmpty(saved["profileID"]?.ToString());launch.IsEnabled=Available(saved);hint.Text=dirty?"Для нового запуска: сохраните или отмените изменения. Открытые сессии не изменятся.":"";
        }
        // Cancelling a local draft needs no core operation and must work during any other.
        cancel.Click+=(_,_)=>{routeDrafts.Cancel(id);routeBaselines.Remove(id);select.SelectedIndex=0;for(int i=0;i<profiles.Count;i++)if(profiles[i]!["id"]!.ToString()==saved["profileID"]!.ToString())select.SelectedIndex=i+1;mode.SelectedIndex=saved["mode"]!.ToString() switch{"api"=>1,"strict"=>2,_=>0};path.Text=saved["executable"]!.ToString();Update();};
        select.SelectionChanged+=(_,_)=>Update();mode.SelectionChanged+=(_,_)=>Update();path.PropertyChanged+=(_,e)=>{if(e.Property==TextBox.TextProperty)Update();};Update();
        page.Children.Add(Stack(Text(saved["name"]!.ToString(),20),Text($"Сохранено: {RouteDrafts.Profile(Config,saved["profileID"]?.ToString())} · {RouteDrafts.Mode(saved["mode"]?.ToString())}"),Text("Прокси-профиль"),select,Text("Защита запуска"),mode,Text("Guarded и Strict на Windows/Linux блокируют запуск. «Только API» выбирается явно и допускает прямые соединения потомков."),Text("Путь к исходному CLI"),path,hint,Actions(save,cancel),Actions(check,launch)));
        page.Children.Add(new Separator());page.Children.Add(Text("Обнаружение и видимость",20));
        if(discoveryError!=null)page.Children.Add(Text(discoveryError));
        page.Children.Add(Button("Обновить список",async()=>{ShowAgents(await DiscoverAgents(Config));Render();}));
        foreach(var found in installedAgents.OfType<JsonObject>()){
            string foundId=found["id"]!.ToString();
            var visible=new CheckBox{Content=found["name"]!.ToString(),IsChecked=!hiddenAgents.Contains(foundId)};
            visible.IsCheckedChanged+=(_,_)=>{var next=new HashSet<string>(hiddenAgents);if(visible.IsChecked==true)next.Remove(foundId);else next.Add(foundId);try{Directory.CreateDirectory(core.DataDirectory);File.WriteAllText(Path.Combine(core.DataDirectory,"agent-visibility.json"),System.Text.Json.JsonSerializer.Serialize(next));hiddenAgents=next;}catch{message.Text="Видимость не сохранена. Проверьте доступ к каталогу данных.";}};page.Children.Add(visible);
            page.Children.Add(Text(found["path"]!.ToString()));if(found["managed"]?.GetValue<bool>()!=true)page.Children.Add(Text(found["reason"]?.ToString()??"Запуск не поддерживается"));
        }
        page.Children.Add(Text("Видимость меняет только обзор и быстрый запуск. CLI, профили и сессии сохраняются."));
    }
    void QuickLaunch()
    {
        page.Children.Add(Text("Используется сохранённый маршрут. Терминал не выбирает рабочую папку. Выполните команду в каталоге проекта; проектные дополнения подключатся только в выбранных папках."));
        foreach(var a in Config["agents"]!.AsArray().OfType<JsonObject>().Where(a=>!hiddenAgents.Contains(a["id"]!.ToString()))){
            page.Children.Add(Text(a["name"]!.ToString(),20));page.Children.Add(LaunchButton(a,a["id"]!.ToString()));page.Children.Add(new SelectableTextBlock{Text=core.TerminalCommand(a["id"]!.ToString()),TextWrapping=TextWrapping.Wrap});
        }
        page.Children.Add(Button("Настроить дополнения и папки",OpenAddons));
    }
    Task BeginEngineCheck()=>Poll(async()=>{var next=await core.Json(["engine","updates"]);return ()=>ShowEngine(next);},"Не удалось проверить выпуски. Повторите проверку.");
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
            Orientation = Orientation.Vertical, Spacing = 12,
            Children = { Button("Добавить профиль", () => EditProfile(null)), exclusions }
        };
        if(!engineUpdatesRequested && Running) {engineUpdatesRequested=true;_ = BeginEngineCheck();}
        var panel=KernelPresentation.From(connectionEngine);
        var engineBox=Stack(Text("Ядро sing-box",22),Text(panel.Status));
        if(EngineUpdating)engineBox.Children.Add(new ProgressBar{Minimum=0,Maximum=100,Value=connectionEngine?["progress"]?.GetValue<int>()??0,IsIndeterminate=connectionEngine?["updateState"]?.ToString()=="checking"});
        if(panel.Notice!=null)engineBox.Children.Add(Text(panel.Notice));
        if(panel.Primary!=null){var install=Button(panel.Primary,InstallEngine);install.Classes.Add("accent");engineBox.Children.Add(install);}
        var check=Button("Проверить обновления",UpdateEngine);check.IsEnabled=!EngineUpdating;engineBox.Children.Add(check);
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
    async Task Smoke() { if(ConnectionAcceptance.Enabled){await ConnectionAcceptance.Run(core,this,page);if(Application.Current?.ApplicationLifetime is IClassicDesktopStyleApplicationLifetime acceptance)acceptance.Shutdown(Environment.ExitCode);return;} try { if (snapshot["config"] == null) throw new InvalidOperationException("No core"); await DesktopSmoke.Run(core, this, page); Environment.ExitCode = 0; } catch (Exception error) { Console.WriteLine(System.Text.Json.JsonSerializer.Serialize(new{desktopSmoke="failed",phase=DesktopSmoke.Phase,errorClass=error.GetType().Name,regressionCheck=ProfileAndAgentSmoke.CheckNumber})); Environment.ExitCode = 1; } finally { await DesktopSmoke.Cleanup(core);if (Application.Current?.ApplicationLifetime is IClassicDesktopStyleApplicationLifetime d) d.Shutdown(Environment.ExitCode); } }
    public Task SmokeRefresh(){epoch++;return Refresh();}
    internal bool SmokeTicking=>polls>0;
    internal Task SmokeTick()=>Tick();
    internal void SetPreviewSnapshot(JsonObject state, JsonArray discovered) { snapshot = (JsonObject)state.DeepClone(); installedAgents = (JsonArray)discovered.DeepClone(); connectionEngine = new JsonObject { ["state"] = "missing", ["message"] = "Ядро не установлено" }; engineUpdatesRequested = true; Render(); }
    public Task AcceptanceAddEngine(string path)=>AddEngineFile(path);
    public bool SmokeLaunchBlocked()=>page.GetVisualDescendants().OfType<Button>().Where(b=>b.Content?.ToString()=="Открыть в терминале").Count(b=>!b.IsEnabled)==3;
    public void SmokePage(int index) { nav.SelectedIndex = index; Render(); }
    internal void SmokeAgent(string id) { selectedAgent=id; }
}
