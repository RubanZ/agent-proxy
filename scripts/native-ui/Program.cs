using AgentProxy.Desktop;
using Avalonia;
using Avalonia.Controls;
using Avalonia.Headless;
using Avalonia.Interactivity;
using Avalonia.Input;
using Avalonia.Input.Raw;
using Avalonia.Media.Imaging;
using Avalonia.Media.TextFormatting;
using Avalonia.Styling;
using Avalonia.Threading;
using Avalonia.VisualTree;
using System.Text.Json.Nodes;

internal static class Program
{
    static string root = "", output = "";
    static Control screen = null!;
    static Func<bool> operationRunning = () => false;
    [STAThread] public static void Main(string[] args)
    {
        root = Path.GetFullPath(args[0]); output = Path.GetFullPath(args[1]); Directory.CreateDirectory(output);
        var state = Path.Combine(output,"isolated-state"); Directory.CreateDirectory(state);
        var fixtureState=Path.Combine(state,"fixture-state.json"); if(File.Exists(fixtureState))File.Delete(fixtureState);
        Environment.SetEnvironmentVariable("AGENTPROXY_DEV_HOME",state);
        Environment.SetEnvironmentVariable("AGENTPROXY_DEV_CLI",Path.Combine(root,"scripts/native-ui/fake_cli.py"));
        AppBuilder.Configure<App>().UseHeadless(new AvaloniaHeadlessPlatformOptions { UseHeadlessDrawing = false }).UseSkia().SetupWithoutStarting();
        SynchronizationContext.SetSynchronizationContext(new AvaloniaSynchronizationContext());
        var task = Run();
        while(!task.IsCompleted) { Dispatcher.UIThread.RunJobs(); Thread.Sleep(10); }
        task.GetAwaiter().GetResult();
    }
    static void Require(bool ok,string detail) { if(!ok)throw new InvalidOperationException(detail); }
    static IEnumerable<Button> Buttons => screen.GetVisualDescendants().OfType<Button>();
    static string Label(Button button) => button.Content is TextBlock text ? text.Text ?? "" : button.Content?.ToString() ?? "";
    static IEnumerable<TextBlock> Texts => screen.GetVisualDescendants().OfType<TextBlock>();
    static string RenderedText(TextBlock text) => string.Concat(text.TextLayout.TextLines.SelectMany(line=>line.TextRuns).OfType<ShapedTextRun>().Select(run=>run.Text.ToString()));
    static async Task Click(string label)
    {
        Buttons.Single(b=>Label(b)==label).RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
        for(int i=0;i<500;i++) { await Task.Delay(20); Dispatcher.UIThread.RunJobs(); if(!operationRunning())break; }
        Require(!operationRunning(),"UI operation did not settle");
        Layout();
    }
    static void Layout() { screen.Measure(new Size(1080,1800)); screen.Arrange(new Rect(0,0,1080,1800)); Dispatcher.UIThread.RunJobs(); }
    static void Capture(string name,int height=1000)
    {
        Layout();using var bitmap=new RenderTargetBitmap(new PixelSize(1080,height),new Vector(96,96));bitmap.Render(screen);using var file=File.Create(Path.Combine(output,name+".png"));bitmap.Save(file,PngBitmapEncoderOptions.Default);
    }
    static async Task Run()
    {
        await NativeUiTests.Run();
        var fixture=JsonNode.Parse(File.ReadAllText(Path.Combine(root,"scripts/fixtures/native-ui.json")))!.AsObject();
        var window=new MainWindow(false){ShowActivated=false,Width=1080,Height=1000}; window.SetPreviewSnapshot(fixture["snapshot"]!.AsObject(),fixture["discovered"]!.AsArray());
        // Headless creates only a virtual root; no native window or OS activation exists.
        window.Show(); await Task.Delay(150); screen=window;
        foreach(var theme in new[]{ThemeVariant.Light,ThemeVariant.Dark}) {
            Application.Current!.RequestedThemeVariant=theme;
            window.SmokePage(0);Capture("avalonia-overview-"+theme);
            Require(Texts.Any(t=>t.Text?.Contains("Личный — длинное")==true),"Real profile name missing");
            var launches=Buttons.Where(b=>Label(b)=="Открыть в терминале").ToArray();
            Require(launches.Length==3&&launches.Count(b=>!b.IsEnabled)==2,"Guarded/Strict must stay blocked: "+string.Join(',',launches.Select(b=>b.IsEnabled)));
            window.SmokePage(1);Capture("avalonia-route-"+theme);
            var focusable=Buttons.First(b=>b.IsEnabled);
            Require(focusable.Focus(),"Keyboard focus unavailable");
            window.KeyPress(Key.Tab,RawInputModifiers.None,PhysicalKey.Tab,"\t");window.KeyRelease(Key.Tab,RawInputModifiers.None,PhysicalKey.Tab,"\t");
            Require(window.FocusManager?.GetFocusedElement()!=null,"Tab navigation lost focus");
            var path=screen.GetVisualDescendants().OfType<TextBox>().Single(t=>t.PlaceholderText=="Абсолютный путь к исходному CLI");path.Text="/fixture/changed";
            window.SmokePage(0);window.SmokePage(1);Layout();
            Require(screen.GetVisualDescendants().OfType<TextBox>().Any(t=>t.Text=="/fixture/changed"),"Navigation lost route draft");
            await Click("Отменить изменения");
            window.SmokePage(3);Capture("avalonia-usage-"+theme);
        }
        var panel=new AddonsPanel(new CoreBridge());
        operationRunning=()=>panel.IsWorking;
        window.Content=new ScrollViewer{Content=new Border{Padding=new Thickness(24),Child=panel}}; window.Height=1800;screen=window;
        await panel.Load(true,true);Layout();Capture("avalonia-addons-list");
        await Click("Открыть «"+fixture["addon"]!["spec"]!["name"]+"»");Capture("avalonia-addon-card",1800);
        Application.Current!.RequestedThemeVariant=ThemeVariant.Light;Capture("avalonia-addon-card-Light",1800);
        var keyButton=Buttons.Single(b=>Label(b)=="Задать «FIXTURE_TOKEN»…");
        Require(keyButton.GetVisualDescendants().OfType<TextBlock>().Any(t=>RenderedText(t)=="Задать «FIXTURE_TOKEN»…"),"Rendered key identifier lost underscores");
        Require(Avalonia.Automation.AutomationProperties.GetName(keyButton)=="Задать «FIXTURE_TOKEN»…","Accessible key name differs");
        Require(Avalonia.Automation.Peers.ControlAutomationPeer.CreatePeerForElement(keyButton)?.GetName()=="Задать «FIXTURE_TOKEN»…","Automation peer key name differs");
        Require(!Buttons.Any(b=>Label(b)=="Выключить"),"Disabled add-on offers Disable");
        Require(!Buttons.Any(b=>Label(b)=="Удалить ключ «FIXTURE_TOKEN»…"),"Absent key offers Delete");

        Application.Current.RequestedThemeVariant=ThemeVariant.Dark;
        await Click("Посмотреть обновление…");await Click("Скачать и просмотреть");Capture("avalonia-addon-review",1800);
        Application.Current.RequestedThemeVariant=ThemeVariant.Light;Capture("avalonia-addon-review-Light",1800);
        Application.Current.RequestedThemeVariant=ThemeVariant.Dark;
        Require(Texts.Any(t=>t.Text=="Было")&&Texts.Any(t=>t.Text=="Станет"),"Update comparison missing");
        var reviewCommands=screen.GetVisualDescendants().OfType<SelectableTextBlock>().Select(t=>t.Text??"").ToArray();
        Require(reviewCommands.Any(t=>t==fixture["addon"]!["components"]![1]!["detail"]!.ToString())&&reviewCommands.Any(t=>t==fixture["preview"]!["components"]![1]!["detail"]!.ToString()),"Shared old/new exact commands not rendered");

        Require(!Buttons.Single(b=>Label(b)=="Обновить до этой версии").IsEnabled,"Update consent not gated");
        screen.GetVisualDescendants().OfType<CheckBox>().Single(c=>c.Content?.ToString()=="Я проверил состав и риски этой версии").IsChecked=true;
        await Click("Обновить до этой версии");
        Require(Texts.Any(t=>t.Text?.Contains("Выключено")==true),"Update switched disabled add-on on");
        Require(screen.GetVisualDescendants().OfType<SelectableTextBlock>().Any(t=>t.Text?.Contains("@fixture/helper@2")==true),"Installed command differs from shared preview");
        await Click("Посмотреть обновление…");
        screen.GetVisualDescendants().OfType<TextBox>().Single(t=>t.PlaceholderText=="Ветка, тег или коммит").Text="file-only";
        await Click("Скачать и просмотреть");
        Require(Texts.Any(t=>t.Text?.Contains("Команды не изменились, но содержимое файлов изменилось")==true),"File-only change not explained");
        Require(screen.GetVisualDescendants().OfType<SelectableTextBlock>().Count(t=>t.Text?.Contains("@fixture/helper@2")==true)==2,"File-only review must show both exact command sets");
        Application.Current.RequestedThemeVariant=ThemeVariant.Light;Capture("avalonia-addon-files-diff-Light",1800);
        Application.Current.RequestedThemeVariant=ThemeVariant.Dark;Capture("avalonia-addon-files-diff",1800);
        await Click("Отмена");

        await Click("Задать «FIXTURE_TOKEN»…");
        screen.GetVisualDescendants().OfType<TextBox>().Single().Text="synthetic-test-only";await Click("Сохранить ключ");
        Require(!Texts.Any(t=>t.Text?.Contains("synthetic-test-only")==true),"Key displayed");
        var keyState=JsonNode.Parse(File.ReadAllText(Path.Combine(output,"isolated-state/fixture-state.json")))!;
        Require(keyState["lastKeyArgument"]?.ToString()=="FIXTURE_TOKEN","Real CLI argument lost underscore");
        Require(Buttons.Any(b=>Label(b)=="Заменить «FIXTURE_TOKEN»…")&&Buttons.Any(b=>Label(b)=="Удалить ключ «FIXTURE_TOKEN»…"),"Set key actions missing");
        foreach(var button in Buttons.Where(b=>Label(b).Contains("FIXTURE_TOKEN"))) {
            Require(button.GetVisualDescendants().OfType<TextBlock>().Any(t=>RenderedText(t)==Label(button)),"Set/delete rendered identifier differs");
            Require(Avalonia.Automation.AutomationProperties.GetName(button)==Label(button),"Set/delete accessible identifier differs");
            Require(Avalonia.Automation.Peers.ControlAutomationPeer.CreatePeerForElement(button)?.GetName()==Label(button),"Set/delete automation peer identifier differs");
        }
        Application.Current.RequestedThemeVariant=ThemeVariant.Light;Capture("avalonia-addon-key-set-Light",1800);
        Application.Current.RequestedThemeVariant=ThemeVariant.Dark;

        await Click("Удалить ключ «FIXTURE_TOKEN»…");await Click("Подтвердить удаление");
        keyState=JsonNode.Parse(File.ReadAllText(Path.Combine(output,"isolated-state/fixture-state.json")))!;
        Require(keyState["lastKeyArgument"]?.ToString()=="FIXTURE_TOKEN"&&keyState["lastKeyOperation"]?.ToString()=="delete","Delete CLI argument differs");
        Require(!Buttons.Any(b=>Label(b)=="Удалить ключ «FIXTURE_TOKEN»…"),"Deleted key still offers Delete");

        await Click("Включить");Require(Texts.Any(t=>t.Text?.Contains("Включено")==true),"Enable failed");
        Require(Buttons.Any(b=>Label(b)=="Выключить"),"Enabled add-on lacks Disable");
        await Click("Выключить");await Click("Удалить дополнение…");await Click("Отмена");
        Require(Texts.Any(t=>t.Text?.Contains("Выключено")==true),"Cancel remove lost add-on");
        await Click("Удалить дополнение…");await Click("Подтвердить удаление");Require(Texts.Any(t=>t.Text=="Дополнений пока нет."),"Remove failed");
        Capture("avalonia-addons-empty");
        await Click("Добавить из Git…");
        screen.GetVisualDescendants().OfType<TextBox>().Single(t=>t.PlaceholderText=="Адрес Git").Text="https://git.invalid/helper";
        await Click("Скачать и просмотреть");
        Require(!Buttons.Single(b=>Label(b)=="Установить эту версию").IsEnabled,"Install consent not gated");
        Capture("avalonia-addon-install",1800);
        screen.GetVisualDescendants().OfType<CheckBox>().Single(c=>c.Content?.ToString()=="Я проверил состав и риски этой версии").IsChecked=true;
        await Click("Установить эту версию");Require(Texts.Any(t=>t.Text?.Contains("Выключено")==true),"First installation enabled add-on");
        foreach(var c in screen.GetVisualDescendants().OfType<CheckBox>().Where(c=>c.Tag?.ToString() is "claude" or "codex"))c.IsChecked=false;
        await Click("Включить");Require(Texts.Any(t=>t.Text?.Contains("Выберите Claude Code")==true),"Empty agent selection accepted");
        screen.GetVisualDescendants().OfType<CheckBox>().Single(c=>c.Tag?.ToString()=="codex").IsChecked=true;
        await Click("Включить");
        var stored=JsonNode.Parse(File.ReadAllText(Path.Combine(output,"isolated-state/fixture-state.json")))!;
        Require(stored["addon"]!["agents"]!.AsArray().Single()!.ToString()=="codex","Agent scope lost");
        Require(!File.ReadAllText(Path.Combine(output,"isolated-state/fixture-state.json")).Contains("synthetic-test-only"),"Key persisted outside key store");
        Capture("avalonia-addon-enabled",1800);
        Console.WriteLine("Headless UI passed: real controls, both themes, route navigation, fail-closed launches, update comparison, consent, keys, enable/disable, removal and cancellation; no native windows");
    }
}
