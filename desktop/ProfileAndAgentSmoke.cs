using Avalonia.Controls;
using Avalonia.Interactivity;
using Avalonia.VisualTree;
using System.Text.Json.Nodes;

namespace AgentProxy.Desktop;

// Synthetic regression scenarios run by the existing isolated native smoke.
static class ProfileAndAgentSmoke
{
    public static int CheckNumber { get; private set; }
    static void Require(bool value, string message) { CheckNumber++; if (!value) throw new InvalidOperationException(message); }
    static async Task Wait(Func<bool> condition) { for (int i=0;i<100;i++) { if(condition())return; await Task.Delay(40); } throw new InvalidOperationException("Profile/agent smoke timed out"); }
    public static async Task Run(CoreBridge core, MainWindow window)
    {
        var snapshot=await core.Json(["status"]); var config=snapshot["config"]!.AsObject();
        var original=(JsonObject)config.DeepClone();
        string id="draft-"+Guid.NewGuid().ToString("N");
        try
        {
            config["profiles"]!.AsArray().Add(new JsonObject{["id"]=id,["name"]="Synthetic alternate",["endpoint"]="http://127.0.0.1:9"});
            config["agents"]!.AsArray()[0]!["mode"]="api";
            await core.Call(["config","set"],config.ToJsonString());
            await window.SmokeRefresh();window.SmokeAgent(config["agents"]!.AsArray()[0]!["id"]!.ToString());
            await BackgroundRefreshSmoke.Run(core,window,Require,Wait);
            await core.Call(["config","set"],config.ToJsonString());await window.SmokeRefresh();window.SmokePage(1);
            var combos=window.GetVisualDescendants().OfType<ComboBox>().Skip(1).ToArray();
            TextBox[] Paths()=>window.GetVisualDescendants().OfType<TextBox>().Where(x=>x.PlaceholderText=="Абсолютный путь к исходному CLI").ToArray();
            var paths=Paths();
            Button Find(string text)=>window.GetVisualDescendants().OfType<Button>().First(b=>b.Content?.ToString()==text);
            // The configuration was restored behind the page's back: drop what it still shows as a draft.
            Find("Отменить изменения").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            var check=Find("Проверить прокси");var launch=Find("Открыть в терминале");
            Require(check.IsEnabled&&launch.IsEnabled,"Saved API configuration must allow its actions");
            int before=combos[0].SelectedIndex;combos[0].SelectedIndex=combos[0].ItemCount-1;
            Require(!check.IsEnabled&&!launch.IsEnabled,"A to B draft still allows saved-route actions");
            Find("Отменить изменения").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            await Wait(()=>combos[0].SelectedIndex==before&&check.IsEnabled&&launch.IsEnabled);
            Require(combos[0].SelectedIndex==before&&check.IsEnabled&&launch.IsEnabled,"Cancel did not restore saved actions");
            combos[1].SelectedIndex=2;
            Require(!check.IsEnabled&&!launch.IsEnabled,"API to Strict draft still allows API actions");
            Find("Отменить изменения").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            paths[0].Text="/synthetic/changed-cli";
            Require(!check.IsEnabled&&!launch.IsEnabled,"Changed path still allows saved executable actions");
            Find("Отменить изменения").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            combos[0].SelectedIndex=combos[0].ItemCount-1;
            Find("Сохранить").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            await Wait(()=>!window.GetVisualDescendants().Contains(check));
            var persisted=await core.Json(["status"]);
            Require(persisted["config"]!["agents"]![0]!["profileID"]!.ToString()==id,"Saved profile selection differs from draft");
            Require(Find("Проверить прокси").IsEnabled&&Find("Открыть в терминале").IsEnabled,"Successful save did not restore actions");
            combos=window.GetVisualDescendants().OfType<ComboBox>().Skip(1).ToArray();
            check=Find("Проверить прокси");combos[1].SelectedIndex=2;
            Find("Сохранить").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            await Wait(()=>!window.GetVisualDescendants().Contains(check));
            persisted=await core.Json(["status"]);
            Require(persisted["config"]!["agents"]![0]!["mode"]!.ToString()=="strict"&&!Find("Открыть в терминале").IsEnabled,"Saved Strict selection did not block launch");
            paths=Paths();
            paths[0].Text=OperatingSystem.IsWindows()?@"C:\synthetic\changed.exe":"/synthetic/changed-cli";
            string expectedPath=paths[0].Text!;
            check=Find("Проверить прокси");Require(!check.IsEnabled,"Unsaved executable path still allows checks");
            Find("Сохранить").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            await Wait(()=>!window.GetVisualDescendants().Contains(check));
            persisted=await core.Json(["status"]);
            Require(persisted["config"]!["agents"]![0]!["executable"]!.ToString()==expectedPath,"Saved path differs from draft");

            int attempts=0;
            Func<JsonObject,Task> persist=draft=>{attempts++;return attempts==1?Task.FromException(new InvalidOperationException("Synthetic storage write failed")):Task.CompletedTask;};
            var editor=new ProxyEditor(core,null,persist);
            var dialog=editor.ShowDialog<JsonObject?>(window);
            await editor.SmokePaste("socks5://synthetic:fixture-only@127.0.0.1:1080","synthetic","fixture-only","127.0.0.1");
            editor.SmokeSave();await Wait(()=>attempts==1);
            await Task.Delay(100);
            Require(!dialog.IsCompleted,"Storage failure closed and discarded the draft");
            await editor.SmokeLoaded("synthetic","fixture-only");
            editor.SmokeSave();await Wait(()=>dialog.IsCompleted);
            Require(await dialog!=null&&attempts==2,"Draft retry did not complete");

            int resolutions=0;
            var uncertain=new ProxyEditor(core,null,_=>++resolutions==1?Task.FromException(new ProfileSavePendingException()):Task.CompletedTask);
            var uncertainDialog=uncertain.ShowDialog<JsonObject?>(window);
            await uncertain.SmokePaste("http://fixture:fixture-only@127.0.0.1:9","fixture","fixture-only","127.0.0.1");
            uncertain.SmokeSave();await Wait(()=>resolutions==1);await Task.Delay(100);
            Require(!uncertainDialog.IsCompleted,"Unknown acknowledgement was treated as a completed save");
            Require(uncertain.GetVisualDescendants().OfType<TextBlock>().Any(x=>x.Text?.Contains("неизвестен")==true),"Unknown acknowledgement was shown as a definite failure");
            Require(uncertain.GetVisualDescendants().OfType<TextBox>().Where(x=>x.PlaceholderText=="Пароль").All(x=>!x.IsEnabled),"Unconfirmed draft remained editable");
            await uncertain.SmokeLoaded("fixture","fixture-only");uncertain.SmokeSave();await Wait(()=>uncertainDialog.IsCompleted);
            Require(await uncertainDialog!=null,"Read-only confirmation did not close the editor");

            // A lost receipt must allow read-only reconciliation and explicit
            // return to editing, while keeping the entered credentials in memory.
            int recoveryPosts = 0, comparisons = 0; bool acceptedComparison = false;
            var lost = new ProxyEditor(core, null,
                _ => { recoveryPosts++; return Task.FromException(new ProfileSavePendingException()); },
                () => { comparisons++; return Task.FromResult<ProfileEditorRecovery?>(new ProfileEditorRecovery(42, new JsonObject{["name"]="Current external profile",["endpoint"]="http://current.invalid:9"}, () => acceptedComparison = true)); });
            var lostDialog = lost.ShowDialog<JsonObject?>(window);
            await lost.SmokePaste("http://fixture:fixture-only@127.0.0.1:9", "fixture", "fixture-only", "127.0.0.1");
            lost.SmokeSave(); await Task.Delay(150);
            Require(lost.GetVisualDescendants().OfType<Button>().Any(x => x.Content?.ToString() == "Сверить с AgentProxy"), "Lost receipt has no editor recovery action");
            lost.GetVisualDescendants().OfType<Button>().Single(x=>x.Content?.ToString()=="Сверить с AgentProxy").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            await Wait(()=>comparisons==1);
            Require(!lostDialog.IsCompleted&&!acceptedComparison&&recoveryPosts==1,"Comparison replayed or confirmed the unknown mutation");
            await lost.SmokeLoaded("fixture","fixture-only");
            Require(lost.GetVisualDescendants().OfType<TextBlock>().Any(x=>x.Text?.Contains("Current external profile")==true),"Current state missing from comparison");
            lost.GetVisualDescendants().OfType<Button>().Single(x=>x.Content?.ToString()=="Продолжить редактирование с этой версией").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            Require(acceptedComparison&&recoveryPosts==1,"Accepting comparison posted the draft again");
            Require(lost.GetVisualDescendants().OfType<TextBox>().Where(x=>x.PlaceholderText=="Пароль").All(x=>x.IsEnabled),"Explicit comparison did not unlock the preserved draft");
            Require(lost.GetVisualDescendants().OfType<CheckBox>().All(x=>x.IsChecked==false),"Unconfirmed credentials would be resent without deliberate opt-in");
            await lost.SmokeLoaded("fixture","fixture-only");
            lost.Close(null); await lostDialog;

            await ProfileCredentialRecoverySmoke.Run(core, window);

            var linkEditor = new ProxyEditor(core, null);
            var linkDialog = linkEditor.ShowDialog<JsonObject?>(window);
            await linkEditor.SmokePaste("vless://00112233-4455-6677-8899-aabbccddeeff@127.0.0.1:443?security=tls&type=ws&path=%2Fsynthetic", "00112233-4455-6677-8899-aabbccddeeff", "", "127.0.0.1");
            linkEditor.SmokeOptions("path=%2Fsynthetic&security=tls&type=ws");
            linkEditor.SmokeSave();
            var linkProfile = await linkDialog ?? throw new InvalidOperationException("Link draft failed");
            var linkState = await core.Json(["status"]);
            await core.Json(["profile-save"], new JsonObject { ["operationVersion"] = 2, ["expectedRevision"] = linkState["configRevision"]!.DeepClone(), ["profile"] = new JsonObject { ["id"] = linkProfile["id"]!.DeepClone(), ["name"] = "Synthetic link", ["endpoint"] = linkProfile["endpoint"]!.DeepClone() }, ["credentials"] = linkProfile["credentials"]!.DeepClone() }.ToJsonString());
            var linkReopened = new ProxyEditor(core, linkProfile);
            var linkReopenDialog = linkReopened.ShowDialog<JsonObject?>(window);
            await linkReopened.SmokeLoaded("00112233-4455-6677-8899-aabbccddeeff", "");
            linkReopened.SmokeOptions("path=%2Fsynthetic&security=tls&type=ws");
            linkReopened.SmokeServerChange(); linkReopened.SmokeOptions(""); linkReopened.Close(null); await linkReopenDialog;

            // Opening a new editor must capture a fresh revision, even if a
            // different window edited config while this page was idle.
            await core.Call(["config","set"],persisted["config"]!.ToJsonString());
            window.SmokePage(2);
            Find("Добавить профиль").RaiseEvent(new RoutedEventArgs(Button.ClickEvent));
            await Wait(()=>window.OwnedWindows.OfType<ProxyEditor>().Any());
            var actual=window.OwnedWindows.OfType<ProxyEditor>().Single();
            await actual.SmokePaste("http://127.0.0.1:9","","","127.0.0.1");
            actual.SmokeSave();
            await Wait(()=>!window.OwnedWindows.Contains(actual));
            var afterOpen=await core.Json(["status"]);
            Require(afterOpen["config"]!["profiles"]!.AsArray().Count==config["profiles"]!.AsArray().Count+1,"Fresh editor did not commit against the current revision");
        }
        finally { await core.Call(["config","set"],original.ToJsonString());await window.SmokeRefresh(); }
    }
}
