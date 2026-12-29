using Avalonia;
using Avalonia.Controls;
using Avalonia.Interactivity;
using Avalonia.Threading;
using Avalonia.Media.Imaging;
using Avalonia.VisualTree;
using SkiaSharp;
using System.Text.Json.Nodes;
namespace AgentProxy.Desktop;

static class ConnectionAcceptance
{
    public static bool Enabled => Environment.GetEnvironmentVariable("AGENTPROXY_DEV_LINK_ACCEPTANCE")=="1" && Environment.GetEnvironmentVariable("AGENTPROXY_DEV_SMOKE")=="1" && (Environment.GetEnvironmentVariable("AGENTPROXY_DEV_HOME")?.Contains("ap-link-smoke-")??false);
    static async Task Wait(Func<bool> condition){for(int i=0;i<200;i++){if(condition())return;await Task.Delay(30);}throw new InvalidOperationException("Visible form condition failed");}
    static void Capture(Window window,string name){string directory=Environment.GetEnvironmentVariable("AGENTPROXY_DEV_ACCEPTANCE_DIR")!;using var bitmap=new RenderTargetBitmap(new PixelSize((int)window.Bounds.Width,(int)window.Bounds.Height));bitmap.Render(window);using var file=File.Create(Path.Combine(directory,name+".png"));bitmap.Save(file,PngBitmapEncoderOptions.Default);}
    static bool VisibleProfile(StackPanel page)=>page.GetVisualDescendants().OfType<TextBlock>().Any(x=>x.Text=="Synthetic link");
    static Button Find(StackPanel page,string label)=>page.GetVisualDescendants().OfType<Button>().First(x=>x.Content?.ToString()==label);
    static async Task RenderedFrame(Window window)
    {
        // A model/visual-tree update invalidates layout. Await the actual frame
        // pipeline before measuring or photographing the newly created controls.
        await Dispatcher.UIThread.InvokeAsync(()=>{},DispatcherPriority.Loaded);
        for(int i=0;i<2;i++)
        {
            var completed=new TaskCompletionSource();
            window.RequestAnimationFrame(_=>completed.TrySetResult());
            await completed.Task.WaitAsync(TimeSpan.FromSeconds(5));
            await Dispatcher.UIThread.InvokeAsync(()=>{},DispatcherPriority.Background);
        }
    }
    static Rect ViewportBounds(Window window,Control control)
    {
        if(!window.IsVisible||!control.IsEffectivelyVisible||!control.IsMeasureValid||!control.IsArrangeValid||TopLevel.GetTopLevel(control)!=window)
            throw new InvalidOperationException("Control is not laid out and visible in this window");
        var point=control.TranslatePoint(new Point(),window)??throw new InvalidOperationException("Detached control");
        var bounds=new Rect(point,control.Bounds.Size);
        var viewport=control.GetVisualAncestors().OfType<ScrollViewer>().FirstOrDefault();
        if(bounds.Width<8||bounds.Height<8||!new Rect(window.Bounds.Size).Contains(bounds))
            throw new InvalidOperationException("Control bounds outside window");
        if(viewport!=null)
        {
            var origin=viewport.TranslatePoint(new Point(),window)??throw new InvalidOperationException("Detached viewport");
            if(!new Rect(origin,viewport.Bounds.Size).Contains(bounds))throw new InvalidOperationException("Control outside viewport");
        }
        if(control.GetVisualAncestors().Any(v=>!v.IsEffectivelyVisible||v.Opacity<=0))throw new InvalidOperationException("Invisible ancestor");
        return bounds;
    }
    static JsonObject PixelEvidence(SKBitmap bitmap,Rect bounds)
    {
        int left=(int)Math.Ceiling(bounds.Left),top=(int)Math.Ceiling(bounds.Top),right=(int)Math.Floor(bounds.Right),bottom=(int)Math.Floor(bounds.Bottom);
        if(left<0||top<0||right>bitmap.Width||bottom>bitmap.Height||right<=left||bottom<=top)throw new InvalidOperationException("Invalid pixel region");
        var colors=new HashSet<uint>();int darkest=255,lightest=0,dark=0;
        for(int y=top;y<bottom;y++)for(int x=left;x<right;x++)
        {
            var pixel=bitmap.GetPixel(x,y);int value=(pixel.Red+pixel.Green+pixel.Blue)/3;
            darkest=Math.Min(darkest,value);lightest=Math.Max(lightest,value);if(value<180)dark++;
            colors.Add((uint)(pixel.Red<<16|pixel.Green<<8|pixel.Blue));
        }
        int area=(right-left)*(bottom-top);
        if(colors.Count<8||lightest-darkest<50||dark<Math.Max(12,area/200))throw new InvalidOperationException("Snapshot region has no rendered text or button ink");
        return new JsonObject{["x"]=left,["y"]=top,["width"]=right-left,["height"]=bottom-top,["colors"]=colors.Count,["contrast"]=lightest-darkest,["darkPixels"]=dark};
    }
    static async Task<JsonObject> CaptureList(Window window,StackPanel page,string name)
    {
        var label=page.GetVisualDescendants().OfType<TextBlock>().Single(x=>x.Text=="Synthetic link");
        var result=new JsonObject{["beforeFrameArrangeValid"]=label.IsArrangeValid,["beforeFrameWidth"]=label.Bounds.Width};
        page.GetVisualDescendants().OfType<Expander>().Single(x=>x.Header?.ToString()=="Дополнительно").IsExpanded=true;
        await RenderedFrame(window);
        var controls=new Dictionary<string,Control>{["profileName"]=label,["editButton"]=Find(page,"Изменить"),["deleteButton"]=Find(page,"Удалить"),["engineStatus"]=page.GetVisualDescendants().OfType<TextBlock>().Single(x=>x.Text=="Установлена версия 1.14.12"||x.Text=="1.14.12 — установлена последняя совместимая версия"),["checkEngineButton"]=Find(page,"Проверить целостность"),["addEngineButton"]=Find(page,"Установить из файла…")};
        var bounds=controls.ToDictionary(pair=>pair.Key,pair=>ViewportBounds(window,pair.Value));
        Capture(window,name);
        string directory=Environment.GetEnvironmentVariable("AGENTPROXY_DEV_ACCEPTANCE_DIR")!;
        using var bitmap=SKBitmap.Decode(Path.Combine(directory,name+".png"))??throw new InvalidOperationException("Screenshot decode failed");
        var regions=new JsonObject();foreach(var pair in bounds)regions[pair.Key]=PixelEvidence(bitmap,pair.Value);
        result["regions"]=regions;result["viewportVerified"]=true;result["pixelsVerified"]=true;
        var bad=Environment.GetEnvironmentVariable("AGENTPROXY_DEV_REJECTED_SNAPSHOT");
        if(!string.IsNullOrEmpty(bad))
        {
            using var rejected=SKBitmap.Decode(bad)??throw new InvalidOperationException("Negative control decode failed");
            bool failed=false;try{PixelEvidence(rejected,bounds["profileName"]);}catch(InvalidOperationException){failed=true;}
            if(!failed)throw new InvalidOperationException("Blank historical screenshot passed pixel regression");
            result["blankSnapshotRejected"]=true;
        }
        File.WriteAllText(Path.Combine(directory,name+".json"),result.ToJsonString(new System.Text.Json.JsonSerializerOptions{WriteIndented=true}));
        return result;
    }
    public static async Task Run(CoreBridge core,MainWindow window,StackPanel page)
    {
        var report=new JsonObject{["desktopSmoke"]="passed",["nativeWindow"]=window.IsVisible};
        try{
            window.SmokePage(2);
            bool restart=Environment.GetEnvironmentVariable("AGENTPROXY_DEV_ACCEPTANCE_RESTART")=="1";
            if(!restart){
                var before=await core.Json(["engine","status"]);if(before["state"]?.ToString()!="missing")throw new InvalidOperationException("Expected missing engine");
                await window.AcceptanceAddEngine(Environment.GetEnvironmentVariable("AGENTPROXY_DEV_ACCEPTANCE_ENGINE")!);
                Find(page,"Добавить профиль").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
                await Wait(()=>window.OwnedWindows.OfType<ProxyEditor>().Any());
                var editor=window.OwnedWindows.OfType<ProxyEditor>().Single();
                string port=Environment.GetEnvironmentVariable("AGENTPROXY_DEV_ACCEPTANCE_PORT")!;
                await editor.SmokePaste("vless://00112233-4455-6677-8899-aabbccddeeff@127.0.0.1:"+port+"?type=tcp&security=none","00112233-4455-6677-8899-aabbccddeeff","","127.0.0.1");
                editor.AcceptanceName();await RenderedFrame(editor);Capture(editor,"avalonia-editor");
                editor.AcceptanceSave();await Wait(()=>!window.OwnedWindows.OfType<ProxyEditor>().Any());await Wait(()=>VisibleProfile(page));
                report["saveCapture"]=await CaptureList(window,page,"avalonia-list-after-save");report["formSavedVisible"]=true;
            }else{if(!VisibleProfile(page))throw new InvalidOperationException("Profile absent after GUI restart");report["restartCapture"]=await CaptureList(window,page,"avalonia-list-after-restart");report["restartVisible"]=true;}
            Find(page,"Изменить").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));await Wait(()=>window.OwnedWindows.OfType<ProxyEditor>().Any());
            var reopened=window.OwnedWindows.OfType<ProxyEditor>().Single();await reopened.SmokeLoaded("00112233-4455-6677-8899-aabbccddeeff","");reopened.SmokeOptions("security=none&type=tcp");
            reopened.SmokeServerChange();reopened.SmokeOptions("");reopened.Close(null);await Wait(()=>!window.OwnedWindows.OfType<ProxyEditor>().Any());
            report["profileReopen"]=true;report["listVisible"]=VisibleProfile(page);report["engineReady"]=(await core.Json(["engine","status"]))["state"]?.ToString()=="ready";
        }catch(Exception e){report["desktopSmoke"]="failed";report["errorClass"]=e.GetType().Name;Environment.ExitCode=1;}
        Console.WriteLine(report.ToJsonString());
        // Keep the same isolated service/profile alive for a second GUI launch.
    }
}
